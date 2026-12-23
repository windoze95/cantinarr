import 'dart:convert';

import 'package:dio/dio.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/storage/secure_storage.dart';
import '../../core/network/backend_client.dart';
import '../auth/logic/auth_provider.dart';
import 'notification_prefs_service.dart';

const _path = '/api/devices/push-registration';
const _channel = MethodChannel('codes.julian.cantinarr/push');

class _DeviceSession {
  _DeviceSession(this.account, this.device, this.epoch)
      : owner = jsonEncode([
          account.connection!.serverUrl,
          account.user!.id,
          device,
        ]),
        dio = Dio(BaseOptions(
          baseUrl: account.connection!.serverUrl,
          headers: {
            'Authorization': 'Bearer ${account.connection!.accessToken}'
          },
          followRedirects: false,
          connectTimeout: const Duration(seconds: 8),
          receiveTimeout: const Duration(seconds: 15),
        ));
  final AuthState account;
  final String device, owner;
  final int epoch;
  // A registration request must never borrow the *next* session's interceptor
  // or retry a previous device's credentials at a newly selected origin.
  final Dio dio;
  bool get secure => Uri.parse(account.connection!.serverUrl).scheme == 'https';
}

class AndroidPushRegistration {
  AndroidPushRegistration(this.ref);
  final Ref ref;
  int _epoch = 0;
  bool _clearing = false;
  String? _retiredOwner;
  Future<void> _operations = Future.value();

  Future<_DeviceSession?> _session({bool forRemoval = false}) async {
    final epoch = _epoch;
    final account = ref.read(authProvider).valueOrNull;
    if (account == null || !account.isAuthenticated || account.isReconnecting) {
      return null;
    }
    final device =
        await ref.read(storageServiceProvider).read(key: StorageKeys.deviceId);
    if (device == null || device.isEmpty) return null;
    final session = _DeviceSession(account, device, epoch);
    if (!_matches(session, forRemoval: forRemoval)) return null;
    session.dio.httpClientAdapter =
        ref.read(backendClientProvider).httpClientAdapter;
    return session;
  }

  bool _matches(_DeviceSession s, {bool forRemoval = false}) {
    final account = ref.read(authProvider).valueOrNull;
    return (forRemoval || (!_clearing && s.owner != _retiredOwner)) &&
        _epoch == s.epoch &&
        account?.isReconnecting == false &&
        account?.connection?.serverUrl == s.account.connection!.serverUrl &&
        account?.user?.id == s.account.user!.id;
  }

  Future<Map<String, dynamic>?> _server(_DeviceSession session) async {
    try {
      final response = await session.dio.get<Map<String, dynamic>>(_path);
      return response.data;
    } on DioException catch (e) {
      if (e.response?.statusCode == 404) return null; // old server only
      rethrow;
    }
  }

  Future<Map<String, dynamic>> describe() async {
    final s = await _session();
    if (s == null) return {'state': 'reconnecting'};
    final server = await _server(s);
    if (!_matches(s)) return {'state': 'reconnecting'};
    await _channel.invokeMethod('deliveryOwner', {'owner': s.owner});
    final native =
        await _channel.invokeMapMethod<String, dynamic>('deliveryStatus') ?? {};
    final legacy = native['active'] == 'legacy';
    final reportedActive = native['state'] == 'active';
    final confirmed = !legacy &&
        server?['active_binding'] != null &&
        server?['active_binding'] == native['active'];
    final activeTransport = server?['active'];
    final replacing = server?['active_binding'] != null &&
        server?['active_binding'] == native['active'] &&
        native['pending'] != null;
    return {
      ...native,
      'olderServer': server == null,
      if (replacing) 'previousRoute': activeTransport,
      if (reportedActive && !confirmed)
        'state': legacy && server == null
            ? 'legacy'
            : legacy && server?['active'] == 'android'
                ? 'active'
                : 'unavailable',
      'direct': s.secure && server?['unifiedpush'] == true,
      'relay': server == null || server['relay'] == true
    };
  }

  Future<void> reconcile({String? choose}) {
    final epoch = _epoch;
    final next = _operations.then((_) async {
      if (epoch == _epoch) await _reconcile(choose);
    });
    _operations = next.catchError((Object _) {});
    return next;
  }

  Future<void> _reconcile(String? choose) async {
    if (choose == 'off') {
      await clear(off: true);
      return;
    }
    final s = await _session();
    if (s == null) return;
    await _channel.invokeMethod('deliveryOwner', {'owner': s.owner});
    final prefs =
        await ref.read(notificationPrefsServiceProvider).getPreferences();
    if (!_matches(s)) return;
    await _channel.invokeMethod('deliveryAllowed', {
      'owner': s.owner,
      'allowed': prefs.serverEnabled && prefs.pushEnabled,
      'accountEnabled': prefs.pushEnabled,
    });
    if (!prefs.serverEnabled || !prefs.pushEnabled) return;
    final native =
        await _channel.invokeMapMethod<String, dynamic>('deliveryStatus') ?? {};
    final saved = native['choice'] as String? ?? '';
    final transport = choose ?? (saved.isEmpty ? 'android' : saved);
    if (transport == 'off' ||
        (transport == 'android' && native['google'] != true)) {
      return;
    }
    final status = await _server(s);
    if (!_matches(s)) return;
    if (transport == 'android' && status?['relay'] == false) return;
    if (transport == 'unifiedpush' &&
        (!s.secure || status?['unifiedpush'] != true)) {
      throw StateError('UnifiedPush is unavailable');
    }
    if (await _channel.invokeMethod<bool>('requestPermission') != true ||
        !_matches(s)) {
      return;
    }
    String? token;
    if (transport == 'android') {
      token = await _channel
          .invokeMethod<String>('getApnsToken', {'owner': s.owner});
      if (token == null || token.isEmpty || !_matches(s)) return;
    }
    // Legacy FCM registration is also the supported path for existing HTTP
    // LAN accounts. Never transmit a maintenance ticket or subscription there.
    if (status == null || !s.secure) {
      if (transport != 'android' || status?['managed'] == true) return;
      await s.dio.post('/api/devices/push-token', data: {
        'device_id': s.device,
        'apns_token': token,
        'platform': 'android',
      });
      if (_matches(s)) {
        await _channel.invokeMethod('legacyDelivery', {'owner': s.owner});
      }
      return;
    }
    final active = status['active_binding'];
    if (active != null && active == native['pending']) {
      await _channel.invokeMethod('activateDelivery', {'binding': active});
      if (choose == null && status['active'] == transport) return;
    }
    if (status['active'] == transport &&
        active == native['active'] &&
        native['pending'] == null) {
      if (transport == 'android' &&
          await _channel.invokeMethod<bool>(
                  'sameFirebaseToken', {'owner': s.owner, 'token': token}) ==
              true) {
        return;
      }
      if (transport == 'unifiedpush' && choose == null) {
        await _channel.invokeMethod('startDistributor', {
          'owner': s.owner,
          'binding': active,
          'vapid': status['vapid'],
          'pick': false
        });
        return;
      }
    }
    if (!_matches(s)) return;
    final candidate =
        await _channel.invokeMapMethod<String, dynamic>('prepareDelivery', {
      'owner': s.owner,
      'server': s.account.connection!.serverUrl,
      'transport': transport,
      'token': token,
    });
    if (!_matches(s) || candidate == null) return;
    final id = candidate['binding'];
    if (status['pending_binding'] != id) {
      final resp = await s.dio.put<Map<String, dynamic>>(_path, data: {
        ...candidate,
        'transport': transport,
        'revision': status['revision'],
        if (token != null) 'token': token,
      });
      if (!_matches(s)) return;
      if (resp.data?['active_binding'] == id) {
        await _channel.invokeMethod('activateDelivery', {'binding': id});
        return;
      }
    }
    if (transport == 'unifiedpush' && _matches(s)) {
      final started = await _channel.invokeMethod<bool>('startDistributor', {
        'owner': s.owner,
        'binding': id,
        'vapid': status['vapid'],
        'pick': choose != null,
      });
      if (started != true) throw StateError('Distributor unavailable');
    } else if (_matches(s)) {
      await _channel.invokeMethod('retryDelivery');
    }
  }

  Future<void> clear({bool off = false}) async {
    final epoch = ++_epoch;
    _clearing = true;
    _DeviceSession? s;
    try {
      final owner = await _channel
          .invokeMethod<String>('clearDelivery', {'off': off, 'owner': ''});
      if (!off && epoch == _epoch) _retiredOwner = owner;
      s = await _session(forRemoval: true);
      if (!off && s != null) _retiredOwner = s.owner;
    } finally {
      if (_epoch == epoch) _clearing = false;
    }
    if (s == null) return;
    final status = await _server(s);
    if (!_matches(s, forRemoval: true)) return;
    if (status == null || !s.secure) {
      await s.dio
          .delete('/api/devices/push-token/${Uri.encodeComponent(s.device)}');
    } else {
      await s.dio.delete(_path, data: {'revision': status['revision']});
    }
  }

  Future<void> invalidateLocally() async {
    final epoch = ++_epoch;
    _clearing = true;
    try {
      final owner = await _channel
          .invokeMethod<String>('clearDelivery', {'off': false, 'owner': ''});
      if (_epoch == epoch) _retiredOwner = owner;
    } finally {
      if (_epoch == epoch) _clearing = false;
    }
  }

  Future<Object?> takeTap() async {
    final s = await _session();
    if (s == null) return null;
    final tap = await _channel.invokeMapMethod<String, String>(
        'pendingDeliveryTap', {'owner': s.owner});
    if (tap == null || !_matches(s)) return null;
    final prefs =
        await ref.read(notificationPrefsServiceProvider).getPreferences();
    if (!_matches(s)) return null;
    final current = await _session();
    if (current == null || current.owner != s.owner || !_matches(s)) {
      return null;
    }
    final status = await _server(current);
    if (!_matches(s)) return null;
    final valid = tap['binding'] == 'legacy'
        ? status == null ||
            (status['managed'] == false && status['active'] == 'android')
        : status?['active_binding'] == tap['binding'];
    final payload = await _channel.invokeMethod(
        'takeDeliveryTap', {'owner': s.owner, 'handle': tap['handle']});
    return valid && prefs.serverEnabled && prefs.pushEnabled && _matches(s)
        ? payload
        : null;
  }
}
