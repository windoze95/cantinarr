import 'package:cantinarr/l10n/shell_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../../discover/logic/discovery_access.dart';
import '../../../core/providers/config_sync_provider.dart';
import '../../downloads/logic/downloads_activity_provider.dart';
import '../../downloads/ui/downloads_menu_badge.dart';
import '../../../core/automation/web_semantics.dart';
import '../../../core/layout/adaptive.dart';
import '../../../core/models/app_module.dart';
import '../../../core/models/backend_connection.dart';
import '../../../core/network/backend_client.dart';
import '../../../core/providers/instance_provider.dart';
import '../../../core/providers/library_refresh_provider.dart';
import '../../../core/providers/module_provider.dart';
import '../../../core/providers/realtime_provider.dart';
import '../../../core/storage/preferences.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/search_bar.dart';
import '../../../core/widgets/settings_save_action.dart';
import '../../../core/widgets/shimmer_border.dart';
import '../../../navigation/back_destination.dart';
import '../../ai_assistant/logic/ai_chat_provider.dart';
import '../../auth/logic/auth_provider.dart';
import '../../discover/data/tmdb_models.dart';
import '../../discover/logic/cover_4k_badges_provider.dart';
import '../../discover/logic/search_library_status.dart';
import '../../discover/ui/book_search_results_view.dart';
import '../../discover/ui/music_search_results_view.dart';
import '../../discover/ui/search_results_view.dart';
import '../../issues/logic/issues_provider.dart';
import '../../media_access/data/media_access_service.dart';
import '../../media_access/logic/media_access_guide_provider.dart';
import '../../profile_proposals/logic/profile_proposals_provider.dart';
import '../../radarr/data/radarr_api_service.dart';
import '../../radarr/logic/radarr_movies_provider.dart';
import '../../request/logic/pending_approvals_provider.dart';
import '../../server_status/logic/server_status_provider.dart';
import '../../server_status/ui/server_status_presentation.dart';
import '../../settings/logic/plex_invites_provider.dart';
import '../../settings/logic/setup_status_provider.dart';
import '../../sonarr/data/sonarr_api_service.dart';
import '../../sonarr/logic/sonarr_series_provider.dart';
import '../../discover/logic/book_discovery_provider.dart';
import '../logic/shell_book_search_provider.dart';
import '../logic/shell_music_search_provider.dart';
import '../logic/shell_search_provider.dart';

/// The root shell widget with persistent search bar and navigation chrome.
/// On mobile/tablet that chrome is a hamburger drawer plus per-module bottom
/// navs (inner StatefulShellRoutes); on desktop it is a persistent sidebar
/// whose active module expands into its pages, replacing the bottom nav.
class AppShell extends ConsumerStatefulWidget {
  /// Current location inside the shell (e.g. `/radarr/queue`), used to
  /// highlight the active module and page in the desktop sidebar.
  final String currentPath;
  final Widget child;

  const AppShell({
    super.key,
    required this.currentPath,
    required this.child,
  });

  @override
  ConsumerState<AppShell> createState() => _AppShellState();
}

class _AppShellState extends ConsumerState<AppShell>
    with TickerProviderStateMixin, WidgetsBindingObserver {
  static const _compactSidebarWidth = 72.0;
  final _scaffoldKey = GlobalKey<ScaffoldState>();
  final _searchController = TextEditingController();
  final _searchFocusNode = FocusNode();
  RadarrMoviesNotifier? _radarrNotifier;
  SonarrSeriesNotifier? _sonarrNotifier;

  /// When the search-chip library snapshot was last (re)loaded, for throttling
  /// the passive refresh triggers.
  DateTime? _lastLibraryLoad;
  Timer? _libraryRefreshDebounce;

  /// Floor between passive snapshot refreshes (search focus, app resume).
  static const _libraryRefreshThrottle = Duration(seconds: 30);

  // Search bar collapse on scroll (mobile)
  late final AnimationController _searchBarAnim;
  late final Animation<double> _searchBarCurve;

  /// Last module route the search bar was shown over. Its collapse state
  /// belongs to that page, so it survives a pushed route and resets when a
  /// different module page takes over.
  String? _searchBarPath;

  // Shimmer sweep rotation for aiReady state
  late final AnimationController _shimmerRotationAnim;

  /// Idle gate for the Ask AI pill: true only once the user has typed and
  /// then paused. Focus alone never sets it, so the pill reads as a
  /// response to hesitation mid-entry, never a pop-up racing the keyboard.
  /// Never trust this flag alone: the clear X empties the field without
  /// firing onChanged, so pill visibility must also require non-empty text.
  bool _searchIdle = false;
  Timer? _askAiIdleTimer;

  /// Longer than a between-words typing pause, short enough to feel like a
  /// response to hesitation.
  static const _askAiPillIdleDelay = Duration(milliseconds: 1200);

  SearchMode _prevMode = SearchMode.search;
  bool? _prevReduceMotion;

  /// Whether "Needs attention" is showing its queues. Desktop navigation
  /// preserves this state; closing the mobile drawer resets it so reopening
  /// the drawer starts with the module list.
  bool _attentionExpanded = false;

  // The child Navigator reports after updating its history. Reading canPop
  // while building this outer shell can still see the previous page stack.
  bool _childHandlesBack = false;

  bool _hasRouteHistory() {
    // GoRouter updates its matches before building the child Navigator. Read
    // that prospective page stack to protect even the first pushed frame.
    var matches =
        GoRouter.of(context).routerDelegate.currentConfiguration.matches;
    while (matches.isNotEmpty) {
      if (matches.length > 1) return true;
      final match = matches.single;
      if (match is! ShellRouteMatch) return false;
      matches = match.matches;
    }
    return false;
  }

  bool _handleNavigationNotification(NavigationNotification notification) {
    if (_childHandlesBack != notification.canHandlePop) {
      setState(() => _childHandlesBack = notification.canHandlePop);
    }
    // Android also needs this notification to choose its native back handler.
    return false;
  }

  bool get _atModuleRoot {
    final path = widget.currentPath;
    if (path == '/dashboard') return true;
    final module = _moduleTypeForPath(path);
    return module != null &&
        modulePagesFor(module, includeBooks: true, includeMusic: true)
            .any((page) => page.route == path);
  }

  Future<void> _backFromDirectPage() async {
    final router = GoRouter.of(context);
    final configuration = router.routerDelegate.currentConfiguration;
    // go_router selects the outer Navigator when the shell's only page has
    // no history. Let that page's own PopScope veto Back before going up.
    final shell = configuration.matches.last;
    final child =
        shell is ShellRouteMatch ? shell.navigatorKey.currentState : null;
    if (child != null && await child.maybePop()) return;
    if (mounted &&
        router.routerDelegate.currentConfiguration == configuration &&
        !router.canPop()) {
      router.go(secondaryBackDestination(router));
    }
  }

  @override
  void initState() {
    super.initState();
    _searchBarAnim = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 200),
      value: 1.0,
    );
    _searchBarCurve = CurvedAnimation(
      parent: _searchBarAnim,
      curve: Curves.easeOut,
    );
    _shimmerRotationAnim = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 3000),
    );
    WidgetsBinding.instance.addObserver(this);
    _searchFocusNode.addListener(_onSearchFocusChanged);
    _searchBarPath = _searchBarPathFor(widget.currentPath);
    WidgetsBinding.instance.addPostFrameCallback((_) => _initLibraries());
  }

  @override
  void didUpdateWidget(covariant AppShell oldWidget) {
    super.didUpdateWidget(oldWidget);
    // A different module page means a fresh scroll view sitting at the top, so
    // the search bar comes back with it. Pushed routes (detail pages, forms)
    // aren't module pages, so popping back leaves the bar as its page had it.
    final path = _searchBarPathFor(widget.currentPath);
    if (path != null && path != _searchBarPath) {
      _searchBarPath = path;
      _searchBarAnim.forward();

      // SEARCH-04: a query must not outlive the discovery tab that produced
      // it. Clear the controller synchronously (no onChanged fires from a
      // programmatic clear, so this alone triggers no search) and cancel any
      // pending Ask AI idle timer. Both search notifiers are reset on the
      // next frame regardless of which tab is being entered or left, so no
      // stale debounce from the outgoing context can fire into the
      // incoming one.
      _searchController.clear();
      _cancelAskAiIdle();
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (!mounted) return;
        ref.read(shellSearchProvider.notifier).updateSearch('');
        ref.read(shellBookSearchProvider.notifier).reset();
        ref.read(shellMusicSearchProvider.notifier).reset();
      });
    }
  }

  /// [path] when it owns the search bar, else null (pushed routes don't).
  static String? _searchBarPathFor(String path) =>
      _moduleTypeForPath(path) == null ? null : path;

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    // The libraries may have changed while the app was backgrounded (downloads
    // finishing, an admin working directly in the arrs) — re-pull the chips'
    // snapshot.
    if (state == AppLifecycleState.resumed) _refreshLibraries();
  }

  void _onSearchFocusChanged() {
    // About to search: make sure the chips aren't serving a stale snapshot.
    if (_searchFocusNode.hasFocus) _refreshLibraries();
    // Losing focus ends any pending pause; a later refocus never resurfaces
    // the pill on its own — only typing does.
    if (!_searchFocusNode.hasFocus) _cancelAskAiIdle();
  }

  void _cancelAskAiIdle() {
    _askAiIdleTimer?.cancel();
    if (_searchIdle) setState(() => _searchIdle = false);
  }

  /// Re-arms the pause detector behind the Ask AI pill. Runs on every
  /// keystroke — and only there: the pill appears [_askAiPillIdleDelay]
  /// after the user stops typing, never from focus alone. An emptied field
  /// never arms it: nothing typed means nothing to hand the AI.
  void _resetAskAiIdle() {
    _cancelAskAiIdle();
    if (!_searchFocusNode.hasFocus) return;
    if (_searchController.text.trim().isEmpty) return;
    _askAiIdleTimer = Timer(_askAiPillIdleDelay, () {
      if (!mounted) return;
      setState(() => _searchIdle = true);
    });
  }

  void _initLibraries() {
    final auth = ref.read(authProvider).valueOrNull;
    final backendDio = ref.read(backendClientProvider);

    // Use instance-aware API services
    final defaultRadarr = auth?.connection?.defaultRadarrInstance;
    if (defaultRadarr != null) {
      _radarrNotifier = RadarrMoviesNotifier(
        RadarrApiService(backendDio: backendDio, instanceId: defaultRadarr.id),
      );
      _radarrNotifier!.addListener(_onLibraryChanged);
      _radarrNotifier!.loadMovies();
    }

    final defaultSonarr = auth?.connection?.defaultSonarrInstance;
    if (defaultSonarr != null) {
      _sonarrNotifier = SonarrSeriesNotifier(
        SonarrApiService(backendDio: backendDio, instanceId: defaultSonarr.id),
      );
      _sonarrNotifier!.addListener(_onLibraryChanged);
      _sonarrNotifier!.loadSeries();
    }

    _lastLibraryLoad = DateTime.now();
  }

  void _disposeLibraries() {
    _radarrNotifier?.removeListener(_onLibraryChanged);
    _sonarrNotifier?.removeListener(_onLibraryChanged);
    _radarrNotifier = null;
    _sonarrNotifier = null;
  }

  /// Re-pulls the search-chip library snapshot (see
  /// [buildSearchLibraryStatus]),
  /// which is otherwise loaded once per session and would drift whenever the
  /// libraries change without this app's involvement. Passive triggers are
  /// throttled by [_libraryRefreshThrottle]; [force] callers (websocket pings,
  /// a submitted request, an instance change) signal a real change and skip it.
  void _refreshLibraries({bool force = false}) {
    if (_radarrNotifier == null && _sonarrNotifier == null) {
      // Login-time init found no default instances; the connection may carry
      // some now (e.g. an admin granted one mid-session).
      _initLibraries();
      return;
    }
    final now = DateTime.now();
    if (!force &&
        _lastLibraryLoad != null &&
        now.difference(_lastLibraryLoad!) < _libraryRefreshThrottle) {
      return;
    }
    _lastLibraryLoad = now;
    _radarrNotifier?.loadMovies();
    _sonarrNotifier?.loadSeries();
  }

  /// Coalesces bursts of websocket pings into a single snapshot refresh.
  void _scheduleLibraryRefresh() {
    _libraryRefreshDebounce?.cancel();
    _libraryRefreshDebounce = Timer(const Duration(seconds: 3), () {
      if (mounted) _refreshLibraries(force: true);
    });
  }

  void _onLibraryChanged() {
    if (mounted) setState(() {});
  }

  void _dismissKeyboard() {
    _searchFocusNode.unfocus();
    FocusManager.instance.primaryFocus?.unfocus();
  }

  /// React to the AI-ready hand-off and drive its bounded visual state.
  void _onSearchModeChanged(SearchMode mode, {required bool reduceMotion}) {
    if (mode == _prevMode && reduceMotion == _prevReduceMotion) return;
    _prevMode = mode;
    _prevReduceMotion = reduceMotion;

    switch (mode) {
      case SearchMode.aiReady:
        if (reduceMotion) {
          _shimmerRotationAnim
            ..stop()
            ..value = 0;
        } else {
          _shimmerRotationAnim.repeat();
        }

      case SearchMode.search:
        _shimmerRotationAnim.stop();
        _shimmerRotationAnim.value = 0;
    }
  }

  void _exitAiMode() {
    _searchController.clear();
    ref.read(shellSearchProvider.notifier).exitAiMode();
    // GAP-SC1 desync: reset the book and music notifiers too, so a result
    // hidden by an AI-mode entry can never reappear stale after a clear.
    ref.read(shellBookSearchProvider.notifier).reset();
    ref.read(shellMusicSearchProvider.notifier).reset();
    _dismissKeyboard();
  }

  /// Explicit entry into AI mode from the search bar's "Ask AI" pill.
  void _enterAiMode() {
    // Reset unconditionally (not only on the Books tab): on other tabs the
    // book notifier is already at its default, so this is a no-op there,
    // and unconditional is what makes "at most one notifier ever holds a
    // live query" true by construction. On the Books tab this cancels the
    // pending debounce and drops any in-flight lookup via the generation
    // bump, so no Chaptarr request is issued for a query the user just
    // converted into an AI question.
    ref.read(shellBookSearchProvider.notifier).reset();
    ref.read(shellMusicSearchProvider.notifier).reset();
    ref.read(shellSearchProvider.notifier).enterAiMode();
    // The pill sits in a TextFieldTapRegion so tapping it doesn't blur the
    // field; re-assert focus anyway so typing can continue immediately.
    _searchFocusNode.requestFocus();
  }

  /// Fixed framing prepended to a Books-tab AI hand-off's wire payload only
  /// — never shown in the chat bubble. This is a compile-time literal with
  /// nothing interpolated into it: the only user-controlled text in the
  /// outgoing message stays the trimmed question appended after it
  /// (threat T-04-01).
  static const String _booksAiHandoffPrefix = 'Context: this question was '
      'asked from the Books tab of Cantinarr, which searches the user\'s '
      'book library. Treat it as a question about books, authors and '
      'reading.\n\n';

  /// The Music tab's twin of [_booksAiHandoffPrefix] — the same compile-time
  /// literal rule (T-04-01: nothing interpolated; user text only appended).
  static const String _musicAiHandoffPrefix = 'Context: this question was '
      'asked from the Music tab of Cantinarr, which searches the music '
      'catalog with live library availability. Treat it as a question about albums, artists and '
      'listening.\n\n';

  /// Shows the books of an author the library does not hold, by running the
  /// search the user could have typed themselves.
  ///
  /// A metadata-only author has no detail screen to open — Cantinarr's author
  /// page renders *library* titles with ownership pills — so their books, in
  /// this same overlay, are the useful destination: each row is already a
  /// requestable book. Setting the field programmatically does not fire
  /// `onChanged` (see `_exitAiMode`), so the notifier is fed explicitly.
  void _searchAuthorBooks(String authorName) {
    final term = authorName.trim();
    if (term.isEmpty) return;
    _searchController.text = term;
    _searchController.selection = TextSelection.collapsed(offset: term.length);
    // Treat it as a fresh keystroke: the Ask AI pill's idle timer restarts
    // rather than firing off the tap that just happened.
    _resetAskAiIdle();
    ref.read(shellBookSearchProvider.notifier).updateSearch(term);
  }

  /// Submit top-bar input through the full-screen assistant route.
  void _submitSearchBarToAi() {
    final text = _searchController.text.trim();
    if (text.isEmpty) return;

    // Captured before `_exitAiMode()`/the route push change `currentPath` —
    // reading it from inside the post-frame callback below would ask "which
    // tab am I on?" of the assistant route and always answer "not Books".
    final String? wireContent;
    if (_isBooksTab(widget.currentPath)) {
      wireContent = '$_booksAiHandoffPrefix$text';
    } else if (_isMusicTab(widget.currentPath)) {
      wireContent = '$_musicAiHandoffPrefix$text';
    } else {
      wireContent = null;
    }

    _exitAiMode();
    context.push('/assistant');
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      ref.read(aiChatProvider).sendMessage(text, wireContent: wireContent);
    });
  }

  void _submitSearchBar() {
    final text = _searchController.text.trim();
    if (text.isEmpty) return;

    final searchState = ref.read(shellSearchProvider);
    if (searchState.searchMode == SearchMode.aiReady) {
      _submitSearchBarToAi();
      return;
    }

    _dismissKeyboard();
  }

  /// Module owning [path], or null for paths outside the module shells.
  static ModuleType? _moduleTypeForPath(String path) {
    if (path.startsWith('/dashboard')) return ModuleType.dashboard;
    if (path.startsWith('/radarr')) return ModuleType.radarr;
    if (path.startsWith('/sonarr')) return ModuleType.sonarr;
    if (path.startsWith('/chaptarr')) return ModuleType.chaptarr;
    if (path.startsWith('/lidarr')) return ModuleType.lidarr;
    if (path.startsWith('/downloads')) return ModuleType.downloads;
    if (path.startsWith('/monitoring')) return ModuleType.monitoring;
    if (path.startsWith('/tdarr')) return ModuleType.tdarr;
    return null;
  }

  /// True on the Books discovery tab, where the toolbar searches Chaptarr
  /// books instead of TMDB. Requires the same route-boundary check
  /// `_isWithinRoute` uses in `app_router.dart` — a bare prefix match would
  /// let a future sibling route sharing the `/dashboard/books` prefix
  /// silently impersonate the Books tab and have its query rerouted to
  /// Chaptarr (WR-01).
  static bool _isBooksTab(String path) =>
      path == '/dashboard/books' || path.startsWith('/dashboard/books/');

  /// True on the Music discovery tab, where the toolbar searches Lidarr
  /// albums and artists instead of TMDB. Same route-boundary rule as
  /// [_isBooksTab] (WR-01).
  static bool _isMusicTab(String path) =>
      path == '/dashboard/music' || path.startsWith('/dashboard/music/');

  bool _handleScrollNotification(ScrollNotification notification) {
    // Side-scrolling shelves (poster rows, chip strips) bubble their
    // notifications up to this listener too. Only the page's own vertical
    // scroll may drive the shell chrome: otherwise swiping a row sideways
    // hides the search bar, and swiping it back to the start pops it open.
    if (notification.metrics.axis != Axis.vertical) return false;

    final atTop =
        notification.metrics.pixels <= notification.metrics.minScrollExtent + 4;

    // EditableText programmatically scrolls its focused field into view when
    // the keyboard changes the viewport. Those notifications have no drag
    // details; dismissing focus for them makes the keyboard immediately close
    // again on fields near the bottom of long forms.
    final isUserDrag = switch (notification) {
      ScrollStartNotification(:final dragDetails) => dragDetails != null,
      ScrollUpdateNotification(:final dragDetails) => dragDetails != null,
      OverscrollNotification(:final dragDetails) => dragDetails != null,
      _ => false,
    };
    if (isUserDrag) {
      _dismissKeyboard();
    }

    // Pushed routes show the secondary bar, not the search bar. Scrolling one
    // must not decide what the module page underneath looks like once the user
    // pops back to it.
    if (_searchBarPathFor(widget.currentPath) == null) return false;

    if (atTop) {
      _searchBarAnim.forward();
      return false;
    }

    if (notification is ScrollUpdateNotification) {
      final delta = notification.scrollDelta ?? 0;
      if (delta > 2) {
        _searchBarAnim.reverse();
      } else if (delta < -2) {
        _searchBarAnim.forward();
      }
    }
    return false;
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _libraryRefreshDebounce?.cancel();
    _askAiIdleTimer?.cancel();
    _searchBarAnim.dispose();
    _shimmerRotationAnim.dispose();
    _disposeLibraries();
    _searchController.dispose();
    _searchFocusNode.removeListener(_onSearchFocusChanged);
    _searchFocusNode.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    // Keep the search-chip snapshot tracking reality: refresh on library-
    // affecting websocket pings and submitted requests, and rebuild the
    // notifiers when the user's default instances change (they're pinned to
    // an instance id at construction).
    ref.listen(libraryChangedEventsProvider, (_, next) {
      if (next.hasValue) _scheduleLibraryRefresh();
    });
    ref.listen(libraryRefreshTickProvider, (prev, next) {
      if (prev != next) _refreshLibraries(force: true);
    });
    ref.listen(
        authProvider.select((a) => (
              a.valueOrNull?.connection?.defaultRadarrInstance?.id,
              a.valueOrNull?.connection?.defaultSonarrInstance?.id,
            )), (prev, next) {
      if (prev != next) {
        _disposeLibraries();
        _initLibraries();
      }
    });
    // BOOK-07: an instance switch re-runs the currently typed book search
    // against the new Chaptarr instance rather than stranding it against the
    // old one. Tells the *existing* notifier instance to redo its work —
    // does not `ref.watch(instanceProvider...)` inside the provider's own
    // definition, which would tear down and rebuild the notifier and drop
    // the query under stale-looking typed text.
    ref.listen(
      instanceProvider.select((state) => state.activeChaptarrInstance?.id),
      (previous, next) {
        if (previous == next) return;
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (!mounted) return;
          ref.read(shellBookSearchProvider.notifier).rerunForInstance();
        });
      },
    );

    final searchState = ref.watch(shellSearchProvider);
    final searchNotifier = ref.read(shellSearchProvider.notifier);
    final bookSearchState = ref.watch(shellBookSearchProvider);
    final bookSeed = ref.watch(bookDiscoverySearchSeedProvider);
    if (_isBooksTab(widget.currentPath) && bookSeed != null) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (!mounted || ref.read(bookDiscoverySearchSeedProvider) != bookSeed) {
          return;
        }
        ref.read(bookDiscoverySearchSeedProvider.notifier).state = null;
        if (bookSeed.instanceId != null) {
          ref
              .read(instanceProvider.notifier)
              .setActiveChaptarrInstance(bookSeed.instanceId!);
        }
        _searchAuthorBooks(bookSeed.query);
      });
    }
    final bookSearchNotifier = ref.read(shellBookSearchProvider.notifier);
    final musicSearchState = ref.watch(shellMusicSearchProvider);
    final musicSearchNotifier = ref.read(shellMusicSearchProvider.notifier);
    final hasAi =
        ref.watch(authProvider).valueOrNull?.connection?.services.ai ?? false;
    ref.watch(configSyncProvider);
    ref.watch(downloadsSummaryProvider);
    final discoveryAccess = ref.watch(discoveryAccessProvider);
    // Admin approval queue depth — drives the hamburger dot (here) and the
    // drawer "Approvals" entry. Always 0 for non-admins.
    final pendingApprovals = ref.watch(pendingApprovalsProvider);
    // Open-issue count — drives the drawer "Issues" entry and contributes to
    // the hamburger dot. Always 0 for non-admins. Watched here (not just in
    // the drawer) so the badge stays live app-wide.
    final openIssues = ref.watch(openIssuesProvider);
    // Agent fixes are already represented by their parent open issue, so the
    // hamburger total deliberately does not add the proposal count again. The
    // drawer watches that count for its own dedicated badge.
    // External profile-change proposals have no parent issue, so unlike agent
    // fixes they DO count toward the hamburger dot — nothing else represents
    // them there.
    final pendingProfileProposals = ref.watch(pendingProfileProposalsProvider);
    // Users waiting for a Plex invite — drives the drawer "Plex invites"
    // entry (only shown while someone waits) and the hamburger dot.
    final plexInvitesWaiting = ref.watch(plexInvitesWaitingProvider);
    final menuBadgeCount = pendingApprovals +
        openIssues +
        pendingProfileProposals +
        plexInvitesWaiting;
    final showSearchResults = searchState.searchMode == SearchMode.search ||
        searchState.searchMode == SearchMode.aiReady;
    final show4K = ref.watch(cover4KBadgesProvider);
    final libraryStatus = searchState.isSearching && showSearchResults
        ? buildSearchLibraryStatus(
            searchResults: searchState.searchResults,
            movies: _radarrNotifier?.state.movies ?? const [],
            series: _sonarrNotifier?.state.series ?? const [],
            show4K: show4K,
          )
        : const <(MediaType, int), LibraryStatus>{};

    final mobile = AppBreakpoints.isMobile(context);
    final desktop = AppBreakpoints.isDesktop(context);
    final showGlobalSearch = _moduleTypeForPath(widget.currentPath) != null;
    final reduceMotion = MediaQuery.disableAnimationsOf(context);

    // Drive animations from state changes
    _onSearchModeChanged(
      searchState.searchMode,
      reduceMotion: reduceMotion || !showGlobalSearch,
    );

    final isAiReady = searchState.searchMode == SearchMode.aiReady;
    // Single resolution point for the route decision (was five scattered
    // `_isBooksTab(widget.currentPath)` call sites) — every gate below reads
    // this local rather than re-deriving it.
    final booksTab = _isBooksTab(widget.currentPath);
    final musicTab = _isMusicTab(widget.currentPath);
    // The prefix badge's glyph: the sparkle while the bar is actually in AI
    // mode, otherwise the active discovery tab's own icon (read from the
    // same `modulePagesFor` table the drawer already uses — no second icon
    // map). Gated on `ModuleType.dashboard` specifically, not on
    // `showGlobalSearch`: Radarr/Sonarr/Chaptarr/Downloads/Monitoring get no
    // context of their own this phase (SEARCH-06, deferred) and keep the
    // generic search glyph. A dashboard path matching no tab (a bare
    // `/dashboard`, or `/dashboard/books` without the Chaptarr grant) also
    // keeps the generic glyph rather than borrowing another tab's icon —
    // the shell must not assert a context it has not determined.
    IconData contextIcon = Icons.search_rounded;
    if (isAiReady) {
      contextIcon = Icons.auto_awesome_rounded;
    } else if (_moduleTypeForPath(widget.currentPath) == ModuleType.dashboard) {
      final dashboardPages = discoveryAccess.pages;
      for (final page in dashboardPages) {
        if (page.route == widget.currentPath) {
          contextIcon = page.activeIcon;
          break;
        }
      }
    }
    // Books-aware "a search is active" predicate: on the Books tab this
    // reads the Chaptarr notifier, never the TMDB one, so the overlay and
    // scroll gates cannot be driven by a notifier that no longer receives
    // Books-tab keystrokes.
    final searchOverlayActive = booksTab
        ? bookSearchState.isSearching
        : musicTab
            ? musicSearchState.isSearching
            : searchState.isSearching;

    final searchBar = Padding(
      padding: EdgeInsets.fromLTRB(desktop ? 24 : 6, 12, desktop ? 24 : 12, 10),
      child: AnimatedBuilder(
        animation: _shimmerRotationAnim,
        builder: (context, child) {
          return CustomPaint(
            foregroundPainter: isAiReady
                ? ShimmerBorderPainter(
                    progress: _shimmerRotationAnim.value,
                    borderRadius: AppTheme.radiusLarge,
                    accentColor: AppTheme.signal,
                  )
                : null,
            child: child,
          );
        },
        child: CantinarrSearchBar(
          controller: _searchController,
          focusNode: _searchFocusNode,
          hintText: isAiReady
              ? context.l10n.shellAskAnything
              : (booksTab
                  ? context.l10n.shellSearchBooks
                  : (musicTab
                      ? context.l10n.shellSearchMusic
                      : (hasAi
                          ? context.l10n.shellSearchOrAsk
                          : context.l10n.shellSearchTitlesPeople))),
          aiEnabled: hasAi,
          contextIcon: contextIcon,
          onSubmitted: _submitSearchBar,
          onSend: isAiReady ? _submitSearchBarToAi : null,
          onChanged: (q) {
            _resetAskAiIdle();
            // Exclusive dispatch: exactly one notifier is ever fed by a
            // keystroke, chosen by the active discovery tab. While AI mode
            // is active on the Books tab, neither notifier is fed a non-empty
            // query — `_manualAiMode` keeps `searchMode` sticky without a
            // feed, the book overlay is suppressed anyway, and
            // `_submitSearchBarToAi` reads `_searchController.text`, not
            // provider state.
            if (booksTab) {
              if (!isAiReady) {
                bookSearchNotifier.updateSearch(q);
              } else if (q.trim().isEmpty) {
                // The one exception, for parity with every other discovery
                // tab: emptying the field by typing leaves AI mode. Only
                // `ShellSearchNotifier.updateSearch('')` clears
                // `_manualAiMode`, so without this the Books tab could be
                // left only via the explicit clear button. The empty string
                // cannot reopen the escalation path exclusive dispatch
                // closed: `updateSearch` short-circuits on empty — it resets
                // `searchMode` to `search` and returns before
                // `_executeSearch`, so neither `isAiPromptQuery` nor the
                // empty-results auto-escalation is ever consulted.
                searchNotifier.updateSearch('');
              }
            } else if (musicTab) {
              if (!isAiReady) {
                musicSearchNotifier.updateSearch(q);
              } else if (q.trim().isEmpty) {
                // Same AI-mode exit parity as the Books arm above.
                searchNotifier.updateSearch('');
              }
            } else {
              searchNotifier.updateSearch(q);
            }
          },
          onClear: isAiReady
              ? _exitAiMode
              : () {
                  // Clear means "nothing is being searched anywhere" — both
                  // notifiers are reset in both directions so a stale query
                  // can never linger in the one that wasn't being fed.
                  ref.read(shellBookSearchProvider.notifier).reset();
                  ref.read(shellMusicSearchProvider.notifier).reset();
                  searchNotifier.updateSearch('');
                },
        ),
      ),
    );

    // Top bar: hamburger + search on non-desktop; on desktop just the search
    // bar, capped to a readable width (the results overlay centers to match).
    Widget topBar;
    if (desktop) {
      topBar = Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(
            maxWidth: 880,
          ),
          child: searchBar,
        ),
      );
    } else {
      topBar = Row(
        children: [
          Padding(
            padding: const EdgeInsets.only(left: 10, top: 12, bottom: 10),
            child: DecoratedBox(
              decoration: BoxDecoration(
                color: AppTheme.surfaceVariant,
                borderRadius: BorderRadius.circular(AppTheme.radiusLarge),
                border: Border.all(color: AppTheme.border),
                boxShadow: [
                  BoxShadow(
                    color: Colors.black.withValues(alpha: 0.2),
                    blurRadius: 12,
                    offset: const Offset(0, 6),
                  ),
                ],
              ),
              child: IconButton(
                icon: Badge(
                  isLabelVisible: menuBadgeCount > 0,
                  backgroundColor: AppTheme.accent,
                  smallSize: 9,
                  child: const Icon(
                    Icons.menu,
                    color: AppTheme.textPrimary,
                  ),
                ),
                tooltip: pendingApprovals > 0
                    ? context.l10n.shellApprovalCount(pendingApprovals)
                    : context.l10n.shellOpenNavigation,
                onPressed: () {
                  _dismissKeyboard();
                  // The waiting count only moves on events; a grant that
                  // settled a request off the request is caught here.
                  ref.read(plexInvitesWaitingProvider.notifier).refresh();
                  _scaffoldKey.currentState?.openDrawer();
                },
              ),
            ),
          ),
          Expanded(child: searchBar),
        ],
      );
    }

    final secondaryTopBar = Container(
      margin: const EdgeInsets.fromLTRB(10, 10, 10, 5),
      height: 48,
      decoration: BoxDecoration(
        color: AppTheme.surfaceVariant.withValues(alpha: 0.9),
        borderRadius: BorderRadius.circular(AppTheme.radiusLarge),
        border: Border.all(color: AppTheme.border),
      ),
      child: Row(
        children: [
          IconButton(
            icon: Badge(
              isLabelVisible: menuBadgeCount > 0,
              backgroundColor: AppTheme.accent,
              smallSize: 9,
              child: const Icon(Icons.menu),
            ),
            tooltip: context.l10n.shellOpenNavigation,
            onPressed: () {
              _dismissKeyboard();
              _scaffoldKey.currentState?.openDrawer();
            },
          ),
          Container(width: 1, height: 20, color: AppTheme.border),
          const SizedBox(width: 12),
          Expanded(
            child: Text(
              _secondaryRouteLabel(context, widget.currentPath).toUpperCase(),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: const TextStyle(
                color: AppTheme.textSecondary,
                fontSize: 10.5,
                fontWeight: FontWeight.w800,
                letterSpacing: 1.2,
              ),
            ),
          ),
          const Padding(
            padding: EdgeInsets.only(right: 15),
            child: Icon(
              Icons.blur_on_rounded,
              size: 16,
              color: AppTheme.signal,
            ),
          ),
        ],
      ),
    );

    final platform = Theme.of(context).platform;
    final android = !kIsWeb && platform == TargetPlatform.android;
    final mobileBack = android || (!kIsWeb && platform == TargetPlatform.iOS);
    final hasHistory = mobileBack && _hasRouteHistory();
    final searchVisible =
        isAiReady || (showGlobalSearch && searchOverlayActive);
    final handleDirectBack = android &&
        !hasHistory &&
        ModalRoute.canPopOf(context) != true &&
        (searchVisible || !_atModuleRoot);
    final scaffold = Scaffold(
      key: _scaffoldKey,
      // Reserve native mobile back swipes for the pushed page instead of
      // opening the shell drawer. The hamburger and root drawer swipe remain.
      drawerEnableOpenDragGesture: !mobileBack ||
          (!hasHistory && !_childHandlesBack && !handleDirectBack),
      // A closed drawer collapses its attention group again, so reopening it
      // always lands on the same short menu rather than on however far the
      // last visit had unfolded it.
      onDrawerChanged: (isOpened) {
        if (!isOpened && _attentionExpanded) {
          setState(() => _attentionExpanded = false);
        }
      },
      body: SafeArea(
        bottom: false,
        child: Stack(
          children: [
            // Base layer: search bar + module content
            Column(
              children: [
                // Search bar at top (hidden during AI mode). Navigating
                // between module and pushed routes swaps this slot (search
                // bar <-> secondary label bar, or nothing on desktop); the
                // swap cross-fades and height-morphs so the chrome glides
                // with the page transition below instead of snapping.
                AnimatedSize(
                  duration: const Duration(milliseconds: 220),
                  curve: Curves.easeOutCubic,
                  alignment: Alignment.topCenter,
                  child: AnimatedSwitcher(
                    duration: const Duration(milliseconds: 220),
                    layoutBuilder: (currentChild, previousChildren) => Stack(
                      alignment: Alignment.topCenter,
                      children: [
                        ...previousChildren,
                        if (currentChild != null) currentChild,
                      ],
                    ),
                    child: showGlobalSearch
                        ? KeyedSubtree(
                            key: const ValueKey('module-top-bar'),
                            child: mobile
                                ? SizeTransition(
                                    sizeFactor: _searchBarCurve,
                                    axisAlignment: -1,
                                    child: topBar,
                                  )
                                : topBar,
                          )
                        : !desktop
                            ? KeyedSubtree(
                                key: const ValueKey('secondary-top-bar'),
                                child: secondaryTopBar,
                              )
                            : const SizedBox.shrink(
                                key: ValueKey('no-top-bar'),
                              ),
                  ),
                ),
                // Module content (includes its own bottom nav)
                Expanded(
                  child: Stack(
                    children: [
                      NotificationListener<ScrollNotification>(
                        onNotification:
                            mobile && !searchOverlayActive && !isAiReady
                                ? _handleScrollNotification
                                : null,
                        child: NotificationListener<NavigationNotification>(
                          onNotification: _handleNavigationNotification,
                          child: widget.child,
                        ),
                      ),
                      if (isAiReady)
                        Positioned.fill(
                          child: Container(
                            color: AppTheme.background.withValues(alpha: 0.96),
                            child: Column(
                              children: [
                                Padding(
                                  padding:
                                      const EdgeInsets.fromLTRB(16, 20, 16, 12),
                                  child: Column(
                                    children: [
                                      Icon(
                                        Icons.auto_awesome,
                                        size: 32,
                                        color: AppTheme.accent
                                            .withValues(alpha: 0.5),
                                      ),
                                      const SizedBox(height: 8),
                                      Text(
                                        _searchController.text.trim().isNotEmpty
                                            ? context.l10n.shellPressSendAi
                                            : context.l10n.shellTypeSend,
                                        style: const TextStyle(
                                          color: AppTheme.textSecondary,
                                          fontSize: 14,
                                        ),
                                      ),
                                    ],
                                  ),
                                ),
                                if (searchState.searchResults.isNotEmpty ||
                                    searchState.isLoadingSearch)
                                  Expanded(
                                    child: SearchResultsView(
                                      resolveTVStatus: true,
                                      results: searchState.searchResults,
                                      isLoading: searchState.isLoadingSearch,
                                      query: searchState.searchQuery,
                                      onLoadMore: searchNotifier.loadMoreSearch,
                                      libraryStatus: libraryStatus,
                                      onResultTap: _dismissKeyboard,
                                    ),
                                  )
                                else
                                  const Spacer(),
                              ],
                            ),
                          ),
                        ),
                      // Search lives in the same measured content region as
                      // the module, so it always begins below the actual top
                      // bar height (including text scaling). On the Books tab
                      // this slot renders Chaptarr book results instead of
                      // TMDB results — one overlay, chosen by route. The
                      // gate itself is books-aware (`searchOverlayActive`)
                      // rather than reading the TMDB notifier's `searchMode`,
                      // so a completed Chaptarr search can never be
                      // suppressed by an AI-mode flip the Books tab no
                      // longer feeds. `!isAiReady` is equivalent to the old
                      // `searchMode == SearchMode.search` comparison
                      // (exactly two members), so Movies/TV/Releases
                      // behavior is bit-identical.
                      if (showGlobalSearch && !isAiReady && searchOverlayActive)
                        Positioned.fill(
                          child: ColoredBox(
                            color: AppTheme.background.withValues(alpha: 0.97),
                            child: booksTab
                                ? BookSearchResultsView(
                                    results: bookSearchState.results,
                                    authors: bookSearchState.authors,
                                    authorsLoading:
                                        bookSearchState.authorsLoading,
                                    query: bookSearchState.searchQuery,
                                    isLoading: bookSearchState.isLoadingSearch,
                                    searched: bookSearchState.searched,
                                    error: bookSearchState.error,
                                    authorsUnavailable:
                                        bookSearchState.authorsUnavailable,
                                    onResultTap: _dismissKeyboard,
                                    onAuthorDrillDown: _searchAuthorBooks,
                                  )
                                : musicTab
                                    ? MusicSearchResultsView(
                                        results: musicSearchState.results,
                                        artists: musicSearchState.artists,
                                        query: musicSearchState.searchQuery,
                                        isLoading:
                                            musicSearchState.isLoadingSearch,
                                        searched: musicSearchState.searched,
                                        error: musicSearchState.error,
                                        artistsUnavailable:
                                            musicSearchState.artistsUnavailable,
                                        onResultTap: _dismissKeyboard,
                                        artistsLoading:
                                            musicSearchState.artistsLoading,
                                      )
                                    : SearchResultsView(
                                        resolveTVStatus: true,
                                        results: searchState.searchResults,
                                        isLoading: searchState.isLoadingSearch,
                                        query: searchState.searchQuery,
                                        onLoadMore:
                                            searchNotifier.loadMoreSearch,
                                        libraryStatus: libraryStatus,
                                        onResultTap: _dismissKeyboard,
                                      ),
                          ),
                        ),
                      // Floating "Ask AI" pill: the explicit door into AI
                      // mode. It appears only after the user types and then
                      // pauses — focus alone never surfaces it, and further
                      // typing hides it — so it reads as a suggestion on
                      // hesitation, not chrome racing the keyboard. Typing
                      // something question-shaped remains the implicit path;
                      // the pill is for prompts the heuristic would read as
                      // a title.
                      if (showGlobalSearch && hasAi && !isAiReady)
                        Positioned(
                          top: 6,
                          left: 0,
                          right: 0,
                          child: Center(
                            child: ConstrainedBox(
                              constraints: BoxConstraints(
                                maxWidth: desktop ? 880 : double.infinity,
                              ),
                              child: Align(
                                alignment: Alignment.centerRight,
                                child: Padding(
                                  padding: EdgeInsets.only(
                                    right: desktop ? 24 : 12,
                                  ),
                                  child: ListenableBuilder(
                                    // The controller matters too: the clear
                                    // X empties the text without firing
                                    // onChanged, and the pill must drop the
                                    // same instant.
                                    listenable: Listenable.merge([
                                      _searchFocusNode,
                                      _searchController,
                                    ]),
                                    builder: (context, child) {
                                      final visible =
                                          _searchFocusNode.hasFocus &&
                                              _searchIdle &&
                                              _searchController.text
                                                  .trim()
                                                  .isNotEmpty;
                                      final duration = reduceMotion
                                          ? Duration.zero
                                          : AppTheme.motionFast;
                                      return IgnorePointer(
                                        ignoring: !visible,
                                        child: AnimatedSlide(
                                          offset: visible
                                              ? Offset.zero
                                              : const Offset(0, -0.4),
                                          duration: duration,
                                          curve: Curves.easeOutCubic,
                                          child: AnimatedOpacity(
                                            opacity: visible ? 1 : 0,
                                            duration: duration,
                                            child: child,
                                          ),
                                        ),
                                      );
                                    },
                                    child: TextFieldTapRegion(
                                      child: _AskAiPill(onTap: _enterAiMode),
                                    ),
                                  ),
                                ),
                              ),
                            ),
                          ),
                        ),
                    ],
                  ),
                ),
              ],
            ),

            // Quiet depth cue above module navigation.
            if (showGlobalSearch)
              Positioned(
                left: 0,
                right: 0,
                bottom: 0,
                height: 32,
                child: IgnorePointer(
                  child: DecoratedBox(
                    decoration: BoxDecoration(
                      gradient: LinearGradient(
                        begin: Alignment.topCenter,
                        end: Alignment.bottomCenter,
                        colors: [
                          AppTheme.background.withValues(alpha: 0),
                          AppTheme.signal.withValues(alpha: 0.035),
                        ],
                      ),
                    ),
                  ),
                ),
              ),
          ],
        ),
      ),
      drawer: desktop ? null : _buildDrawer(context),
    );

    final compact = desktop && ref.watch(desktopSidebarCompactProvider);
    final content = SettingsSaveFeedback(child: scaffold);
    // Consume horizontal insets once, outside the animated width, so the
    // rail keeps its full usable width even as the safe area changes.
    final shell = desktop
        ? SafeArea(
            top: false,
            bottom: false,
            child: Row(children: [
              AnimatedContainer(
                duration: MediaQuery.disableAnimationsOf(context)
                    ? Duration.zero
                    : AppTheme.motionMedium,
                curve: Curves.easeOutCubic,
                width: compact
                    ? _compactSidebarWidth
                    : AppBreakpoints.sidebarWidth,
                decoration: const BoxDecoration(
                  gradient: LinearGradient(
                    begin: Alignment.topLeft,
                    end: Alignment.bottomRight,
                    colors: [AppTheme.surfaceRaised, AppTheme.surface],
                  ),
                  border: Border(
                    right: BorderSide(color: AppTheme.border),
                  ),
                ),
                child: Material(
                  color: Colors.transparent,
                  child: LayoutBuilder(
                    builder: (context, constraints) => Consumer(
                      builder: (context, ref, _) => _buildDrawerContent(
                        context,
                        ref,
                        isOverlay: false,
                        // Keep icon controls usable at intermediate widths. The
                        // full rows need their normal space for labels and chips.
                        compact: compact ||
                            constraints.maxWidth <
                                AppBreakpoints.sidebarWidth - 1,
                        toggle: () => ref
                            .read(desktopSidebarCompactProvider.notifier)
                            .setCompact(!compact),
                        collapsed: compact,
                      ),
                    ),
                  ),
                ),
              ),
              Expanded(child: content),
            ]),
          )
        : content;

    if (!android) return shell;
    // Register on the shell's route: this also tells Android ahead of the
    // gesture whether the framework can handle Back. A cancellation never
    // reaches the callback. Actual page history keeps its native transition.
    return PopScope<Object?>(
      canPop: !handleDirectBack,
      onPopInvokedWithResult: (didPop, _) {
        if (didPop || !handleDirectBack) return;
        if (searchVisible) {
          _exitAiMode();
        } else {
          unawaited(_backFromDirectPage());
        }
      },
      child: shell,
    );
  }

  Widget _buildDrawer(BuildContext context) {
    return Drawer(
      backgroundColor: AppTheme.surface,
      child: _buildDrawerContent(context, ref, isOverlay: true),
    );
  }

  static String _secondaryRouteLabel(BuildContext context, String path) {
    if (path.startsWith('/browse/')) return context.l10n.shellBrowse;
    if (path.startsWith('/detail/')) return context.l10n.shellMediaDetails;
    if (path.startsWith('/settings')) return context.l10n.shellSettings;
    if (path == '/approvals/history') return context.l10n.shellRequestHistory;
    if (path.startsWith('/approvals')) return context.l10n.shellApprovals;
    if (path.startsWith('/issues')) return context.l10n.shellIssues;
    if (path.startsWith('/agent-')) return context.l10n.shellAgentWorkspace;
    if (path.startsWith('/assistant')) return context.l10n.shellAiAssistant;
    if (path.startsWith('/setup')) return context.l10n.shellSetup;
    if (path == '/status') return context.l10n.serverStatusTitle;
    if (path.startsWith('/media-servers'))
      return context.l10n.shellMediaServerAccess;
    return 'Cantinarr';
  }

  Widget _buildDrawerContent(
    BuildContext context,
    WidgetRef ref, {
    required bool isOverlay,
    bool compact = false,
    bool collapsed = false,
    VoidCallback? toggle,
  }) {
    final moduleState = ref.watch(moduleProvider);
    final instanceState = ref.watch(instanceProvider);
    final isAdmin = ref.watch(authProvider).valueOrNull?.user?.isAdmin ?? false;
    // Highlight the module that owns the current route; fall back to the
    // last drawer selection for locations outside the module shells.
    final pathModule = _moduleTypeForPath(widget.currentPath);
    final discoveryAccess = ref.watch(discoveryAccessProvider);
    final connection = ref.watch(authProvider).valueOrNull?.connection;
    final mediaAccessGuideVisible =
        ref.watch(mediaAccessGuideNavigationVisibleProvider);
    final mediaAccessGuideTypes =
        connection?.mediaAccessGuideTypes ?? const <String>{};
    final pendingApprovals = ref.watch(pendingApprovalsProvider);
    final approvalsStale = ref.watch(pendingApprovalsStaleProvider);
    final openIssues = ref.watch(openIssuesProvider);
    final activeIssues = ref.watch(activeIssuesProvider);
    final issuesStale = ref.watch(issueQueueCountsStaleProvider);
    final pendingAgentActions = ref.watch(pendingAgentActionsProvider);
    final agentActionsStale = ref.watch(pendingAgentActionsStaleProvider);
    final plexInvitesWaiting = ref.watch(plexInvitesWaitingProvider);
    // Setup reminder: unconfigured-feature count, shown while the admin
    // hasn't muted it from the checklist screen.
    final setupRemaining = ref.watch(setupStatusProvider)?.remaining ?? 0;
    final showSetupReminder =
        setupRemaining > 0 && ref.watch(setupReminderEnabledProvider);
    // Conditional entries assume an in-flight first load will land empty and
    // stay hidden — flashing every entry on cold start taught nothing. They
    // fail open only when a queue is genuinely unknowable (refresh failed).
    final showApprovals = !ref.watch(approvalsMenuOnlyWhenPendingProvider) ||
        approvalsStale ||
        pendingApprovals > 0;
    final showIssues = !ref.watch(issuesMenuOnlyWhenActiveProvider) ||
        issuesStale ||
        activeIssues > 0;
    final showAgentFixes =
        !ref.watch(agentFixesMenuOnlyWhenAwaitingReviewProvider) ||
            agentActionsStale ||
            pendingAgentActions > 0;
    final pendingProfileProposals = ref.watch(pendingProfileProposalsProvider);
    final profileProposalsStale =
        ref.watch(pendingProfileProposalsStaleProvider);
    final showProfileApprovals =
        !ref.watch(profileApprovalsMenuOnlyWhenPendingProvider) ||
            profileProposalsStale ||
            pendingProfileProposals > 0;
    // The admin queues, as data rather than as six inline rows: the collapsed
    // "Needs attention" entry's total is summed from this same list, so the
    // number on the closed row can never disagree with what opening it shows.
    final attentionEntries = <_AttentionEntry>[
      if (showApprovals)
        _AttentionEntry(
          icon: Icons.fact_check_outlined,
          title: context.l10n.shellApprovals,
          semanticsIdentifier: 'nav-action-approvals',
          count: pendingApprovals,
          route: '/approvals',
        ),
      if (showIssues)
        _AttentionEntry(
          icon: Icons.flag_outlined,
          title: context.l10n.shellIssues,
          semanticsIdentifier: 'nav-action-issues',
          count: openIssues,
          route: '/issues',
        ),
      if (showAgentFixes)
        _AttentionEntry(
          icon: Icons.build_circle_outlined,
          title: context.l10n.shellAgentFixes,
          semanticsIdentifier: 'nav-action-agent-fixes',
          count: pendingAgentActions,
          route: '/agent-actions',
          detailRoutePrefix: '/agent-runs',
        ),
      if (showProfileApprovals)
        _AttentionEntry(
          icon: Icons.tune,
          title: context.l10n.shellProfileApprovals,
          semanticsIdentifier: 'nav-action-profile-approvals',
          count: pendingProfileProposals,
          route: '/settings/profile-approvals',
        ),
      // Appears only while someone is waiting on a Plex invite (e.g. the push
      // was missed or an auto-invite failed); lands on the Users screen where
      // the invite is one tap.
      if (plexInvitesWaiting > 0)
        _AttentionEntry(
          icon: Icons.play_circle_outline,
          title: context.l10n.shellPlexInvites,
          semanticsIdentifier: 'nav-action-plex-invites',
          count: plexInvitesWaiting,
          route: '/settings/users',
        ),
      // Setup reminder: how many features remain to set up or skip. Muteable
      // from the checklist; the Settings tile always remains.
      if (showSetupReminder)
        _AttentionEntry(
          icon: Icons.checklist_outlined,
          title: context.l10n.shellSetupChecklist,
          semanticsIdentifier: 'nav-action-setup-checklist',
          count: setupRemaining,
          route: '/setup',
        ),
    ];
    final attentionTotal =
        attentionEntries.fold<int>(0, (sum, entry) => sum + entry.count);

    // AI Assistant is a tool, not a library, so it sits with the footer actions
    // instead of among the library modules. It's always last in
    // moduleState.modules, so pulling it out leaves the remaining indices (used
    // by the active-highlight fallback below) unchanged.
    AppModule? assistantModule;
    final libraryModules = <AppModule>[];
    for (final m in moduleState.modules) {
      if (m.type == ModuleType.assistant) {
        assistantModule = m;
      } else {
        libraryModules.add(m);
      }
    }

    // Builds one module row plus its desktop sub-pages when active.
    Widget buildModuleTile(AppModule module) {
      final isActive = pathModule != null && module.type == pathModule;
      final selectorInstances = isAdmin
          ? _instancesForModule(instanceState, module.type)
          : const <ServiceInstance>[];
      final activeInstance =
          _activeInstanceForModule(instanceState, module.type);
      // Downloads offers the aggregate "All" view above its clients; the raw
      // stored id is passed through so the sentinel can be marked active.
      final isDownloads = module.type == ModuleType.downloads;
      final hasDownloadBadge = isDownloads &&
          ref.watch(authProvider).valueOrNull?.connection?.downloadsActivity ==
              true;
      final activeInstanceId = isDownloads
          ? instanceState.activeDownloadInstanceId
          : activeInstance?.id;

      final selector = selectorInstances.length > 1
          ? _InstanceSelector(
              compact: compact,
              appName: localizeShellLabel(context, module.label),
              instances: selectorInstances,
              activeInstanceId: activeInstanceId,
              aggregateOption: isDownloads
                  ? (id: allDownloadInstancesId, label: context.l10n.shellAll)
                  : null,
              onSelected: (instanceId) {
                if (isOverlay) Navigator.pop(context);
                _navigateToModule(context, module, instanceId: instanceId);
                ref.read(moduleProvider.notifier).setActiveModule(module.type);
              },
            )
          : null;
      final item = _DrawerItem(
        icon: module.icon,
        title: localizeShellLabel(context, module.label),
        semanticsIdentifier: 'nav-module-${module.type.name}',
        selected: isActive,
        compact: compact,
        compactSelector: compact ? selector : null,
        compactBadge:
            compact && hasDownloadBadge ? const DownloadsMenuBadge() : null,
        trailingFlex: hasDownloadBadge && selectorInstances.length > 1 ? 3 : 2,
        trailing: !compact && (hasDownloadBadge || selector != null)
            ? Row(mainAxisSize: MainAxisSize.min, children: [
                if (hasDownloadBadge) const DownloadsMenuBadge(),
                if (selector != null) Flexible(child: selector),
              ])
            : null,
        onTap: () {
          if (isOverlay) Navigator.pop(context);
          _navigateToModule(
            context,
            module,
            instanceId: _defaultInstanceIdForModule(
              instanceState,
              module.type,
            ),
          );
          if (module.type != ModuleType.assistant) {
            ref.read(moduleProvider.notifier).setActiveModule(
                  module.type,
                );
          }
        },
      );

      final pages = !isOverlay && isActive
          ? (module.type == ModuleType.dashboard
              ? discoveryAccess.pages
              : module.type == ModuleType.downloads && !isAdmin
                  ? const <ModulePage>[]
                  : modulePagesFor(module.type))
          : const <ModulePage>[];
      if (pages.isEmpty) return item;

      return Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          item,
          for (final page in pages)
            _DrawerSubItem(
              page: page,
              compact: compact,
              selected: widget.currentPath == page.route,
              onTap: () => context.go(page.route),
            ),
        ],
      );
    }

    return SafeArea(
      child: Column(
        children: [
          _DrawerHeader(
            compact: compact,
            collapsed: collapsed,
            onTap: toggle,
          ),
          const Divider(color: AppTheme.border),

          // Module navigation. Discover (the browse/home surface) leads, the
          // managed arr modules follow as one plain list. On desktop the active
          // module also expands into its pages — those replace the module
          // shell's bottom nav there. The mobile drawer stays modules-only
          // because the bottom nav covers page switching.
          //
          // The admin queues ride at the top of this same list rather than as
          // fixed rows above it: six of them left the modules a ~40px slot on a
          // phone, so Discover and the libraries were scrolled out of a menu
          // that is supposed to show them.
          Expanded(
            child: ListView(
              padding: EdgeInsets.fromLTRB(
                  compact ? 4 : 10, 8, compact ? 4 : 10, 12),
              children: [
                // Admin action queues, behind one row carrying their running
                // total — the first thing an admin sees, without the queues
                // themselves crowding out the navigation. Tapping unfolds them
                // in place; nothing here navigates.
                if (isAdmin && attentionEntries.isNotEmpty) ...[
                  _DrawerItem(
                    icon: Icons.notifications_active_outlined,
                    title: context.l10n.shellNeedsAttention,
                    semanticsIdentifier: 'nav-action-needs-attention',
                    compact: compact,
                    badgeCount: compact ? attentionTotal : 0,
                    trailing: compact
                        ? null
                        : Row(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              if (attentionTotal > 0) ...[
                                _CountPill(count: attentionTotal),
                                const SizedBox(width: 6),
                              ],
                              AnimatedRotation(
                                turns: _attentionExpanded ? 0.5 : 0,
                                duration: AppTheme.motionFast,
                                child: const Icon(
                                  Icons.expand_more,
                                  size: 20,
                                  color: AppTheme.textMuted,
                                ),
                              ),
                            ],
                          ),
                    onTap: () => setState(
                      () => _attentionExpanded = !_attentionExpanded,
                    ),
                  ),
                  AnimatedSize(
                    duration: AppTheme.motionMedium,
                    curve: Curves.easeOutCubic,
                    alignment: Alignment.topCenter,
                    child: _attentionExpanded
                        ? Column(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              for (final entry in attentionEntries)
                                Padding(
                                  padding: EdgeInsetsDirectional.only(
                                      start: compact ? 8 : 12),
                                  child: _DrawerItem(
                                    icon: entry.icon,
                                    compact: compact,
                                    title: entry.title,
                                    semanticsIdentifier:
                                        entry.semanticsIdentifier,
                                    selected:
                                        entry.matchesPath(widget.currentPath),
                                    badgeCount: entry.count,
                                    onTap: () {
                                      if (isOverlay) Navigator.pop(context);
                                      _pushMenuRoute(context, entry.route);
                                    },
                                  ),
                                ),
                            ],
                          )
                        : const SizedBox(width: double.infinity),
                  ),
                  const Divider(color: AppTheme.border),
                ],
                for (final module in libraryModules) buildModuleTile(module),
              ],
            ),
          ),

          const Divider(color: AppTheme.border),

          if (assistantModule != null)
            _DrawerItem(
              icon: assistantModule.icon,
              compact: compact,
              title: localizeShellLabel(context, assistantModule.label),
              semanticsIdentifier: 'nav-action-ai-assistant',
              onTap: () {
                if (isOverlay) Navigator.pop(context);
                _pushMenuRoute(context, '/assistant');
              },
            ),
          if (mediaAccessGuideVisible)
            _DrawerItem(
              icon: Icons.live_tv_outlined,
              compact: compact,
              title: localizeShellLabel(
                  context, mediaServerGuideTitle(mediaAccessGuideTypes)),
              semanticsIdentifier: 'nav-action-media-servers',
              onTap: () {
                if (isOverlay) Navigator.pop(context);
                _pushMenuRoute(context, '/media-servers');
              },
            ),
          if (ref.watch(serverStatusAvailableProvider))
            _DrawerItem(
              icon: Icons.dns_outlined,
              compact: compact,
              title: context.l10n.serverStatusTitle,
              semanticsIdentifier: 'nav-action-server-status',
              selected: widget.currentPath == '/status',
              trailing: const _ServerStatusDot(),
              onTap: () {
                if (isOverlay) Navigator.pop(context);
                _pushMenuRoute(context, '/status');
              },
            ),
          _DrawerItem(
            icon: Icons.settings,
            compact: compact,
            title: context.l10n.shellSettings,
            semanticsIdentifier: 'nav-action-settings',
            onTap: () {
              if (isOverlay) Navigator.pop(context);
              _pushMenuRoute(context, '/settings');
            },
          ),
          const SizedBox(height: 8),
        ],
      ),
    );
  }

  List<ServiceInstance> _instancesForModule(
    InstanceState state,
    ModuleType type,
  ) {
    switch (type) {
      case ModuleType.radarr:
        return state.radarrInstances;
      case ModuleType.sonarr:
        return state.sonarrInstances;
      case ModuleType.downloads:
        return state.downloadInstances;
      case ModuleType.monitoring:
        return state.watchHistoryInstances;
      case ModuleType.tdarr:
        return state.tdarrInstances;
      case ModuleType.chaptarr:
        return state.chaptarrInstances;
      case ModuleType.lidarr:
        return state.lidarrInstances;
      default:
        return const [];
    }
  }

  ServiceInstance? _activeInstanceForModule(
    InstanceState state,
    ModuleType type,
  ) {
    switch (type) {
      case ModuleType.radarr:
        return state.activeRadarrInstance;
      case ModuleType.sonarr:
        return state.activeSonarrInstance;
      case ModuleType.downloads:
        return state.activeDownloadInstance;
      case ModuleType.monitoring:
        return state.activeWatchHistoryInstance;
      case ModuleType.tdarr:
        return state.activeTdarrInstance;
      case ModuleType.chaptarr:
        return state.activeChaptarrInstance;
      case ModuleType.lidarr:
        return state.activeLidarrInstance;
      default:
        return null;
    }
  }

  /// The selection a plain module-row tap resets to. For downloads with
  /// several clients that is the aggregate "All" view, matching its default.
  String? _defaultInstanceIdForModule(
    InstanceState state,
    ModuleType type,
  ) {
    final instances = _instancesForModule(state, type);
    if (instances.isEmpty) return null;
    if (type == ModuleType.downloads && instances.length > 1) {
      return allDownloadInstancesId;
    }
    return instances
        .firstWhere(
          (instance) => instance.isDefault,
          orElse: () => instances.first,
        )
        .id;
  }

  void _pushMenuRoute(BuildContext context, String path) {
    final router = GoRouter.of(context);
    // Read the router instead of currentPath, which can lag behind rapid taps
    // until the shell rebuilds. Compare exact paths so a detail page can still
    // open its parent menu destination.
    if (router.state.uri.path == path) return;
    router.push(path);
  }

  void _navigateToModule(
    BuildContext context,
    AppModule module, {
    String? instanceId,
  }) {
    if (instanceId != null) {
      final instances = ref.read(instanceProvider.notifier);
      switch (module.type) {
        case ModuleType.radarr:
          instances.setActiveRadarrInstance(instanceId);
        case ModuleType.sonarr:
          instances.setActiveSonarrInstance(instanceId);
        case ModuleType.downloads:
          instances.setActiveDownloadInstance(instanceId);
        case ModuleType.monitoring:
          instances.setActiveWatchHistoryInstance(instanceId);
        case ModuleType.tdarr:
          instances.setActiveTdarrInstance(instanceId);
        case ModuleType.chaptarr:
          instances.setActiveChaptarrInstance(instanceId);
        case ModuleType.lidarr:
          instances.setActiveLidarrInstance(instanceId);
        default:
          break;
      }
    }
    switch (module.type) {
      case ModuleType.dashboard:
        context.go('/dashboard/movies');
      case ModuleType.radarr:
        context.go('/radarr/library');
      case ModuleType.sonarr:
        context.go('/sonarr/library');
      case ModuleType.chaptarr:
        context.go('/chaptarr/library');
      case ModuleType.lidarr:
        context.go('/lidarr/library');
      case ModuleType.downloads:
        context.go('/downloads/queue');
      case ModuleType.monitoring:
        context.go('/monitoring/activity');
      case ModuleType.tdarr:
        context.go('/tdarr/activity');
      case ModuleType.assistant:
        _pushMenuRoute(context, '/assistant');
    }
  }
}

class _DrawerHeader extends StatefulWidget {
  const _DrawerHeader({
    required this.compact,
    required this.collapsed,
    this.onTap,
  });

  final bool compact;
  final bool collapsed;
  final VoidCallback? onTap;

  @override
  State<_DrawerHeader> createState() => _DrawerHeaderState();
}

class _DrawerHeaderState extends State<_DrawerHeader> {
  final _tooltip = GlobalKey<TooltipState>();

  @override
  Widget build(BuildContext context) {
    final toggle = widget.onTap;
    final compact = widget.compact;
    final brand = SizedBox(
      width: double.infinity,
      child: Padding(
        padding: EdgeInsets.symmetric(horizontal: compact ? 4 : 18)
            .copyWith(top: 20, bottom: 18),
        child: Row(
          mainAxisAlignment:
              compact ? MainAxisAlignment.center : MainAxisAlignment.start,
          children: [
            SizedBox(
              width: compact ? 38 : 50,
              height: 50,
              child: Image.asset('assets/logo.png'),
            ),
            if (!compact) ...[
              const SizedBox(width: 13),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Image.asset(
                      'assets/wordmark.png',
                      height: 30,
                      fit: BoxFit.contain,
                      alignment: Alignment.centerLeft,
                      semanticLabel: 'Cantinarr',
                    ),
                    const SizedBox(height: 3),
                    Text(
                      context.l10n.shellPirateGreeting,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: const TextStyle(
                        color: AppTheme.textMuted,
                        fontSize: 11,
                        fontWeight: FontWeight.w500,
                      ),
                    ),
                  ],
                ),
              ),
            ],
            if (toggle != null)
              RotatedBox(
                quarterTurns: widget.collapsed ? 2 : 0,
                child: const Icon(Icons.chevron_left,
                    size: 16, color: AppTheme.textMuted),
              ),
          ],
        ),
      ),
    );
    if (toggle == null) return brand;

    final label = widget.collapsed
        ? context.l10n.shellExpandSidebar
        : context.l10n.shellCollapseSidebar;
    return Semantics(
      label: label,
      button: true,
      expanded: !widget.collapsed,
      identifier: 'nav-toggle-sidebar',
      child: Tooltip(
        key: _tooltip,
        message: label,
        excludeFromSemantics: true,
        // Resizing the sidebar is part of the current workspace; it should
        // not dismiss the focused search or form field as an outside tap.
        child: TextFieldTapRegion(
          child: InkWell(
            onTap: toggle,
            onFocusChange: (focused) {
              if (focused) {
                _tooltip.currentState?.ensureTooltipVisible();
              } else {
                Tooltip.dismissAllToolTips();
              }
            },
            child: ExcludeSemantics(child: brand),
          ),
        ),
      ),
    );
  }
}

/// The state of everything together, readable without opening the screen.
class _ServerStatusDot extends ConsumerWidget {
  const _ServerStatusDot();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final health =
        ref.watch(serverStatusProvider.select((status) => status?.health));
    if (health == null) return const SizedBox.shrink();
    return Semantics(
      label: health.headline(context),
      child: Container(
        width: 10,
        height: 10,
        decoration: BoxDecoration(color: health.color, shape: BoxShape.circle),
      ),
    );
  }
}

class _DrawerItem extends StatelessWidget {
  final IconData icon;
  final String title;
  final String semanticsIdentifier;
  final bool selected;
  final VoidCallback onTap;
  final Widget? trailing;
  final int trailingFlex;
  final bool compact;
  final Widget? compactBadge;
  final Widget? compactSelector;

  /// When > 0, renders a trailing count pill (e.g. the pending-approvals count).
  final int badgeCount;

  const _DrawerItem({
    required this.icon,
    required this.title,
    required this.semanticsIdentifier,
    this.selected = false,
    required this.onTap,
    this.trailing,
    this.trailingFlex = 2,
    this.badgeCount = 0,
    this.compact = false,
    this.compactBadge,
    this.compactSelector,
  });

  @override
  Widget build(BuildContext context) {
    final trailingWidget =
        badgeCount > 0 ? _CountPill(count: badgeCount) : trailing;
    final leading = AnimatedContainer(
      duration: AppTheme.motionFast,
      width: 34,
      height: 34,
      decoration: BoxDecoration(
        color: selected
            ? AppTheme.accent.withValues(alpha: 0.14)
            : AppTheme.surfaceVariant.withValues(alpha: 0.7),
        borderRadius: BorderRadius.circular(AppTheme.radiusMedium),
      ),
      child: Icon(
        icon,
        size: 20,
        color: selected ? AppTheme.accent : AppTheme.textSecondary,
      ),
    );
    final badge = compactBadge ?? trailingWidget;
    final item = Padding(
      padding: const EdgeInsets.symmetric(vertical: 2),
      child: AnimatedContainer(
        duration: AppTheme.motionMedium,
        decoration: BoxDecoration(
          gradient: selected
              ? LinearGradient(
                  colors: [
                    AppTheme.accent.withValues(alpha: 0.16),
                    AppTheme.signal.withValues(alpha: 0.045),
                  ],
                )
              : null,
          borderRadius: BorderRadius.circular(AppTheme.radiusLarge),
          border: Border.all(
            color: selected
                ? AppTheme.accent.withValues(alpha: 0.28)
                : Colors.transparent,
          ),
        ),
        child: Semantics(
          identifier: semanticsIdentifier,
          label:
              e2eWebSemanticsEnabled ? context.l10n.shellNavigate(title) : null,
          button: e2eWebSemanticsEnabled,
          selected: e2eWebSemanticsEnabled ? selected : null,
          excludeSemantics: e2eWebSemanticsEnabled,
          onTap: e2eWebSemanticsEnabled ? onTap : null,
          // Ink (ripple/hover) must find a Material *inside* the scrolling
          // list; otherwise it paints on the sidebar-level Material and
          // escapes the list's clip, bleeding over the fixed rows above.
          child: Material(
            type: MaterialType.transparency,
            child: ListTile(
              contentPadding: compact ? EdgeInsets.zero : null,
              leading: compact ? null : leading,
              // The trailing widget rides inside the title row rather than in
              // ListTile's own trailing slot. ListTile measures trailing first
              // and hands the title whatever is left, so a 128px instance chip
              // left "Chaptarr" 31px of the sidebar's 167px title slot and it
              // wrapped mid-word to "Chapta / rr". Splitting the slot by flex
              // instead guarantees the module name enough room for the longest
              // label that can carry a chip, and makes the user-supplied
              // instance name the side that ellipsizes. Both children are
              // flexible, so no width can overflow this row.
              title: compact
                  ? Tooltip(
                      message: title,
                      child: SizedBox(
                        height: 48,
                        child: Stack(
                          alignment: Alignment.center,
                          children: [
                            leading,
                            if (badge != null)
                              PositionedDirectional(
                                top: 0,
                                end: 0,
                                width: 30,
                                child: FittedBox(
                                  fit: BoxFit.scaleDown,
                                  alignment: AlignmentDirectional.centerEnd,
                                  child: badge,
                                ),
                              ),
                          ],
                        ),
                      ),
                    )
                  : Row(
                      children: [
                        Flexible(
                          flex: 3,
                          child: Text(
                            title,
                            maxLines: 1,
                            softWrap: false,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              color: selected
                                  ? AppTheme.textPrimary
                                  : AppTheme.textSecondary,
                              fontWeight:
                                  selected ? FontWeight.w700 : FontWeight.w500,
                              letterSpacing: selected ? 0.05 : 0,
                            ),
                          ),
                        ),
                        if (trailingWidget != null) ...[
                          const SizedBox(width: 8),
                          Expanded(
                            flex: trailingFlex,
                            child: Align(
                              alignment: Alignment.centerRight,
                              child: trailingWidget,
                            ),
                          ),
                        ],
                      ],
                    ),
              selected: selected,
              selectedTileColor: Colors.transparent,
              shape: RoundedRectangleBorder(
                borderRadius: BorderRadius.circular(AppTheme.radiusLarge),
              ),
              onTap: onTap,
            ),
          ),
        ),
      ),
    );
    if (compactSelector == null) return item;
    return Row(
      mainAxisAlignment: MainAxisAlignment.center,
      children: [
        Flexible(child: SizedBox(width: 37, child: item)),
        SizedBox(width: 26, height: 48, child: compactSelector),
      ],
    );
  }
}

/// One admin queue listed under the drawer's "Needs attention" row.
///
/// Describing them as data keeps the collapsed row's total and the rows it
/// hides derived from one list: the badge is the sum of these counts, so it
/// cannot claim a number the expanded group doesn't account for.
class _AttentionEntry {
  const _AttentionEntry({
    required this.icon,
    required this.title,
    required this.semanticsIdentifier,
    required this.count,
    required this.route,
    this.detailRoutePrefix,
  });

  final IconData icon;
  final String title;
  final String semanticsIdentifier;

  /// How many items are waiting in this queue; 0 renders no badge.
  final int count;
  final String route;

  /// Detail pages that live outside the queue's own route.
  final String? detailRoutePrefix;

  bool matchesPath(String path) =>
      path == route ||
      path.startsWith('$route/') ||
      (detailRoutePrefix != null && path.startsWith('$detailRoutePrefix/'));
}

/// A page entry nested under the active module in the desktop sidebar —
/// the desktop counterpart of one bottom-nav tab.
class _DrawerSubItem extends StatelessWidget {
  final ModulePage page;
  final bool selected;
  final bool compact;
  final VoidCallback onTap;

  const _DrawerSubItem({
    required this.page,
    required this.selected,
    required this.compact,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final label = localizeShellLabel(context, page.label);
    final icon = Icon(
      selected ? page.activeIcon : page.icon,
      size: 18,
      color: selected ? AppTheme.signal : AppTheme.textMuted,
    );
    return Padding(
      padding: EdgeInsetsDirectional.only(
          start: compact ? 8 : 20, top: 1, bottom: 1),
      child: Semantics(
        identifier: 'nav-page-${page.route.substring(1).replaceAll('/', '-')}',
        label: e2eWebSemanticsEnabled ? 'Navigate to ${page.route}' : null,
        button: e2eWebSemanticsEnabled,
        selected: e2eWebSemanticsEnabled ? selected : null,
        excludeSemantics: e2eWebSemanticsEnabled,
        onTap: e2eWebSemanticsEnabled ? onTap : null,
        // The selected pill (selectedTileColor) is painted as ink on the
        // nearest Material. That Material must live *inside* the scrolling
        // list; otherwise the pill paints at the sidebar level, escaping the
        // list's clip and bleeding across the fixed rows while scrolling.
        child: Material(
          type: MaterialType.transparency,
          child: ListTile(
            dense: true,
            contentPadding: compact
                ? EdgeInsets.zero
                : const EdgeInsets.only(left: 13, right: 12),
            minLeadingWidth: 0,
            horizontalTitleGap: 11,
            leading: compact ? null : icon,
            title: compact
                ? Tooltip(message: label, child: Center(child: icon))
                : Text(
                    label,
                    style: TextStyle(
                      fontSize: 13,
                      color: selected
                          ? AppTheme.textPrimary
                          : AppTheme.textSecondary,
                      fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
                    ),
                  ),
            selected: selected,
            selectedTileColor: AppTheme.signal.withValues(alpha: 0.075),
            shape: RoundedRectangleBorder(
              borderRadius: BorderRadius.circular(AppTheme.radiusMedium),
            ),
            onTap: onTap,
          ),
        ),
      ),
    );
  }
}

class _InstanceSelector extends StatelessWidget {
  final String appName;
  final List<ServiceInstance> instances;
  final String? activeInstanceId;
  final ValueChanged<String> onSelected;
  final bool compact;

  /// Optional aggregate entry (the downloads "All" view) listed above the
  /// instances; selecting it reports its id through [onSelected].
  final ({String id, String label})? aggregateOption;

  const _InstanceSelector({
    required this.appName,
    required this.instances,
    required this.activeInstanceId,
    required this.onSelected,
    this.aggregateOption,
    this.compact = false,
  });

  @override
  Widget build(BuildContext context) {
    final aggregate = aggregateOption;
    final aggregateActive =
        aggregate != null && activeInstanceId == aggregate.id;
    final activeInstance = instances.firstWhere(
      (instance) => instance.id == activeInstanceId,
      orElse: () => instances.firstWhere(
        (instance) => instance.isDefault,
        orElse: () => instances.first,
      ),
    );
    final activeName = aggregateActive ? aggregate.label : activeInstance.name;

    final label = context.l10n.shellChooseInstance(appName);
    return PopupMenuButton<String>(
      tooltip: compact ? '$label: $activeName' : label,
      color: AppTheme.surface,
      onSelected: onSelected,
      itemBuilder: (context) => [
        if (aggregate != null)
          PopupMenuItem<String>(
            value: aggregate.id,
            child: Row(
              children: [
                Expanded(
                  child: Text(
                    aggregate.label,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                if (aggregateActive)
                  const Icon(
                    Icons.check,
                    size: 18,
                    color: AppTheme.accent,
                  ),
              ],
            ),
          ),
        for (final instance in instances)
          PopupMenuItem<String>(
            value: instance.id,
            child: Row(
              children: [
                Expanded(
                  child: Text(
                    instance.name,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                if (!aggregateActive && instance.id == activeInstance.id)
                  const Icon(
                    Icons.check,
                    size: 18,
                    color: AppTheme.accent,
                  ),
              ],
            ),
          ),
      ],
      child: compact
          ? const Icon(Icons.arrow_drop_down,
              color: AppTheme.textSecondary, size: 20)
          : ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 128),
              child: Container(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
                decoration: BoxDecoration(
                  color: AppTheme.surfaceVariant.withValues(alpha: 0.8),
                  border: Border.all(color: AppTheme.borderStrong),
                  borderRadius: BorderRadius.circular(AppTheme.radiusMedium),
                ),
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Flexible(
                      child: Text(
                        activeName,
                        overflow: TextOverflow.ellipsis,
                        style: const TextStyle(
                          color: AppTheme.textSecondary,
                          fontSize: 12,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ),
                    const SizedBox(width: 4),
                    const Icon(
                      Icons.arrow_drop_down,
                      color: AppTheme.textSecondary,
                      size: 18,
                    ),
                  ],
                ),
              ),
            ),
    );
  }
}

/// A small filled pill showing a count (capped at 99+), used for the drawer
/// approvals badge.
class _CountPill extends StatelessWidget {
  final int count;

  const _CountPill({required this.count});

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
      decoration: BoxDecoration(
        color: AppTheme.accent,
        borderRadius: BorderRadius.circular(AppTheme.radiusPill),
        boxShadow: [
          BoxShadow(
            color: AppTheme.accent.withValues(alpha: 0.2),
            blurRadius: 10,
          ),
        ],
      ),
      child: Text(
        count > 99 ? '99+' : '$count',
        style: const TextStyle(
          color: AppTheme.onAccent,
          fontSize: 12,
          fontWeight: FontWeight.w700,
        ),
      ),
    );
  }
}

/// Floating capsule under the focused search bar offering the explicit
/// switch into AI mode (typing something question-shaped is the implicit
/// one).
class _AskAiPill extends StatelessWidget {
  final VoidCallback onTap;

  const _AskAiPill({required this.onTap});

  @override
  Widget build(BuildContext context) {
    return Semantics(
      identifier: 'search-ask-ai',
      button: true,
      child: Material(
        color: Colors.transparent,
        child: InkWell(
          onTap: onTap,
          borderRadius: BorderRadius.circular(AppTheme.radiusPill),
          child: Ink(
            decoration: BoxDecoration(
              color: AppTheme.surfaceRaised,
              borderRadius: BorderRadius.circular(AppTheme.radiusPill),
              border: Border.all(
                color: AppTheme.signal.withValues(alpha: 0.45),
              ),
              boxShadow: [
                BoxShadow(
                  color: Colors.black.withValues(alpha: 0.35),
                  blurRadius: 12,
                  offset: const Offset(0, 4),
                ),
                BoxShadow(
                  color: AppTheme.signal.withValues(alpha: 0.18),
                  blurRadius: 14,
                ),
              ],
            ),
            child: Padding(
              padding: EdgeInsets.symmetric(horizontal: 12, vertical: 7),
              child: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  Icon(
                    Icons.auto_awesome_rounded,
                    size: 14,
                    color: AppTheme.signal,
                  ),
                  SizedBox(width: 6),
                  Text(
                    context.l10n.shellAskAi,
                    style: TextStyle(
                      color: AppTheme.signal,
                      fontSize: 11.5,
                      fontWeight: FontWeight.w700,
                      letterSpacing: 0.4,
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}
