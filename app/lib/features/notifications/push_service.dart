import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/network/backend_client.dart';
import '../../core/storage/secure_storage.dart';
import '../../navigation/app_router.dart';
import '../auth/logic/auth_provider.dart';
import 'notification_prefs_service.dart';
import 'android_push_registration.dart';

/// Bridges native push registration (APNs on iOS, FCM on Android) to the
/// Cantinarr backend.
///
/// Both platforms implement the same [MethodChannel] contract — iOS in
/// `AppDelegate.swift`, Android in `MainActivity.kt`/`PushMessagingService.kt`
/// — which requests notification authorization, obtains the platform token,
/// and reports it back. The token is then sent to the backend's device
/// registry. The method names keep their historical `Apns` spelling; the token
/// is opaque to Dart and is an FCM registration token on Android.
///
/// This is a pure platform-channel integration (no Flutter Firebase plugin):
/// notification presentation is handled natively on both platforms (iOS via
/// `UNUserNotificationCenterDelegate`, Android by rendering the gateway's
/// data-only FCM messages in the messaging service). All operations are
/// best-effort and must never block or break the auth flow, so failures are
/// logged and swallowed.
class PushService {
  PushService(this._ref, {bool? supported}) : _supported = supported {
    // Listen for tokens pushed from native (initial registration and APNs
    // token rotation). Re-register whenever the token changes.
    _channel.setMethodCallHandler(_handleNativeCall);
  }

  static const _channel = MethodChannel('codes.julian.cantinarr/push');

  final Ref _ref;
  final bool? _supported;

  /// The last push token successfully sent to the backend, used to avoid
  /// redundant registration calls when the token hasn't changed.
  String? _registeredToken;
  late final android = AndroidPushRegistration(_ref);
  final deliveryChanges = ValueNotifier<int>(0);
  bool get isAndroid => !kIsWeb && Platform.isAndroid;

  bool get isSupported =>
      _supported ?? (!kIsWeb && (Platform.isIOS || Platform.isAndroid));

  Future<dynamic> _handleNativeCall(MethodCall call) async {
    switch (call.method) {
      case 'onDeliveryChanged':
        deliveryChanges.value++;
      case 'onDeliveryTap':
        await drainAndroidTap();
      case 'onFirebaseTokenChanged':
        if (isAndroid) await registerForPush();
      case 'onApnsToken':
        final token = call.arguments as String?;
        if (token != null && token.isNotEmpty && token != _registeredToken) {
          await _sendToken(token);
        }
      case 'onNotificationTap':
        _routeNotification(call.arguments);
    }
    return null;
  }

  /// Requests notification permission, obtains the APNs token, and registers
  /// the device with the backend. Safe to call repeatedly; a no-op on
  /// unsupported platforms.
  Future<void> registerForPush() async {
    if (!isSupported) return;
    try {
      // Inline auth restoration publishes the validated session on return.
      await Future<void>.delayed(Duration.zero);
      if (isAndroid) {
        await android.reconcile();
        return;
      }
      // Let an auth restoration finish publishing its state before reading the
      // connection. Policy lookup must never delay login or prompt a muted user.
      final account = _ref.read(authProvider).valueOrNull;
      if (account?.isAuthenticated != true) return;
      final prefs =
          await _ref.read(notificationPrefsServiceProvider).getPreferences();
      final current = _ref.read(authProvider).valueOrNull;
      if (current?.user?.id != account?.user?.id ||
          current?.connection?.serverUrl != account?.connection?.serverUrl ||
          !prefs.pushEnabled ||
          !prefs.serverEnabled) {
        return;
      }
      final granted =
          await _channel.invokeMethod<bool>('requestPermission') ?? false;
      if (!granted) {
        debugPrint('Push: notification permission not granted');
        return;
      }
      // The token may already be cached natively from a prior launch; the
      // native side also fires onApnsToken once registration completes.
      final token = await _channel.invokeMethod<String>('getApnsToken');
      if (token != null && token.isNotEmpty) {
        await _sendToken(token);
      }
    } catch (e) {
      debugPrint('Push registration unavailable (${e.runtimeType})');
    }
  }

  /// Returns the current notification authorization status as reported by the
  /// OS: one of `authorized`, `denied`, `notDetermined`, `provisional`, or
  /// `ephemeral` (Android only ever reports the first three). On unsupported
  /// platforms (or on any failure) reports `notDetermined`.
  Future<String> authorizationStatus() async {
    if (!isSupported) return 'notDetermined';
    try {
      return await _channel.invokeMethod<String>('getAuthorizationStatus') ??
          'notDetermined';
    } catch (e) {
      debugPrint('Push: authorizationStatus failed: $e');
      return 'notDetermined';
    }
  }

  /// Opens this app's page in the system Settings so the user can change
  /// notification permissions. A no-op on unsupported platforms.
  Future<void> openSystemSettings() async {
    if (!isSupported) return;
    try {
      await _channel.invokeMethod<bool>('openNotificationSettings');
    } catch (e) {
      debugPrint('Push: openSystemSettings failed: $e');
    }
  }

  /// Sets the home-screen app-icon badge to [count] (0 clears it), mirroring
  /// the in-app approvals count. Best-effort; a no-op on unsupported platforms
  /// and on Android (no public numeric-badge API — launcher dots are
  /// automatic, so the native side succeeds without doing anything).
  Future<void> setBadgeCount(int count) async {
    if (!isSupported) return;
    try {
      await _channel.invokeMethod('setBadgeCount', {'count': count});
    } catch (e) {
      debugPrint('Push: setBadgeCount failed: $e');
    }
  }

  /// Pulls the notification (if any) that cold-started the app and routes to it,
  /// and signals the native side that subsequent (warm) taps can be delivered
  /// live. Call once at startup, after the router exists. No-op off iOS.
  Future<void> handleInitialNotification() async {
    if (!isSupported) return;
    try {
      if (isAndroid) {
        await drainAndroidTap();
        return;
      }
      final args = await _channel.invokeMethod('getInitialNotification');
      if (args != null) _routeNotification(args);
    } catch (e) {
      debugPrint('Push: getInitialNotification failed: $e');
    }
  }

  Future<void> drainAndroidTap() async {
    if (!isAndroid) return;
    try {
      final payload = await android.takeTap();
      if (payload != null) _routeNotification(payload);
    } catch (_) {
      // Keystore may be temporarily unavailable during cold restoration.
    }
  }

  Future<void> invalidateAndroid() async {
    if (isAndroid) await android.invalidateLocally();
  }

  /// Routes a tapped notification to the right screen from its custom payload:
  /// the approvals queue for `request_pending`; the media detail page for an
  /// approval decision or a new-content alert (a book payload — decision or
  /// `new_book` availability — opens the book detail via its `foreign_id`, or
  /// the Books tab when an older server's payload omits it; a music payload
  /// opens the album detail the same way, falling back to the Music tab); the agent
  /// approval queue for a pending fix; the issue thread for an issue/decision
  /// update; and the remediation settings for the auto-dispatch
  /// circuit-breaker notice.
  void _routeNotification(Object? arguments) {
    final data = _asStringMap(arguments);
    final type = data['type'] as String?;
    if (type == null) return;
    final router = _ref.read(appRouterProvider);
    switch (type) {
      case 'request_pending':
        router.push('/approvals');
      case 'agent_digest':
        router.push('/agent-actions');
      case 'agent_action_pending':
        // A fix needs approval — go straight to the agent approval queue.
        router.push('/agent-actions');
      case 'profile_change_pending':
        // An external assistant parked a quality-profile change. The
        // approvals screen shows every pending proposal with the newest
        // first, so the list is the right destination whether or not this
        // particular proposal is still pending on arrival.
        router.push('/settings/profile-approvals');
      case 'plex_access_request':
        // A user shared their Plex email — the Users screen shows it with the
        // invite actions.
        router.push('/settings/users');
      case 'media_server_access':
      case 'plex_invite_sent': // Notifications delivered before the rename.
        // The guide reads current access and the next steps for each service.
        router.push('/media-servers');
      case 'remediation_autodispatch_disabled':
        // The circuit breaker turned auto-dispatch off — open the settings the
        // admin uses to re-enable it.
        router.push('/settings/ai-remediation');
      case 'agent_autoapproval_paused':
        // A standing auto-approval rule disarmed itself. The triggering issue
        // holds the evidence; without one, the rules screen shows the paused
        // rule and its re-arm control.
        final pausedIssueId = _asInt(data['issue_id']);
        if (pausedIssueId == null || pausedIssueId <= 0) {
          router.push('/settings/agent-approval-rules');
          return;
        }
        router.push('/issues/$pausedIssueId');
      case 'request_auto_approved':
      case 'request_decision':
      case 'new_movie':
      case 'new_episode':
      case 'new_book':
      case 'new_music':
      // An admin's quality-upgrade alert carries the same identity shape as
      // the new-content payloads (tmdb_id for movie/tv, foreign_id for
      // books and music), so it deep-links to the same media detail.
      case 'content_upgraded':
        // Books never carry a TMDB id (the server sends tmdb_id 0; a book is
        // keyed on its Chaptarr foreignBookId, carried as foreign_id on
        // decision and new_book payloads). With a foreign_id, deep-link to
        // the requester book detail; without one (old servers) the Books tab
        // is the only reachable book surface. Movie/TV open media detail; an
        // unknown media_type keeps the movie fallback.
        if (data['media_type'] == 'book') {
          final foreignId = _asTrimmedString(data['foreign_id']);
          if (foreignId == null) {
            // go(), not push(): a module surface must replace the stack — a
            // pushed module shell has no back affordance (no app-bar back
            // button, and its fade page has no iOS swipe-back gesture).
            router.go('/dashboard/books');
            return;
          }
          // The payload's title rides along so the detail screen can still
          // name a book the library can't resolve (e.g. denied, never added).
          // Pin the destination instance too: approvals can complete after the
          // user has switched the drawer to another Chaptarr library.
          final title = _asTrimmedString(data['title']);
          final instanceId = _asTrimmedString(data['instance_id']);
          final query = <String>[
            'source=chaptarr',
            if (title != null) 'title=${Uri.encodeComponent(title)}',
            if (instanceId != null)
              'instance_id=${Uri.encodeComponent(instanceId)}',
          ];
          final suffix = query.isEmpty ? '' : '?${query.join('&')}';
          router.push(
            '/detail/book/${Uri.encodeComponent(foreignId)}$suffix',
          );
          return;
        }
        // Music follows the book shape: no TMDB id, keyed on the MusicBrainz
        // release-group id carried as foreign_id on decision payloads. With a
        // foreign_id, deep-link to the requester album detail; without one
        // the Music tab is the only reachable music surface.
        if (data['media_type'] == 'music') {
          final foreignId = _asTrimmedString(data['foreign_id']);
          if (foreignId == null) {
            router.go('/dashboard/music');
            return;
          }
          final title = _asTrimmedString(data['title']);
          final instanceId = _asTrimmedString(data['instance_id']);
          final query = <String>[
            if (title != null) 'title=${Uri.encodeComponent(title)}',
            if (instanceId != null)
              'instance_id=${Uri.encodeComponent(instanceId)}',
          ];
          final suffix = query.isEmpty ? '' : '?${query.join('&')}';
          router.push(
            '/detail/album/${Uri.encodeComponent(foreignId)}$suffix',
          );
          return;
        }
        final tmdbId = _asInt(data['tmdb_id']);
        if (tmdbId == null || tmdbId <= 0) return;
        final mediaType = data['media_type'] == 'tv' ? 'tv' : 'movie';
        final instanceId =
            mediaType == 'tv' ? _asTrimmedString(data['instance_id']) : null;
        final suffix = instanceId == null
            ? ''
            : '?instance_id=${Uri.encodeQueryComponent(instanceId)}';
        router.push('/detail/$mediaType/$tmdbId$suffix');
      case 'issue_created':
        // A coalesced alert stands for a whole wave of incidents, so it carries
        // no issue_id — the list is the only honest destination. A single-issue
        // alert still deep-links to its thread.
        final createdId = _asInt(data['issue_id']);
        if (createdId == null || createdId <= 0) {
          router.push('/issues');
          return;
        }
        router.push('/issues/$createdId');
      case 'issue_question':
      case 'issue_fix_confirm':
      case 'issue_closed':
      case 'issue_updated':
      case 'issue_resolved':
      case 'agent_action_decided':
      case 'agent_action_terminal':
      case 'agent_action_superseded':
        final issueId = _asInt(data['issue_id']);
        if (issueId == null || issueId <= 0) return;
        router.push('/issues/$issueId');
    }
  }

  Map<String, dynamic> _asStringMap(Object? value) =>
      value is Map ? value.map((k, v) => MapEntry(k.toString(), v)) : const {};

  int? _asInt(Object? value) {
    if (value is int) return value;
    if (value is num) return value.toInt();
    if (value is String) return int.tryParse(value);
    return null;
  }

  /// The trimmed string form of a payload value, or null when it isn't a
  /// non-blank string — so a malformed field degrades to the fallback route.
  String? _asTrimmedString(Object? value) {
    if (value is! String) return null;
    final trimmed = value.trim();
    return trimmed.isEmpty ? null : trimmed;
  }

  /// Asks the backend to send a test push to this account's own devices and
  /// returns the diagnostic outcome (tokens registered + per-device results).
  /// Throws on transport/HTTP errors (including a 503 when push isn't
  /// configured) so the caller can surface the failure.
  Future<PushTestResult> sendTest() async {
    final dio = _ref.read(backendClientProvider);
    final resp = await dio.post('/api/notifications/test');
    return PushTestResult.fromJson(
        resp.data as Map<String, dynamic>? ?? const {});
  }

  /// Admin-only: send a test push to another user's devices. Mirrors [sendTest]
  /// but targets [userId] via the admin endpoint, so an admin can verify a
  /// specific account's delivery (the self-test can't reach another account).
  /// Throws on error.
  Future<PushTestResult> sendTestToUser(int userId) async {
    final dio = _ref.read(backendClientProvider);
    final resp = await dio.post('/api/admin/users/$userId/test-push');
    return PushTestResult.fromJson(
        resp.data as Map<String, dynamic>? ?? const {});
  }

  /// Removes this device's push token from the backend. Best-effort; call
  /// before clearing auth state on logout.
  Future<void> unregister() async {
    if (!isSupported) return;
    try {
      if (isAndroid) {
        await android.clear();
        return;
      }
      final storage = _ref.read(storageServiceProvider);
      final deviceId = await storage.read(key: StorageKeys.deviceId);
      if (deviceId == null || deviceId.isEmpty) return;

      final dio = _ref.read(backendClientProvider);
      await dio.delete('/api/devices/push-token/$deviceId');
      _registeredToken = null;
    } catch (e) {
      debugPrint('Push: unregister failed: $e');
    }
  }

  /// POSTs the push token to the backend device registry. The `apns_token`
  /// field name is the historical wire contract — the server stores and
  /// forwards it verbatim for every platform, so it carries the FCM token too.
  Future<void> _sendToken(String token) async {
    try {
      final storage = _ref.read(storageServiceProvider);
      final deviceId = await storage.read(key: StorageKeys.deviceId);
      if (deviceId == null || deviceId.isEmpty) {
        debugPrint('Push: no device id; skipping token registration');
        return;
      }

      final dio = _ref.read(backendClientProvider);
      await dio.post('/api/devices/push-token', data: {
        'device_id': deviceId,
        'apns_token': token,
        'platform': Platform.isAndroid ? 'android' : 'ios',
      });
      _registeredToken = token;
    } catch (e) {
      debugPrint('Push: failed to send token: $e');
    }
  }
}

/// Provides the app-wide [PushService].
final pushServiceProvider = Provider<PushService>(PushService.new);

/// The outcome of a test-push request: how many tokens the target has
/// registered, plus the gateway's per-device delivery results.
class PushTestResult {
  const PushTestResult({
    required this.tokens,
    required this.sent,
    required this.failed,
    required this.results,
  });

  /// Number of push tokens registered for the target user. Zero is the headline
  /// diagnostic — the device never registered, so nothing could be delivered.
  final int tokens;
  final int sent;
  final int failed;
  final List<PushTestDeviceResult> results;

  factory PushTestResult.fromJson(Map<String, dynamic> json) => PushTestResult(
        tokens: (json['tokens'] as num?)?.toInt() ?? 0,
        sent: (json['sent'] as num?)?.toInt() ?? 0,
        failed: (json['failed'] as num?)?.toInt() ?? 0,
        results: (json['results'] as List<dynamic>?)
                ?.map((e) =>
                    PushTestDeviceResult.fromJson(e as Map<String, dynamic>))
                .toList() ??
            const [],
      );

  /// The first non-empty per-device error reason, if any (e.g. a rejected
  /// token's `BadDeviceToken`).
  String? get firstError {
    for (final r in results) {
      if (r.error.isNotEmpty) return r.error;
    }
    return null;
  }
}

/// One device's delivery outcome within a [PushTestResult].
class PushTestDeviceResult {
  const PushTestDeviceResult({
    required this.ok,
    required this.pruned,
    required this.error,
  });

  final bool ok;
  final bool pruned;
  final String error;

  factory PushTestDeviceResult.fromJson(Map<String, dynamic> json) =>
      PushTestDeviceResult(
        ok: json['ok'] as bool? ?? false,
        pruned: json['pruned'] as bool? ?? false,
        error: json['error'] as String? ?? '',
      );
}

/// Builds a human-readable summary of a [PushTestResult] for a snackbar. Pass
/// [username] for an admin test of another account; omit it for the caller's
/// own self-test.
String describePushTest(PushTestResult r, {String? username}) {
  if (r.tokens == 0) {
    final subject = username == null ? 'You have' : '$username has';
    return '$subject no registered push devices yet. Open the app on the '
        'device (while connected) and allow notifications so it can register.';
  }
  if (r.sent > 0 && r.failed == 0) {
    final n = r.sent == 1 ? '1 device' : '${r.sent} devices';
    return username == null
        ? 'Test sent to $n.'
        : 'Test sent to $username ($n).';
  }
  if (r.sent == 0 && r.failed == 0) {
    // Tokens exist locally but the gateway accepted none — usually a desync
    // where the gateway already pruned them.
    return 'No devices were reached — the push gateway has no active token for '
        '${username ?? 'this account'}. Have them reopen the app to re-register.';
  }
  final hint = _providerHint(r.firstError);
  if (r.sent > 0) {
    return 'Sent to ${r.sent}, but ${r.failed} failed$hint.';
  }
  final n = r.failed == 1 ? '1 device' : '${r.failed} devices';
  return username == null
      ? 'Delivery failed for $n$hint.'
      : '$username: delivery failed for $n$hint.';
}

/// Maps the common APNs/FCM rejection reasons to a short hint; otherwise
/// echoes the raw reason in parentheses (or empty when there is none). The
/// all-caps codes are FCM's; the CamelCase ones are APNs' — check the specific
/// FCM codes first so `UNREGISTERED` never falls through to a substring match.
String _providerHint(String? error) {
  if (error == null || error.isEmpty) return '';
  if (error.contains('UNREGISTERED')) {
    return ' (Google says the token is no longer valid — the app was removed, '
        'reinstalled, or its data cleared; it re-registers on next launch)';
  }
  if (error.contains('SENDER_ID_MISMATCH')) {
    return ' (the token belongs to a different Firebase project — the app was '
        'built against a different google-services.json than the push gateway '
        'serves)';
  }
  if (error.contains('INVALID_ARGUMENT')) {
    return ' (Google rejected the send — a malformed token or payload)';
  }
  if (error.contains('provider_not_enabled')) {
    return ' (the push gateway does not have this platform’s provider '
        'enabled)';
  }
  if (error.contains('BadDeviceToken')) {
    return ' (Apple rejected the token — usually a dev build’s sandbox '
        'token sent to production APNs, or a stale token)';
  }
  if (error.contains('Unregistered')) {
    return ' (Apple says the token is no longer valid — the app was removed or '
        'reinstalled; it re-registers on next launch)';
  }
  return ' ($error)';
}
