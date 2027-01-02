import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/server_status/data/server_status.dart';
import 'package:cantinarr/features/server_status/logic/server_status_provider.dart';
import 'package:cantinarr/core/widgets/message_text.dart';
import 'package:cantinarr/features/server_status/ui/server_status_notice.dart';
import 'package:cantinarr/features/server_status/ui/server_status_screen.dart';
import 'package:dio/dio.dart';
import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:shared_preferences/shared_preferences.dart';

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  testWidgets('sends nothing while no status page is connected',
      (tester) async {
    final server = _Server();
    await _pump(tester, server, connected: false);
    await tester.pump(const Duration(minutes: 5));
    expect(server.reads, 0);
    expect(find.byIcon(Icons.info_outline), findsNothing);

    // Connecting one reaches the open app through the config refresh.
    _auth(tester).publish(_state(connected: true));
    await _settle(tester);
    expect(server.reads, 1);
    expect(find.text('Slow streams'), findsOneWidget);
    await _close(tester);
  });

  testWidgets('asks once a minute, but only in the foreground', (tester) async {
    final server = _Server();
    await _pump(tester, server);
    expect(server.reads, 1);
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(server.reads, 2);

    for (final state in [
      AppLifecycleState.inactive,
      AppLifecycleState.hidden,
      AppLifecycleState.paused,
    ]) {
      tester.binding.handleAppLifecycleStateChanged(state);
    }
    await tester.pump(const Duration(minutes: 10));
    expect(server.reads, 2, reason: 'a hidden app must stay quiet');

    for (final state in [
      AppLifecycleState.hidden,
      AppLifecycleState.inactive,
      AppLifecycleState.resumed,
    ]) {
      tester.binding.handleAppLifecycleStateChanged(state);
    }
    await _settle(tester);
    expect(server.reads, 3, reason: 'returning shows the current state');
    await _close(tester);
  });

  testWidgets('a failed read keeps the last status, another server drops it',
      (tester) async {
    final server = _Server();
    await _pump(tester, server);
    expect(find.text('Slow streams'), findsOneWidget);

    server.offline = true;
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(find.text('Slow streams'), findsOneWidget);

    _auth(tester).publish(_state(url: 'http://other'));
    await _settle(tester);
    expect(find.text('Slow streams'), findsNothing);
    await _close(tester);
  });

  testWidgets('asks nothing while no screen shows the status', (tester) async {
    final server = _Server();
    await _pump(tester, server);
    _router.go('/movies');
    await _settle(tester);
    final before = server.reads;
    await tester.pump(const Duration(minutes: 10));
    await _settle(tester);
    expect(server.reads, before, reason: 'nobody looks at the answer');

    // Back on Discover it is current again, and keeps asking.
    _router.go('/');
    await _settle(tester);
    expect(server.reads, before + 1);
    expect(find.text('Slow streams'), findsOneWidget);
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(server.reads, before + 2);
    await _close(tester);
  });

  testWidgets('a short visit elsewhere keeps the notice in place',
      (tester) async {
    final server = _Server();
    await _pump(tester, server);
    _router.go('/movies');
    await _settle(tester);
    server.hold = Completer<void>();
    _router.go('/');
    await tester.pumpAndSettle();
    expect(find.text('Slow streams'), findsOneWidget);
    server.hold!.complete();
    await _settle(tester);
    await _close(tester);
  });

  testWidgets('a status nobody could confirm stops showing', (tester) async {
    final server = _Server();
    await _pump(tester, server);
    server.offline = true;
    for (var minute = 0; minute < 5; minute++) {
      await tester.pump(ServerStatusNotifier.interval);
      await _settle(tester);
    }
    expect(find.text('Slow streams'), findsNothing);

    server.offline = false;
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(find.text('Slow streams'), findsOneWidget);
    await _close(tester);
  });

  for (final onScreen in [false, true]) {
    testWidgets(
        'returning after a while does not show the old status '
        '(status screen: $onScreen)', (tester) async {
      final server = _Server();
      await _pump(tester, server);
      if (onScreen) {
        _router.go('/status');
        await _settle(tester);
      }
      for (final state in [
        AppLifecycleState.inactive,
        AppLifecycleState.hidden,
        AppLifecycleState.paused,
      ]) {
        tester.binding.handleAppLifecycleStateChanged(state);
      }
      // A phone that sleeps runs no timers, so only its clock moves.
      server.asleep = const Duration(hours: 8);
      server.hold = Completer<void>();
      for (final state in [
        AppLifecycleState.hidden,
        AppLifecycleState.inactive,
        AppLifecycleState.resumed,
      ]) {
        tester.binding.handleAppLifecycleStateChanged(state);
      }
      await tester.pump();
      expect(find.text('Slow streams'), findsNothing);
      expect(find.text('Could not read the server status.'), findsNothing,
          reason: 'nothing has failed yet');
      server.hold!.complete();
      await _settle(tester);
      expect(find.text('Slow streams'), findsOneWidget);
      await _close(tester);
    });
  }

  testWidgets('an outage comes before maintenance and incidents',
      (tester) async {
    final server = _Server()
      ..body['state'] = 'partial'
      ..body['services'] = [
        {'name': 'Plex', 'state': 'down'},
        {'name': 'Requests', 'state': 'up'},
      ]
      ..body['maintenance'] = [
        {'id': 1, 'title': 'Disk swap', 'description': 'Back soon'},
      ];
    await _pump(tester, server);
    expect(find.text('Plex is not working'), findsOneWidget);
    expect(find.text('2 other messages'), findsOneWidget);
    expect(find.byIcon(Icons.close), findsNothing,
        reason: 'an outage cannot be waved away');

    server.body['services'] = [
      {'name': 'Plex', 'state': 'up'},
    ];
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(find.text('Disk swap'), findsOneWidget);
    expect(find.text('Back soon · 1 other message'), findsOneWidget);
    await _close(tester);
  });

  testWidgets('a closed incident returns only when its text changes',
      (tester) async {
    final server = _Server();
    await _pump(tester, server);
    expect(find.text('Since 20:30 we are on it'), findsOneWidget);
    await tester.tap(find.byIcon(Icons.close));
    await _settle(tester);
    expect(find.text('Slow streams'), findsNothing);
    await _close(tester);

    // Still closed after a restart of the app.
    await _pump(tester, server);
    expect(find.text('Slow streams'), findsNothing);

    (server.body['incidents'] as List).single['updated_at'] =
        '2026-12-30T19:00:00Z';
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(find.text('Slow streams'), findsOneWidget);

    // The screen keeps everything, closed or not.
    await tester.tap(find.byIcon(Icons.close));
    await _settle(tester);
    _router.push('/status');
    await _settle(tester);
    expect(find.text('Slow streams'), findsOneWidget);
    await _close(tester);
  });

  testWidgets('the screen lists every service and says when reading fails',
      (tester) async {
    final server = _Server()
      ..body['state'] = 'partial'
      ..body['services'] = [
        {'name': 'Plex', 'state': 'down'},
        {'name': 'Requests', 'state': 'up'},
        {'name': 'Sign-in', 'state': 'a word from the future'},
      ];
    await _pump(tester, server);
    await tester.tap(find.text('Plex is not working'));
    await _settle(tester);
    expect(find.text('Some things are not working'), findsOneWidget);
    expect(find.text('Not working'), findsOneWidget);
    expect(find.text('Works'), findsOneWidget);
    expect(find.text('Unknown'), findsOneWidget);

    server.offline = true;
    await tester.fling(find.text('Plex'), const Offset(0, 400), 1000);
    await _settle(tester);
    expect(find.text('Could not read the server status.'), findsOneWidget);
    expect(find.text('Plex'), findsOneWidget,
        reason: 'the last known state stays readable');

    // Until nobody can say any more whether it still holds.
    await tester.pump(ServerStatusNotifier.keepFor);
    await _settle(tester);
    expect(find.text('Plex'), findsNothing);
    expect(find.text('Could not read the server status.'), findsOneWidget);
    server.offline = false;
    await tester.pump(ServerStatusNotifier.interval);
    await _settle(tester);
    expect(find.text('Plex'), findsOneWidget);
    expect(find.text('Could not read the server status.'), findsNothing);
    await _close(tester);
  });

  testWidgets('without a status page the screen says so', (tester) async {
    await _pump(tester, _Server(), connected: false);
    _router.push('/status');
    await _settle(tester);
    expect(
        find.text('This server has no status page connected.'), findsOneWidget);
    await _close(tester);
  });

  test('message text drops Markdown marks but keeps ordinary ones', () {
    expect(
      plainMessage('## New\n**Bold** and *soft*, see '
          '[the list](https://example.com/list).\n- one\n- two'),
      'New\nBold and soft, see the list.\n• one\n• two',
    );
    expect(plainMessage('2 * 3 * 4, snake_case_name, 5 > 4'),
        '2 * 3 * 4, snake_case_name, 5 > 4');
  });

  testWidgets('links in a message can be tapped', (tester) async {
    await tester.pumpWidget(const MaterialApp(
        home: MessageText('Vote [here](https://example.com/vote) or at '
            'https://example.com/form.')));
    final links = <String>[];
    tester.widget<Text>(find.byType(Text)).textSpan!.visitChildren((span) {
      if (span is TextSpan && span.recognizer is TapGestureRecognizer) {
        links.add(span.text!);
      }
      return true;
    });
    expect(links, ['here', 'https://example.com/form']);
  });

  test('an unfamiliar state never reads as working', () {
    expect(ServerHealth.parse('degraded'), ServerHealth.unknown);
    expect(ServerHealth.parse(null), ServerHealth.unknown);
    expect(ServerStatus.fromJson(const {}).configured, isFalse);
  });
}

late GoRouter _router;

_Auth _auth(WidgetTester tester) =>
    ProviderScope.containerOf(tester.element(find.byType(ServerStatusNotice)))
        .read(authProvider.notifier) as _Auth;

Future<void> _pump(WidgetTester tester, _Server server,
    {bool connected = true}) async {
  _router = GoRouter(routes: [
    GoRoute(
      path: '/',
      builder: (_, __) => const Scaffold(
        body: Column(children: [
          ServerStatusNotice(),
          Expanded(child: Text('posters')),
        ]),
      ),
    ),
    GoRoute(path: '/status', builder: (_, __) => const ServerStatusScreen()),
    GoRoute(
        path: '/movies', builder: (_, __) => const Scaffold(body: Text('M'))),
  ]);
  final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
    ..httpClientAdapter = server;
  await tester.pumpWidget(ProviderScope(
    key: UniqueKey(),
    overrides: [
      authProvider.overrideWith(() => _Auth(_state(connected: connected))),
      backendClientProvider.overrideWithValue(dio),
      serverStatusClockProvider.overrideWithValue(
          () => tester.binding.clock.now().add(server.asleep)),
    ],
    child: MaterialApp.router(routerConfig: _router),
  ));
  await _settle(tester);
}

/// A read finishes over a few event-loop turns that schedule no frame.
Future<void> _settle(WidgetTester tester) async {
  for (var turn = 0; turn < 5; turn++) {
    await tester.pump(const Duration(milliseconds: 1));
  }
  await tester.pumpAndSettle();
}

/// Ends the poll before the test does, as closing the app would.
Future<void> _close(WidgetTester tester) =>
    tester.pumpWidget(const SizedBox.shrink());

AuthState _state({bool connected = true, String url = 'http://localhost'}) =>
    AuthState(
      connection: BackendConnection(
        serverUrl: url,
        accessToken: 'access',
        refreshToken: 'refresh',
        serverStatus: connected,
      ),
      user: const UserProfile(id: 2, username: 'guest', role: 'user'),
    );

class _Auth extends AuthNotifier {
  _Auth(this.initial);
  final AuthState initial;

  void publish(AuthState value) => state = AsyncData(value);

  @override
  Future<AuthState> build() async => initial;
}

class _Server implements HttpClientAdapter {
  int reads = 0;
  bool offline = false;
  Completer<void>? hold;
  Duration asleep = Duration.zero;
  final Map<String, dynamic> body = {
    'configured': true,
    'state': 'up',
    'services': [
      {'name': 'Plex', 'state': 'up'},
    ],
    'incidents': [
      {
        'id': 7,
        'title': 'Slow streams',
        'content': 'Since **20:30**\nwe are on it',
        'style': 'info',
        'created_at': '2026-12-30T17:00:00Z',
      },
    ],
    'maintenance': <Map<String, dynamic>>[],
  };

  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    if (options.path == '/api/server-status') reads++;
    await hold?.future;
    return ResponseBody.fromString(
        jsonEncode(offline ? {'error': 'unavailable'} : body),
        offline ? 503 : 200,
        headers: {
          'content-type': ['application/json']
        });
  }

  @override
  void close({bool force = false}) {}
}
