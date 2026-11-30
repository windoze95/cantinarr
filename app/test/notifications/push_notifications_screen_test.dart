import 'dart:async';
import 'dart:convert';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/storage/secure_storage.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/notifications/notification_categories.dart';
import 'package:cantinarr/features/notifications/push_service.dart';
import 'package:cantinarr/features/notifications/ui/push_notifications_screen.dart';
import 'package:cantinarr/features/notifications/ui/server_push_notifications_screen.dart';
import 'package:cantinarr/l10n/app_localizations.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';

class _Auth extends AuthNotifier {
  _Auth(this.admin);
  final bool admin;
  void restoreAt(String url) {
    final current = state.requireValue;
    state = AsyncData(current.copyWith(
        connection: current.connection!.copyWith(serverUrl: url)));
  }

  @override
  Future<AuthState> build() async => AuthState(
        user: UserProfile(
            id: 1, username: 'viewer', role: admin ? 'admin' : 'user'),
        connection: const BackendConnection(
            serverUrl: 'https://cantinarr.test',
            accessToken: 'test',
            refreshToken: 'test',
            services: AvailableServices(chaptarr: true, lidarr: true)),
      );
}

class _Adapter implements HttpClientAdapter {
  final registration = <String, dynamic>{
    'revision': 1,
    'unifiedpush': true,
    'relay': true,
    'vapid': 'public'
  };
  Map<String, dynamic>? choice;
  Map<String, dynamic>? oldToken;
  bool oldServer = false;
  Completer<void>? holdRegistration;
  Completer<void>? registrationStarted;
  Map<String, dynamic> direct = {
    'enabled': false,
    'origin': '',
    'private_address': ''
  };
  bool serverEnabled = true;
  bool legacy = false;
  bool requesterOnlySupported = true;
  bool failSave = false;
  Map<String, dynamic>? lastPersonalSave;
  Completer<void>? holdSave;
  int saves = 0;
  final allowed = {for (final c in pushCategories) c.key: true};
  final prefs = <String, dynamic>{
    'push_enabled': true,
    'requester_only': false,
    for (final c in pushCategories)
      c.key: !{'request_auto_approved', 'request_decision', 'content_upgraded'}
          .contains(c.key),
  };
  Map<String, dynamic> get policy =>
      {'enabled': serverEnabled, 'categories': allowed};

  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    ResponseBody json(Map<String, dynamic> value) =>
        ResponseBody.fromString(jsonEncode(value), 200, headers: {
          Headers.contentTypeHeader: [Headers.jsonContentType]
        });
    if (options.path == '/api/devices/push-registration') {
      expect(options.headers['Authorization'], 'Bearer test');
      if (oldServer) return ResponseBody.fromString('', 404);
      if (options.method == 'PUT') choice = Map.from(options.data as Map);
      registrationStarted?.complete();
      if (holdRegistration != null) await holdRegistration!.future;
      return json(registration);
    }
    if (options.path == '/api/devices/push-token') {
      oldToken = Map.from(options.data as Map);
      return json({'success': true});
    }
    if (options.path == '/api/admin/push-notifications/unifiedpush') {
      if (options.method == 'PUT') {
        if (failSave) return ResponseBody.fromString('{}', 422);
        direct = Map.from(options.data as Map);
      }
      return json(direct);
    }
    final server = options.path == '/api/admin/push-notifications';
    if (options.method == 'PUT') {
      saves++;
      if (holdSave != null) await holdSave!.future;
      if (failSave) {
        return ResponseBody.fromString('{"error":"Could not save"}', 500);
      }
      final body = options.data as Map<String, dynamic>;
      expect(body.containsKey('server_policy'), isFalse);
      if (server) {
        serverEnabled = body['enabled'] == true;
        allowed.addAll(Map<String, bool>.from(body['categories'] as Map));
      } else {
        lastPersonalSave = Map<String, dynamic>.from(body);
        prefs.addAll(body);
      }
    }
    final result = server
        ? policy
        : {
            ...prefs,
            if (!legacy) 'server_policy': policy,
          };
    if (legacy && !server) {
      result.remove('push_enabled');
      result.remove('request_auto_approved');
    }
    if (!server && (legacy || !requesterOnlySupported)) {
      result.remove('requester_only');
    }
    return ResponseBody.fromString(jsonEncode(result), 200, headers: {
      Headers.contentTypeHeader: [Headers.jsonContentType],
    });
  }

  @override
  void close({bool force = false}) {}
}

class _AndroidPush extends PushService {
  _AndroidPush(Ref ref) : super(ref, supported: true);
  @override
  bool get isAndroid => true;
}

class _DeviceStorage extends Fake implements StorageService {
  @override
  Future<String?> read({required String key}) async =>
      key == StorageKeys.deviceId ? 'phone' : null;
}

Future<ProviderContainer> _container(_Adapter adapter,
    {required bool admin, required bool android}) async {
  final dio = Dio(BaseOptions(baseUrl: 'https://cantinarr.test'))
    ..httpClientAdapter = adapter;
  final container = ProviderContainer(overrides: [
    authProvider.overrideWith(() => _Auth(admin)),
    backendClientProvider.overrideWithValue(dio),
    if (android) ...[
      pushServiceProvider.overrideWith(_AndroidPush.new),
      storageServiceProvider.overrideWithValue(_DeviceStorage()),
    ],
  ]);
  addTearDown(container.dispose);
  await container.read(authProvider.future);
  return container;
}

Future<ProviderContainer> _pump(WidgetTester tester, _Adapter adapter,
    {bool admin = true,
    bool android = false,
    Locale locale = const Locale('en')}) async {
  final router =
      GoRouter(initialLocation: '/settings/push-notifications', routes: [
    GoRoute(
        path: '/settings/push-notifications',
        builder: (_, __) => const PushNotificationsScreen(highlightId: 'test')),
    GoRoute(
        path: '/settings/push-notifications/server',
        builder: (_, __) =>
            const ServerPushNotificationsScreen(highlightId: 'test')),
  ]);
  addTearDown(router.dispose);
  final container = await _container(adapter, admin: admin, android: android);
  await tester.pumpWidget(UncontrolledProviderScope(
      container: container,
      child: MaterialApp.router(
        routerConfig: router,
        locale: locale,
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
      )));
  await tester.pumpAndSettle();
  return container;
}

Finder _tile(String title) =>
    find.ancestor(of: find.text(title), matching: find.byType(SwitchListTile));
Future<void> _reveal(WidgetTester tester, String title) async {
  final finder = find.text(title);
  if (finder.evaluate().isEmpty) {
    tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position
        .jumpTo(0);
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(finder, 180,
        scrollable: find.byType(Scrollable).first);
  }
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
}

Future<SwitchListTile> _switch(WidgetTester tester, String title) async {
  await _reveal(tester, title);
  return tester.widget<SwitchListTile>(_tile(title));
}

Future<void> _tap(WidgetTester tester, String title) async {
  await _reveal(tester, title);
  await tester.tap(find.text(title));
  await tester.pumpAndSettle();
}

void main() {
  const channel = MethodChannel('codes.julian.cantinarr/push');
  testWidgets('device picker selects ntfy on a phone without Play Services',
      (tester) async {
    final adapter = _Adapter();
    final calls = <String>[];
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(channel, (call) async {
      calls.add(call.method);
      return switch (call.method) {
        'deliveryStatus' => {'google': false, 'distributors': 1, 'choice': ''},
        'getAuthorizationStatus' => 'authorized',
        'requestPermission' || 'startDistributor' => true,
        'prepareDelivery' => {
            'binding': 'candidate',
            'maintenance': 'update',
            'retirement': 'remove'
          },
        _ => null,
      };
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    await _pump(tester, adapter, admin: false, android: true);
    await _reveal(tester, 'Delivery on this device');
    await tester.tap(find.byIcon(Icons.tune));
    await tester.pumpAndSettle();
    expect(
        tester
            .widget<PopupMenuItem<String>>(find.ancestor(
                of: find.text('Firebase'),
                matching: find.byType(PopupMenuItem<String>)))
            .enabled,
        isFalse);
    await tester.tap(find.text('UnifiedPush'));
    await tester.pumpAndSettle();
    expect(adapter.choice?['transport'], 'unifiedpush');
    expect(adapter.choice?['revision'], 1);
    expect(calls, contains('startDistributor'));
    expect(calls, isNot(contains('getApnsToken')));
  });

  testWidgets('tap rechecks owner, live binding and master before routing',
      (tester) async {
    final adapter = _Adapter();
    final messenger = tester.binding.defaultBinaryMessenger;
    final owner = jsonEncode(['https://cantinarr.test', 1, 'phone']);
    String? pending = 'first';
    messenger.setMockMethodCallHandler(channel, (call) async {
      switch (call.method) {
        case 'getAuthorizationStatus':
          return 'authorized';
        case 'pendingDeliveryTap':
          expect(call.arguments['owner'], owner);
          return pending == null
              ? null
              : {'binding': 'selected', 'handle': pending};
        case 'takeDeliveryTap':
          expect(call.arguments['owner'], owner);
          expect(call.arguments['handle'], pending);
          pending = null;
          return {'type': 'request_decision', 'tmdb_id': '12'};
        case 'clearDelivery':
          pending = null;
      }
      return null;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    final container = await _pump(tester, adapter, android: true, admin: false);
    await tester.runAsync(() async {
      final registration = container.read(pushServiceProvider).android;
      adapter.registration['active_binding'] = 'retired';
      expect(await registration.takeTap(), isNull);
      pending = 'second';
      adapter.registration['active_binding'] = 'selected';
      adapter.serverEnabled = false;
      expect(await registration.takeTap(), isNull);
      pending = 'third';
      adapter.serverEnabled = true;
      expect(await registration.takeTap(),
          {'type': 'request_decision', 'tmdb_id': '12'});
      expect(await registration.takeTap(), isNull);
      pending = 'before-logout';
      adapter.holdRegistration = Completer();
      adapter.registrationStarted = Completer();
      final inFlight = registration.takeTap();
      await adapter.registrationStarted!.future;
      await registration.invalidateLocally();
      adapter.holdRegistration!.complete();
      expect(await inFlight, isNull);
    });
  });

  test('previous server uses the existing FCM contract only', () async {
    final adapter = _Adapter()..oldServer = true;
    final calls = <String>[];
    final messenger =
        TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(channel, (call) async {
      calls.add(call.method);
      return switch (call.method) {
        'getAuthorizationStatus' => 'authorized',
        'deliveryStatus' => {'google': true, 'distributors': 1},
        'requestPermission' => true,
        'getApnsToken' => 'fixture-token',
        _ => null,
      };
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    final container = await _container(adapter, android: true, admin: false);
    final registration = container.read(pushServiceProvider).android;
    expect((await registration.describe())['direct'], false);
    await registration.reconcile();
    expect(adapter.oldToken, {
      'device_id': 'phone',
      'platform': 'android',
      'apns_token': 'fixture-token'
    });
    expect(calls, contains('legacyDelivery'));
    expect(calls, isNot(contains('prepareDelivery')));
    await expectLater(
        registration.reconcile(choose: 'unifiedpush'), throwsStateError);
    expect(calls, isNot(contains('startDistributor')));
  });

  test(
      'switching servers discards a tap even with identical user and device IDs',
      () async {
    final adapter = _Adapter()
      ..holdRegistration = Completer()
      ..registrationStarted = Completer();
    adapter.registration['active_binding'] = 'original';
    final messenger =
        TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
    final owner = jsonEncode(['https://cantinarr.test', 1, 'phone']);
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method == 'pendingDeliveryTap' &&
          call.arguments['owner'] == owner) {
        return {'handle': 'pending', 'binding': 'original'};
      }
      if (call.method == 'takeDeliveryTap') fail('Tap crossed server switch');
      return null;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    final container = await _container(adapter, android: true, admin: false);
    final registration = container.read(pushServiceProvider).android;
    final tap = registration.takeTap();
    await adapter.registrationStarted!.future;
    (container.read(authProvider.notifier) as _Auth)
        .restoreAt('https://second.test');
    adapter.holdRegistration!.complete();
    expect(await tap, isNull);
    expect(await registration.takeTap(), isNull);
  });
  testWidgets(
      'requester-only saves every preference and survives other changes',
      (tester) async {
    final adapter = _Adapter();
    final before = Map<String, dynamic>.from(adapter.prefs);
    await _pump(tester, adapter, admin: false);
    expect((await _switch(tester, 'Only my requests')).value, isFalse);
    await _tap(tester, 'Only my requests');
    expect(adapter.lastPersonalSave, {
      ...before,
      'requester_only': true,
      'plex_invite_sent': before['media_server_access'],
    });
    await _tap(tester, 'New movie available');
    expect(adapter.lastPersonalSave!['requester_only'], isTrue);
    await _tap(tester, 'Receive push notifications');
    final muted = await _switch(tester, 'Only my requests');
    expect(muted.value, isTrue);
    expect(muted.onChanged, isNull);
    await _tap(tester, 'Receive push notifications');
    expect((await _switch(tester, 'Only my requests')).value, isTrue);
  });

  testWidgets('requester-only hides on servers without the preference',
      (tester) async {
    final adapter = _Adapter()..requesterOnlySupported = false;
    await _pump(tester, adapter);
    expect(find.text('Only my requests'), findsNothing);
    await _tap(tester, 'New movie available');
    expect(adapter.lastPersonalSave, isNot(contains('requester_only')));
  });

  testWidgets('requester-only failure restores the previous choice',
      (tester) async {
    final adapter = _Adapter()..failSave = true;
    await _pump(tester, adapter, admin: false);
    await _tap(tester, 'Only my requests');
    expect((await _switch(tester, 'Only my requests')).value, isFalse);
    expect(adapter.prefs['requester_only'], isFalse);
  });

  testWidgets(
      'French requester-only control fits a narrow phone with large text',
      (tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    tester.platformDispatcher.textScaleFactorTestValue = 1.5;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    final adapter = _Adapter();
    await _pump(tester, adapter, admin: false, locale: const Locale('fr'));
    await _tap(tester, 'Uniquement mes demandes');
    expect(adapter.prefs['requester_only'], isTrue);
    expect(tester.takeException(), isNull);
  });

  testWidgets(
      'users choose success alerts while repair review stays admin-only',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter, admin: false);
    expect((await _switch(tester, 'Problem resolved')).value, isTrue);
    expect(find.text('My report updates'), findsNothing);
    expect(find.text('Fixes to review'), findsNothing);
    await _tap(tester, 'Problem resolved');
    expect(adapter.prefs['issue_report_update'], isFalse);
    expect(adapter.allowed['issue_report_update'], isTrue);
  });

  testWidgets('media server access has one personal choice and one server gate',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    expect((await _switch(tester, 'Media server access')).value, isTrue);
    await _tap(tester, 'Media server access');
    expect(adapter.prefs['media_server_access'], isFalse);
    expect(adapter.prefs['plex_invite_sent'], isFalse);
    expect(adapter.allowed['media_server_access'], isTrue);
    await _tap(tester, 'Server settings');
    await _tap(tester, 'Media server access');
    expect(adapter.allowed['media_server_access'], isFalse);
    expect(adapter.prefs['media_server_access'], isFalse);
    expect(tester.takeException(), isNull);
  });

  testWidgets(
      'personal master preserves categories and automatic alerts require opting in',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    expect((await _switch(tester, 'Automatically approved requests')).value,
        isFalse);
    await _tap(tester, 'Receive push notifications');
    expect(adapter.prefs['push_enabled'], isFalse);
    expect(adapter.prefs['new_movie'], isTrue);
    expect((await _switch(tester, 'New movie available')).onChanged, isNull);
    await _tap(tester, 'Receive push notifications');
    expect((await _switch(tester, 'New movie available')).value, isTrue);
    await _tap(tester, 'Automatically approved requests');
    expect(adapter.prefs['request_auto_approved'], isTrue);
    expect(adapter.serverEnabled, isTrue);
  });

  testWidgets(
      'regular users can opt out while the server is off and cannot manage it',
      (tester) async {
    final adapter = _Adapter()..serverEnabled = false;
    await _pump(tester, adapter, admin: false);
    expect(find.text('Server settings'), findsNothing);
    expect(find.text('Automatically approved requests'), findsNothing);
    expect((await _switch(tester, 'New movie available')).onChanged, isNull);
    await _tap(tester, 'Receive push notifications');
    expect(adapter.prefs['push_enabled'], isFalse);
    expect(adapter.serverEnabled, isFalse);
  });

  testWidgets('server settings have independent master and category controls',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _tap(tester, 'Server settings');
    expect(find.text('Server Push Notifications'), findsOneWidget);
    await _tap(tester, 'New movie available');
    expect(adapter.allowed['new_movie'], isFalse);
    expect(adapter.prefs['new_movie'], isTrue);
    await _tap(tester, 'Allow push notifications');
    expect(adapter.serverEnabled, isFalse);
    expect((await _switch(tester, 'New episodes available')).onChanged, isNull);
    await _tap(tester, 'Allow push notifications');
    await tester.tap(find.byTooltip('Back'));
    await tester.pumpAndSettle();
    expect((await _switch(tester, 'New movie available')).onChanged, isNull);
    expect(
        (await _switch(tester, 'New episodes available')).onChanged, isNotNull);
  });

  testWidgets('failed and overlapping saves cannot overwrite saved choices',
      (tester) async {
    final adapter = _Adapter()
      ..holdSave = Completer<void>()
      ..failSave = true;
    await _pump(tester, adapter);
    await tester.ensureVisible(find.text('Receive push notifications'));
    await tester.tap(find.text('Receive push notifications'));
    await tester.pump();
    expect(
        tester
            .widget<SwitchListTile>(_tile('Receive push notifications'))
            .onChanged,
        isNull);
    for (var i = 0; i < 10 && adapter.saves == 0; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }
    expect(adapter.saves, 1);
    adapter.holdSave!.complete();
    await tester.pumpAndSettle();
    expect((await _switch(tester, 'Receive push notifications')).value, isTrue);
    expect(adapter.prefs['push_enabled'], isTrue);
    expect((await _switch(tester, 'New movie available')).onChanged, isNotNull);
  });

  testWidgets(
      'older servers keep existing choices and explain unavailable controls',
      (tester) async {
    final adapter = _Adapter()..legacy = true;
    await _pump(tester, adapter);
    expect((await _switch(tester, 'Receive push notifications')).onChanged,
        isNull);
    expect((await _switch(tester, 'Automatically approved requests')).onChanged,
        isNull);
    await _reveal(tester, 'Receive push notifications');
    expect(find.textContaining('Update your server to use the master switch'),
        findsOneWidget);
    expect((await _switch(tester, 'New movie available')).onChanged, isNotNull);
  });

  testWidgets('notification pages fit a narrow phone with large text',
      (tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    tester.platformDispatcher.textScaleFactorTestValue = 1.5;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    await _pump(tester, _Adapter());
    expect(tester.takeException(), isNull);
    await _tap(tester, 'Server settings');
    expect(tester.takeException(), isNull);
  });
}
