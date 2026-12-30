import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// Async provider for SharedPreferences.
final sharedPreferencesProvider = FutureProvider<SharedPreferences>(
  (_) => SharedPreferences.getInstance(),
);

const _desktopSidebarCompactKey = 'desktop_sidebar_compact';

final desktopSidebarCompactProvider =
    StateNotifierProvider<DesktopSidebarPreference, bool>(
  (ref) =>
      DesktopSidebarPreference(ref.watch(sharedPreferencesProvider.future)),
);

/// Device-local layout choice. A click during startup wins over the saved value.
class DesktopSidebarPreference extends StateNotifier<bool> {
  DesktopSidebarPreference(this._preferences) : super(false) {
    _load();
  }

  final Future<SharedPreferences> _preferences;
  bool _changed = false;

  Future<void> _load() async {
    final prefs = await _preferences;
    if (mounted && !_changed) {
      state = prefs.getBool(_desktopSidebarCompactKey) ?? false;
    }
  }

  Future<void> setCompact(bool compact) async {
    _changed = true;
    state = compact;
    final prefs = await _preferences;
    await prefs.setBool(_desktopSidebarCompactKey, compact);
  }
}

const _setupReminderKey = 'setup_reminder_enabled';

/// Whether the drawer shows a "Setup checklist" reminder while features
/// remain to set up or skip. Admins can mute it from the checklist; the
/// Settings tile always remains.
class SetupReminderNotifier extends StateNotifier<bool> {
  SetupReminderNotifier() : super(true) {
    _load();
  }

  Future<void> _load() async {
    final prefs = await SharedPreferences.getInstance();
    state = prefs.getBool(_setupReminderKey) ?? true;
  }

  Future<void> set(bool value) async {
    state = value;
    final prefs = await SharedPreferences.getInstance();
    await prefs.setBool(_setupReminderKey, value);
  }
}

final setupReminderEnabledProvider =
    StateNotifierProvider<SetupReminderNotifier, bool>(
  (ref) => SetupReminderNotifier(),
);

const _approvalsMenuOnlyWhenPendingKey = 'approvals_menu_only_when_pending';
const _issuesMenuOnlyWhenActiveKey = 'issues_menu_only_when_active';
const _agentFixesMenuOnlyWhenAwaitingReviewKey =
    'agent_fixes_menu_only_when_awaiting_review';
const _profileApprovalsMenuOnlyWhenPendingKey =
    'profile_approvals_menu_only_when_pending';

/// A device-local preference that hides an admin queue from the navigation
/// menu while that queue has no active work. Hidden while empty by default;
/// an explicitly saved preference still wins.
class ConditionalMenuVisibilityNotifier extends StateNotifier<bool> {
  ConditionalMenuVisibilityNotifier(this._key) : super(true) {
    _load();
  }

  final String _key;

  Future<void> _load() async {
    final prefs = await SharedPreferences.getInstance();
    state = prefs.getBool(_key) ?? true;
  }

  Future<void> set(bool value) async {
    state = value;
    final prefs = await SharedPreferences.getInstance();
    await prefs.setBool(_key, value);
  }
}

/// Whether Approvals appears in the menu only while requests are pending.
final approvalsMenuOnlyWhenPendingProvider =
    StateNotifierProvider<ConditionalMenuVisibilityNotifier, bool>(
  (ref) => ConditionalMenuVisibilityNotifier(
    _approvalsMenuOnlyWhenPendingKey,
  ),
);

/// Whether Issues appears in the menu only while an issue needs attention or
/// is being passively tracked.
final issuesMenuOnlyWhenActiveProvider =
    StateNotifierProvider<ConditionalMenuVisibilityNotifier, bool>(
  (ref) => ConditionalMenuVisibilityNotifier(_issuesMenuOnlyWhenActiveKey),
);

/// Whether Agent fixes appears only while a proposal awaits admin review.
final agentFixesMenuOnlyWhenAwaitingReviewProvider =
    StateNotifierProvider<ConditionalMenuVisibilityNotifier, bool>(
  (ref) => ConditionalMenuVisibilityNotifier(
    _agentFixesMenuOnlyWhenAwaitingReviewKey,
  ),
);

/// Whether Profile approvals appears only while an external agent's
/// quality-profile proposal awaits an admin decision.
final profileApprovalsMenuOnlyWhenPendingProvider =
    StateNotifierProvider<ConditionalMenuVisibilityNotifier, bool>(
  (ref) => ConditionalMenuVisibilityNotifier(
    _profileApprovalsMenuOnlyWhenPendingKey,
  ),
);

const _dismissedAppSkewPairKey = 'dismissed_app_skew_pair';
const _dismissedServerSkewPairKey = 'dismissed_server_skew_pair';

/// A device-local "don't show this exact notice again" slot: one string
/// holding the identity of the dismissed notice (a `version|floor` pair). The
/// notice resurfaces as soon as its identity changes, so a dismissal only ever
/// silences the thing it was for.
class DismissedNoticeNotifier extends StateNotifier<String?> {
  DismissedNoticeNotifier(this._key) : super(null) {
    _load();
  }

  final String _key;

  Future<void> _load() async {
    final prefs = await SharedPreferences.getInstance();
    state = prefs.getString(_key);
  }

  Future<void> set(String value) async {
    state = value;
    final prefs = await SharedPreferences.getInstance();
    await prefs.setString(_key, value);
  }
}

/// The same for notices of which several can be open at once.
class DismissedNoticesNotifier extends StateNotifier<Set<String>> {
  DismissedNoticesNotifier(this._key) : super(const {}) {
    _load();
  }

  final String _key;

  Future<void> _load() async {
    final prefs = await SharedPreferences.getInstance();
    if (!mounted) return;
    state = {...?prefs.getStringList(_key), ...state};
  }

  /// Closes [key]. Only keys in [current] are kept with it, so notices that
  /// are gone cannot pile up in storage.
  Future<void> dismiss(String key, {required Iterable<String> current}) async {
    final next = {
      for (final other in current)
        if (state.contains(other)) other,
      key,
    };
    state = next;
    final prefs = await SharedPreferences.getInstance();
    await prefs.setStringList(_key, next.toList());
  }
}

/// The `appVersion|serverFloor` pair whose "update this app" skew warning was
/// dismissed; either side changing brings the warning back.
final dismissedAppSkewPairProvider =
    StateNotifierProvider<DismissedNoticeNotifier, String?>(
  (ref) => DismissedNoticeNotifier(_dismissedAppSkewPairKey),
);

/// The `serverVersion|appFloor` pair whose "update the server" skew warning
/// was dismissed; either side changing brings the warning back.
final dismissedServerSkewPairProvider =
    StateNotifierProvider<DismissedNoticeNotifier, String?>(
  (ref) => DismissedNoticeNotifier(_dismissedServerSkewPairKey),
);
