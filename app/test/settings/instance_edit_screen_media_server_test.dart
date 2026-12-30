import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/widgets/unsaved_changes_guard.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/features/auth/data/auth_service.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/settings/ui/instance_edit_screen.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';

/// Fake Dio adapter for the Jellyfin editor: serves the instance list and
/// grant rows, answers the connection test and the live library probe, and
/// records every request (method, path, decoded body) for assertions.
class _FakeAdapter implements HttpClientAdapter {
  _FakeAdapter({
    this.instances = const [],
    this.grants = const [],
    // Names differ from their kind labels so a finder for the tile title
    // never also matches the subtitle.
    this.libraries = const [
      {'id': 'lib-movies', 'name': 'Films', 'collection_type': 'movies'},
      {'id': 'lib-shows', 'name': 'Series', 'collection_type': 'tvshows'},
    ],
    this.librariesError,
    this.plexBeginStatus = 0,
    this.mediaAccessError = false,
    this.detailDelay = Duration.zero,
  });

  /// When set, the Plex link begin answers this status with a JSON error
  /// body (404: a server from before Plex instances, whose arr proxy
  /// wildcard answers; 502: the server could not reach plex.tv).
  final int plexBeginStatus;
  final bool mediaAccessError;
  final Duration detailDelay;
  final accounts = <Map<String, dynamic>>[];
  Map<String, dynamic> mediaAccess = {
    'default_library_ids': ['books'],
    'user_ids': [1, 2],
    'policies': <String, dynamic>{}
  };

  final List<Map<String, dynamic>> instances;
  final List<Map<String, dynamic>> grants;
  final List<Map<String, dynamic>> libraries;

  /// The library probe answers 502 with this message when set.
  final String? librariesError;
  final List<({String method, String path, dynamic body})> requests = [];

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    dynamic body;
    if (requestStream != null) {
      final bytes = await requestStream.expand((c) => c).toList();
      if (bytes.isNotEmpty) body = jsonDecode(utf8.decode(bytes));
    }
    final path = options.uri.path;
    requests.add((method: options.method, path: path, body: body));

    dynamic response = <String, dynamic>{};
    if (options.method == 'GET' && path == '/api/instances/media-roots') {
      response = ['/media'];
    } else if (options.method == 'GET' && path == '/api/instances') {
      if (requests.where((r) => r.method == 'GET' && r.path == path).length ==
          1) {
        await Future<void>.delayed(detailDelay);
      }
      response = instances;
    } else if (path.endsWith('/media-access')) {
      if (mediaAccessError) {
        return ResponseBody.fromString('{"error":"unavailable"}', 503,
            headers: {
              'content-type': ['application/json']
            });
      }
      if (options.method == 'PUT') {
        mediaAccess = {
          ...body as Map<String, dynamic>,
          'policies': {
            ...mediaAccess['policies'] as Map<String, dynamic>,
            ...body['policies'] as Map<String, dynamic>
          }
        };
      }
      response = mediaAccess;
    } else if (path == '/api/admin/media-servers/accounts') {
      response = accounts;
    } else if (path.endsWith('/grant-users')) {
      response = grants;
    } else if (options.method == 'GET' && path.endsWith('/users')) {
      response = const [];
    } else if (options.method == 'POST' && path == '/api/instances/test') {
      return ResponseBody.fromString('', 204, headers: {});
    } else if (options.method == 'POST' &&
        path == '/api/instances/plex/link/begin') {
      if (plexBeginStatus != 0) {
        return ResponseBody.fromString(
          '${jsonEncode({'error': 'not found'})}\n',
          plexBeginStatus,
          headers: {
            'content-type': ['text/plain; charset=utf-8'],
          },
        );
      }
      response = {
        'pin_id': 42,
        'code': 'ABCD',
        'url': 'https://app.plex.tv/auth#?code=ABCD'
      };
    } else if (options.method == 'POST' &&
        path == '/api/instances/plex/link/check') {
      response = {'linked': true, 'account': 'cantina-owner'};
    } else if (options.method == 'POST' &&
        path == '/api/instances/plex/servers') {
      response = {
        'servers': [
          {'name': 'Cantina', 'machine_identifier': 'm1'},
          {'name': 'Den', 'machine_identifier': 'm2'},
        ],
      };
    } else if (options.method == 'POST' &&
        path == '/api/instances/media-server/libraries') {
      final error = librariesError;
      if (error != null) {
        // Mirrors Go's http.Error: JSON-shaped body, text/plain content type.
        return ResponseBody.fromString(
          '${jsonEncode({'error': error})}\n',
          502,
          headers: {
            'content-type': ['text/plain; charset=utf-8'],
          },
        );
      }
      response = {
        'server_name': 'Home Jellyfin',
        'version': '10.10.7',
        'libraries': libraries,
      };
    } else if (options.method == 'POST' && path == '/api/instances') {
      final map = body as Map<String, dynamic>;
      response = {...map, 'id': '${map['service_type']}-new'};
    } else if (options.method == 'GET' && path.endsWith('/webhook')) {
      return ResponseBody.fromString(
        '404 page not found\n',
        404,
        headers: {
          'content-type': ['text/plain; charset=utf-8'],
        },
      );
    } else if (options.method == 'PUT') {
      final id = path.split('/').last;
      response = {
        ...body as Map<String, dynamic>,
        'id': id,
        'service_type': 'jellyfin',
      };
    }
    return ResponseBody.fromString(
      jsonEncode(response),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

class _FakeAuthNotifier extends AuthNotifier {
  _FakeAuthNotifier(this.users, this.management);
  final bool management;

  final List<UserSummary> users;

  @override
  Future<AuthState> build() async => AuthState(
        connection: BackendConnection(
          serverUrl: 'http://localhost',
          accessToken: 'access',
          refreshToken: 'refresh',
          mediaAccountManagement: management,
        ),
        user: const UserProfile(id: 1, username: 'admin', role: 'admin'),
      );

  // A fresh, growable copy: the screen sorts what it is handed.
  @override
  Future<List<UserSummary>> listUsers() async => List.of(users);

  @override
  Future<void> refreshConfig() async {}
}

UserSummary _user(int id, String username) => UserSummary(
      id: id,
      username: username,
      role: 'user',
      permissions: const [],
      createdAt: '',
      deviceCount: 0,
      hasPassword: false,
      passwordEnabled: false,
      passkeyEnabled: false,
      hasPendingInvite: false,
    );

const _homeJellyfin = {
  'id': 'jf-a',
  'service_type': 'jellyfin',
  'name': 'Home Jellyfin',
  'url': 'http://jellyfin:8096',
  'is_default': false,
  'sort_order': 0,
  'media_server_config': {
    'public_address': 'https://jf.example.com',
    'library_ids': ['lib-movies', 'lib-gone'],
  },
};

Future<void> _pumpEdit(
  WidgetTester tester, {
  required _FakeAdapter adapter,
  List<UserSummary> users = const [],
  InstanceEditScreen screen = const InstanceEditScreen(),
  Size viewport = const Size(800, 2200),
  double textScale = 1,
  bool management = false,
}) async {
  // Tall viewport so the whole (lazily built) form list is materialized.
  tester.view.physicalSize = viewport;
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.reset);

  final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
    ..httpClientAdapter = adapter;
  final router = GoRouter(
    initialLocation: '/',
    routes: [
      GoRoute(path: '/', builder: (_, __) => const Scaffold(body: SizedBox())),
      GoRoute(path: '/edit', builder: (_, __) => screen),
      GoRoute(
          path: '/settings/users/import',
          builder: (_, state) => Scaffold(
                appBar: AppBar(title: const Text('Shared import workflow')),
                body: Text(
                    'Import source ${state.uri.queryParameters['instanceId']}'),
              )),
    ],
  );
  await tester.pumpWidget(
    ProviderScope(
      overrides: [
        authProvider.overrideWith(() => _FakeAuthNotifier(users, management)),
        backendClientProvider.overrideWithValue(dio),
      ],
      child: MaterialApp.router(
        routerConfig: router,
        builder: (context, child) => MediaQuery(
          data: MediaQuery.of(context).copyWith(
            textScaler: TextScaler.linear(textScale),
          ),
          child: child!,
        ),
      ),
    ),
  );
  await tester.pumpAndSettle();
  router.push('/edit');
  await tester.pumpAndSettle();
}

/// Opens a new-instance form already on the Jellyfin type.
Future<void> _pumpNewJellyfin(
  WidgetTester tester, {
  required _FakeAdapter adapter,
  List<UserSummary> users = const [],
}) async {
  await _pumpEdit(
    tester,
    adapter: adapter,
    users: users,
    screen: const InstanceEditScreen(initialServiceType: 'jellyfin'),
  );
}

Future<void> _fillForm(WidgetTester tester) async {
  await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Home');
  await tester.enterText(
      find.widgetWithText(TextField, 'URL'), 'http://jellyfin:8096');
  await tester.enterText(find.widgetWithText(TextField, 'API Key'), 'key');
}

Future<void> _testConnection(WidgetTester tester) async {
  final test = find.widgetWithText(OutlinedButton, 'Test Connection');
  await tester.ensureVisible(test);
  await tester.tap(test);
  await tester.pumpAndSettle();
}

Future<void> _tapSave(WidgetTester tester, String label) async {
  final save = find.widgetWithText(ElevatedButton, label);
  await tester.ensureVisible(save);
  await tester.tap(save);
  await tester.pumpAndSettle();
}

Iterable<({String method, String path, dynamic body})> _libraryProbes(
        _FakeAdapter adapter) =>
    adapter.requests.where((r) =>
        r.method == 'POST' &&
        r.path == '/api/instances/media-server/libraries');

void main() {
  for (final type in ['plex', 'jellyfin', 'emby', 'audiobookshelf']) {
    testWidgets('$type saved instance opens import with that server selected',
        (tester) async {
      final adapter = _FakeAdapter(instances: [
        {..._homeJellyfin, 'service_type': type}
      ]);
      await _pumpEdit(tester,
          adapter: adapter,
          screen:
              InstanceEditScreen(instanceId: 'jf-a', initialServiceType: type));
      await tester.tap(find.text('Import users'));
      await tester.pumpAndSettle();
      expect(find.text('Import source jf-a'), findsOneWidget);
      expect(
          adapter.requests
              .where((r) => r.method == 'POST' && r.path == '/api/instances'),
          isEmpty);
    });
  }

  testWidgets(
      'new media server offers import after creation and cannot be created twice',
      (tester) async {
    final adapter = _FakeAdapter();
    await _pumpNewJellyfin(tester, adapter: adapter);
    await _fillForm(tester);
    await _tapSave(tester, 'Add Instance');
    expect(find.text('Media server connected'), findsOneWidget);
    expect(
        adapter.requests
            .where((r) => r.method == 'POST' && r.path == '/api/instances'),
        hasLength(1));
    await tester.tap(find.text('Import users'));
    await tester.pumpAndSettle();
    expect(find.text('Import source jellyfin-new'), findsOneWidget);
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(find.text('Add Instance'), findsNothing);
    expect(
        adapter.requests
            .where((r) => r.method == 'POST' && r.path == '/api/instances'),
        hasLength(1));
  });

  testWidgets('new media-server import is optional', (tester) async {
    final adapter = _FakeAdapter();
    await _pumpNewJellyfin(tester, adapter: adapter);
    await _fillForm(tester);
    await _tapSave(tester, 'Add Instance');
    await tester.tap(find.text('Not now'));
    await tester.pumpAndSettle();
    expect(find.text('Media server connected'), findsNothing);
    expect(find.text('Add Instance'), findsNothing);
    expect(
        adapter.requests
            .where((r) => r.method == 'POST' && r.path == '/api/instances'),
        hasLength(1));
  });

  testWidgets(
      'Tdarr accepts optional authentication without media configuration',
      (tester) async {
    final adapter = _FakeAdapter();
    await _pumpEdit(tester,
        adapter: adapter,
        screen: const InstanceEditScreen(initialServiceType: 'tdarr'));
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Progress');
    await tester.enterText(
        find.widgetWithText(TextField, 'URL'), 'http://tdarr:8266');
    expect(find.textContaining('normally port 8266'), findsOneWidget);
    expect(find.text('Address users open'), findsNothing);
    await _testConnection(tester);
    await _tapSave(tester, 'Add Instance');
    final create = adapter.requests
        .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
    expect(create.body['service_type'], 'tdarr');
    expect(create.body['api_key'], '');
    expect(_libraryProbes(adapter), isEmpty);
    expect(adapter.requests.where((r) => r.path.endsWith('/webhook')), isEmpty);
  });

  testWidgets('Uptime Kuma asks for a status page and never for a key',
      (tester) async {
    final adapter = _FakeAdapter();
    await _pumpEdit(tester,
        adapter: adapter,
        screen: const InstanceEditScreen(initialServiceType: 'uptimekuma'));
    expect(find.widgetWithText(TextField, 'API Key'), findsNothing);
    expect(find.textContaining('published status page'), findsOneWidget);
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Status');
    await tester.enterText(find.widgetWithText(TextField, 'URL'),
        'http://uptime-kuma:3001/status/home');
    await _testConnection(tester);
    await _tapSave(tester, 'Add Instance');
    final create = adapter.requests
        .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
    expect(create.body['service_type'], 'uptimekuma');
    expect(create.body['url'], 'http://uptime-kuma:3001/status/home');
    expect(create.body['api_key'], '');
    expect(_libraryProbes(adapter), isEmpty);
    expect(adapter.requests.where((r) => r.path.endsWith('/webhook')), isEmpty);
  });

  testWidgets('Tdarr explicitly removes the saved key in both test and save',
      (tester) async {
    final adapter = _FakeAdapter(instances: [
      {
        'id': 'tdarr',
        'service_type': 'tdarr',
        'name': 'Progress',
        'url': 'http://tdarr:8266',
        'has_api_key': true,
      }
    ]);
    await _pumpEdit(tester,
        adapter: adapter,
        screen: const InstanceEditScreen(instanceId: 'tdarr'));
    await _testConnection(tester);
    var tested =
        adapter.requests.lastWhere((r) => r.path == '/api/instances/test');
    expect(tested.body['clear_api_key'], isNull);
    final remove =
        find.widgetWithText(CheckboxListTile, 'Remove saved API key');
    await tester.ensureVisible(remove);
    await tester.tap(remove);
    await tester.pumpAndSettle();
    await _testConnection(tester);
    tested = adapter.requests.lastWhere((r) => r.path == '/api/instances/test');
    expect(tested.body['clear_api_key'], true);
    expect(tested.body['api_key'], '');
    await _tapSave(tester, 'Save Changes');
    final saved = adapter.requests.singleWhere(
        (r) => r.method == 'PUT' && r.path == '/api/instances/tdarr');
    expect(saved.body['clear_api_key'], true);
    expect(saved.body['api_key'], '');
  });

  for (final type in ['plex', 'jellyfin', 'emby']) {
    for (final editLibraries in [false, true]) {
      testWidgets(
          '$type app-only and combined library edits persist (libraries=$editLibraries)',
          (tester) async {
        final adapter = _FakeAdapter(instances: [
          {
            ..._homeJellyfin,
            'id': 'video-a',
            'service_type': type,
            'media_server_config': {
              'public_address': type == 'plex'
                  ? 'https://app.plex.tv'
                  : 'https://watch.example.com',
              'library_ids': ['lib-movies'],
              if (type == 'plex') 'machine_identifier': 'machine-1',
              'video_apps': {'ios': 'infuse'},
            },
          }
        ], grants: [
          {'id': 1, 'username': 'reader'}
        ]);
        await _pumpEdit(tester,
            adapter: adapter,
            users: [_user(1, 'reader')],
            screen: const InstanceEditScreen(instanceId: 'video-a'));
        expect(find.text('Infuse'), findsOneWidget);
        if (editLibraries) {
          final series = find.widgetWithText(CheckboxListTile, 'Series');
          await tester.ensureVisible(series);
          await tester.tap(series);
          await tester.pumpAndSettle();
        }
        final apps = find.widgetWithText(
            DropdownButtonFormField<String>, 'iPhone and iPad');
        await tester.ensureVisible(apps);
        await tester.tap(apps);
        await tester.pumpAndSettle();
        await tester.tap(find.text('Browser').last);
        await tester.pumpAndSettle();
        await _tapSave(tester, 'Save Changes');
        final save = adapter.requests.singleWhere(
            (r) => r.method == 'PUT' && r.path == '/api/instances/video-a');
        expect(
            save.body['media_server_config']['video_apps'], {'ios': 'browser'});
        expect(save.body['media_server_config']['library_ids'],
            ['lib-movies', if (editLibraries) 'lib-shows']);
        expect(save.body['media_server_config'].containsKey('listening_apps'),
            isFalse);
        expect(
            adapter.requests.where(
                (r) => r.method == 'PUT' && r.path.endsWith('/grant-users')),
            isEmpty);
        expect(adapter.grants.single['id'], 1);
      });
    }
  }

  testWidgets('Audiobookshelf defaults save independently for both platforms',
      (tester) async {
    final adapter = _FakeAdapter();
    await _pumpEdit(tester,
        adapter: adapter,
        screen: const InstanceEditScreen(initialServiceType: 'audiobookshelf'));
    await _fillForm(tester);
    for (final choice in [
      ('iPhone and iPad', 'ShelfPlayer'),
      ('Android', 'TheShelf')
    ]) {
      final field =
          find.widgetWithText(DropdownButtonFormField<String>, choice.$1);
      await tester.ensureVisible(field);
      await tester.tap(field);
      await tester.pumpAndSettle();
      await tester.tap(find.text(choice.$2).last);
      await tester.pumpAndSettle();
    }
    await _tapSave(tester, 'Add Instance');
    final create = adapter.requests
        .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
    expect(create.body['media_server_config']['listening_apps'],
        {'ios': 'shelfplayer', 'android': 'theshelf'});
  });

  for (final changeLibraries in [false, true]) {
    testWidgets(
        'editing an ABS app preserves user library assignments (change defaults=$changeLibraries)',
        (tester) async {
      final adapter = _FakeAdapter(libraries: const [
        {'id': 'books-a', 'name': 'Main books', 'collection_type': 'book'},
        {'id': 'books-b', 'name': 'Family books', 'collection_type': 'book'},
      ], instances: [
        {
          ..._homeJellyfin,
          'id': 'abs-a',
          'service_type': 'audiobookshelf',
          'name': 'Shared books',
          'media_server_config': {
            'public_address': 'https://books.example.com',
            'library_ids': ['books-a', 'books-b'],
            'listening_apps': {'ios': 'shelfplayer', 'android': 'theshelf'},
          },
        }
      ])
        ..mediaAccess = {
          'default_library_ids': ['books-a', 'books-b'],
          'user_ids': [1, 2],
          'policies': {
            '1': {
              'mode': 'selected',
              'library_ids': ['books-a']
            },
            '2': {
              'mode': 'selected',
              'library_ids': ['books-b']
            },
          },
        };
      await _pumpEdit(tester,
          adapter: adapter,
          management: true,
          users: [_user(1, 'reader-one'), _user(2, 'reader-two')],
          screen: const InstanceEditScreen(instanceId: 'abs-a'));
      expect(find.text('ShelfPlayer'), findsOneWidget);
      expect(find.text('TheShelf'), findsOneWidget);
      if (changeLibraries) {
        final family =
            find.widgetWithText(CheckboxListTile, 'Family books').first;
        await tester.ensureVisible(family);
        await tester.tap(family);
        await tester.pumpAndSettle();
      }
      final android =
          find.widgetWithText(DropdownButtonFormField<String>, 'Android');
      await tester.ensureVisible(android);
      await tester.tap(android);
      await tester.pumpAndSettle();
      await tester.tap(find.text('Browser').last);
      await tester.pumpAndSettle();
      await _tapSave(tester, 'Save Changes');
      final save = adapter.requests.singleWhere(
          (r) => r.method == 'PUT' && r.path == '/api/instances/abs-a');
      expect(save.body['media_server_config']['listening_apps'],
          {'ios': 'shelfplayer', 'android': 'browser'});
      expect(save.body['media_server_config']['library_ids'],
          ['books-a', 'books-b']);
      final access = adapter.requests.singleWhere(
          (r) => r.method == 'PUT' && r.path.endsWith('/media-access'));
      expect(access.body, {
        'default_library_ids': ['books-a', if (!changeLibraries) 'books-b'],
        'user_ids': [1, 2],
        'policies': {},
      });
      expect(adapter.mediaAccess['policies'], {
        '1': {
          'mode': 'selected',
          'library_ids': ['books-a']
        },
        '2': {
          'mode': 'selected',
          'library_ids': ['books-b']
        },
      });
      expect(adapter.requests.indexOf(save),
          lessThan(adapter.requests.indexOf(access)));
    });
  }

  for (final service in ['audiobookshelf', 'jellyfin', 'emby']) {
    testWidgets('$service copies the user address only when asked',
        (tester) async {
      final adapter = _FakeAdapter();
      await _pumpEdit(tester,
          adapter: adapter,
          screen: InstanceEditScreen(initialServiceType: service));
      final address = find.widgetWithText(TextField, 'Address users open');
      final copy = find.widgetWithText(TextButton, 'Use same URL');
      expect(tester.widget<TextButton>(copy).onPressed, isNull);

      await _fillForm(tester);
      expect(tester.widget<TextField>(address).controller!.text, isEmpty);
      final url = find.widgetWithText(TextField, 'URL');
      const sharedUrl = 'https://media.example.com/base';
      await tester.enterText(url, sharedUrl);
      await tester.pump();
      await tester.tap(copy);
      await tester.pump();
      expect(tester.widget<TextField>(address).controller!.text, sharedUrl);

      // Later connection changes must not silently replace a chosen user URL.
      await tester.enterText(url, 'http://internal-media:8096');
      await tester.pump();
      expect(tester.widget<TextField>(address).controller!.text, sharedUrl);
      await _tapSave(tester, 'Add Instance');
      final create = adapter.requests
          .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
      expect(create.body['url'], 'http://internal-media:8096');
      expect(create.body['media_server_config']['public_address'], sharedUrl);
    });
  }

  testWidgets('address guidance wraps on a narrow screen with larger text',
      (tester) async {
    await _pumpEdit(tester,
        adapter: _FakeAdapter(),
        screen: const InstanceEditScreen(initialServiceType: 'audiobookshelf'),
        viewport: const Size(320, 2200),
        textScale: 2);
    expect(find.textContaining('Used for sign-in and Open / Listen links.'),
        findsOneWidget);
    expect(find.text('Use same URL'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets(
      'ABS direct route waits for the service type before loading grants',
      (tester) async {
    final adapter = _FakeAdapter(
        detailDelay: const Duration(milliseconds: 200),
        instances: [
          {..._homeJellyfin, 'id': 'abs', 'service_type': 'audiobookshelf'}
        ]);
    await _pumpEdit(tester,
        adapter: adapter,
        management: true,
        users: [_user(1, 'julian'), _user(2, 'Yana')],
        screen: const InstanceEditScreen(instanceId: 'abs'));
    expect(find.byKey(const ValueKey('abs-libraries-2')), findsOneWidget);
    expect(adapter.requests.where((r) => r.path.endsWith('/media-access')),
        hasLength(1));
    expect(adapter.requests.where((r) => r.path.endsWith('/grant-users')),
        isEmpty);
    expect(tester.takeException(), isNull);
  });

  testWidgets(
      'ABS saves separate libraries with grants and keeps defaults separate',
      (tester) async {
    final adapter = _FakeAdapter(instances: [
      {
        ..._homeJellyfin,
        'id': 'abs',
        'service_type': 'audiobookshelf',
        'name': 'Books',
        'media_server_config': {
          'public_address': 'https://books.example.com',
          'library_ids': ['books']
        }
      }
    ], libraries: const [
      {'id': 'books', 'name': 'audiobooks', 'collection_type': 'book'},
      {'id': 'yana', 'name': 'audiobooks-yana', 'collection_type': 'book'}
    ]);
    await _pumpEdit(tester,
        adapter: adapter,
        management: true,
        users: [_user(1, 'julian'), _user(2, 'Yana')],
        screen: const InstanceEditScreen(
            instanceId: 'abs', initialServiceType: 'audiobookshelf'));
    expect(find.text('Default libraries'), findsOneWidget);
    final yana = find.byKey(const ValueKey('abs-libraries-2'));
    await tester.ensureVisible(yana);
    await tester.tap(find.descendant(
        of: yana, matching: find.byType(DropdownButton<String>)));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Choose libraries').last);
    await tester.pumpAndSettle();
    expect(find.text('Choose at least one library.'), findsOneWidget);
    await _tapSave(tester, 'Save Changes');
    expect(
        adapter.requests.where(
            (r) => r.method == 'PUT' && r.path.endsWith('/media-access')),
        isEmpty);
    await tester.ensureVisible(yana);
    await tester.tap(find.descendant(
        of: yana,
        matching: find.widgetWithText(CheckboxListTile, 'audiobooks-yana')));
    await tester.pumpAndSettle();
    await _tapSave(tester, 'Save Changes');
    final saved = adapter.requests.singleWhere(
        (r) => r.method == 'PUT' && r.path.endsWith('/media-access'));
    expect(saved.body, {
      'default_library_ids': ['books'],
      'user_ids': [1, 2],
      'policies': {
        '2': {
          'mode': 'selected',
          'library_ids': ['yana']
        }
      }
    });
    expect(
        adapter.requests
            .where((r) => r.method == 'PUT' && r.path == '/api/instances/abs'),
        isEmpty);
    expect(
        adapter.requests
            .where((r) => r.method == 'PUT' && r.path.endsWith('/grant-users')),
        isEmpty);
    expect(tester.takeException(), isNull);
  });

  testWidgets('ABS assignment load failure cannot erase grants',
      (tester) async {
    final adapter = _FakeAdapter(mediaAccessError: true, instances: [
      {..._homeJellyfin, 'id': 'abs', 'service_type': 'audiobookshelf'}
    ]);
    await _pumpEdit(tester,
        adapter: adapter,
        management: true,
        users: [_user(1, 'julian')],
        screen: const InstanceEditScreen(
            instanceId: 'abs', initialServiceType: 'audiobookshelf'));
    await _tapSave(tester, 'Save Changes');
    expect(adapter.requests.where((r) => r.method == 'PUT'), isEmpty);
    expect(find.text('Load the library assignments before saving.'),
        findsOneWidget);
  });

  testWidgets('an imported ABS user can undo opting into managed libraries',
      (tester) async {
    final adapter = _FakeAdapter(instances: [
      {..._homeJellyfin, 'id': 'abs', 'service_type': 'audiobookshelf'}
    ])
      ..accounts.add(
          {'instance_id': 'abs', 'user_id': 1, 'created_by_cantinarr': false});
    await _pumpEdit(tester,
        adapter: adapter,
        management: true,
        users: [_user(1, 'Viewer')],
        screen: const InstanceEditScreen(
            instanceId: 'abs', initialServiceType: 'audiobookshelf'));
    final section = find.byKey(const ValueKey('abs-libraries-1'));
    final picker = find.descendant(
        of: section, matching: find.byType(DropdownButton<String>));
    final guard =
        tester.widget<UnsavedChangesGuard>(find.byType(UnsavedChangesGuard));
    expect(guard.hasChanges(), isFalse);
    await tester.ensureVisible(picker);
    await tester.tap(picker);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Use server default').last);
    await tester.pumpAndSettle();
    expect(guard.hasChanges(), isTrue);
    await tester.tap(picker);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Keep current ABS libraries').last);
    await tester.pumpAndSettle();
    expect(guard.hasChanges(), isFalse);
    expect(adapter.requests.where((r) => r.method == 'PUT'), isEmpty);
  });

  testWidgets(
      'Jellyfin hides the default toggle, shows User Access, and never reads '
      'pins', (tester) async {
    final adapter = _FakeAdapter(
      instances: [Map.of(_homeJellyfin)],
      grants: [
        {'user_id': 1, 'instance_id': 'jf-a'},
      ],
    );
    await _pumpEdit(tester, adapter: adapter, users: [_user(1, 'alice')]);

    // Pick Jellyfin from the type dropdown, the way an admin would.
    await tester.tap(find.text('Radarr'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Jellyfin').last);
    await tester.pumpAndSettle();

    expect(
        find.widgetWithText(SwitchListTile, 'Default Instance'), findsNothing);
    expect(find.text('User Access'), findsOneWidget);
    expect(
      find.textContaining('turns their account off without deleting it'),
      findsOneWidget,
    );
    expect(find.widgetWithText(CheckboxListTile, 'alice'), findsOneWidget);
    expect(
        find.widgetWithText(TextField, 'Address users open'), findsOneWidget);
    expect(find.text('Shared libraries'), findsOneWidget);
    expect(
      find.text('Test the connection to load the libraries this server '
          'reports.'),
      findsOneWidget,
    );

    // The grant rows were read through the existing sibling; the per-user
    // pin endpoint (a default-instance concept) was never touched.
    expect(
      adapter.requests.any((r) =>
          r.method == 'GET' && r.path == '/api/instances/jf-a/grant-users'),
      isTrue,
    );
    expect(
      adapter.requests.any((r) => r.path.endsWith('/users')),
      isFalse,
    );
  });

  testWidgets('Emby gets the media-server form with its own hints',
      (tester) async {
    final adapter = _FakeAdapter();
    await _pumpEdit(
      tester,
      adapter: adapter,
      users: [_user(1, 'alice')],
      screen: const InstanceEditScreen(initialServiceType: 'emby'),
    );

    expect(
        find.widgetWithText(SwitchListTile, 'Default Instance'), findsNothing);
    expect(find.text('User Access'), findsOneWidget);
    expect(find.text('Shared libraries'), findsOneWidget);
    expect(
        find.widgetWithText(TextField, 'Address users open'), findsOneWidget);
    expect(find.text('http://emby:8096'), findsOneWidget);
    expect(find.text('e.g. Home Emby'), findsOneWidget);
    expect(find.text('Your Emby API key (Settings > Advanced > API Keys)'),
        findsOneWidget);
    expect(find.text('https://emby.example.com'), findsOneWidget);

    // The probe carries the type, so the server reads it through the Emby
    // client.
    await _fillForm(tester);
    await _testConnection(tester);
    expect(_libraryProbes(adapter).single.body['service_type'], 'emby');
    expect(find.widgetWithText(CheckboxListTile, 'Films'), findsOneWidget);
  });

  testWidgets(
      'libraries load only after a passing test and save sends the chosen '
      'ids with is_default false', (tester) async {
    final adapter = _FakeAdapter();
    await _pumpNewJellyfin(tester,
        adapter: adapter, users: [_user(1, 'alice')]);
    await _fillForm(tester);

    // Typing alone never dials the server.
    expect(_libraryProbes(adapter), isEmpty);
    expect(find.widgetWithText(CheckboxListTile, 'Films'), findsNothing);

    await _testConnection(tester);
    expect(find.text('Connection successful!'), findsOneWidget);
    final probe = _libraryProbes(adapter).single;
    expect(probe.body['service_type'], 'jellyfin');
    expect(probe.body['url'], 'http://jellyfin:8096');
    expect(probe.body['api_key'], 'key');
    expect(probe.body.containsKey('id'), isFalse);

    expect(find.widgetWithText(CheckboxListTile, 'Films'), findsOneWidget);
    expect(find.widgetWithText(CheckboxListTile, 'Series'), findsOneWidget);
    // The server's kind, humanized, under each name.
    expect(find.text('Movies'), findsOneWidget);
    expect(find.text('Shows'), findsOneWidget);
    expect(find.text('All'), findsOneWidget);

    await tester.tap(find.widgetWithText(CheckboxListTile, 'Films'));
    await tester.pumpAndSettle();
    expect(find.text('1 selected'), findsOneWidget);
    await tester.enterText(
      find.widgetWithText(TextField, 'Address users open'),
      'https://jf.example.com',
    );
    await tester.tap(find.widgetWithText(CheckboxListTile, 'alice'));
    await tester.pumpAndSettle();

    await _tapSave(tester, 'Add Instance');

    final post = adapter.requests
        .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
    expect(post.body['service_type'], 'jellyfin');
    expect(post.body['is_default'], isFalse);
    expect(post.body['media_server_config'], {
      'public_address': 'https://jf.example.com',
      'library_ids': ['lib-movies'],
    });
    final putGrants = adapter.requests.singleWhere((r) =>
        r.method == 'PUT' &&
        r.path == '/api/instances/jellyfin-new/grant-users');
    expect(putGrants.body, {
      'user_ids': [1]
    });
  });

  testWidgets('a failed library read offers Retry and never blocks save',
      (tester) async {
    final adapter = _FakeAdapter(librariesError: 'connection test failed');
    await _pumpNewJellyfin(tester, adapter: adapter);
    await _fillForm(tester);
    await _testConnection(tester);

    expect(
      find.textContaining("Couldn't load the libraries this server reports"),
      findsOneWidget,
    );
    final retry = find.widgetWithText(TextButton, 'Retry');
    expect(retry, findsOneWidget);
    await tester.tap(retry);
    await tester.pumpAndSettle();
    expect(_libraryProbes(adapter), hasLength(2));

    await _tapSave(tester, 'Add Instance');
    final post = adapter.requests
        .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
    // Nothing chosen (nothing could be) means every library is shared.
    expect(post.body['media_server_config'], {
      'public_address': '',
      'library_ids': <String>[],
    });
  });

  testWidgets('a server with no libraries reads as absence, not failure',
      (tester) async {
    final adapter = _FakeAdapter(libraries: const []);
    await _pumpNewJellyfin(tester, adapter: adapter);
    await _fillForm(tester);
    await _testConnection(tester);

    expect(
      find.text('This server reports no libraries yet. Every library you '
          'add later will be shared.'),
      findsOneWidget,
    );
    expect(find.widgetWithText(TextButton, 'Retry'), findsNothing);
    expect(find.text('All'), findsOneWidget);
  });

  testWidgets(
      'edit hydrates the config through the stored key and flags an unknown '
      'stored id', (tester) async {
    final adapter = _FakeAdapter(instances: [Map.of(_homeJellyfin)]);
    await _pumpEdit(
      tester,
      adapter: adapter,
      screen: const InstanceEditScreen(
        instanceId: 'jf-a',
        initialServiceType: 'jellyfin',
        initialName: 'Home Jellyfin',
        initialUrl: 'http://jellyfin:8096',
      ),
    );

    // The library read rides on the stored credential: id set, key blank.
    final probe = _libraryProbes(adapter).single;
    expect(probe.body['id'], 'jf-a');
    expect(probe.body['api_key'], '');

    final address = tester.widget<TextField>(
        find.widgetWithText(TextField, 'Address users open'));
    expect(address.controller!.text, 'https://jf.example.com');
    expect(
      tester
          .widget<CheckboxListTile>(
              find.widgetWithText(CheckboxListTile, 'Films'))
          .value,
      isTrue,
    );
    expect(
      tester
          .widget<CheckboxListTile>(
              find.widgetWithText(CheckboxListTile, 'Series'))
          .value,
      isFalse,
    );
    final unknown = find.widgetWithText(CheckboxListTile, 'Unknown library');
    expect(unknown, findsOneWidget);
    expect(tester.widget<CheckboxListTile>(unknown).value, isTrue);
    expect(
      find.text('No longer reported by the server. Uncheck to drop it.'),
      findsOneWidget,
    );
    expect(find.text('2 selected'), findsOneWidget);
  });

  testWidgets('an unrelated edit omits the media server config',
      (tester) async {
    final adapter = _FakeAdapter(instances: [Map.of(_homeJellyfin)]);
    await _pumpEdit(
      tester,
      adapter: adapter,
      screen: const InstanceEditScreen(
        instanceId: 'jf-a',
        initialServiceType: 'jellyfin',
        initialName: 'Home Jellyfin',
        initialUrl: 'http://jellyfin:8096',
      ),
    );

    await tester.enterText(
        find.widgetWithText(TextField, 'Name'), 'Renamed Jellyfin');
    await _tapSave(tester, 'Save Changes');

    final update = adapter.requests.singleWhere(
        (r) => r.method == 'PUT' && r.path == '/api/instances/jf-a');
    expect(update.body['name'], 'Renamed Jellyfin');
    expect(update.body.containsKey('media_server_config'), isFalse);
  });

  testWidgets('dropping an unknown stored id sends the remaining choice',
      (tester) async {
    final adapter = _FakeAdapter(instances: [Map.of(_homeJellyfin)]);
    await _pumpEdit(
      tester,
      adapter: adapter,
      screen: const InstanceEditScreen(
        instanceId: 'jf-a',
        initialServiceType: 'jellyfin',
        initialName: 'Home Jellyfin',
        initialUrl: 'http://jellyfin:8096',
      ),
    );

    await tester.tap(find.widgetWithText(CheckboxListTile, 'Unknown library'));
    await tester.pumpAndSettle();
    expect(
        find.widgetWithText(CheckboxListTile, 'Unknown library'), findsNothing);
    expect(find.text('1 selected'), findsOneWidget);

    await _tapSave(tester, 'Save Changes');
    final update = adapter.requests.singleWhere(
        (r) => r.method == 'PUT' && r.path == '/api/instances/jf-a');
    expect(update.body['media_server_config'], {
      'public_address': 'https://jf.example.com',
      'library_ids': ['lib-movies'],
    });
  });

  testWidgets('the address users open must be an http(s) URL', (tester) async {
    final adapter = _FakeAdapter();
    await _pumpNewJellyfin(tester, adapter: adapter);
    await _fillForm(tester);
    await tester.enterText(
      find.widgetWithText(TextField, 'Address users open'),
      'jf.example.com',
    );

    await _tapSave(tester, 'Add Instance');

    expect(find.text('Enter an http:// or https:// address for users.'),
        findsOneWidget);
    expect(
      adapter.requests
          .where((r) => r.method == 'POST' && r.path == '/api/instances'),
      isEmpty,
    );
  });

  testWidgets(
      'a server without Plex linking says to update it, and one that '
      'cannot reach plex.tv says that', (tester) async {
    for (final (status, message) in [
      (
        404,
        "This server doesn't have Plex linking yet. Update the Cantinarr "
            'server, then try again.',
      ),
      (
        502,
        "Your server couldn't reach plex.tv. Check its internet access and "
            'try again.',
      ),
    ]) {
      final adapter = _FakeAdapter(plexBeginStatus: status);
      await _pumpEdit(
        tester,
        adapter: adapter,
        screen: const InstanceEditScreen(initialServiceType: 'plex'),
      );
      await tester
          .tap(find.widgetWithText(OutlinedButton, 'Link Plex account'));
      await tester.pumpAndSettle();
      expect(find.text(message), findsOneWidget, reason: '$status');
      expect(find.textContaining('Waiting for approval'), findsNothing);
      await tester.pumpWidget(const SizedBox());
      await tester.pumpAndSettle();
    }
  });

  testWidgets(
      'Plex links an account by PIN, picks a server, and saves with the pin '
      'and no URL or key', (tester) async {
    final adapter = _FakeAdapter();
    await _pumpEdit(
      tester,
      adapter: adapter,
      screen: const InstanceEditScreen(initialServiceType: 'plex'),
    );

    // No URL, no API key: the credential is the link.
    expect(find.widgetWithText(TextField, 'URL'), findsNothing);
    expect(find.widgetWithText(TextField, 'API Key'), findsNothing);
    expect(find.text('Use same URL'), findsNothing);
    expect(find.text('Plex account'), findsOneWidget);
    expect(find.text('Not linked'), findsOneWidget);
    expect(
        find.widgetWithText(SwitchListTile, 'Default Instance'), findsNothing);
    expect(find.text('User Access'), findsOneWidget);
    expect(find.textContaining('recognised as the owner, never invited'),
        findsOneWidget);
    // The sign-in address is prefilled with where everyone signs in to Plex.
    expect(find.text('https://app.plex.tv'), findsOneWidget);

    // Saving before linking is refused locally.
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Cantina');
    await _tapSave(tester, 'Add Instance');
    expect(find.text('Link a Plex account first'), findsOneWidget);
    expect(
      adapter.requests
          .where((r) => r.method == 'POST' && r.path == '/api/instances'),
      isEmpty,
    );

    final link = find.widgetWithText(OutlinedButton, 'Link Plex account');
    await tester.ensureVisible(link);
    await tester.tap(link);
    await tester.pumpAndSettle();
    expect(
        adapter.requests.any((r) => r.path == '/api/instances/plex/link/begin'),
        isTrue);
    // The form polls every few seconds; the fake approves on the first
    // check, so the poll may already have landed. Either way the "check
    // now" button gets there.
    final check =
        find.widgetWithText(OutlinedButton, "I've approved, check now");
    if (check.evaluate().isNotEmpty) {
      expect(find.textContaining('Waiting for approval'), findsOneWidget);
      await tester.ensureVisible(check);
      await tester.tap(check);
      await tester.pumpAndSettle();
    }
    expect(find.text('Linked'), findsOneWidget);
    expect(find.textContaining('Linked as cantina-owner'), findsOneWidget);
    expect(find.text('Server to share'), findsOneWidget);
    expect(find.widgetWithText(ListTile, 'Cantina'), findsOneWidget);
    expect(find.widgetWithText(ListTile, 'Den'), findsOneWidget);
    final serversCall = adapter.requests
        .singleWhere((r) => r.path == '/api/instances/plex/servers');
    expect(serversCall.body['plex_link_pin'], 42);
    expect(serversCall.body['api_key'], '');

    // Two servers: nothing is picked for the admin; picking one reads its
    // libraries through the pin and the machine identifier.
    expect(_libraryProbes(adapter), isEmpty);
    await tester.tap(find.text('Den'));
    await tester.pumpAndSettle();
    final probe = _libraryProbes(adapter).single;
    expect(probe.body['plex_link_pin'], 42);
    expect(probe.body['media_server_config'], {'machine_identifier': 'm2'});
    expect(find.text('Films'), findsOneWidget);

    final auto =
        find.widgetWithText(SwitchListTile, 'Auto-approve access requests');
    await tester.ensureVisible(auto);
    await tester.tap(auto);
    await tester.pumpAndSettle();

    await _tapSave(tester, 'Add Instance');
    final create = adapter.requests
        .singleWhere((r) => r.method == 'POST' && r.path == '/api/instances');
    expect(create.body['service_type'], 'plex');
    expect(create.body['plex_link_pin'], 42);
    expect(create.body['api_key'], '');
    expect(create.body['url'], '');
    expect(create.body['is_default'], isFalse);
    expect(create.body['media_server_config'], {
      'public_address': 'https://app.plex.tv',
      'library_ids': <String>[],
      'machine_identifier': 'm2',
      'auto_approve': true,
    });
  });
}
