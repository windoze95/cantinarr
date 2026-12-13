import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/network/websocket_client.dart';
import 'package:cantinarr/core/providers/realtime_provider.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/media_detail/ui/media_detail_screen.dart';
import 'package:cantinarr/features/discover/data/tmdb_models.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';

import '../support/destination_evidence.dart';

const _tmdbId = 603;

/// The detail dock's per-library status chips: a user granted two libraries
/// sees one chip per library labeled with that library's own status, and
/// tapping a sibling retargets the status read at that library.
void main() {
  late _StatusAdapter adapter;

  Future<void> pumpDetail(WidgetTester tester, {AuthState? auth, MediaType mediaType = MediaType.movie}) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    await loadDestinationEvidenceFont(tester);
    addTearDown(() {
      tester.view.resetPhysicalSize();
      tester.view.resetDevicePixelRatio();
    });

    final router = GoRouter(
      initialLocation: '/detail/movie/$_tmdbId',
      routes: [
        GoRoute(
          path: '/detail/:type/:id',
          builder: (_, state) => MediaDetailScreen(
            id: int.parse(state.pathParameters['id']!),
            mediaType: mediaType,
          ),
        ),
      ],
    );

    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'));
    dio.httpClientAdapter = adapter;

    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          authProvider.overrideWith(() => _FakeAuthNotifier(auth ?? _twoLibraryState())),
          backendClientProvider.overrideWithValue(dio),
          realtimeEventsProvider.overrideWithValue(const Stream<WsEvent>.empty()),
        ],
        child: destinationEvidenceFrame(MaterialApp.router(
          theme: destinationEvidenceTheme(),
          debugShowCheckedModeBanner: false,
          routerConfig: router,
        )),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('two granted libraries render one status chip each',
      (tester) async {
    adapter = _StatusAdapter();
    await pumpDetail(tester);

    expect(find.text('Movies · Available'), findsOneWidget);
    expect(find.text('4K Movies · Not Available'), findsOneWidget);
  });

  testWidgets('tapping a sibling chip retargets the status read at it',
      (tester) async {
    adapter = _StatusAdapter();
    await pumpDetail(tester);

    await tester.tap(find.text('4K Movies · Not Available'));
    await tester.pumpAndSettle();

    expect(adapter.statusInstanceIds.last, 'radarr-4k');
    // The headline follows the selected library: absent from 4K, the title
    // offers Request again.
    expect(find.widgetWithText(ElevatedButton, 'Request'), findsOneWidget);
  });

  testWidgets('a single-status payload renders no chips', (tester) async {
    adapter = _StatusAdapter(instanceStatuses: const {});
    await pumpDetail(tester);

    expect(find.textContaining('Movies ·'), findsNothing);
  });

  AuthState destinationState({bool supported = true, bool missingTv = false,
      bool twoLibraries = false}) {
    final base = _twoLibraryState();
    final connection = base.connection!;
    return AuthState(
      user: base.user,
      connection: connection.copyWith(
        radarrRequestDestinations: supported,
        sonarrRequestDestinations: supported,
        mediaLibraryAvailability: missingTv,
        instances: missingTv
            ? const [
                ServiceInstance(id: 'sonarr-main', serviceType: 'sonarr',
                    name: 'TV HD', isDefault: true, assigned: true),
              ]
            : twoLibraries ? connection.instances : [connection.instances.first],
      ),
    );
  }

  testWidgets('strict default is one tap and sends revision only', (tester) async {
    adapter = _StatusAdapter(unavailable: true, destinationOptions: true);
    await pumpDetail(tester, auth: destinationState());
    await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
    await tester.pumpAndSettle();
    expect(adapter.destinationReads.single['tmdb_id'], _tmdbId);
    expect(adapter.posts.single, containsPair('destination_revision', 'radarr-main-1'));
    expect(adapter.posts.single, isNot(contains('destination_key')));
    expect(find.text('Request options'), findsNothing);
  });

  testWidgets('a pre-capability server retains one tap with no destination fields',
      (tester) async {
    adapter = _StatusAdapter(unavailable: true);
    await pumpDetail(tester, auth: destinationState(supported: false));
    await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
    await tester.pumpAndSettle();
    expect(adapter.destinationReads, isEmpty);
    expect(adapter.posts.single, isNot(contains('destination_revision')));
  });

  testWidgets('chip, actual request body, and stale revision recovery stay scoped',
      (tester) async {
    adapter = _StatusAdapter(unavailable: true, destinationOptions: true,
        chooseDestination: true, rejectFirstDestination: true);
    await pumpDetail(tester, auth: destinationState(twoLibraries: true));
    await tester.tap(find.text('4K Movies · Not Available'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
    await tester.pumpAndSettle();
    expect(adapter.destinationReads.first['instance_id'], 'radarr-4k');
    final root = find.byType(DropdownButtonFormField<String>);
    await tester.tap(root);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Archive'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Request').last);
    await tester.pumpAndSettle();
    expect(adapter.posts.single, containsPair('destination_key', 'radarr-4k-archive'));
    expect(adapter.posts.single, containsPair('destination_revision', 'radarr-4k-1'));
    expect(find.textContaining('TV matching'), findsNothing);
    await captureDestinationEvidence(tester, '10-stale-request-response');
    await tester.tap(find.text('Reload options'));
    await tester.pumpAndSettle();
    expect(adapter.posts, hasLength(1));
    expect(find.text('Archive'), findsNothing);
    await captureDestinationEvidence(tester, '11-stale-request-reviewed');
    await tester.tap(find.text('Request').last);
    await tester.pumpAndSettle();
    expect(adapter.posts.last, containsPair('destination_revision', 'radarr-4k-2'));
    expect(adapter.posts.last, isNot(contains('destination_key')));
  });

  testWidgets('verified existing title sends no destination with its request',
      (tester) async {
    adapter = _StatusAdapter(unavailable: true, destinationOptions: true,
        existingTitle: true);
    await pumpDetail(tester, auth: destinationState());
    await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
    await tester.pumpAndSettle();
    expect(adapter.destinationReads, hasLength(1));
    expect(adapter.posts.single, isNot(contains('destination_revision')));
    expect(adapter.posts.single, containsPair('existing_title_revision', 'native-title'));
    expect(find.text('Destination'), findsNothing);
  });

  for (final type in [MediaType.movie, MediaType.tv]) {
    for (final admin in [false, true]) {
      testWidgets('${type.name} confirms personal default instead of browsed instance, admin=$admin', (tester) async {
        adapter = _StatusAdapter(unavailable: true);
        final service = type == MediaType.movie ? 'radarr' : 'sonarr';
        await pumpDetail(tester, mediaType: type, auth: AuthState(
          user: UserProfile(id: 1, username: 'viewer', role: admin ? 'admin' : 'user'),
          connection: BackendConnection(serverUrl: 'http://localhost', accessToken: 'access', refreshToken: 'refresh',
            instances: [
              ServiceInstance(id: 'radarr-main', serviceType: service, name: 'Browsing', isDefault: true, assigned: true, requestDefault: false),
              ServiceInstance(id: 'radarr-4k', serviceType: service, name: 'Personal default', assigned: true, requestDefault: true),
              if (admin) ServiceInstance(id: 'admin-only', serviceType: service, name: 'Admin navigation', assigned: false, requestDefault: false),
            ]),
        ));
        await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
        await tester.pumpAndSettle();
        expect(adapter.posts, isEmpty);
        expect(tester.widget<ChoiceChip>(find.widgetWithText(ChoiceChip, 'Personal default')).selected, isTrue);
        expect(find.widgetWithText(ChoiceChip, 'Admin navigation'), findsNothing);
        await tester.tap(find.text('Cancel'));
        await tester.pumpAndSettle();
        expect(adapter.posts, isEmpty);
        await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
        await tester.pumpAndSettle();
        await tester.tap(find.text('Request').last);
        await tester.pumpAndSettle();
        expect(adapter.posts.single['instance_id'], 'radarr-4k');
        expect(adapter.posts.single['media_type'], type.name);
        expect(adapter.posts.single['tmdb_id'], _tmdbId);
        await tester.pumpWidget(const SizedBox.shrink());
      });
    }
  }
}

AuthState _twoLibraryState() => const AuthState(
      connection: BackendConnection(
        serverUrl: 'http://localhost',
        accessToken: 'access',
        refreshToken: 'refresh',
        services: AvailableServices(),
        instances: [
          ServiceInstance(
            id: 'radarr-main',
            serviceType: 'radarr',
            name: 'Movies',
            isDefault: true,
          ),
          ServiceInstance(
            id: 'radarr-4k',
            serviceType: 'radarr',
            name: '4K Movies',
          ),
        ],
      ),
      user: UserProfile(id: 1, username: 'viewer', role: 'user'),
    );

class _FakeAuthNotifier extends AuthNotifier {
  final AuthState authState;
  _FakeAuthNotifier(this.authState);

  @override
  Future<AuthState> build() async => authState;
}

/// Serves the TMDB detail plus a status whose headline depends on the
/// requested library: available on the default, unavailable on the 4K
/// sibling. Records each status call's instance_id (null for none).
class _StatusAdapter implements HttpClientAdapter {
  final Map<String, Map<String, String>> instanceStatuses;
  final List<String?> statusInstanceIds = [];
  final posts = <Map<String, dynamic>>[];
  final destinationReads = <Map<String, dynamic>>[];
  final bool unavailable;
  final bool destinationOptions;
  final bool chooseDestination;
  final bool rejectFirstDestination;
  final bool existingTitle;

  _StatusAdapter({
    this.unavailable = false,
    this.destinationOptions = false,
    this.chooseDestination = false,
    this.rejectFirstDestination = false,
    this.existingTitle = false,
    this.instanceStatuses = const {
      'radarr-main': {'status': 'available'},
      'radarr-4k': {'status': 'unavailable'},
    },
  });

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    final path = options.path;
    final Object body;
    var status = 200;
    if (options.method == 'POST' && path == '/api/requests') {
      posts.add(Map<String, dynamic>.from(options.data as Map));
      if (rejectFirstDestination && posts.length == 1) {
        status = 409;
        body = {'code': 'destination_changed'};
      } else {
        body = {'status': 'requested'};
      }
    } else if (path == '/api/requests/options') {
      final titleSpecific = options.queryParameters.containsKey('tmdb_id');
      final id = options.queryParameters['instance_id'] as String?;
      if (titleSpecific) destinationReads.add(options.queryParameters);
      body = {
        'can_choose_season': false,
        'can_choose_quality': false,
        'default_season_scope': 'all',
        'quality_profiles': <dynamic>[],
        if (titleSpecific && destinationOptions) ...{
          'request_destinations': true,
          'destination_applicable': !existingTitle,
          'can_choose_destination': chooseDestination && !existingTitle,
          'destination_instance_id': id,
          if (!existingTitle)
            'destination_revision': '$id-${destinationReads.length}',
          if (existingTitle) 'existing_title_revision': 'native-title',
          'default_destination_key': '$id-family',
          'destinations': [
            if (chooseDestination && !existingTitle) ...[
              {'key': '$id-family', 'label': 'Family'},
              {'key': '$id-archive', 'label': 'Archive'},
            ],
          ],
        },
      };
    } else if (path.endsWith('/status')) {
      final instanceId = options.queryParameters['instance_id'] as String?;
      statusInstanceIds.add(instanceId);
      body = {
        'status': unavailable || instanceId == 'radarr-4k' ? 'unavailable' : 'available',
        'seasons': <dynamic>[],
        if (instanceStatuses.isNotEmpty) 'instance_statuses': instanceStatuses,
      };
    } else if (path.endsWith('/recommendations') || path.endsWith('/similar')) {
      body = {'results': <dynamic>[]};
    } else if (path.contains('/api/media/movie/')) {
      body = {'id': _tmdbId, 'title': 'Fixture Movie'};
    } else if (path.contains('/api/media/tv/')) {
      body = {'id': _tmdbId, 'name': 'Test show', 'seasons': <dynamic>[]};
    } else {
      body = <dynamic>[];
    }
    return ResponseBody.fromString(
      jsonEncode(body),
      status,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}
