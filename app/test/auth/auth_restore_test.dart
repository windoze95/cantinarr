import 'dart:async';
import 'dart:convert';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/storage/secure_storage.dart';
import 'package:cantinarr/features/auth/data/auth_service.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

/// Exercises [AuthNotifier] session restore: the seamless optimistic restore,
/// background validation, and — critically — that a transport failure NEVER
/// destroys the stored session (only a genuine 401 does). These are the branches
/// behind the offline-logout bug, so they're worth pinning down.
void main() {
  // The real PushService (constructed by _registerForPush on success paths)
  // sets a MethodChannel handler; it needs the test binding initialised. It
  // then no-ops off-iOS, so no platform calls actually happen.
  TestWidgetsFlutterBinding.ensureInitialized();

  const user = UserProfile(id: 1, username: 'tester', role: 'user');
  const freshResp = AuthResponse(
    accessToken: 'new-access',
    refreshToken: 'new-refresh',
    user: user,
    deviceId: 'dev-1',
  );
  const config = ServerConfig(
    serverName: 'Home',
    services: AvailableServices(radarr: true, mediaDownloads: true),
  );

  final connectionError = DioException(
    requestOptions: RequestOptions(path: '/api/auth/refresh'),
    type: DioExceptionType.connectionError,
  );
  final unauthorized = DioException(
    requestOptions: RequestOptions(path: '/api/auth/refresh'),
    type: DioExceptionType.badResponse,
    response: Response(
      requestOptions: RequestOptions(path: '/api/auth/refresh'),
      statusCode: 401,
    ),
  );

  Map<String, String?> tokensOnlyStorage() => {
        StorageKeys.serverUrl: 'http://localhost',
        StorageKeys.jwt: 'old-access',
        StorageKeys.refreshToken: 'old-refresh',
        StorageKeys.deviceId: 'dev-1',
      };

  Map<String, String?> snapshotStorage() => {
        ...tokensOnlyStorage(),
        StorageKeys.sessionUser: jsonEncode(user.toJson()),
        StorageKeys.sessionConnection: jsonEncode({
          'server_name': 'Home',
          'services': const AvailableServices(
            radarr: true,
            mediaDownloads: true,
          ).toJson(),
          'instances': const <Map<String, dynamic>>[],
        }),
      };

  ProviderContainer makeContainer(
    Map<String, String?> storage,
    AuthService authService,
  ) {
    final container = ProviderContainer(overrides: [
      storageServiceProvider.overrideWithValue(_FakeStorage(storage)),
      authServiceProvider.overrideWithValue(authService),
    ]);
    addTearDown(container.dispose);
    return container;
  }

  test(
      'metadata languages survive restore and persistence, and clear on older servers',
      () async {
    final storage = snapshotStorage();
    final snapshot = jsonDecode(storage[StorageKeys.sessionConnection]!)
        as Map<String, dynamic>;
    snapshot['metadata_languages'] = ['en-US', 'fr-FR'];
    snapshot['metadata_language_tags'] = true;
    storage[StorageKeys.sessionConnection] = jsonEncode(snapshot);
    final fake = _FakeAuthService(
        refreshResult: freshResp,
        config: const ServerConfig(
            serverName: 'Home',
            services: AvailableServices(),
            metadataLanguages: ['en-US', 'fr-FR'],
            metadataLanguageTags: true));
    final container = makeContainer(storage, fake);
    expect(
        (await container.read(authProvider.future))
            .connection!
            .metadataLanguages,
        ['en-US', 'fr-FR']);
    await _pumpUntil(
        () => !container.read(authProvider).valueOrNull!.isReconnecting);
    expect(
        jsonDecode(
            storage[StorageKeys.sessionConnection]!)['metadata_languages'],
        ['en-US', 'fr-FR']);
    final connection = container.read(authProvider).requireValue.connection!;
    expect(connection.metadataLanguageTags, isTrue);
    expect(connection.copyWith(accessToken: 'rotated').metadataLanguageTags,
        isTrue);
    expect(
        jsonDecode(
            storage[StorageKeys.sessionConnection]!)['metadata_language_tags'],
        isTrue);
    expect(connection.copyWith(accessToken: 'rotated').metadataLanguages,
        ['en-US', 'fr-FR']);
    fake.config = config;
    await container.read(authProvider.notifier).refreshConfig();
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .metadataLanguageTags,
        isFalse);
    expect(
        jsonDecode(
            storage[StorageKeys.sessionConnection]!)['metadata_language_tags'],
        isFalse);
    expect(
        container.read(authProvider).requireValue.connection!.metadataLanguages,
        isEmpty);
    expect(
        jsonDecode(
            storage[StorageKeys.sessionConnection]!)['metadata_languages'],
        isEmpty);
  });

  test(
      'hidden tabs survive restore, live refresh, persistence, and an older server',
      () async {
    final storage = snapshotStorage();
    final snapshot = jsonDecode(storage[StorageKeys.sessionConnection]!)
        as Map<String, dynamic>;
    snapshot['hidden_discover_tabs'] = ['movie'];
    storage[StorageKeys.sessionConnection] = jsonEncode(snapshot);
    final fake = _FakeAuthService(
        refreshResult: freshResp,
        config: const ServerConfig(
            serverName: 'Home',
            services: AvailableServices(),
            hiddenDiscoverTabs: ['book', 'music']));
    final container = makeContainer(storage, fake);
    final optimistic = await container.read(authProvider.future);
    expect(optimistic.connection!.hiddenDiscoverTabs, ['movie']);
    expect(optimistic.connection!.configConfirmed, isFalse);
    await _pumpUntil(
        () => !container.read(authProvider).valueOrNull!.isReconnecting);
    final conn = container.read(authProvider).requireValue.connection!;
    expect(conn.hiddenDiscoverTabs, ['book', 'music']);
    expect(conn.configConfirmed, isTrue);
    expect(
        jsonDecode(
            storage[StorageKeys.sessionConnection]!)['hidden_discover_tabs'],
        ['book', 'music']);
    fake.config = config; // An older server omits the new field.
    await container.read(authProvider.notifier).refreshConfig();
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .hiddenDiscoverTabs,
        isNull);
    expect(
        jsonDecode(storage[StorageKeys.sessionConnection]!)
            .containsKey('hidden_discover_tabs'),
        isFalse);
  });

  test(
      'initial setup survives offline restore and ends permanently on config refresh',
      () async {
    final storage = snapshotStorage();
    final snapshot = jsonDecode(storage[StorageKeys.sessionConnection]!)
        as Map<String, dynamic>;
    snapshot['initial_instance_setup'] = true;
    snapshot['instance_assignments'] = true;
    storage[StorageKeys.sessionConnection] = jsonEncode(snapshot);
    final fake = _FakeAuthService(
        refreshResult: freshResp,
        config: const ServerConfig(
          serverName: 'Home', services: AvailableServices(),
          instanceAssignments: true,
          // The last instance has been removed; this is no longer first setup.
          initialInstanceSetup: false,
        ));
    final container = makeContainer(storage, fake);
    final optimistic = await container.read(authProvider.future);
    expect(optimistic.connection!.initialInstanceSetup, isTrue);
    expect(optimistic.connection!.instanceAssignments, isTrue);
    await _pumpUntil(
        () => !container.read(authProvider).valueOrNull!.isReconnecting);
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .initialInstanceSetup,
        isFalse);
    expect(
        jsonDecode(
            storage[StorageKeys.sessionConnection]!)['initial_instance_setup'],
        isFalse);
    await container.read(authProvider.notifier).refreshConfig();
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .initialInstanceSetup,
        isFalse);
    expect(ServerConfig.fromJson({}).initialInstanceSetup, isFalse);
    expect(
        ServerConfig.fromJson({'initial_instance_setup': true})
            .initialInstanceSetup,
        isTrue);
  });

  test('4K badges follow the server through restore, refresh and persistence',
      () async {
    final storage = snapshotStorage();
    final snapshot = jsonDecode(storage[StorageKeys.sessionConnection]!)
        as Map<String, dynamic>;
    snapshot['cover_4k_badges'] = true;
    storage[StorageKeys.sessionConnection] = jsonEncode(snapshot);
    // An admin has since turned them off.
    final fake = _FakeAuthService(refreshResult: freshResp, config: config);
    final container = makeContainer(storage, fake);
    final optimistic = await container.read(authProvider.future);
    expect(optimistic.connection!.cover4KBadges, isTrue);
    await _pumpUntil(
        () => !container.read(authProvider).valueOrNull!.isReconnecting);
    expect(container.read(authProvider).requireValue.connection!.cover4KBadges,
        isFalse);
    expect(
        jsonDecode(storage[StorageKeys.sessionConnection]!)['cover_4k_badges'],
        isFalse);
    fake.config = const ServerConfig(
        serverName: 'Home', services: AvailableServices(), cover4KBadges: true);
    await container.read(authProvider.notifier).refreshConfig();
    expect(container.read(authProvider).requireValue.connection!.cover4KBadges,
        isTrue);
    expect(
        jsonDecode(storage[StorageKeys.sessionConnection]!)['cover_4k_badges'],
        isTrue);
  });

  test('a connected status page follows the server and survives a restart',
      () async {
    final storage = snapshotStorage();
    final fake = _FakeAuthService(refreshResult: freshResp, config: config);
    final container = makeContainer(storage, fake);
    expect((await container.read(authProvider.future)).connection!.serverStatus,
        isFalse);
    await _pumpUntil(
        () => !container.read(authProvider).valueOrNull!.isReconnecting);
    fake.config = const ServerConfig(
        serverName: 'Home', services: AvailableServices(), serverStatus: true);
    await container.read(authProvider.notifier).refreshConfig();
    expect(container.read(authProvider).requireValue.connection!.serverStatus,
        isTrue);

    final restarted = makeContainer(storage, fake);
    expect((await restarted.read(authProvider.future)).connection!.serverStatus,
        isTrue);
  });

  test(
      'configuration refreshes defer during setup, including an in-flight read',
      () async {
    final fake = _FakeAuthService(refreshResult: freshResp, config: config);
    final container = makeContainer(tokensOnlyStorage(), fake);
    await container.read(authProvider.future);
    final auth = container.read(authProvider.notifier);
    final before = fake.configReads;
    auth.deferConfigRefresh();
    await auth.refreshConfig();
    await auth.refreshConfig();
    expect(fake.configReads, before);
    fake.config = const ServerConfig(
        serverName: 'Home',
        services: AvailableServices(),
        hiddenDiscoverTabs: ['movie']);
    await auth.resumeConfigRefresh();
    expect(fake.configReads, before + 1);
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .hiddenDiscoverTabs,
        ['movie']);

    final pending = Completer<ServerConfig>();
    fake.configFuture = pending.future;
    final refresh = auth.refreshConfig();
    auth.deferConfigRefresh();
    pending.complete(const ServerConfig(
        serverName: 'Home',
        services: AvailableServices(),
        hiddenDiscoverTabs: ['tv']));
    await refresh;
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .hiddenDiscoverTabs,
        ['movie'],
        reason:
            'a response arriving while setup is open must not change routes');
    fake.configFuture = null;
    fake.config = const ServerConfig(
        serverName: 'Home',
        services: AvailableServices(),
        hiddenDiscoverTabs: []);
    await auth.resumeConfigRefresh();
    expect(
        container
            .read(authProvider)
            .requireValue
            .connection!
            .hiddenDiscoverTabs,
        isEmpty);
  });

  test('config refresh preserves tokens renewed while the request is in flight',
      () async {
    final fake = _FakeAuthService(refreshResult: freshResp, config: config);
    final container = makeContainer(tokensOnlyStorage(), fake);
    await container.read(authProvider.future);
    final pending = Completer<ServerConfig>();
    fake.configFuture = pending.future;
    final auth = container.read(authProvider.notifier);
    final refresh = auth.refreshConfig();
    await auth.updateTokens('newer-access', 'newer-refresh');
    pending.complete(config);
    await refresh;
    expect(container.read(authProvider).requireValue.connection!.accessToken,
        'newer-access');
    expect(container.read(authProvider).requireValue.connection!.refreshToken,
        'newer-refresh');
  });

  group('with a cached snapshot (optimistic restore)', () {
    test('admin catalog capability survives restore and follows config refresh',
        () async {
      final storage = snapshotStorage();
      final snapshot = jsonDecode(storage[StorageKeys.sessionConnection]!)
          as Map<String, dynamic>;
      snapshot['admin_catalog_browsing'] = true;
      storage[StorageKeys.sessionConnection] = jsonEncode(snapshot);
      final fake = _FakeAuthService(refreshResult: freshResp, config: config);
      final container = makeContainer(storage, fake);
      final optimistic = await container.read(authProvider.future);
      expect(optimistic.connection!.adminCatalogBrowsing, isTrue);
      await _pumpUntil(
          () => !container.read(authProvider).valueOrNull!.isReconnecting);
      expect(
          container
              .read(authProvider)
              .valueOrNull!
              .connection!
              .adminCatalogBrowsing,
          isFalse,
          reason: 'an older server must clear the cached capability');
      fake.config = const ServerConfig(
          serverName: 'Home',
          services: AvailableServices(),
          adminCatalogBrowsing: true);
      await container.read(authProvider.notifier).refreshConfig();
      expect(
          container
              .read(authProvider)
              .valueOrNull!
              .connection!
              .adminCatalogBrowsing,
          isTrue);
      final saved = jsonDecode(storage[StorageKeys.sessionConnection]!)
          as Map<String, dynamic>;
      expect(saved['admin_catalog_browsing'], isTrue);
      expect((saved['services'] as Map)['chaptarr'], isFalse);
    });
    test(
        'opens authenticated + reconnecting, then upgrades to fresh on '
        'successful validation', () async {
      final storage = snapshotStorage();
      final container = makeContainer(
        storage,
        _FakeAuthService(refreshResult: freshResp, config: config),
      );

      // Build returns the optimistic session immediately, from the snapshot.
      final optimistic = await container.read(authProvider.future);
      expect(optimistic.isAuthenticated, isTrue);
      expect(optimistic.isReconnecting, isTrue);
      expect(optimistic.user?.username, 'tester');
      expect(optimistic.connection?.services.radarr, isTrue);
      expect(optimistic.connection?.services.mediaDownloads, isTrue);

      // Background validation then refreshes and clears the reconnecting flag.
      await _pumpUntil(() {
        final s = container.read(authProvider).valueOrNull;
        return s != null && !s.isReconnecting;
      });
      final settled = container.read(authProvider).valueOrNull!;
      expect(settled.isAuthenticated, isTrue);
      expect(settled.isReconnecting, isFalse);
      expect(storage[StorageKeys.jwt], 'new-access');
      expect(storage[StorageKeys.refreshToken], 'new-refresh');
    });

    test(
        'keeps the session (reconnecting) and retains tokens on a transport '
        'failure', () async {
      final storage = snapshotStorage();
      final fake = _FakeAuthService(refreshError: connectionError);
      final container = makeContainer(storage, fake);

      await container.read(authProvider.future);
      await _pumpUntil(() => fake.refreshCalls > 0);
      // Let the (synchronous) catch + reconnecting handling fully settle.
      await Future<void>.delayed(const Duration(milliseconds: 30));

      final s = container.read(authProvider).valueOrNull!;
      expect(s.isAuthenticated, isTrue,
          reason: 'must not log out while offline');
      expect(s.isReconnecting, isTrue);
      expect(storage[StorageKeys.refreshToken], 'old-refresh',
          reason: 'tokens must survive a transport failure');
      expect(storage[StorageKeys.jwt], 'old-access');
      expect(storage[StorageKeys.sessionUser], isNotNull);
    });

    test('clears the session on a genuine 401', () async {
      final storage = snapshotStorage();
      final container =
          makeContainer(storage, _FakeAuthService(refreshError: unauthorized));

      await container.read(authProvider.future);
      await _pumpUntil(() {
        final s = container.read(authProvider).valueOrNull;
        return s != null && !s.isAuthenticated;
      });

      expect(
          container.read(authProvider).valueOrNull!.isAuthenticated, isFalse);
      expect(storage[StorageKeys.refreshToken], isNull);
      expect(storage[StorageKeys.jwt], isNull);
      expect(storage[StorageKeys.sessionUser], isNull,
          reason: 'a real rejection should drop the cached snapshot too');
    });
  });

  group('without a snapshot (inline fallback)', () {
    test('authenticates and writes a snapshot on success', () async {
      final storage = tokensOnlyStorage();
      final container = makeContainer(
        storage,
        _FakeAuthService(refreshResult: freshResp, config: config),
      );

      final state = await container.read(authProvider.future);
      expect(state.isAuthenticated, isTrue);
      expect(state.isReconnecting, isFalse);
      expect(storage[StorageKeys.jwt], 'new-access');
      expect(storage[StorageKeys.sessionUser], isNotNull,
          reason:
              'a snapshot should be written so the next launch is seamless');
    });

    test('stays unauthenticated but RETAINS tokens on a transport failure',
        () async {
      final storage = tokensOnlyStorage();
      final container = makeContainer(
          storage, _FakeAuthService(refreshError: connectionError));

      final state = await container.read(authProvider.future);
      expect(state.isAuthenticated, isFalse);
      expect(storage[StorageKeys.refreshToken], 'old-refresh',
          reason: 'offline restore must not wipe the credential');
    });

    test('clears tokens on a genuine 401', () async {
      final storage = tokensOnlyStorage();
      final container =
          makeContainer(storage, _FakeAuthService(refreshError: unauthorized));

      final state = await container.read(authProvider.future);
      expect(state.isAuthenticated, isFalse);
      expect(storage[StorageKeys.refreshToken], isNull);
    });

    test(
        'enters the app degraded (not login) when config fails after a '
        'successful refresh', () async {
      final storage = tokensOnlyStorage();
      final container = makeContainer(
        storage,
        _FakeAuthService(
          refreshResult: freshResp,
          configError: DioException(
            requestOptions: RequestOptions(path: '/api/config'),
            type: DioExceptionType.badResponse,
            response: Response(
              requestOptions: RequestOptions(path: '/api/config'),
              statusCode: 401,
            ),
          ),
        ),
      );

      final state = await container.read(authProvider.future);
      expect(state.isAuthenticated, isTrue,
          reason: 'the server just accepted the refresh token — a config '
              'failure (even a 401) must never end the session');
      expect(state.isReconnecting, isTrue);
      expect(storage[StorageKeys.refreshToken], 'new-refresh');
    });
  });

  group('config failures with a cached snapshot', () {
    test('keeps the session on cached config when the config fetch fails',
        () async {
      final storage = snapshotStorage();
      final container = makeContainer(
        storage,
        _FakeAuthService(
          refreshResult: freshResp,
          configError: DioException(
            requestOptions: RequestOptions(path: '/api/config'),
            type: DioExceptionType.connectionError,
          ),
        ),
      );

      await container.read(authProvider.future);
      await _pumpUntil(
          () => storage[StorageKeys.jwt] == 'new-access'); // refresh persisted
      await Future<void>.delayed(const Duration(milliseconds: 30));

      final s = container.read(authProvider).valueOrNull!;
      expect(s.isAuthenticated, isTrue);
      expect(s.connection?.services.radarr, isTrue,
          reason: 'falls back to the snapshot config');
      expect(s.connection?.accessToken, 'new-access',
          reason: 'fresh tokens ride on the cached config');
      expect(storage[StorageKeys.sessionUser], isNotNull);
    });
  });

  group('unreadable secure storage (locked keychain at launch)', () {
    test(
        'never treats a blocked read as logged out, and restores once '
        'storage is readable again', () async {
      final storage = snapshotStorage();
      // First read throws (prewarmed launch while locked); later reads work.
      final blocked = _BlockedStorage(storage, failingReads: 1);
      final container = ProviderContainer(overrides: [
        storageServiceProvider.overrideWithValue(blocked),
        authServiceProvider.overrideWithValue(
            _FakeAuthService(refreshResult: freshResp, config: config)),
      ]);
      addTearDown(container.dispose);

      final initial = await container.read(authProvider.future);
      expect(initial.isAuthenticated, isFalse,
          reason: 'no session can be shown yet — storage is unreadable');
      expect(storage[StorageKeys.refreshToken], 'old-refresh',
          reason: 'blocked storage must never be cleared');

      // The user foregrounds the app (device now unlocked).
      container.read(authProvider.notifier).reconnectNow();
      await _pumpUntil(() =>
          container.read(authProvider).valueOrNull?.isAuthenticated == true);

      final restored = container.read(authProvider).valueOrNull!;
      expect(restored.user?.username, 'tester');
    });

    test('falls back to the backup refresh token when the primary is missing',
        () async {
      final storage = snapshotStorage();
      storage.remove(StorageKeys.refreshToken);
      storage[StorageKeys.refreshTokenBackup] = 'old-refresh';
      final container = makeContainer(
        storage,
        _FakeAuthService(refreshResult: freshResp, config: config),
      );

      final optimistic = await container.read(authProvider.future);
      expect(optimistic.isAuthenticated, isTrue);
      await _pumpUntil(() {
        final s = container.read(authProvider).valueOrNull;
        return s != null && !s.isReconnecting;
      });
      expect(storage[StorageKeys.refreshToken], isNotNull,
          reason: 'the primary key is healed from the backup');
    });
  });
}

/// Pumps the event loop until [predicate] holds or the timeout elapses.
Future<void> _pumpUntil(
  bool Function() predicate, {
  Duration timeout = const Duration(seconds: 2),
}) async {
  final sw = Stopwatch()..start();
  while (!predicate()) {
    if (sw.elapsed > timeout) fail('Condition not met within $timeout');
    await Future<void>.delayed(const Duration(milliseconds: 5));
  }
}

/// In-memory [StorageService] backed by a caller-owned map so tests can both
/// seed it and assert on it after the notifier mutates it.
class _FakeStorage implements StorageService {
  _FakeStorage(this._data);

  final Map<String, String?> _data;

  @override
  Future<String?> read({required String key}) async => _data[key];

  @override
  Future<void> write({required String key, required String? value}) async {
    if (value == null) {
      _data.remove(key);
    } else {
      _data[key] = value;
    }
  }

  @override
  Future<void> delete({required String key}) async => _data.remove(key);

  @override
  Future<void> hardenAuthKeys() async {}
}

/// Storage whose reads throw for a while before working — models a locked
/// keychain during an iOS prewarmed/background launch that becomes readable
/// once the device is unlocked.
class _BlockedStorage extends _FakeStorage {
  _BlockedStorage(super.data, {required this.failingReads});

  int failingReads;

  @override
  Future<String?> read({required String key}) async {
    if (failingReads > 0) {
      failingReads--;
      throw Exception('keychain unavailable (locked)');
    }
    return super.read(key: key);
  }
}

/// Fake [AuthService] that returns a canned refresh result or throws a chosen
/// error, so restore can be driven through every branch without the network.
class _FakeAuthService extends AuthService {
  _FakeAuthService({
    this.refreshResult,
    this.refreshError,
    this.config,
    this.configError,
  });

  final AuthResponse? refreshResult;
  final Object? refreshError;
  ServerConfig? config;
  final Object? configError;
  int refreshCalls = 0;
  int configReads = 0;
  Future<ServerConfig>? configFuture;

  @override
  Future<AuthResponse> refreshToken(
      String serverUrl, String refreshToken) async {
    refreshCalls++;
    final error = refreshError;
    if (error != null) throw error;
    return refreshResult!;
  }

  @override
  Future<ServerConfig> fetchConfig(String serverUrl, String accessToken) async {
    configReads++;
    if (configFuture != null) return configFuture!;
    final error = configError;
    if (error != null) throw error;
    return config ??
        const ServerConfig(serverName: 'Home', services: AvailableServices());
  }
}
