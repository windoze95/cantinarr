import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/network/websocket_client.dart';
import 'package:cantinarr/core/providers/realtime_provider.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/discover/data/tmdb_models.dart';
import 'package:cantinarr/features/discover/logic/media_card_status_provider.dart';
import 'package:cantinarr/features/discover/logic/tv_card_status_provider.dart';
import 'package:cantinarr/features/discover/ui/catalog_status_builder.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  for (final type in [MediaType.movie, MediaType.tv]) {
    for (final trigger in [
      'websocket',
      'auth-token',
      'foreground',
      'refresh',
      'account',
      'server',
      'grants',
      'default-instance',
      'policy',
      'profile-refresh',
      'config-refresh',
      '4k'
    ]) {
      testWidgets(
          '$type $trigger while status pending never renders synthetic unknown',
          (tester) async {
        final h = await _harness(tester, type);
        expect(h.adapter.pending, hasLength(1));
        expect(h.labels, everyElement(isNull));
        final old = h.adapter.pending.single;
        switch (trigger) {
          case 'websocket':
            h.events.add(const WsEvent(type: 'arr_queue_changed', data: {
              'service_type': 'lidarr',
              'instance_id': 'unrelated-music'
            }));
          case 'auth-token':
            h.auth.switchTo(_state.copyWith(
                connection:
                    _state.connection!.copyWith(accessToken: 'renewed')));
          case 'account':
            h.auth.switchTo(_state.copyWith(
                user:
                    const UserProfile(id: 2, username: 'other', role: 'user')));
          case 'server':
            h.auth.switchTo(_state.copyWith(
                connection:
                    _state.connection!.copyWith(serverUrl: 'http://other')));
          case 'grants':
            h.auth.switchTo(_state.copyWith(
                user: const UserProfile(
                    id: 1,
                    username: 'tester',
                    role: 'user',
                    permissions: ['request'])));
          case 'default-instance':
            h.auth.switchTo(_state.copyWith(
                connection: _state.connection!.copyWith(instances: [
              ServiceInstance(
                  id: 'replacement',
                  serviceType: type == MediaType.movie ? 'radarr' : 'sonarr',
                  name: 'Replacement',
                  isDefault: true),
            ])));
          case 'policy':
            h.auth.switchTo(_state.copyWith(
                user: const UserProfile(
                    id: 1,
                    username: 'tester',
                    role: 'user',
                    child: true,
                    contentLimits: ContentLimits(
                        maxMovieRating: 'PG',
                        maxTvRating: 'TV-PG',
                        ratingRegion: 'US'))));
          case 'profile-refresh':
            h.auth.switchTo(_state.copyWith(
                user: UserProfile.fromJson(_state.user!.toJson())));
          case 'config-refresh':
            h.auth.switchTo(
                _state.copyWith(connection: _state.connection!.copyWith()));
          case '4k':
            h.auth.switchTo(_state.copyWith(
                connection: _state.connection!.copyWith(cover4KBadges: true)));
          case 'foreground':
            final cache = h.container.read(mediaCardStatusCacheProvider(type));
            cache.didChangeAppLifecycleState(AppLifecycleState.inactive);
            await tester.pump();
            cache.didChangeAppLifecycleState(AppLifecycleState.resumed);
          case 'refresh':
            h.container.read(mediaCardStatusCacheProvider(type)).invalidate();
        }
        for (var n = 0; n < 6; n++) {
          await tester.pump(const Duration(milliseconds: 1));
        }
        expect(h.adapter.pending.length, greaterThanOrEqualTo(2));
        if (trigger == 'default-instance') {
          expect(h.adapter.optionsSeen.last.queryParameters['instance_id'],
              'replacement');
        }
        if (trigger == '4k') {
          expect(
              h.adapter.optionsSeen.last.queryParameters['include_4k'], isTrue);
        }
        expect(h.labels, everyElement(isNull));
        h.adapter.pending.last.complete(_body(known: true));
        for (var n = 0; n < 3; n++) {
          await tester.pump(const Duration(milliseconds: 1));
        }
        expect(h.labels, everyElement(isNull));
        old.complete({
          'status': 'available',
          'status_known': true,
          'availability': {'status': 'available', 'status_known': true}
        });
        for (var n = 0; n < 3; n++) {
          await tester.pump(const Duration(milliseconds: 1));
        }
        expect(h.labels, everyElement(isNull));
        await _dispose(tester, h);
      });
    }

    testWidgets('$type failed status reads remain unknown and can recover',
        (tester) async {
      final h = await _harness(tester, type);
      h.adapter.pending.single
          .completeError(StateError('provider unavailable'));
      await tester.pumpAndSettle();
      expect(find.text('Status unknown'), findsOneWidget);
      h.container.read(mediaCardStatusCacheProvider(type)).invalidate();
      for (var n = 0; n < 3; n++) {
        await tester.pump(const Duration(milliseconds: 1));
      }
      expect(find.text('Status unknown'), findsOneWidget);
      expect(h.adapter.pending, hasLength(2));
      h.adapter.pending.last.complete(_body(known: true));
      await tester.pumpAndSettle();
      expect(find.text('Status unknown'), findsNothing);
      await _dispose(tester, h);
    });

    testWidgets(
        '$type real unknown remains visible during refresh until known response',
        (tester) async {
      final h = await _harness(tester, type);
      h.adapter.pending.single.complete(_body(known: false));
      await tester.pumpAndSettle();
      expect(find.text('Status unknown'), findsOneWidget);
      h.container.read(mediaCardStatusCacheProvider(type)).invalidate();
      for (var n = 0; n < 3; n++) {
        await tester.pump(const Duration(milliseconds: 1));
      }
      expect(find.text('Status unknown'), findsOneWidget);
      h.adapter.pending.last.complete(_body(known: true));
      await tester.pumpAndSettle();
      expect(find.text('Status unknown'), findsNothing);
      await _dispose(tester, h);
    });

    testWidgets('$type going back to a page shows its badges without rereading',
        (tester) async {
      final h = await _harness(tester, type);
      h.adapter.pending.single.complete(_available);
      await tester.pumpAndSettle();
      await _openTitle(tester);
      expect(find.text('Available'), findsNothing);
      h.labels.clear();
      await _goBack(tester);
      expect(h.labels, isNotEmpty);
      expect(h.labels, everyElement('Available'));
      expect(h.adapter.pending, hasLength(1));
      await _dispose(tester, h);
    });

    testWidgets('$type an expired badge stays up while its refresh runs',
        (tester) async {
      final h = await _harness(tester, type);
      h.adapter.pending.single.complete(_requested);
      await tester.pumpAndSettle();
      await _openTitle(tester);
      await tester.pump(const Duration(seconds: 31));
      expect(h.adapter.pending, hasLength(1));
      h.labels.clear();
      await _goBack(tester);
      expect(h.adapter.pending, hasLength(2));
      expect(h.labels, everyElement('Requested'));
      h.adapter.pending.last.complete(_body(known: true));
      await tester.pumpAndSettle();
      expect(find.text('No badge'), findsOneWidget);
      await _dispose(tester, h);
    });

    testWidgets('$type switching apps keeps badges up while they refresh',
        (tester) async {
      final h = await _harness(tester, type);
      h.adapter.pending.single.complete(_requested);
      await tester.pumpAndSettle();
      h.labels.clear();
      final cache = h.container.read(mediaCardStatusCacheProvider(type));
      cache.didChangeAppLifecycleState(AppLifecycleState.inactive);
      await tester.pumpAndSettle();
      expect(find.text('Requested'), findsOneWidget);
      cache.didChangeAppLifecycleState(AppLifecycleState.resumed);
      for (var n = 0; n < 6; n++) {
        await tester.pump(const Duration(milliseconds: 1));
      }
      expect(h.adapter.pending, hasLength(2));
      expect(h.labels, everyElement('Requested'));
      h.adapter.pending.last.complete(_body(known: true));
      await tester.pumpAndSettle();
      expect(find.text('No badge'), findsOneWidget);
      await _dispose(tester, h);
    });

    for (final change in ['config', 'token', 'profile']) {
      testWidgets('$type a $change refresh keeps badges up while they refresh',
          (tester) async {
        final h = await _harness(tester, type);
        h.adapter.pending.single.complete(_requested);
        await tester.pumpAndSettle();
        await _openTitle(tester);
        h.auth.switchTo(switch (change) {
          'config' =>
            _state.copyWith(connection: _state.connection!.copyWith()),
          'token' => _state.copyWith(
              connection: _state.connection!.copyWith(accessToken: 'renewed')),
          _ =>
            _state.copyWith(user: UserProfile.fromJson(_state.user!.toJson())),
        });
        await tester.pumpAndSettle();
        h.labels.clear();
        await _goBack(tester);
        expect(h.labels, isNotEmpty);
        expect(h.labels, everyElement('Requested'));
        expect(h.adapter.pending, hasLength(2));
        h.adapter.pending.last.complete(_body(known: true));
        await tester.pumpAndSettle();
        expect(find.text('No badge'), findsOneWidget);
        await _dispose(tester, h);
      });
    }

    testWidgets(
        '$type an available title is left alone until something changes',
        (tester) async {
      final h = await _harness(tester, type);
      final cache = h.container.read(mediaCardStatusCacheProvider(type));
      h.adapter.pending.single.complete(_available);
      await tester.pumpAndSettle();
      h.labels.clear();
      cache.didChangeAppLifecycleState(AppLifecycleState.inactive);
      await tester.pumpAndSettle();
      cache.didChangeAppLifecycleState(AppLifecycleState.resumed);
      await tester.pumpAndSettle();
      h.auth
          .switchTo(_state.copyWith(connection: _state.connection!.copyWith()));
      await tester.pumpAndSettle();
      h.events.add(const WsEvent(type: 'arr_queue_changed', data: {}));
      await tester.pumpAndSettle();
      await tester.pump(const Duration(minutes: 9));
      expect(h.adapter.pending, hasLength(1));
      expect(h.labels, everyElement('Available'));
      await tester.pump(const Duration(minutes: 1));
      await tester.pump(const Duration(milliseconds: 1));
      expect(h.adapter.pending, hasLength(2));
      await _dispose(tester, h);
    });

    for (final change in [
      'media_availability_changed',
      'request_status_changed'
    ]) {
      testWidgets('$type a removed title loses its badge on $change',
          (tester) async {
        final h = await _harness(tester, type);
        h.adapter.pending.single.complete(_available);
        await tester.pumpAndSettle();
        h.events.add(WsEvent(type: change, data: const {}));
        for (var n = 0; n < 6; n++) {
          await tester.pump(const Duration(milliseconds: 1));
        }
        expect(h.adapter.pending, hasLength(2));
        h.adapter.pending.last.complete(_body(known: true));
        await tester.pumpAndSettle();
        expect(find.text('No badge'), findsOneWidget);
        await _dispose(tester, h);
      });
    }

    testWidgets('$type a kept badge never reaches another account',
        (tester) async {
      final h = await _harness(tester, type);
      h.adapter.pending.single.complete(_available);
      await tester.pumpAndSettle();
      await _openTitle(tester);
      h.auth.switchTo(_state.copyWith(
          user: const UserProfile(id: 2, username: 'other', role: 'user')));
      await tester.pumpAndSettle();
      h.labels.clear();
      await _goBack(tester);
      expect(h.adapter.pending, hasLength(2));
      expect(h.labels, everyElement(isNull));
      await _dispose(tester, h);
    });
  }
}

const _available = {
  'status': 'available',
  'status_known': true,
  'availability': {'status': 'available', 'status_known': true},
};

const _requested = {
  'status': 'requested',
  'status_known': true,
  'availability': {'status': 'unavailable', 'status_known': true},
};

/// Covers the catalog the way opening a title does.
Future<void> _openTitle(WidgetTester tester) async {
  unawaited(tester.state<NavigatorState>(find.byType(Navigator)).push(
      MaterialPageRoute<void>(builder: (_) => const Text('Title details'))));
  await tester.pumpAndSettle();
}

Future<void> _goBack(WidgetTester tester) async {
  tester.state<NavigatorState>(find.byType(Navigator)).pop();
  await tester.pumpAndSettle();
}

Map<String, Object> _body({required bool known}) => {
      'status': 'unavailable',
      'status_known': true,
      'availability': {'status': 'unavailable', 'status_known': known},
    };

const _state = AuthState(
  user: UserProfile(id: 1, username: 'tester', role: 'user'),
  connection: BackendConnection(
      serverUrl: 'http://localhost',
      accessToken: 'access',
      refreshToken: 'refresh',
      services: AvailableServices(sonarr: true, radarr: true),
      tvMatchCorrections: true,
      mediaLibraryAvailability: true,
      instances: [
        ServiceInstance(
            id: 'shows', serviceType: 'sonarr', name: 'TV', isDefault: true),
        ServiceInstance(
            id: 'movies',
            serviceType: 'radarr',
            name: 'Movies',
            isDefault: true),
      ]),
);

class _Auth extends AuthNotifier {
  @override
  Future<AuthState> build() async => _state;
  void switchTo(AuthState next) => state = AsyncData(next);
}

class _Adapter implements HttpClientAdapter {
  final pending = <Completer<Map<String, Object>>>[];
  final optionsSeen = <RequestOptions>[];
  @override
  Future<ResponseBody> fetch(RequestOptions options, Stream<Uint8List>? stream,
      Future<void>? cancelFuture) async {
    final response = Completer<Map<String, Object>>();
    pending.add(response);
    optionsSeen.add(options);
    return ResponseBody.fromString(jsonEncode(await response.future), 200,
        headers: {
          'content-type': ['application/json']
        });
  }

  @override
  void close({bool force = false}) {}
}

typedef _Harness = ({
  ProviderContainer container,
  _Auth auth,
  _Adapter adapter,
  StreamController<WsEvent> events,
  List<String?> labels
});

Future<_Harness> _harness(WidgetTester tester, MediaType type) async {
  tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
  final adapter = _Adapter();
  final auth = _Auth();
  final events = StreamController<WsEvent>.broadcast();
  final labels = <String?>[];
  final container = ProviderContainer(overrides: [
    authProvider.overrideWith(() => auth),
    backendClientProvider.overrideWithValue(
        Dio(BaseOptions(baseUrl: 'http://localhost'))
          ..httpClientAdapter = adapter),
    libraryChangedEventsProvider.overrideWith((_) => events.stream),
    tvCardStatusClockProvider.overrideWithValue(tester.binding.clock.now),
  ]);
  await container.read(authProvider.future);
  await tester.pumpWidget(UncontrolledProviderScope(
      container: container,
      child: MaterialApp(
          home: Scaffold(
        body: CatalogStatusBuilder(
            item: MediaItem(id: 42, title: 'Unowned title', mediaType: type),
            builder: (status) {
              labels.add(status?.label);
              return Text(status?.label ?? 'No badge');
            }),
      ))));
  await tester.pumpAndSettle();
  return (
    container: container,
    auth: auth,
    adapter: adapter,
    events: events,
    labels: labels
  );
}

Future<void> _dispose(WidgetTester tester, _Harness h) async {
  await tester.pumpWidget(const SizedBox.shrink());
  h.container.dispose();
  await h.events.close();
  for (final pending in h.adapter.pending) {
    if (!pending.isCompleted) pending.complete(_body(known: true));
  }
  await tester.pump();
}
