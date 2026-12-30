import '../features/request/ui/request_allowance_screen.dart';
import '../features/apple_tv/ui/apple_tvs_screen.dart';
import '../core/providers/instance_provider.dart';
import '../features/discover/logic/discovery_access.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../features/discover/data/book_discovery_service.dart';
import '../features/discover/logic/book_discovery_provider.dart';
import '../features/discover/ui/book_browse_screen.dart';
import '../features/auth/ui/oidc_return_screen.dart';
import '../features/auth/ui/plex_continue_screen.dart';
import '../features/auth/data/plex_auth_service.dart';
import '../features/server_status/ui/server_status_screen.dart';
import '../features/settings/ui/plex_auth_settings_screen.dart';
import '../features/settings/ui/oidc_settings_screen.dart';
import '../features/settings/ui/oidc_account_screen.dart';
import '../features/ai_assistant/ui/ai_chat_screen.dart';
import '../features/ai_assistant/ui/ai_access_screen.dart';
import '../features/ai_assistant/ui/codex_connection_screen.dart';
import '../features/ai_assistant/data/codex_oauth_service.dart';
import '../features/ai_assistant/ui/grok_connection_screen.dart';
import '../features/ai_assistant/data/grok_oauth_service.dart';
import '../features/auth/logic/auth_provider.dart';
import '../features/auth/ui/auth_screen.dart';
import '../features/auth/ui/passkey_create_screen.dart';
import '../features/auth/ui/passkey_management_screen.dart';
import '../features/auth/ui/set_password_screen.dart';
import '../features/chaptarr/data/chaptarr_models.dart';
import '../features/chaptarr/ui/chaptarr_history_screen.dart';
import '../features/chaptarr/ui/chaptarr_home_screen.dart';
import '../features/chaptarr/ui/chaptarr_module_shell.dart';
import '../features/chaptarr/ui/chaptarr_queue_screen.dart';
import '../features/chaptarr/ui/chaptarr_wanted_screen.dart';
import '../features/lidarr/data/lidarr_models.dart';
import '../features/lidarr/ui/lidarr_calendar_screen.dart';
import '../features/lidarr/ui/lidarr_history_screen.dart';
import '../features/lidarr/ui/lidarr_home_screen.dart';
import '../features/lidarr/ui/lidarr_module_shell.dart';
import '../features/lidarr/ui/lidarr_queue_screen.dart';
import '../features/lidarr/ui/lidarr_wanted_screen.dart';
import '../features/config_changes/ui/config_change_detail_screen.dart';
import '../features/config_changes/ui/config_change_history_screen.dart';
import '../features/profile_proposals/ui/profile_proposals_screen.dart';
import '../features/dashboard/ui/dashboard_books_tab.dart';
import '../features/dashboard/ui/dashboard_music_tab.dart';
import '../features/dashboard/ui/dashboard_movies_tab.dart';
import '../features/dashboard/ui/dashboard_releases_tab.dart';
import '../features/dashboard/ui/dashboard_shell.dart';
import '../features/dashboard/ui/dashboard_tv_tab.dart';
import '../features/dashboard/ui/requester_album_detail_screen.dart';
import '../features/dashboard/ui/requester_artist_detail_screen.dart';
import '../features/dashboard/ui/requester_author_detail_screen.dart';
import '../features/dashboard/ui/requester_book_detail_screen.dart';
import '../features/dashboard/ui/requester_series_detail_screen.dart';
import '../features/discover/data/tmdb_models.dart';
import '../features/discover/data/music_models.dart';
import '../features/discover/logic/music_browse_query.dart';
import '../features/discover/ui/music_browse_screen.dart';
import '../features/discover/logic/browse_query.dart';
import '../features/discover/ui/browse_grid_screen.dart';
import '../features/downloads/ui/downloads_history_screen.dart';
import '../features/downloads/ui/downloads_module_shell.dart';
import '../features/downloads/ui/downloads_queue_page.dart';
import '../features/issues/ui/agent_run_screen.dart';
import '../features/issues/ui/agent_approval_rules_screen.dart';
import '../features/issues/ui/ai_remediation_settings_screen.dart';
import '../features/issues/ui/issue_thread_screen.dart';
import '../features/issues/ui/issues_list_screen.dart';
import '../features/issues/ui/pending_agent_actions_screen.dart';
import '../features/media_access/ui/media_access_guide.dart';
import '../features/media_detail/ui/media_detail_screen.dart';
import '../features/media_detail/ui/tv_library_detail_screen.dart';
import '../features/notifications/ui/push_notifications_screen.dart';
import '../features/notifications/ui/server_push_notifications_screen.dart';
import '../features/radarr/ui/radarr_calendar_screen.dart';
import '../features/radarr/ui/radarr_history_screen.dart';
import '../features/radarr/ui/radarr_home_screen.dart';
import '../features/radarr/ui/radarr_module_shell.dart';
import '../features/radarr/ui/radarr_queue_screen.dart';
import '../features/radarr/ui/radarr_wanted_screen.dart';
import '../features/settings/ui/ai_tools_screen.dart';
import '../features/settings/ui/credentials_screen.dart';
import '../features/settings/ui/devices_screen.dart';
import '../features/settings/ui/discovery_settings_screen.dart';
import '../features/settings/ui/discord_notifications_screen.dart';
import '../features/settings/ui/discord_preferences_screen.dart';
import '../features/settings/ui/telegram_notifications_screen.dart';
import '../features/settings/ui/webhook_notifications_screen.dart';
import '../features/settings/ui/seerr_api_screen.dart';
import '../features/settings/ui/instance_edit_screen.dart';
import '../features/settings/ui/pending_requests_screen.dart';
import '../features/settings/ui/request_history_screen.dart';
import '../features/settings/ui/request_settings_screen.dart';
import '../features/request/ui/tv_matches_screen.dart';
import '../features/settings/ui/settings_screen.dart';
import '../features/settings/ui/listening_apps_screen.dart';
import '../features/settings/ui/video_apps_screen.dart';
import '../features/settings/ui/user_request_settings_screen.dart';
import '../features/settings/ui/users_screen.dart';
import '../features/media_access/ui/media_user_import_screen.dart';
import '../features/setup_wizard/ui/setup_wizard_screen.dart';
import '../features/shell/ui/app_shell.dart';
import '../features/sonarr/ui/sonarr_calendar_screen.dart';
import '../features/sonarr/ui/sonarr_history_screen.dart';
import '../features/sonarr/ui/sonarr_home_screen.dart';
import '../features/sonarr/ui/sonarr_module_shell.dart';
import '../features/sonarr/ui/sonarr_queue_screen.dart';
import '../features/sonarr/ui/sonarr_wanted_screen.dart';
import '../features/monitoring/ui/monitoring_activity_screen.dart';
import '../features/monitoring/ui/monitoring_history_screen.dart';
import '../features/monitoring/ui/monitoring_module_shell.dart';
import '../features/monitoring/ui/monitoring_stats_screen.dart';
import '../features/tdarr/ui/tdarr_module_shell.dart';
import '../features/tdarr/ui/tdarr_screen.dart';
import '../core/widgets/app_ambient_background.dart';
import '../core/widgets/unsaved_changes_guard.dart';

final _rootNavigatorKey = GlobalKey<NavigatorState>();

/// Lateral page for top-level surfaces: login, the app shell, and the module
/// shells. The incoming page dissolves in over whatever it replaces.
///
/// Scaffolds are transparent by theme, so every routed page must paint its own
/// opaque backdrop (AppAmbientBackground) — otherwise the previous route shows
/// through during transitions and both screens render at once as a jarring
/// double exposure. Lateral surfaces fade because they're peer navigation with
/// no back stack; pushed routes keep MaterialPage's platform slide (and iOS
/// swipe-back), made correct by the same opaque backdrop on their children.
CustomTransitionPage<void> _fadeSurfacePage({
  required LocalKey key,
  required Widget child,
}) {
  return CustomTransitionPage<void>(
    key: key,
    transitionDuration: const Duration(milliseconds: 280),
    reverseTransitionDuration: const Duration(milliseconds: 220),
    transitionsBuilder: (context, animation, secondaryAnimation, child) {
      return FadeTransition(
        opacity: CurvedAnimation(parent: animation, curve: Curves.easeOutCubic),
        child: child,
      );
    },
    child: AppAmbientBackground(child: child),
  );
}

/// Central router configuration using GoRouter with module-based navigation.
/// Outer ShellRoute provides the drawer + search bar.
/// Inner StatefulShellRoutes provide per-module bottom nav.
final appRouterProvider = Provider<GoRouter>((ref) {
  // A pushed browse/detail page keeps the previous page alive for Back, while
  // its complete filter/instance URL must still be copyable and reloadable.
  GoRouter.optionURLReflectsImperativeAPIs = true;
  // Re-run redirects when auth state changes WITHOUT rebuilding the router.
  // Watching authProvider here would create a brand-new GoRouter on every auth
  // change (token refresh, profile reload, etc.), which resets navigation to
  // the initial route. A refreshListenable keeps the router instance stable.
  final authRefresh = ValueNotifier<int>(0);
  ref.onDispose(authRefresh.dispose);
  ref.listen(authProvider, (_, __) => authRefresh.value++);
  ref.listen(plexPendingProvider, (_, __) => authRefresh.value++);

  Future<bool> confirmSettingsExit(
      BuildContext context, GoRouterState state) async {
    final auth = ref.read(authProvider).valueOrNull;
    // An expired session or revoked role must still reach its safe destination.
    if (auth?.isAuthenticated != true ||
        (_isAdminOnlyRoute(state.uri.path) && auth?.user?.isAdmin != true)) {
      return true;
    }
    return ref.read(unsavedChangesProvider).confirmExit(context, state);
  }

  // Keep an in-memory return target while authentication (or the first-login
  // passkey offer) temporarily sends the user to /login. This deliberately
  // accepts only app-internal locations, so it cannot become an open redirect.
  String? pendingReturnTo;

  return GoRouter(
    navigatorKey: _rootNavigatorKey,
    initialLocation: '/dashboard/movies',
    refreshListenable: authRefresh,
    redirect: (context, state) {
      final auth = ref.read(authProvider).valueOrNull;
      final isAuthenticated = auth?.isAuthenticated ?? false;
      // Use the same visibility calculation with this exact auth snapshot.
      // A derived provider may still hold its previous value when the auth
      // listener synchronously asks GoRouter to rerun redirects.
      final discovery =
          DiscoveryAccess(auth?.user, auth?.connection, const InstanceState());
      final landing = discovery.landingRoute;
      final isAuthRoute = state.matchedLocation == '/login';
      final pendingPasskey = auth?.pendingPasskeyOffer ?? false;
      if (state.uri.path == '/plex/continue') return null;
      // Refresh keeps the previous value while native secure storage is read.
      // After completion/cancellation, that stale attempt must not redirect
      // the navigation back onto the approval screen.
      final pendingPlex = ref.read(plexPendingProvider);
      if (!pendingPlex.isLoading && pendingPlex.valueOrNull != null) {
        return '/plex/continue';
      }
      if (state.uri.path == '/oidc/return' || state.uri.path == '/oidc/start') {
        return null;
      }

      if (!isAuthenticated && !isAuthRoute) {
        if (_isInternalReturnLocation(state.uri)) {
          pendingReturnTo = state.uri.toString();
        }
        return '/login';
      }
      // During passkey offer, force user to /login (where the offer renders)
      if (isAuthenticated && pendingPasskey) {
        if (!isAuthRoute && _isInternalReturnLocation(state.uri)) {
          pendingReturnTo = state.uri.toString();
        }
        return isAuthRoute ? null : '/login';
      }
      if (isAuthenticated && isAuthRoute) {
        final destination = pendingReturnTo;
        pendingReturnTo = null;
        return destination ?? landing;
      }
      if (isAuthenticated &&
          (state.uri.path == '/dashboard' ||
              (state.uri.path.startsWith('/dashboard/') &&
                  !discovery.pages
                      .any((page) => page.route == state.uri.path)))) {
        return state.uri.path == landing ? null : landing;
      }
      final isAdmin = auth?.user?.isAdmin ?? false;
      final browseType = state.uri.pathSegments.length >= 2 &&
              state.uri.pathSegments.first == 'browse'
          ? state.uri.pathSegments[1]
          : null;
      if (isAuthenticated &&
          (auth?.connection?.instanceAssignments ?? false) &&
          const ['movie', 'tv', 'books', 'music'].contains(browseType) &&
          !discovery.isVisible(browseType == 'books' ? 'book' : browseType!)) {
        return landing;
      }
      if (isAuthenticated && !isAdmin && _isAdminOnlyRoute(state.uri.path)) {
        return landing;
      }
      if (isAuthenticated &&
          !isAdmin &&
          state.uri.path.startsWith('/downloads') &&
          auth?.connection?.downloadsActivity != true) {
        return landing;
      }
      // Requester book surfaces — the Books tab and the id-addressable book
      // and author details — require the books grant and degrade the same way
      // without it.
      final hasChaptarrGrant = auth?.connection?.services.chaptarr ?? false;
      final retiredBookLink =
          state.uri.queryParameters['source'] == 'openlibrary' ||
              (state.uri.queryParameters['source'] != 'chaptarr' &&
                  DiscoveryBook.validId(state.pathParameters['id'] ?? '') &&
                  state.extra is! ChaptarrBook);
      if (isAuthenticated &&
          !hasChaptarrGrant &&
          ((!isAdmin && _isWithinRoute(state.uri.path, '/dashboard/books')) ||
              (_isWithinRoute(state.uri.path, '/detail/book') &&
                  !retiredBookLink) ||
              _isWithinRoute(state.uri.path, '/detail/author') ||
              _isWithinRoute(state.uri.path, '/detail/series'))) {
        return landing;
      }
      // Requester music surfaces — the Music tab and the id-addressable album
      // and artist details — require the music grant and degrade the same way
      // without it.
      final hasLidarrGrant = auth?.connection?.services.lidarr ?? false;
      if (isAuthenticated &&
          !hasLidarrGrant &&
          ((!isAdmin && _isWithinRoute(state.uri.path, '/dashboard/music')) ||
              (!isAdmin && _isWithinRoute(state.uri.path, '/browse/music')) ||
              (!isAdmin && _isWithinRoute(state.uri.path, '/detail/album')) ||
              _isWithinRoute(state.uri.path, '/detail/artist'))) {
        return landing;
      }
      return null;
    },
    routes: [
      // Auth route (outside the shell)
      GoRoute(
        path: '/login',
        parentNavigatorKey: _rootNavigatorKey,
        pageBuilder: (context, state) => _fadeSurfacePage(
          key: state.pageKey,
          child: const AuthScreen(),
        ),
      ),

      GoRoute(
          path: '/plex/continue',
          builder: (_, state) => PlexContinueScreen(uri: state.uri)),
      GoRoute(
        path: '/oidc/return',
        builder: (_, state) => OIDCReturnScreen(uri: state.uri),
      ),
      GoRoute(
        path: '/oidc/start',
        builder: (_, state) => OIDCReturnScreen(uri: state.uri, start: true),
      ),

      // Module shell (provides drawer/sidebar + search bar, no bottom nav)
      ShellRoute(
        pageBuilder: (context, state, child) => _fadeSurfacePage(
          key: state.pageKey,
          child: AppShell(currentPath: state.uri.path, child: child),
        ),
        routes: [
          GoRoute(
            path: '/dashboard',
            builder: (_, __) => const EmptyDiscoverScreen(),
          ),
          // Dashboard module (Movies/TV tabs)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: DashboardShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/dashboard/movies',
                    builder: (_, __) => const DiscoverTabContent(
                        mediaType: 'movie', child: DashboardMoviesTab()),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/dashboard/tv',
                    builder: (_, __) => const DiscoverTabContent(
                        mediaType: 'tv', child: DashboardTvTab()),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/dashboard/releases',
                    builder: (_, __) => const DashboardReleasesTab(),
                  ),
                ],
              ),
              // Fixed branch identities survive server visibility changes
              // and the existing requester book/music grants.
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/dashboard/books',
                    builder: (_, __) => const DiscoverTabContent(
                        mediaType: 'book', child: DashboardBooksTab()),
                  ),
                ],
              ),
              // Music follows Books in the existing tab order.
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/dashboard/music',
                    builder: (_, __) => const DiscoverTabContent(
                        mediaType: 'music', child: DashboardMusicTab()),
                  ),
                ],
              ),
            ],
          ),

          // Radarr module (Library/Queue/History/Wanted/Calendar tabs)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: RadarrModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/radarr/library',
                    builder: (_, __) => const RadarrHomeScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/radarr/queue',
                    builder: (_, __) => const RadarrQueueScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/radarr/history',
                    builder: (_, __) => const RadarrHistoryScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/radarr/wanted',
                    builder: (_, __) => const RadarrWantedScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/radarr/calendar',
                    builder: (_, __) => const RadarrCalendarScreen(),
                  ),
                ],
              ),
            ],
          ),

          // Sonarr module (Library/Queue/History/Wanted/Calendar tabs)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: SonarrModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/sonarr/library',
                    builder: (_, __) => const SonarrHomeScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/sonarr/queue',
                    builder: (_, __) => const SonarrQueueScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/sonarr/history',
                    builder: (_, __) => const SonarrHistoryScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/sonarr/wanted',
                    builder: (_, __) => const SonarrWantedScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/sonarr/calendar',
                    builder: (_, __) => const SonarrCalendarScreen(),
                  ),
                ],
              ),
            ],
          ),

          // Chaptarr module (Library/Queue/History/Wanted tabs)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: ChaptarrModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/chaptarr/library',
                    builder: (_, __) => const ChaptarrHomeScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/chaptarr/queue',
                    builder: (_, __) => const ChaptarrQueueScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/chaptarr/history',
                    builder: (_, __) => const ChaptarrHistoryScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/chaptarr/wanted',
                    builder: (_, __) => const ChaptarrWantedScreen(),
                  ),
                ],
              ),
            ],
          ),

          // Lidarr module (Library/Queue/History/Wanted tabs)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: LidarrModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/lidarr/library',
                    builder: (_, __) => const LidarrHomeScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/lidarr/queue',
                    builder: (_, __) => const LidarrQueueScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/lidarr/history',
                    builder: (_, __) => const LidarrHistoryScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/lidarr/wanted',
                    builder: (_, __) => const LidarrWantedScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/lidarr/calendar',
                    builder: (_, __) => const LidarrCalendarScreen(),
                  ),
                ],
              ),
            ],
          ),

          // Downloads module (Queue/History tabs, admin only)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: DownloadsModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/downloads/queue',
                    builder: (_, __) => const DownloadsQueuePage(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/downloads/history',
                    builder: (_, __) => const DownloadsHistoryScreen(),
                  ),
                ],
              ),
            ],
          ),

          // Monitoring module (Tautulli or Tracearr; Activity/History/Stats
          // tabs, admin only)
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: MonitoringModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/monitoring/activity',
                    builder: (_, __) => const MonitoringActivityScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/monitoring/history',
                    builder: (_, __) => const MonitoringHistoryScreen(),
                  ),
                ],
              ),
              StatefulShellBranch(
                routes: [
                  GoRoute(
                    path: '/monitoring/stats',
                    builder: (_, __) => const MonitoringStatsScreen(),
                  ),
                ],
              ),
            ],
          ),
          StatefulShellRoute.indexedStack(
            pageBuilder: (context, state, navigationShell) => _fadeSurfacePage(
              key: state.pageKey,
              child: TdarrModuleShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: (index) => navigationShell.goBranch(index),
                child: navigationShell,
              ),
            ),
            branches: [
              StatefulShellBranch(routes: [
                GoRoute(
                    path: '/tdarr/activity',
                    builder: (_, __) => const TdarrScreen(activity: true))
              ]),
              StatefulShellBranch(routes: [
                GoRoute(
                    path: '/tdarr/libraries',
                    builder: (_, __) => const TdarrScreen(activity: false))
              ]),
            ],
          ),
          // Authenticated secondary routes stay inside the same shell. On
          // desktop this preserves the command sidebar through details,
          // settings, approvals, and issue work; compact layouts still use
          // each screen's own back affordance.
          GoRoute(
            path: '/assistant',
            builder: (_, __) =>
                const AppAmbientBackground(child: AiChatScreen()),
          ),
          // Open to every account: which services work right now.
          GoRoute(
            path: '/status',
            builder: (_, __) =>
                const AppAmbientBackground(child: ServerStatusScreen()),
          ),
          // A feed as a full grid: the "See all" behind every discovery
          // row and the Browse page. Everything it needs is in the URL, so
          // web deep links and pushes are the same thing.
          GoRoute(
            path: '/browse/books/:feed',
            builder: (_, state) {
              final query = BookBrowseQuery.tryParse(state.uri);
              return AppAmbientBackground(
                  child: query == null
                      ? const _InvalidRouteScreen(
                          message: 'This book browse link is invalid.')
                      : BookBrowseScreen(query: query));
            },
          ),
          GoRoute(
            path: '/browse/:type/:feed',
            redirect: (_, state) => state.pathParameters['type'] == 'music'
                ? (MusicBrowseQuery.tryParse(state.uri) == null
                    ? '/dashboard/music'
                    : null)
                : BrowseQuery.tryParse(state.uri) == null
                    ? (state.pathParameters['type'] == 'tv'
                        ? '/dashboard/tv'
                        : '/dashboard/movies')
                    : null,
            builder: (_, state) {
              if (state.pathParameters['type'] == 'music') {
                return AppAmbientBackground(
                  child: MusicBrowseScreen(
                      query: MusicBrowseQuery.tryParse(state.uri)!),
                );
              }
              final query = BrowseQuery.tryParse(state.uri);
              if (query == null) {
                return const AppAmbientBackground(
                  child: _InvalidRouteScreen(
                    message: 'This browse link is invalid.',
                  ),
                );
              }
              return AppAmbientBackground(
                child: BrowseGridScreen(query: query),
              );
            },
          ),
          GoRoute(
            path: '/detail/tv-library/:seriesId',
            builder: (_, state) {
              final id = int.tryParse(state.pathParameters['seriesId'] ?? '');
              final instance = state.uri.queryParameters['instance_id']?.trim();
              if (id == null ||
                  id <= 0 ||
                  instance == null ||
                  instance.isEmpty) {
                return const _InvalidRouteScreen(
                    message: 'This TV library link is invalid.');
              }
              return AppAmbientBackground(
                  child: TVLibraryDetailScreen(
                      seriesId: id, instanceId: instance));
            },
          ),
          GoRoute(
            path: '/detail/:type/:id',
            redirect: (_, state) => _mediaDetailRedirect(state),
            builder: (context, state) =>
                AppAmbientBackground(child: _mediaDetailChild(state)),
          ),
          GoRoute(
            path: '/settings',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: SettingsScreen(highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/ai',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: AiAccessScreen(highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/apple-tvs',
            builder: (_, __) =>
                const AppAmbientBackground(child: AppleTVsScreen()),
          ),
          GoRoute(
            path: '/settings/video-apps',
            builder: (context, state) =>
                const AppAmbientBackground(child: VideoAppsScreen()),
          ),
          GoRoute(
            path: '/settings/listening-apps',
            builder: (_, __) =>
                const AppAmbientBackground(child: ListeningAppsScreen()),
          ),
          GoRoute(
            path: '/settings/chatgpt',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: CodexConnectionScreen()),
          ),
          GoRoute(
            path: '/settings/credentials/chatgpt',
            onExit: confirmSettingsExit,
            builder: (_, __) => const AppAmbientBackground(
              child: CodexConnectionScreen(
                scope: CodexOAuthScope.adminShared,
              ),
            ),
          ),
          GoRoute(
            path: '/settings/grok',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: GrokConnectionScreen()),
          ),
          GoRoute(
            path: '/settings/credentials/grok',
            onExit: confirmSettingsExit,
            builder: (_, __) => const AppAmbientBackground(
              child: GrokConnectionScreen(
                scope: GrokOAuthScope.adminShared,
              ),
            ),
          ),
          GoRoute(
            path: '/settings/credentials',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: CredentialsScreen(highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/ai-tools',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: AiToolsScreen(highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/change-history',
            onExit: confirmSettingsExit,
            builder: (_, __) => const AppAmbientBackground(
              child: ConfigChangeHistoryScreen(),
            ),
          ),
          GoRoute(
            path: '/settings/profile-approvals',
            onExit: confirmSettingsExit,
            builder: (_, __) => const AppAmbientBackground(
              child: ProfileProposalsScreen(),
            ),
          ),
          GoRoute(
            path: '/settings/change-history/:id',
            onExit: confirmSettingsExit,
            redirect: (_, state) => _positiveIntParameter(state, 'id') == null
                ? '/settings/change-history'
                : null,
            builder: (context, state) {
              final id = _positiveIntParameter(state, 'id');
              if (id == null) {
                return const AppAmbientBackground(
                  child: _InvalidRouteScreen(
                    message: 'This change-history link is invalid.',
                  ),
                );
              }
              return AppAmbientBackground(
                child: ConfigChangeDetailScreen(changeId: id),
              );
            },
          ),
          GoRoute(
            path: '/settings/users',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: UsersScreen()),
          ),
          GoRoute(
            path: '/settings/users/import',
            builder: (_, state) => AppAmbientBackground(
              child: MediaUserImportScreen(
                instanceId: state.uri.queryParameters['instanceId'],
              ),
            ),
          ),
          GoRoute(
            path: '/settings/users/:userId/access',
            redirect: (_, state) =>
                _positiveIntParameter(state, 'userId') == null
                    ? '/settings/users'
                    : null,
            builder: (_, state) => AppAmbientBackground(
              child:
                  UsersScreen(userId: _positiveIntParameter(state, 'userId')),
            ),
          ),
          GoRoute(
            path: '/settings/users/:userId/request-settings',
            onExit: confirmSettingsExit,
            redirect: (_, state) =>
                _positiveIntParameter(state, 'userId') == null
                    ? '/settings/users'
                    : null,
            builder: (context, state) {
              final userId = _positiveIntParameter(state, 'userId');
              if (userId == null) {
                return const AppAmbientBackground(
                  child: _InvalidRouteScreen(
                    message: 'This user settings link is invalid.',
                  ),
                );
              }
              final username = state.extra as String? ?? '';
              return AppAmbientBackground(
                child: UserRequestSettingsScreen(
                  key: ValueKey(state.uri.path),
                  userId: userId,
                  username: username,
                  targetIsAdmin: state.uri.queryParameters['admin'] == '1',
                ),
              );
            },
          ),
          GoRoute(
            path: '/approvals',
            builder: (_, __) =>
                const AppAmbientBackground(child: PendingRequestsScreen()),
          ),
          GoRoute(
            path: '/approvals/history',
            builder: (_, __) =>
                const AppAmbientBackground(child: RequestHistoryScreen()),
          ),
          GoRoute(
            path: '/issues',
            builder: (_, __) =>
                const AppAmbientBackground(child: IssuesListScreen()),
          ),
          GoRoute(
            path: '/issues/:id',
            builder: (context, state) {
              final id = int.tryParse(state.pathParameters['id'] ?? '') ?? 0;
              return AppAmbientBackground(
                  child: IssueThreadScreen(issueId: id));
            },
          ),
          GoRoute(
            path: '/agent-actions',
            builder: (_, __) =>
                const AppAmbientBackground(child: PendingAgentActionsScreen()),
          ),
          GoRoute(
            path: '/agent-runs/:id',
            builder: (context, state) {
              final id = int.tryParse(state.pathParameters['id'] ?? '') ?? 0;
              return AppAmbientBackground(child: AgentRunScreen(runId: id));
            },
          ),
          GoRoute(
            path: '/settings/ai-remediation',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: AiRemediationSettingsScreen(
                    highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/agent-approval-rules',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: AgentApprovalRulesScreen()),
          ),
          GoRoute(
            path: '/settings/request-allowance',
            builder: (_, __) =>
                const AppAmbientBackground(child: RequestAllowanceScreen()),
          ),
          GoRoute(
            path: '/settings/request-settings',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child:
                    RequestSettingsScreen(highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/tv-matches',
            builder: (_, __) =>
                const AppAmbientBackground(child: TVMatchesScreen()),
          ),
          GoRoute(
            path: '/settings/tv-matches/:tmdbId',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: TVMatchEditorScreen(
                    tmdbId:
                        int.tryParse(state.pathParameters['tmdbId'] ?? '') ?? 0,
                    instanceId: state.uri.queryParameters['instance_id'])),
          ),
          GoRoute(
            path: '/settings/discord-notifications',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: DiscordPreferencesScreen()),
          ),
          GoRoute(
            path: '/settings/discord-notifications/server',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: DiscordNotificationsScreen()),
          ),
          GoRoute(
            path: '/settings/telegram-notifications',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: TelegramNotificationsScreen()),
          ),
          GoRoute(
            path: '/settings/webhook-notifications',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: WebhookNotificationsScreen()),
          ),
          GoRoute(
            path: '/settings/seerr-api',
            builder: (_, __) =>
                const AppAmbientBackground(child: SeerrApiScreen()),
          ),
          GoRoute(
            path: '/settings/discovery',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: DiscoverySettingsScreen(
                    highlightId: _highlightParam(state))),
          ),
          GoRoute(
              path: '/settings/plex-auth',
              onExit: confirmSettingsExit,
              builder: (_, state) => const PlexAuthSettingsScreen()),
          GoRoute(
            path: '/settings/oidc',
            onExit: confirmSettingsExit,
            builder: (_, state) =>
                OIDCSettingsScreen(key: ValueKey(state.uri.path)),
          ),
          GoRoute(
            path: '/settings/sso-account',
            onExit: confirmSettingsExit,
            builder: (_, state) => OIDCAccountScreen(key: ValueKey(state.uri)),
          ),
          GoRoute(
            path: '/settings/users/:userId/sso',
            onExit: confirmSettingsExit,
            redirect: (_, state) =>
                _positiveIntParameter(state, 'userId') == null
                    ? '/settings/users'
                    : null,
            builder: (_, state) => OIDCAccountScreen(
                userId: _positiveIntParameter(state, 'userId')),
          ),
          GoRoute(
            path: '/settings/devices',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: DevicesScreen()),
          ),
          // Plex lives in the instance editor now; the old Plex Invites
          // address opens a new Plex instance so shared links keep working.
          GoRoute(
            path: '/settings/plex',
            onExit: confirmSettingsExit,
            builder: (_, __) => const AppAmbientBackground(
                child: InstanceEditScreen(initialServiceType: 'plex')),
          ),
          GoRoute(
            path: '/settings/push-notifications/server',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: ServerPushNotificationsScreen(
                    highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/push-notifications',
            onExit: confirmSettingsExit,
            builder: (_, state) => AppAmbientBackground(
                child: PushNotificationsScreen(
                    highlightId: _highlightParam(state))),
          ),
          GoRoute(
            path: '/settings/passkeys',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: PasskeyManagementScreen()),
          ),
          GoRoute(
            path: '/settings/passkeys/new',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: PasskeyCreateScreen()),
          ),
          GoRoute(
            path: '/settings/password',
            onExit: confirmSettingsExit,
            builder: (_, __) =>
                const AppAmbientBackground(child: SetPasswordScreen()),
          ),
          GoRoute(
            path: '/settings/instance/new',
            onExit: confirmSettingsExit,
            builder: (context, state) {
              // The setup checklist names the service type (or, for the
              // download-client category, a selection prompt) when it sends
              // an admin here; the generic Add Instance button sends none
              // and keeps the Radarr default.
              final extra = state.extra as Map<String, dynamic>?;
              return AppAmbientBackground(
                child: InstanceEditScreen(
                  key: ValueKey(state.uri.path),
                  initialServiceType: extra?['service_type'] as String?,
                  refreshConfigAfterReturn:
                      extra?['refresh_config_after_return'] == true,
                  serviceTypePrompt: extra?['service_type_prompt'] as String?,
                ),
              );
            },
          ),
          GoRoute(
            path: '/settings/instance/:id',
            onExit: confirmSettingsExit,
            builder: (context, state) {
              final extra = state.extra as Map<String, dynamic>?;
              return AppAmbientBackground(
                child: InstanceEditScreen(
                  key: ValueKey(state.uri.path),
                  instanceId: state.pathParameters['id'],
                  initialServiceType: extra?['service_type'] as String?,
                  initialName: extra?['name'] as String?,
                  initialUrl: extra?['url'] as String?,
                  initialApiKey: extra?['api_key'] as String?,
                  initialUsername: extra?['username'] as String?,
                  initialIsDefault: extra?['is_default'] as bool? ?? false,
                ),
              );
            },
          ),
          GoRoute(
            path: '/setup',
            builder: (_, __) =>
                const AppAmbientBackground(child: SetupWizardScreen()),
          ),
          // The old static Plex guide is the media-server guide now.
          GoRoute(
            path: '/plex-guide',
            redirect: (_, __) => '/media-servers',
          ),
          // The Tautulli-only module became the provider-neutral Monitoring
          // module; old bookmarks land on the same tab.
          GoRoute(
            path: '/tautulli/:tab',
            redirect: (_, state) {
              const tabs = {'activity', 'history', 'stats'};
              final tab = state.pathParameters['tab'];
              return '/monitoring/${tabs.contains(tab) ? tab : 'activity'}';
            },
          ),
          GoRoute(
            path: '/media-servers',
            builder: (_, __) =>
                const AppAmbientBackground(child: MediaAccessGuide()),
          ),
        ],
      ),
    ],
  );
});

/// The settings-search anchor requested via `?highlight=<anchorId>`, passed
/// through to screens that support scroll-to-and-flash on arrival.
String? _highlightParam(GoRouterState state) =>
    state.uri.queryParameters['highlight'];

bool _isInternalReturnLocation(Uri uri) {
  return !uri.hasScheme &&
      !uri.hasAuthority &&
      uri.path.startsWith('/') &&
      !uri.path.startsWith('//') &&
      uri.path != '/login';
}

bool _isWithinRoute(String path, String route) =>
    path == route || path.startsWith('$route/');

/// Every route whose UI is explicitly admin-only. Issue threads are omitted:
/// reporters must be able to follow a notification back to their own thread,
/// while the aggregate `/issues` queue remains an admin surface.
bool _isAdminOnlyRoute(String path) {
  const adminRoots = [
    '/radarr',
    '/sonarr',
    '/chaptarr',
    '/lidarr',
    '/downloads/history',
    '/monitoring',
    '/tdarr',
    '/approvals',
    '/agent-actions',
    '/agent-runs',
    '/setup',
    '/settings/credentials',
    '/settings/ai-tools',
    '/settings/change-history',
    '/settings/profile-approvals',
    '/settings/users',
    '/settings/oidc',
    '/settings/plex-auth',
    '/settings/ai-remediation',
    '/settings/agent-approval-rules',
    '/settings/request-settings',
    '/settings/tv-matches',
    '/settings/discord-notifications/server',
    '/settings/telegram-notifications',
    '/settings/webhook-notifications',
    '/settings/seerr-api',
    '/settings/push-notifications/server',
    '/settings/devices',
    '/settings/apple-tvs',
    '/settings/plex',
    '/settings/instance',
  ];

  // '/issues' is deliberately NOT admin-gated any more: for non-admins the
  // same route is the reporter inbox ("My reports"), scoped server-side.
  return adminRoots.any((route) => _isWithinRoute(path, route));
}

int? _positiveIntParameter(GoRouterState state, String name) {
  final value = int.tryParse(state.pathParameters[name] ?? '');
  return value != null && value > 0 ? value : null;
}

/// The `/detail/:type/:id` route body. Books are addressed by their (string)
/// Chaptarr foreignBookId — the identity request rows store and decision push
/// payloads carry — not a TMDB id; authors by their foreignAuthorId.
Widget _mediaDetailChild(GoRouterState state) {
  final type = state.pathParameters['type']!;
  if (type == 'series') {
    // A series has no id in the library — Chaptarr stores no series record a
    // library-wide read can reach — so its name is the identity, and a blank
    // one addresses nothing.
    final name = state.pathParameters['id']?.trim() ?? '';
    if (name.isEmpty) {
      return const _InvalidRouteScreen(
        message: 'This series link is invalid.',
      );
    }
    return RequesterSeriesDetailScreen(
      seriesName: name,
      instanceId: state.uri.queryParameters['instance_id'],
    );
  }
  if (type == 'author') {
    final foreignId = state.pathParameters['id']?.trim() ?? '';
    if (foreignId.isEmpty) {
      return const _InvalidRouteScreen(
        message: 'This author link is invalid.',
      );
    }
    return RequesterAuthorDetailScreen(
      foreignAuthorId: foreignId,
      nameHint: state.uri.queryParameters['name'],
      instanceId: state.uri.queryParameters['instance_id'],
    );
  }
  if (type == 'artist') {
    final foreignId = state.pathParameters['id']?.trim() ?? '';
    if (foreignId.isEmpty) {
      return const _InvalidRouteScreen(
        message: 'This artist link is invalid.',
      );
    }
    return RequesterArtistDetailScreen(
      foreignArtistId: foreignId,
      initialArtist:
          state.extra is MusicArtist ? state.extra as MusicArtist : null,
      searchTerm: state.uri.queryParameters['q'],
      nameHint: state.uri.queryParameters['name'],
      instanceId: state.uri.queryParameters['instance_id'],
    );
  }
  if (type == 'album') {
    final foreignId = state.pathParameters['id']?.trim() ?? '';
    if (foreignId.isEmpty) {
      return const _InvalidRouteScreen(
        message: 'This album link is invalid.',
      );
    }
    return RequesterAlbumDetailScreen(
      foreignId: foreignId,
      titleHint: state.uri.queryParameters['title'],
      searchTerm: state.uri.queryParameters['q'],
      instanceId: state.uri.queryParameters['instance_id'],
      initialAlbum:
          state.extra is LidarrAlbum ? state.extra! as LidarrAlbum : null,
      discoveryAlbum:
          state.extra is MusicAlbum ? state.extra! as MusicAlbum : null,
    );
  }
  if (type == 'book') {
    final foreignId = state.pathParameters['id']?.trim() ?? '';
    if (foreignId.isEmpty) {
      return const _InvalidRouteScreen(
        message: 'This book link is invalid.',
      );
    }
    return RequesterBookDetailScreen(
      foreignId: foreignId,
      discoveryBook:
          state.extra is DiscoveryBook ? state.extra! as DiscoveryBook : null,
      discovery: state.uri.queryParameters['source'] == 'openlibrary' ||
          (state.uri.queryParameters['source'] != 'chaptarr' &&
              DiscoveryBook.validId(foreignId) &&
              state.extra is! ChaptarrBook),
      titleHint: state.uri.queryParameters['title'],
      searchTerm: state.uri.queryParameters['q'],
      instanceId: state.uri.queryParameters['instance_id'],
      initialBook:
          state.extra is ChaptarrBook ? state.extra! as ChaptarrBook : null,
    );
  }
  final id = _positiveIntParameter(state, 'id');
  if (id == null) {
    return const _InvalidRouteScreen(
      message: 'This media link is invalid.',
    );
  }
  final mediaType = type == 'tv' ? MediaType.tv : MediaType.movie;
  return MediaDetailScreen(
    key: ValueKey((mediaType, id, state.uri.queryParameters['instance_id'])),
    id: id,
    mediaType: mediaType,
    instanceId: state.uri.queryParameters['instance_id'],
  );
}

bool _hasValidMediaDetailParameters(GoRouterState state) {
  final type = state.pathParameters['type'];
  return (type == 'movie' || type == 'tv') &&
      _positiveIntParameter(state, 'id') != null;
}

/// Route-level guard for `/detail/:type/:id`. Books, authors, albums and
/// artists use a string foreign id and a series uses its name, so the only
/// malformed shape is a blank id — degrade to that media's own tab. Movie/TV
/// keep positive-TMDB-id validation and return to their own dashboard tab.
String? _mediaDetailRedirect(GoRouterState state) {
  final type = state.pathParameters['type'];
  if (type == 'book' || type == 'author' || type == 'series') {
    final id = state.pathParameters['id']?.trim() ?? '';
    return id.isEmpty ? '/dashboard/books' : null;
  }
  if (type == 'album' || type == 'artist') {
    final id = state.pathParameters['id']?.trim() ?? '';
    return id.isEmpty ? '/dashboard/music' : null;
  }
  return _hasValidMediaDetailParameters(state)
      ? null
      : type == 'tv'
          ? '/dashboard/tv'
          : '/dashboard/movies';
}

/// Defensive fallback for a malformed parameter if a future router version
/// invokes a builder before its route-level redirect has settled.
class _InvalidRouteScreen extends StatelessWidget {
  final String message;

  const _InvalidRouteScreen({required this.message});

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(),
      body: Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(message, textAlign: TextAlign.center),
        ),
      ),
    );
  }
}
