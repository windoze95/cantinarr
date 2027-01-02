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

/// Whether the last read failed. Another server starts afresh.
final serverStatusFailedProvider = StateProvider<bool>((ref) {
  ref.watch(_statusSourceProvider);
  return false;
});

/// The current status, null while unknown or when no status page is connected.
///
/// Uptime Kuma sends no events, so this asks once a minute while a screen shows
/// the status and the app is in the foreground, and at once when that becomes
/// so again. The server shares one read among everyone who asks.
class ServerStatusNotifier extends StateNotifier<ServerStatus?>
    with WidgetsBindingObserver {
  ServerStatusNotifier(this._ref) : super(null) {
    WidgetsBinding.instance.addObserver(this);
    _ref.listen(_statusSourceProvider, (_, __) => _bind(),
        fireImmediately: true);
  }

  static const interval = Duration(minutes: 1);

  /// How long an answer stays without a newer one. This rides out a missed read
  /// or two, but yesterday's outage must not show as today's.
  static const keepFor = Duration(minutes: 3);

  final Ref _ref;
  Timer? _timer;
  Timer? _expiry;
  DateTime? _readAt;
  bool _watched = true;
  bool _foreground = true;
  int _epoch = 0;

  bool get _hasSource => _ref.read(_statusSourceProvider) != null;

  void _bind() {
    _epoch++;
    // Cleared before the refetch: another server's status must never keep
    // showing here, even when the refetch fails.
    state = null;
    _timer?.cancel();
    _timer = null;
    _update();
  }

  /// Whether any screen shows the status.
  void setWatched(bool watched) {
    _watched = watched;
    _update();
  }

  void _update() {
    if (!_watched || !_foreground || !_hasSource) {
      _timer?.cancel();
      _timer = null;
    } else if (_timer == null) {
      unawaited(refresh());
      _timer = Timer.periodic(interval, (_) => refresh());
    }
  }

  /// Reads the status again. A failure keeps the last known status for a while
  /// rather than inventing an outage.
  Future<void> refresh() async {
    if (!_hasSource) return;
    final epoch = ++_epoch;
    ServerStatus? status;
    try {
      status = await _ref.read(serverStatusApiProvider).fetch();
    } catch (_) {
      // Reported below.
    }
    if (!mounted || epoch != _epoch) return;
    _ref.read(serverStatusFailedProvider.notifier).state = status == null;
    if (status == null) return;
    state = status.configured ? status : null;
    _readAt = _ref.read(serverStatusClockProvider)();
    _expiry?.cancel();
    _expiry = Timer(keepFor, () => state = null);
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      // Timers stand still while a phone sleeps, so look at the clock too.
      final readAt = _readAt;
      if (readAt != null &&
          _ref.read(serverStatusClockProvider)().difference(readAt) >=
              keepFor) {
        this.state = null;
        _ref.read(serverStatusFailedProvider.notifier).state = false;
      }
      _foreground = true;
      _update();
    } else if (state != AppLifecycleState.inactive) {
      _foreground = false;
      _update();
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _timer?.cancel();
    _expiry?.cancel();
    super.dispose();
  }
}

final serverStatusClockProvider =
    Provider<DateTime Function()>((_) => DateTime.now);

final serverStatusProvider =
    StateNotifierProvider<ServerStatusNotifier, ServerStatus?>((ref) {
  final notifier = ServerStatusNotifier(ref);
  ref.onCancel(() => notifier.setWatched(false));
  ref.onResume(() => notifier.setWatched(true));
  return notifier;
});

/// The incidents this device closed on Discover. They stay readable on the
/// status screen.
final dismissedIncidentsProvider =
    StateNotifierProvider<DismissedNoticesNotifier, Set<String>>(
  (ref) => DismissedNoticesNotifier('dismissed_server_incidents'),
);

/// Incidents that still belong on Discover.
final openIncidentsProvider = Provider.autoDispose<List<ServerIncident>>((ref) {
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
