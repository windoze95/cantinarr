import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/storage/preferences.dart';
import '../../auth/logic/auth_provider.dart';
import '../data/server_status.dart';

/// The signed-in server while it has a status page connected, otherwise null.
/// Everything below stays silent, and sends nothing, without one.
final _statusSourceProvider =
    Provider<String?>((ref) => ref.watch(authProvider.select((auth) {
          final connection = auth.valueOrNull?.connection;
          return auth.valueOrNull?.user != null &&
                  (connection?.serverStatus ?? false)
              ? connection!.serverUrl
              : null;
        })));

/// Whether this server has a status page to show.
final serverStatusAvailableProvider =
    Provider<bool>((ref) => ref.watch(_statusSourceProvider) != null);

/// The current status, null while unknown or when no status page is connected.
///
/// Uptime Kuma sends no events, so this asks once a minute while the app is in
/// the foreground, and at once when it returns there. The server shares one
/// read among everyone who asks.
class ServerStatusNotifier extends StateNotifier<ServerStatus?>
    with WidgetsBindingObserver {
  ServerStatusNotifier(this._ref) : super(null) {
    WidgetsBinding.instance.addObserver(this);
    _ref.listen(_statusSourceProvider, (_, __) => _bind(),
        fireImmediately: true);
  }

  static const interval = Duration(minutes: 1);

  final Ref _ref;
  Timer? _timer;
  int _epoch = 0;

  bool get _hasSource => _ref.read(_statusSourceProvider) != null;

  void _bind() {
    _epoch++;
    // Cleared before the refetch: another server's status must never keep
    // showing here, even when the refetch fails.
    state = null;
    _start();
  }

  void _start() {
    _timer?.cancel();
    _timer = null;
    if (!_hasSource) return;
    unawaited(refresh());
    _timer = Timer.periodic(interval, (_) => refresh());
  }

  /// Reads the status again. Returns whether it could be read; a failure keeps
  /// the last known status rather than inventing an outage.
  Future<bool> refresh() async {
    if (!_hasSource) return false;
    final epoch = ++_epoch;
    try {
      final status = await _ref.read(serverStatusApiProvider).fetch();
      if (mounted && epoch == _epoch) {
        state = status.configured ? status : null;
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      if (_timer == null) _start();
    } else if (state != AppLifecycleState.inactive) {
      _timer?.cancel();
      _timer = null;
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _timer?.cancel();
    super.dispose();
  }
}

final serverStatusProvider =
    StateNotifierProvider<ServerStatusNotifier, ServerStatus?>(
  ServerStatusNotifier.new,
);

/// The incidents this device closed on Discover. They stay readable on the
/// status screen.
final dismissedIncidentsProvider =
    StateNotifierProvider<DismissedNoticesNotifier, Set<String>>(
  (ref) => DismissedNoticesNotifier('dismissed_server_incidents'),
);

/// Incidents that still belong on Discover.
final openIncidentsProvider = Provider<List<ServerIncident>>((ref) {
  final dismissed = ref.watch(dismissedIncidentsProvider);
  final all = ref.watch(serverStatusProvider)?.incidents ?? const [];
  return [
    for (final item in all)
      if (!dismissed.contains(item.noticeKey)) item,
  ];
});

Future<void> dismissIncident(WidgetRef ref, ServerIncident item) =>
    ref.read(dismissedIncidentsProvider.notifier).dismiss(
      item.noticeKey,
      current: [
        for (final other
            in ref.read(serverStatusProvider)?.incidents ?? const [])
          other.noticeKey,
      ],
    );
