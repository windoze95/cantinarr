import '../../media_availability/ui/follow_seasons_dialog.dart';
import '../../media_availability/ui/media_availability_panel.dart';
import 'package:intl/intl.dart';
import 'package:cantinarr/features/discover/ui/browse_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import '../../apple_tv/ui/apple_tv_open_button.dart';
import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:url_launcher/url_launcher.dart';
import '../../../navigation/back_destination.dart';
import '../../discover/logic/discovery_access.dart';
import '../../discover/ui/catalog_setup_button.dart';
import '../../../core/config/app_config.dart';
import '../../../core/layout/adaptive.dart';
import '../../../core/network/backend_client.dart';
import '../../../core/providers/instance_provider.dart';
import '../../../core/providers/library_refresh_provider.dart';
import '../../../core/providers/realtime_provider.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/app_panel.dart';
import '../../../core/widgets/app_sheet.dart';
import '../../../core/widgets/cached_image.dart';
import '../../../core/widgets/horizontal_item_row.dart';
import '../../../core/widgets/media_card.dart';
import '../../../core/widgets/phone_apps_sheet.dart';
import '../../../core/widgets/section_header.dart';
import '../../../core/widgets/see_all_button.dart';
import '../../../navigation/ambient_page_route.dart';
import '../../auth/logic/auth_provider.dart';
import '../../discover/data/tmdb_models.dart';
import '../../discover/data/discover_api_service.dart';
import '../../discover/logic/browse_query.dart';
import '../../issues/logic/issues_provider.dart';
import '../../issues/data/issue_models.dart';
import '../../issues/ui/report_problem_sheet.dart';
import '../../media_access/data/media_access_service.dart';
import '../../media_access/logic/media_app_launcher.dart';
import '../../media_access/data/video_apps.dart';
import '../../media_access/logic/video_apps_provider.dart';
import '../../media_download/data/media_download_models.dart';
import '../../media_download/ui/media_download_button.dart';
import '../../person/ui/person_detail_sheet.dart';
import '../../radarr/data/radarr_api_service.dart';
import '../../radarr/data/radarr_models.dart';
import '../../radarr/ui/radarr_movie_detail_screen.dart';
import '../../request/data/request_service.dart';
import '../../request/data/tv_match_service.dart';
import '../../request/logic/request_provider.dart';
import '../../request/ui/request_button.dart';
import '../../request/ui/request_options_sheet.dart';
import '../../request/ui/request_library_picker.dart';
import '../../request/ui/request_status_sheet.dart';
import '../../sonarr/data/sonarr_api_service.dart';
import '../../sonarr/data/sonarr_models.dart';
import '../../sonarr/ui/sonarr_series_detail_screen.dart';
import '../logic/arr_deep_link.dart';
import '../data/tv_library_service.dart';
import '../logic/media_detail_provider.dart';
import '../logic/title_links.dart';
import '../logic/release_schedule.dart';
import '../logic/release_window.dart';
import '../logic/title_facts.dart';
import '../logic/tv_schedule.dart';
import 'cast_crew_sheet.dart';
import 'media_hero.dart';
import 'season_table.dart';

/// Full detail screen for a movie or TV show.
class MediaDetailScreen extends ConsumerStatefulWidget {
  final int id;
  final MediaType mediaType;
  final String? instanceId;
  final TVLibraryService? librarySeries;

  const MediaDetailScreen({
    super.key,
    required this.id,
    required this.mediaType,
    this.instanceId,
    this.librarySeries,
  });

  @override
  ConsumerState<MediaDetailScreen> createState() => _MediaDetailScreenState();
}

sealed class _TVProblemChoice {
  const _TVProblemChoice();
}

class _CorrectTVMatchChoice extends _TVProblemChoice {
  const _CorrectTVMatchChoice();
}

class _ViewTVReportChoice extends _TVProblemChoice {
  final int reportId;
  const _ViewTVReportChoice(this.reportId);
}

class _ReportTVScopeChoice extends _TVProblemChoice {
  final ReportScope scope;
  const _ReportTVScopeChoice(this.scope);
}

class _MediaDetailScreenState extends ConsumerState<MediaDetailScreen>
    with WidgetsBindingObserver {
  /// Opens a browse grid anchored on this title or on one of its genres.
  void _browse(
    BrowseFeed feed, {
    required String title,
    BrowseFilters filters = BrowseFilters.none,
  }) =>
      context.push(
        BrowseQuery(
          type: widget.mediaType,
          feed: feed,
          id: feed.needsId ? widget.id : null,
          title: title,
          filters: filters,
        ).toLocation(),
      );

  late final MediaDetailNotifier _detailNotifier;
  late final RequestNotifier _requestNotifier;
  TVLibraryService? get _librarySeries => widget.librarySeries;

  /// Anchors the "Seasons" section so "Request More" can scroll the user to the
  /// per-season picker.
  final GlobalKey _seasonsKey = GlobalKey();
  RequestOptionsResult? _lastRequestOptions;
  int _requestContextVersion = 0;
  int _optionsReadVersion = 0;
  bool _openingRequest = false;

  /// The request option set the server allows this user (season/quality
  /// choice). Loaded once for TV so the season picker can hide its request
  /// affordances when the user may not choose seasons — the server ignores an
  /// explicit season list from such users, so offering the picker would be a
  /// silent no-op.
  RequestOptions? _requestOptions;

  /// For admins, a resolved deep link into the backing *arr (Radarr for movies,
  /// Sonarr for TV) when this title actually exists there. Null while loading,
  /// for non-admins, or when the title has no destination in the arr yet — the
  /// "Open in …" affordance is shown only when this is non-null.
  ArrDeepLink? _arrLink;

  /// Exact live files exposed as requester downloads. These are resolved from
  /// the active arr instead of inferred from request status, since admins may
  /// change or replace files directly in Radarr/Sonarr at any time.
  RadarrMovieFile? _downloadMovieFile;
  List<SonarrEpisode> _downloadEpisodes = const [];
  Map<int, int> _downloadSourceSeasons = const {};
  Timer? _tvDeliveryPoll;
  String? _resolvedMatchKey;
  String? _downloadInstanceId;
  int _arrResolveGeneration = 0;

  /// Where this title can be watched on the user's media servers, as they
  /// answered just now; empty until the title is there to watch (available
  /// or partial) and a server has answered.
  List<WatchLink> _watchLinks = const [];
  Map<WatchLink, int> _watchSourceIds = const {};
  int _watchGeneration = 0;
  RequestStatus? _watchedStatus;

  /// The library this screen currently reads and requests against; null means
  /// the user's default. Notification destinations initialize this before any
  /// library reads, even when that library is no longer accessible.
  String? _selectedLibraryId;

  String get _serviceType =>
      widget.mediaType == MediaType.movie ? 'radarr' : 'sonarr';
  bool get _needsSetup {
    if (_selectedLibraryId != null) return false;
    final access = ref.read(discoveryAccessProvider);
    return access.isAdmin && access.activeId(_serviceType) == null;
  }

  void _checkStatus() {
    if (!_needsSetup && !_missingSelectedLibrary)
      _requestNotifier.checkStatus();
  }

  void _loadRequestState() {
    if (_needsSetup || _missingSelectedLibrary) return;
    _checkStatus();
    if (widget.mediaType == MediaType.tv) {
      final library = _effectiveLibraryId;
      final version = ++_optionsReadVersion;
      _requestNotifier.fetchOptions(libraryId: library).then((opts) {
        if (mounted && version == _optionsReadVersion && library == _effectiveLibraryId) {
          setState(() => _requestOptions = opts);
        }
      });
    }
  }

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    final initialInstance = widget.instanceId?.trim();
    _selectedLibraryId = initialInstance == null || initialInstance.isEmpty
        ? null
        : initialInstance;
    final api = ref.read(discoverServiceProvider);
    _detailNotifier = MediaDetailNotifier(
      api: api,
      id: widget.id,
      mediaType: widget.mediaType,
      libraryLoader: _librarySeries == null
          ? null
          : () async =>
              (_librarySeries!.current ?? await _librarySeries!.load()).detail!,
    );
    final backendDio = ref.read(backendClientProvider);
    _requestNotifier = RequestNotifier(
      service: _librarySeries ?? RequestService(backendDio: backendDio),
      tmdbId: widget.id,
      mediaType: widget.mediaType,
    )..instanceId = _selectedLibraryId;

    // Resolve the arr deep link once the TMDB detail is in — Sonarr matching
    // needs the show's TVDB id, which only lands after the detail loads. The
    // watch links need the same detail (year, title, TVDB id) and the request
    // status, so they resolve on whichever lands last.
    _detailNotifier.load().then((_) {
      if (!mounted) return;
      _resolveArrLink();
      _resolveWatchLinks();
    });
    _requestNotifier.addListener(_onRequestStateChanged);
    _loadRequestState();
    if (widget.mediaType == MediaType.tv) {
      _tvDeliveryPoll = Timer.periodic(const Duration(seconds: 15), (_) {
        final state = _requestNotifier.state;
        if (mounted &&
            state.deliveryMessages.isNotEmpty &&
            !state.isCheckingStatus &&
            !state.isRequesting) {
          _checkStatus();
        }
      });
    }
    _loadMyOpenReport();
  }

  @override
  void dispose() {
    _tvDeliveryPoll?.cancel();
    WidgetsBinding.instance.removeObserver(this);
    _requestNotifier.removeListener(_onRequestStateChanged);
    _detailNotifier.dispose();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      _resolveWatchLinks();
      if (widget.mediaType == MediaType.tv) _checkStatus();
    }
  }

  /// Re-asks the media servers when the request status moves, and only then:
  /// the notifier also fires for option loads and request writes, which
  /// change nothing about where the title can be watched.
  void _onRequestStateChanged() {
    final library = _librarySeries?.current;
    if (library?.detail != null && !_requestNotifier.state.isCheckingStatus) {
      _detailNotifier.state = MediaDetailState(tvDetail: library!.detail);
    }
    if (_requestNotifier.state.displayStatus != _watchedStatus)
      _resolveWatchLinks();
    if (widget.mediaType == MediaType.tv) {
      final state = _requestNotifier.state;
      final key =
          '${library?.revision ?? state.match?.revision}:${state.match?.seriesId}:${state.hasStatus}';
      if (key != _resolvedMatchKey) {
        _resolvedMatchKey = key;
        _resolveArrLink();
        if (library != null) _resolveWatchLinks();
      }
    }
  }

  /// Whether the user may pick specific seasons. Defaults to true (the
  /// server's out-of-the-box global setting) until the options load.
  bool get _canChooseSeasons =>
      !_needsSetup && (_requestOptions?.canChooseSeason ?? true);

  bool get _librarySeasonsNeedAttention =>
      _librarySeries != null &&
      _requestNotifier.state.seasons.any((s) => s.hasRequestIssue);

  bool get _canRequestLibrarySeasons =>
      _librarySeries == null ||
      _requestNotifier.state.seasons.any((s) => s.isRequestable);

  /// Libraries available for browsing, including all instances for admins.
  List<LibraryChoice> get _libraryChoices {
    final connection = ref.read(authProvider).valueOrNull?.connection;
    if (connection == null) return const [];
    return connection.instances
        .where((i) =>
            i.serviceType == _serviceType &&
            (_librarySeries == null || i.id == _librarySeries!.libraryId))
        .map((i) => LibraryChoice(id: i.id, name: i.name))
        .toList();
  }

  List<LibraryChoice> get _requestLibraryChoices {
    final connection = ref.read(authProvider).valueOrNull?.connection;
    return requestLibraries(connection, _serviceType)
        .where(
            (i) => _librarySeries == null || i.id == _librarySeries!.libraryId)
        .toList();
  }

  bool get _confirmBoundLibrary =>
      _librarySeries != null &&
      requestLibraries(ref.read(authProvider).valueOrNull?.connection, 'sonarr')
              .length >
          1;

  String? get _boundLibraryNote => _librarySeries == null
      ? null
      : context.l10n
          .browseTheseSeasonsBelongToThisLibraryOpenTheShowInDiscoverToRequestAnotherLibrary;

  /// The connection's default library for this media type.
  String? get _defaultLibraryId {
    final connection = ref.read(authProvider).valueOrNull?.connection;
    return widget.mediaType == MediaType.movie
        ? connection?.defaultRadarrInstance?.id
        : connection?.defaultSonarrInstance?.id;
  }

  /// The library id the screen is effectively reading: the explicit selection,
  /// else the connection's default for this media type.
  String? get _effectiveLibraryId => _selectedLibraryId ?? _defaultLibraryId;

  bool get _missingSelectedLibrary =>
      _selectedLibraryId != null &&
      !(ref.read(authProvider).valueOrNull?.connection?.instances.any(
              (library) =>
                  library.id == _selectedLibraryId &&
                  library.serviceType == _serviceType) ??
          false);

  bool get _libraryUnavailable =>
      _missingSelectedLibrary || _requestNotifier.state.libraryUnavailable;

  /// Switches every read and write on this screen to [libraryId] and
  /// refreshes what depends on it.
  void _selectLibrary(String? libraryId) {
    if (_selectedLibraryId == libraryId) return;
    _requestContextVersion++;
    setState(() {
      _selectedLibraryId = libraryId;
      _requestOptions = null;
      _lastRequestOptions = null;
    });
    _requestNotifier.instanceId = libraryId;
    _loadRequestState();
    _resolveArrLink();
    _loadMyOpenReport();
  }

  @override
  Widget build(BuildContext context) {
    ref.listen(discoverServiceProvider, (_, next) {
      // The native-library wrapper reloads its verified detail and remounts
      // this body for a metadata change.
      if (_librarySeries != null) return;
      _detailNotifier.updateApi(next).then((_) {
        if (!mounted) return;
        _resolveArrLink();
        _resolveWatchLinks();
      });
    });
    // Reporting binds to the currently active arr, so an instance switch must
    // rebuild the affordance and capture the new concrete instance id.
    ref.watch(instanceProvider);
    ref.watch(discoveryAccessProvider);
    ref.watch(authProvider);
    ref.watch(tvMatchesAllowedProvider);
    ref.listen(
        discoveryAccessProvider.select(
            (access) => access.activeId(_serviceType)), (previous, next) {
      if (previous == null && next != null) _loadRequestState();
      if (previous != next) _loadMyOpenReport();
      if (next == null && _needsSetup)
        _requestNotifier.state = const RequestState();
    });
    ref.listen(libraryChangedEventsProvider, (_, next) {
      if (next.valueOrNull?.type == 'media_availability_changed') {
        _checkStatus();
        _resolveWatchLinks();
      }
    });
    // Live-update the request button when an approval decision for THIS title
    // arrives over the socket (complements the global toast).
    ref.listen(requestDecisionEventsProvider, (_, next) {
      final event = next.valueOrNull;
      if (event == null) return;
      final tmdb = (event.data['tmdb_id'] as num?)?.toInt();
      if ((tmdb == widget.id ||
              (_librarySeries?.current?.matches.any((m) => m.tmdbId == tmdb) ??
                  false)) &&
          event.data['media_type'] == widget.mediaType.name) {
        _checkStatus();
      }
    });
    // A request just added the title to the arr (main or per-season request
    // both bump this tick) — re-check so the admin "Open in …" link appears,
    // and ask the media servers again.
    ref.listen(libraryRefreshTickProvider, (_, __) {
      if (widget.mediaType == MediaType.tv &&
          !_requestNotifier.state.isCheckingStatus &&
          !_requestNotifier.state.isRequesting) {
        _checkStatus();
      }
      _resolveArrLink();
      _resolveWatchLinks();
    });
    // Resolve (or re-resolve) the admin link once auth settles — covers auth
    // landing after the initial detail load (e.g. an optimistic reconnect).
    ref.listen(videoAppRevisionProvider, (_, __) => _resolveWatchLinks());
    ref.listen(authProvider, (previous, next) {
      if (_selectedLibraryId != null ||
          next.valueOrNull?.connection?.mediaLibraryAvailability == true)
        _loadRequestState();
      _resolveArrLink();
      if (previous?.valueOrNull?.connection != null) {
        if (previous?.valueOrNull?.user?.id != next.valueOrNull?.user?.id ||
            previous?.valueOrNull?.connection?.serverUrl !=
                next.valueOrNull?.connection?.serverUrl) {
          setState(() => _watchLinks = const []);
        }
        _resolveWatchLinks();
      }
    });
    ref.listen(
      instanceProvider.select((s) => s.activeRadarrInstanceId),
      (_, __) => _resolveArrLink(),
    );
    ref.listen(
      instanceProvider.select((s) => s.activeSonarrInstanceId),
      (_, __) => _resolveArrLink(),
    );
    return ListenableBuilder(
      listenable: Listenable.merge([_detailNotifier, _requestNotifier]),
      builder: (context, _) {
        if (_libraryUnavailable) {
          return Scaffold(
            appBar: AppBar(title: Text(context.l10n.browseLibraryUnavailable)),
            body: Center(
              child: Padding(
                padding: EdgeInsets.all(24),
                child: Text(
                  context.l10n
                      .browseThisLibraryWasRemovedOrYouNoLongerHaveAccessToIt,
                  textAlign: TextAlign.center,
                ),
              ),
            ),
          );
        }
        final state = _detailNotifier.state;

        if (state.isLoading &&
            state.movieDetail == null &&
            state.tvDetail == null) {
          return const Scaffold(
            body: Center(
                child: CircularProgressIndicator(color: AppTheme.accent)),
          );
        }

        // A title the server keeps from this account is an answer, not a
        // failure: a plain line rather than the red error.
        if (state.titleUnavailable &&
            state.movieDetail == null &&
            state.tvDetail == null) {
          return Scaffold(
            appBar: AppBar(),
            body: Center(
              child: Padding(
                padding: EdgeInsets.all(24),
                child: Text(
                  context.l10n.browseThisTitleIsnTAvailableOnThisAccount,
                  textAlign: TextAlign.center,
                  style: TextStyle(color: AppTheme.textSecondary),
                ),
              ),
            ),
          );
        }

        if (state.error != null &&
            state.movieDetail == null &&
            state.tvDetail == null) {
          return Scaffold(
            appBar: AppBar(),
            body: Center(
                child: Text(browseLabel(context, state.error!),
                    style: const TextStyle(color: AppTheme.error))),
          );
        }

        final size = MediaQuery.sizeOf(context);
        final topPadding = MediaQuery.paddingOf(context).top;
        final now = ref.watch(mediaDetailClockProvider)();
        final facts =
            state.facts(now: now, dateLocale: context.l10n.dateLocale);
        final tvDate = state.tvDetail == null
            ? null
            : upcomingTVDateLabel(state.tvDetail!,
                now: now, strings: context.l10n);
        // Resolve once so the status line and full schedule use the same
        // country's dates. The widget locale is always en_US in this app.
        final movieSchedule = resolveReleaseSchedule(
          state.movieDetail?.releaseDates ?? const [],
          preferredRegion: watchRegionFor(
              WidgetsBinding.instance.platformDispatcher.locale.countryCode),
          now: now,
        );
        return Scaffold(
          body: CustomScrollView(
            slivers: [
              // Cinematic hero: pinned, scroll-choreographed backdrop +
              // poster + title that collapses into a marquee bar owning the
              // back affordance (full-bleed; the detail content below it
              // reads as a centered column on desktop).
              SliverPersistentHeader(
                pinned: true,
                delegate: MediaHeroDelegate(
                  title: state.title,
                  year: tmdbPremiereYear(state.movieDetail?.releaseDate ??
                      state.tvDetail?.firstAirDate),
                  posterPath: state.posterPath,
                  backdropPath: state.backdropPath,
                  expandedExtent: MediaHeroDelegate.expandedExtentFor(
                    viewportHeight: size.height,
                    viewportWidth: size.width,
                    hasBackdrop: state.backdropPath != null,
                  ),
                  collapsedExtent: MediaHeroDelegate.collapsedExtentFor(
                    topPadding: topPadding,
                  ),
                  topPadding: topPadding,
                  disableAnimations: MediaQuery.disableAnimationsOf(context),
                  onBack: () =>
                      backFromMediaDetail(context, widget.mediaType.name),
                ),
              ),

              SliverToBoxAdapter(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    const SizedBox(height: 16),
                    CenteredContent(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          // One coherent request/status dock. The previous
                          // tiny status text was easy to miss and not keyboard
                          // accessible; every secondary action is now a real
                          // button in the same decision surface.
                          Padding(
                            padding: const EdgeInsets.symmetric(horizontal: 16),
                            child: AppPanel(
                              accentColor: AppTheme.accent,
                              // Secondary actions land async (request status,
                              // admin arr-link resolution), so the dock height
                              // morphs instead of snapping when one appears.
                              child: _needsSetup
                                  ? Column(
                                      mainAxisSize: MainAxisSize.min,
                                      children: [
                                        CatalogSetupButton(
                                            serviceType: _serviceType),
                                        if (tvDate != null)
                                          _DateStatusLine(label: tvDate),
                                      ],
                                    )
                                  : AnimatedSize(
                                      duration:
                                          const Duration(milliseconds: 220),
                                      curve: Curves.easeOutCubic,
                                      alignment: Alignment.topCenter,
                                      child: ListenableBuilder(
                                        listenable: _requestNotifier,
                                        builder: (_, __) => Column(
                                          mainAxisSize: MainAxisSize.min,
                                          children: [
                                            RequestButton(
                                              status: _requestNotifier
                                                  .state.displayStatus,
                                              isRequesting: _requestNotifier
                                                  .state.isRequesting,
                                              error:
                                                  _requestNotifier.state.error,
                                              onRequest: _requestNotifier
                                                              .state
                                                              .availability
                                                              ?.isKnown ==
                                                          false ||
                                                      widget.mediaType ==
                                                              MediaType.tv &&
                                                          (!_requestNotifier
                                                                  .state
                                                                  .hasStatus ||
                                                              !_canRequestLibrarySeasons)
                                                  ? null
                                                  : () => _onRequest(),
                                            ),
                                            if (_librarySeries == null &&
                                                ref
                                                        .read(authProvider)
                                                        .valueOrNull
                                                        ?.connection
                                                        ?.mediaLibraryAvailability ==
                                                    true)
                                              MediaAvailabilityPanel(
                                                notifier: _requestNotifier,
                                                tvProfileRestricted:
                                                    _requestOptions
                                                            ?.tvProfileRestricted ==
                                                        true,
                                                onFollow: widget.mediaType ==
                                                            MediaType.tv &&
                                                        _canChooseSeasons &&
                                                        _requestNotifier
                                                            .state.hasStatus &&
                                                        _requestNotifier
                                                                .state
                                                                .availability
                                                                ?.hasFiles ==
                                                            true &&
                                                        _requestNotifier
                                                                .state
                                                                .availability
                                                                ?.isKnown ==
                                                            true &&
                                                        state.seasons.any((s) =>
                                                            s.seasonNumber > 0)
                                                    ? _followSeasons
                                                    : null,
                                                onLibraryCopy: _requestNotifier
                                                            .state.hasStatus &&
                                                        _requestLibraryChoices
                                                            .isNotEmpty
                                                    ? () => _onRequest(
                                                        libraryCopy: true)
                                                    : null,
                                              ),
                                            if (_librarySeasonsNeedAttention)
                                              Padding(
                                                  padding:
                                                      const EdgeInsets.only(
                                                          top: 8),
                                                  child: Text(
                                                      _canRequestLibrarySeasons
                                                          ? context.l10n
                                                              .browseSomeSeasonsNeedAttentionYouCanRequestTheOtherSeasonsBelow
                                                          : context.l10n
                                                              .browseSeasonRequestsAreUnavailableSeeTheNotesBesideEachSeason,
                                                      textAlign:
                                                          TextAlign.center)),
                                            if (widget.mediaType ==
                                                    MediaType.tv &&
                                                (!_requestNotifier
                                                        .state.hasStatus ||
                                                    _librarySeasonsNeedAttention))
                                              TextButton.icon(
                                                  onPressed: _requestNotifier
                                                          .state
                                                          .isCheckingStatus
                                                      ? null
                                                      : _requestNotifier
                                                          .checkStatus,
                                                  icon:
                                                      const Icon(Icons.refresh),
                                                  label: Text(_requestNotifier
                                                          .state
                                                          .isCheckingStatus
                                                      ? context.l10n
                                                          .browseCheckingTVMatch
                                                      : context.l10n
                                                          .browseRetryTVMatch)),
                                            for (final message
                                                in _requestNotifier
                                                    .state.deliveryMessages)
                                              Padding(
                                                  padding:
                                                      const EdgeInsets.only(
                                                          top: 8),
                                                  child: Text(
                                                      browseLabel(
                                                          context, message),
                                                      textAlign:
                                                          TextAlign.center)),
                                            // TV dates come from metadata, including
                                            // when existing episodes are Available.
                                            if (tvDate != null)
                                              _DateStatusLine(label: tvDate),
                                            if (widget.mediaType ==
                                                MediaType.movie)
                                              _PendingReleaseLine(
                                                schedule: movieSchedule,
                                                status: _requestNotifier
                                                    .state.displayStatus,
                                                now: now,
                                              ),
                                            // One chip per granted library when the
                                            // user holds more than one (HD vs 4K):
                                            // each carries that library's own
                                            // status, and tapping one retargets the
                                            // whole screen — status, request,
                                            // downloads — at that library.
                                            _LibraryStatusChips(
                                              unknownIds: _requestNotifier
                                                  .state.unknownInstanceIds,
                                              statuses: _requestNotifier
                                                  .state.instanceStatuses,
                                              libraries: _libraryChoices,
                                              selectedId: _effectiveLibraryId,
                                              onSelect: (id) => _selectLibrary(
                                                  id == _defaultLibraryId
                                                      ? null
                                                      : id),
                                            ),
                                            const SizedBox(height: 10),
                                            Wrap(
                                              alignment: WrapAlignment.center,
                                              crossAxisAlignment:
                                                  WrapCrossAlignment.center,
                                              spacing: 6,
                                              runSpacing: 4,
                                              children: [
                                                if (_requestNotifier
                                                        .state.displayStatus !=
                                                    RequestStatus.available)
                                                  TextButton.icon(
                                                    onPressed: () =>
                                                        _showStatusSheet(
                                                      context,
                                                      state.title,
                                                      _requestNotifier
                                                          .state.displayStatus,
                                                    ),
                                                    icon: const Icon(
                                                      Icons
                                                          .info_outline_rounded,
                                                      size: 17,
                                                    ),
                                                    label: Text(
                                                      browseLabel(
                                                          context,
                                                          _requestNotifier
                                                              .state
                                                              .displayStatus
                                                              .label),
                                                    ),
                                                  ),
                                                if (_myOpenReportId != null &&
                                                    !_canCorrectTVMatch)
                                                  TextButton.icon(
                                                    onPressed: () =>
                                                        _viewReport(
                                                            _myOpenReportId!),
                                                    icon: const Icon(
                                                      Icons.flag,
                                                      size: 17,
                                                    ),
                                                    label: Text(
                                                      context.l10n
                                                          .browseViewYourReport,
                                                    ),
                                                  )
                                                else if (_canReport ||
                                                    (_myOpenReportId != null &&
                                                        _canCorrectTVMatch))
                                                  TextButton.icon(
                                                    onPressed: () =>
                                                        _onReportProblem(state),
                                                    icon: const Icon(
                                                      Icons.flag_outlined,
                                                      size: 17,
                                                    ),
                                                    label: Text(
                                                      context.l10n
                                                          .browseReportAProblem,
                                                    ),
                                                  ),
                                                if (widget.mediaType ==
                                                        MediaType.movie &&
                                                    _downloadInstanceId !=
                                                        null &&
                                                    _downloadMovieFile != null)
                                                  MediaDownloadButton(
                                                    instanceId:
                                                        _downloadInstanceId!,
                                                    fileId:
                                                        _downloadMovieFile!.id,
                                                    label: context.l10n
                                                        .browseDownloadMovie,
                                                    reportedPath:
                                                        _downloadMovieFile!
                                                            .path,
                                                  ),
                                                if (_librarySeries == null &&
                                                    _watchLinks.any((link) =>
                                                        link.state ==
                                                        WatchLinkState.found))
                                                  AppleTVOpenButton(
                                                      mediaType:
                                                          widget.mediaType,
                                                      tmdbId: widget.id),
                                                for (final link in _watchLinks)
                                                  if (link.state ==
                                                      WatchLinkState.found)
                                                    TextButton.icon(
                                                      onPressed: () =>
                                                          _openWatchLink(link),
                                                      icon: const Icon(
                                                        Icons
                                                            .play_circle_outline,
                                                        size: 17,
                                                      ),
                                                      label: Text(
                                                        _watchActionLabel(link),
                                                      ),
                                                    )
                                                  else if (link
                                                      .fallbackUrl.isNotEmpty)
                                                    TextButton.icon(
                                                      onPressed: () =>
                                                          _openWatchLink(
                                                        link,
                                                        fallback: true,
                                                      ),
                                                      icon: const Icon(
                                                        Icons
                                                            .open_in_new_rounded,
                                                        size: 17,
                                                      ),
                                                      label: Text(
                                                        _watchActionLabel(link,
                                                            fallback: true),
                                                      ),
                                                    )
                                                  else if (link.state ==
                                                      WatchLinkState.missing)
                                                    TextButton.icon(
                                                      onPressed: null,
                                                      icon: const Icon(
                                                        Icons.hourglass_empty,
                                                        size: 17,
                                                      ),
                                                      label: Text(
                                                        context.l10n
                                                            .detailNotOnServiceYet(
                                                                _watchLabel(
                                                                    link)),
                                                      ),
                                                    ),
                                                if (_arrLink != null)
                                                  TextButton.icon(
                                                    onPressed: _openInArr,
                                                    icon: const Icon(
                                                      Icons.open_in_new_rounded,
                                                      size: 17,
                                                    ),
                                                    label: Text(
                                                      context.l10n
                                                          .detailOpenInService(
                                                              _arrLink!
                                                                  .moduleLabel),
                                                    ),
                                                  ),
                                              ],
                                            ),
                                          ],
                                        ),
                                      ),
                                    ),
                            ),
                          ),
                          const SizedBox(height: 16),

                          // Genres: each opens the Browse grid for that genre.
                          if (state.genres.isNotEmpty)
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: Wrap(
                                spacing: 6,
                                runSpacing: 6,
                                children: state.genres
                                    .map((g) => ActionChip(
                                          label: Text(g.name,
                                              style: const TextStyle(
                                                  fontSize: 12)),
                                          tooltip: context.l10n
                                              .detailBrowseCategory(g.name),
                                          backgroundColor:
                                              AppTheme.surfaceVariant,
                                          side: const BorderSide(
                                              color: AppTheme.border),
                                          materialTapTargetSize:
                                              MaterialTapTargetSize.shrinkWrap,
                                          visualDensity: VisualDensity.compact,
                                          onPressed: () => _browse(
                                            BrowseFeed.discover,
                                            title: g.name,
                                            filters:
                                                BrowseFilters(genreIds: [g.id]),
                                          ),
                                        ))
                                    .toList(),
                              ),
                            ),

                          // Rating
                          if (state.voteAverage != null &&
                              state.voteAverage! > 0) ...[
                            const SizedBox(height: 12),
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: Row(
                                children: [
                                  const Icon(Icons.star,
                                      color: AppTheme.accent, size: 18),
                                  const SizedBox(width: 4),
                                  Text(
                                    state.voteAverage!.toStringAsFixed(1),
                                    style: const TextStyle(
                                      color: AppTheme.textPrimary,
                                      fontSize: 16,
                                      fontWeight: FontWeight.w600,
                                    ),
                                  ),
                                  const Text(' / 10',
                                      style: TextStyle(
                                          color: AppTheme.textSecondary,
                                          fontSize: 14)),
                                ],
                              ),
                            ),
                          ],

                          // Tagline
                          if (state.tagline.isNotEmpty) ...[
                            const SizedBox(height: 16),
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: Text(
                                '"${state.tagline}"',
                                style: const TextStyle(
                                  color: AppTheme.textSecondary,
                                  fontSize: 15,
                                  fontStyle: FontStyle.italic,
                                ),
                              ),
                            ),
                          ],

                          // Overview
                          if (state.overview.isNotEmpty) ...[
                            const SizedBox(height: 12),
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: Text(
                                state.overview,
                                style: const TextStyle(
                                    color: AppTheme.textPrimary,
                                    fontSize: 15,
                                    height: 1.5),
                              ),
                            ),
                          ],

                          // Watch Trailer button
                          if (state.trailerKey != null) ...[
                            const SizedBox(height: 16),
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: OutlinedButton.icon(
                                onPressed: () =>
                                    _openTrailer(state.trailerKey!),
                                icon: const Icon(Icons.play_arrow),
                                label: Text(context.l10n.browseWatchTrailer),
                                style: OutlinedButton.styleFrom(
                                  foregroundColor: AppTheme.textPrimary,
                                  side:
                                      const BorderSide(color: AppTheme.border),
                                  shape: RoundedRectangleBorder(
                                    borderRadius: BorderRadius.circular(12),
                                  ),
                                ),
                              ),
                            ),
                          ],

                          // Cast: billing order, a person sheet per tap,
                          // See all for everyone credited.
                          if (state.credits.cast.isNotEmpty) ...[
                            const SizedBox(height: 24),
                            _CastRow(
                              cast: state.credits.cast,
                              onSeeAll: () => showCastCrewSheet(
                                context,
                                title: state.title,
                                cast: state.credits.cast,
                                crew: state.crew,
                              ),
                            ),
                          ],

                          // Details: the few lines worth reading before
                          // deciding, never a spec sheet. Only known lines
                          // render; the Links line closes it with the
                          // title's own pages elsewhere (TMDB's is always
                          // known, so the section is there once loaded).
                          if (facts.isNotEmpty ||
                              state.studios.isNotEmpty ||
                              state.links.isNotEmpty) ...[
                            const SizedBox(height: 24),
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: _DetailsSection(
                                facts: facts,
                                studios: state.studios,
                                onStudio: (studio) => _browse(
                                  BrowseFeed.discover,
                                  title: studio.name!,
                                  filters: BrowseFilters(companies: [studio]),
                                ),
                                links: state.links,
                                onLink: _openTitleLink,
                              ),
                            ),
                          ],

                          // Full regional schedule, including past dates and
                          // disc releases omitted from the status line.
                          if (state.movieDetail != null)
                            Padding(
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: _ReleaseDatesSection(
                                schedule: movieSchedule,
                              ),
                            ),

                          // Seasons (TV only): interactive per-season request table
                          // fed by live availability from the request notifier.
                          if (state.seasons.isNotEmpty) ...[
                            const SizedBox(height: 24),
                            Padding(
                              key: _seasonsKey,
                              padding:
                                  const EdgeInsets.symmetric(horizontal: 16),
                              child: SectionHeader(
                                  title: context.l10n.browseSeasons),
                            ),
                            const SizedBox(height: 12),
                            SeasonTable(
                              seasons: state.seasons,
                              notifier: _requestNotifier,
                              title: state.title,
                              sourceTitle: state.sourceTitle,
                              tvdbId: state.tvDetail?.externalIds?.tvdbId,
                              usePlaybackAvailability: _librarySeries == null,
                              canRequest: _canChooseSeasons &&
                                  _requestNotifier
                                          .state.availability?.isKnown !=
                                      false,
                              onRequested: _onRequestSucceeded,
                              confirmDestination: _confirmSeasonRequest,
                              downloadInstanceId: _downloadInstanceId,
                              downloadChoicesBySeason:
                                  _episodeDownloadChoicesBySeason,
                            ),
                          ],

                          // Recommendations
                          if (state.recommendations.isNotEmpty) ...[
                            const SizedBox(height: 24),
                            _SectionRow(
                              title: context.l10n.browseRecommended,
                              items: state.recommendations,
                              onSeeAll: () => _browse(
                                BrowseFeed.recommendations,
                                title: 'Recommended',
                              ),
                            ),
                          ],

                          // Similar
                          if (state.similar.isNotEmpty) ...[
                            const SizedBox(height: 24),
                            _SectionRow(
                              title: context.l10n.browseSimilar,
                              items: state.similar,
                              onSeeAll: () =>
                                  _browse(BrowseFeed.similar, title: 'Similar'),
                            ),
                          ],

                          const SizedBox(height: 40),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
        );
      },
    );
  }

  void _scrollToSeasons() {
    final ctx = _seasonsKey.currentContext;
    if (ctx == null) return;
    Scrollable.ensureVisible(
      ctx,
      duration: const Duration(milliseconds: 400),
      curve: Curves.easeInOut,
      alignment: 0.05,
    );
  }

  void _openTrailer(String key) {
    final url = Uri.parse('https://www.youtube.com/watch?v=$key');
    launchUrl(url, mode: LaunchMode.externalApplication);
  }

  /// Handle a request tap: if the user may choose options (season scope /
  /// quality), present the picker first; otherwise submit immediately to keep
  /// the one-tap experience.
  bool get _usesDestinations => _librarySeries == null &&
      ref.read(authProvider).valueOrNull?.connection
              ?.supportsDestinations(_serviceType) ==
          true;

  Future<RequestOptions?> _readRequestOptions(String id) =>
      _requestNotifier.fetchOptions(libraryId: id, withDestination: _usesDestinations);

  Future<void> _onRequest({bool libraryCopy = false, bool review = false}) async {
    if (_openingRequest) return;
    _openingRequest = true;
    try {
      await _submitRequest(libraryCopy: libraryCopy, review: review);
    } finally {
      _openingRequest = false;
    }
  }

  Future<void> _submitRequest({required bool libraryCopy, required bool review}) async {
    if (_needsSetup) return;
    if (widget.mediaType == MediaType.tv &&
        (!_requestNotifier.state.hasStatus || !_canRequestLibrarySeasons)) {
      return;
    }
    final s = _detailNotifier.state;

    final libraries = _requestLibraryChoices;
    if (libraries.isEmpty) {
      await confirmRequestLibrary(context, libraries: libraries);
      return;
    }
    final version = _requestContextVersion;
    bool current() => mounted && version == _requestContextVersion;
    final preferredLibrary = _librarySeries?.libraryId ??
        libraries.where((library) => library.id == _selectedLibraryId).firstOrNull?.id ??
        defaultRequestLibrary(
            ref.read(authProvider).valueOrNull?.connection, _serviceType) ??
        libraries.first.id;
    final options = await _readRequestOptions(preferredLibrary);
    if (!current()) return;
    if (options != null && preferredLibrary == _effectiveLibraryId) {
      setState(() => _requestOptions = options);
    }

    // A partially-available show: "Request More" drops the user into the
    // per-season picker below rather than the coarse season-scope sheet, so
    // they can choose exactly which missing seasons to add. Users who may not
    // choose seasons fall through to the coarse flow instead (the server
    // applies their default season scope to the missing seasons).
    if (!review && !libraryCopy &&
        widget.mediaType == MediaType.tv &&
        (_requestNotifier.state.displayStatus == RequestStatus.partial ||
            _librarySeries != null) &&
        s.seasons.isNotEmpty &&
        options?.canChooseSeason == true) {
      _scrollToSeasons();
      return;
    }

    final title = s.sourceTitle;
    final tvdbId = s.tvDetail?.externalIds?.tvdbId;

    // A multi-library user gets the sheet even with season/quality choice
    // off: the library IS a choice.
    final hasChoices = review || libraryCopy || options == null ||
        options.destinations?.blocker != null ||
        options.hasChoices ||
        libraries.length > 1 ||
        _confirmBoundLibrary;

    var selection = RequestOptionsResult(
      instanceId: preferredLibrary,
      destination: options?.automaticDestination,
      resolvedOptions: options,
    );
    if (hasChoices) {
      if (!mounted) return;
      final result = await reviewRequestOptions(
        context,
        initialSelection: (_lastRequestOptions?.instanceId == null ||
                _lastRequestOptions?.instanceId == preferredLibrary)
            ? _lastRequestOptions
            : null,
        options: options,
        libraries: libraries,
        libraryId: preferredLibrary,
        showLibrary: libraryCopy || _confirmBoundLibrary,
        libraryNote: _boundLibraryNote,
        load: _readRequestOptions,
      );
      if (!current() || result == null) return;
      _lastRequestOptions = result;
      selection = result;
    }

    final target = selection.instanceId ?? preferredLibrary;
    _optionsReadVersion++;
    setState(() {
      _selectedLibraryId = target;
      _requestOptions = selection.resolvedOptions;
    });
    if (_requestNotifier.instanceId != target) {
      _requestNotifier.instanceId = target;
      _resolveArrLink();
      _loadMyOpenReport();
      if (widget.mediaType == MediaType.tv) {
        await _requestNotifier.checkStatus();
        if (!current() || !_requestNotifier.state.hasStatus) return;
      }
    }
    final usesMediaAvailability = ref
            .read(authProvider)
            .valueOrNull
            ?.connection
            ?.mediaLibraryAvailability ==
        true;
    final accepted = await _requestNotifier.request(
      title: title,
      tvdbId: tvdbId,
      seasonScope: selection.seasonScope,
      qualityProfileId: selection.qualityProfileId,
      destination: selection.destination,
      requestMode: libraryCopy
          ? 'library_copy'
          : (usesMediaAvailability ? 'missing' : null),
    );
    if (!mounted) return;
    final quotaMessage = _requestNotifier.state.quotaMessage;
    if (accepted) {
      _onRequestSucceeded();
    } else if (_requestNotifier.lastDestinationError != null) {
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
        content: Text(context.l10n.destinationChanged),
        action: SnackBarAction(
          label: context.l10n.destinationRefresh,
          onPressed: () => _onRequest(libraryCopy: libraryCopy, review: true),
        ),
      ));
    } else if (quotaMessage != null) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(browseLabel(context, quotaMessage))),
      );
    }
  }

  Future<void> _followSeasons() async {
    final version = _requestContextVersion;
    final seasons = await showDialog<List<int>>(
        context: context,
        builder: (_) =>
            FollowSeasonsDialog(seasons: _detailNotifier.state.seasons));
    if (seasons == null || seasons.isEmpty || !mounted ||
        version != _requestContextVersion) return;
    final selection = await _confirmSeasonRequest();
    if (selection == null || !mounted) return;
    final accepted = await _requestNotifier.request(
        title: _detailNotifier.state.sourceTitle,
        tvdbId: _detailNotifier.state.tvDetail?.externalIds?.tvdbId,
        seasons: seasons,
        qualityProfileId: selection.qualityProfileId,
        destination: selection.destination,
        requestMode: 'missing');
    if (!mounted) return;
    if (accepted) _onRequestSucceeded();
    if (!accepted && _requestNotifier.lastDestinationError != null) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(context.l10n.destinationChanged)),
      );
    }
    final message = _requestNotifier.state.quotaMessage;
    if (message != null)
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(browseLabel(context, message))));
  }

  Future<RequestOptionsResult?> _confirmSeasonRequest() async {
    final connection = ref.read(authProvider).valueOrNull?.connection;
    final libraries = _requestLibraryChoices;
    if (libraries.isEmpty) {
      await confirmRequestLibrary(context, libraries: libraries);
      return null;
    }
    final version = _requestContextVersion;
    bool current() => mounted && version == _requestContextVersion;
    final preferred = libraries
            .where((library) => library.id == _selectedLibraryId)
            .firstOrNull
            ?.id ??
        defaultRequestLibrary(connection, 'sonarr') ??
        libraries.first.id;
    // Native season numbers cannot be carried to a sibling library.
    final initialLibrary = _librarySeries?.libraryId ?? preferred;
    final options = await _readRequestOptions(initialLibrary);
    if (!current()) return null;
    final chooseQuality = _librarySeries == null &&
        connection?.mediaLibraryAvailability == true &&
        options?.tvProfileRestricted == true &&
        options!.canChooseQuality &&
        options.qualityProfiles.isNotEmpty;
    final RequestOptionsResult selection;
    if (libraries.length > 1 || _confirmBoundLibrary ||
        options == null || !options.canChooseSeason ||
        options.destinations?.blocker != null ||
        options.destinations?.canChoose == true || chooseQuality) {
      final reviewed = await reviewRequestOptions(
        context,
        options: options,
        libraries: libraries,
        libraryId: initialLibrary,
        showLibrary: _confirmBoundLibrary,
        libraryNote: _boundLibraryNote,
        showSeasonScope: false,
        restrictedQualityOnly: true,
        requireSeasonChoice: true,
        load: _readRequestOptions,
      );
      if (!current() || reviewed == null) return null;
      selection = reviewed;
    } else {
      selection = RequestOptionsResult(
        destination: options.automaticDestination,
        resolvedOptions: options,
      );
    }
    final target = selection.instanceId ?? initialLibrary;
    _optionsReadVersion++;
    setState(() {
      _selectedLibraryId = target;
      _requestOptions = selection.resolvedOptions;
    });
    if (_requestNotifier.instanceId != target) {
      _requestNotifier.instanceId = target;
      await _requestNotifier.checkStatus();
      if (!current() || !_requestNotifier.state.hasStatus) return null;
      _resolveArrLink();
      _loadMyOpenReport();
    }
    return RequestOptionsResult(
      instanceId: target,
      qualityProfileId: selection.qualityProfileId,
      destination: selection.destination,
    );
  }

  Future<void> _correctTVMatch() async {
    if (!_canCorrectTVMatch) return;
    final uri = Uri(
        path: _librarySeries == null
            ? '/settings/tv-matches/${widget.id}'
            : '/settings/tv-matches',
        queryParameters: {
          if (_effectiveLibraryId != null) 'instance_id': _effectiveLibraryId!,
        });
    await context.push(uri.toString());
    if (!mounted) return;
    await _requestNotifier.checkStatus();
    if (mounted) _resolveArrLink();
  }

  /// Every successful submission (coarse request or per-season table) lands
  /// here: refresh the library snapshot, then offer the phone apps — a no-op
  /// everywhere but the first success on a build that shows them.
  void _onRequestSucceeded() {
    _bumpLibraryRefresh();
    unawaited(maybeShowPhoneAppsPrompt(context));
  }

  /// Tell the shell its search-chip library snapshot just went stale (the arr
  /// library changed under it), so the requested title reads "Requested" on
  /// the next search.
  void _bumpLibraryRefresh() {
    ref.read(libraryRefreshTickProvider.notifier).state++;
  }

  /// Resolves this title against the active arr. Admins get a deep link into
  /// the matched record; any user gets exact live file downloads when the
  /// server advertises that capability. Runs again after requests, auth
  /// changes, and instance switches so stale files are never offered.
  Future<void> _resolveArrLink() async {
    final generation = ++_arrResolveGeneration;
    final auth = ref.read(authProvider).valueOrNull;
    final isAdmin = auth?.user?.isAdmin ?? false;
    final backendDio = ref.read(backendClientProvider);
    final instances = ref.read(instanceProvider);
    final connection = auth?.connection;

    if (mounted) {
      setState(() {
        _arrLink = null;
        _downloadMovieFile = null;
        _downloadEpisodes = const [];
        _downloadSourceSeasons = const {};
        _downloadInstanceId = null;
      });
    }
    if (_libraryUnavailable) return;
    try {
      if (widget.mediaType == MediaType.movie) {
        final instanceId = _selectedLibraryId ??
            instances.activeRadarrInstance?.id ??
            connection?.defaultRadarrInstance?.id;
        if (instanceId == null) return;
        final downloadsEnabled =
            connection?.mediaDownloadsEnabledFor(instanceId) ?? false;
        if (!isAdmin && !downloadsEnabled) return;
        final service = RadarrApiService(
          backendDio: backendDio,
          instanceId: instanceId,
        );
        final movies = await service.getMovies();
        var match = matchRadarrMovie(movies, widget.id);
        if (downloadsEnabled && match != null && match.id > 0) {
          try {
            final detail = await service.getMovieById(match.id);
            if (detail.id == match.id) match = detail;
          } catch (_) {
            // The live list may already carry movieFile. Keep that exact
            // response as a fallback when Radarr's detail endpoint is down.
          }
        }
        if (!mounted || generation != _arrResolveGeneration) return;
        final file = match?.movieFile;
        setState(() {
          _arrLink = isAdmin && match != null
              ? ArrDeepLink(instanceId: instanceId, movie: match)
              : null;
          if (downloadsEnabled && file != null && file.id > 0) {
            _downloadMovieFile = file;
            _downloadInstanceId = instanceId;
          }
        });
      } else {
        final instanceId = _selectedLibraryId ??
            instances.activeSonarrInstance?.id ??
            connection?.defaultSonarrInstance?.id;
        if (instanceId == null) return;
        final downloadsEnabled =
            connection?.mediaDownloadsEnabledFor(instanceId) ?? false;
        if (!isAdmin && !downloadsEnabled) return;
        final service = SonarrApiService(
          backendDio: backendDio,
          instanceId: instanceId,
        );
        final serverMatch = _requestNotifier.state.match;
        final library = _librarySeries?.current;
        final correctedServer = connection?.tvMatchCorrections == true;
        if (correctedServer &&
            (!_requestNotifier.state.hasStatus ||
                (library == null &&
                    (serverMatch?.isResolved != true ||
                        serverMatch!.seriesId <= 0)))) {
          return;
        }
        final series = await service.getSeries();
        final exact = correctedServer
            ? series
                .where((s) =>
                    s.id ==
                        (_librarySeries?.seriesId ?? serverMatch!.seriesId) &&
                    s.tvdbId ==
                        (library?.detail?.externalIds?.tvdbId ??
                            serverMatch!.tvdbId))
                .toList()
            : null;
        final match = correctedServer
            ? (exact!.length == 1 ? exact.single : null)
            : matchSonarrSeries(series,
                tvdbId: _detailNotifier.state.tvDetail?.externalIds?.tvdbId,
                tmdbId: widget.id,
                title: _detailNotifier.state.sourceTitle,
                year: tmdbPremiereYear(
                    _detailNotifier.state.tvDetail?.firstAirDate));
        final sourceSeasons = <int, int>{
          if (library != null)
            for (final season in library.detail!.seasons)
              season.seasonNumber: season.seasonNumber
          else if (correctedServer)
            for (final e in serverMatch!.seasonMap.entries) e.value: e.key,
        };
        var episodes = const <SonarrEpisode>[];
        if (downloadsEnabled && match != null && match.id > 0) {
          episodes = (await service.getEpisodes(
            match.id,
            includeEpisodeFile: true,
          ))
              .where((episode) =>
                  episode.hasFile &&
                  episode.episodeFileId > 0 &&
                  (!correctedServer ||
                      sourceSeasons.containsKey(episode.seasonNumber)))
              .toList()
            ..sort((left, right) {
              final season = left.seasonNumber.compareTo(right.seasonNumber);
              return season != 0
                  ? season
                  : left.episodeNumber.compareTo(right.episodeNumber);
            });
        }
        if (!mounted || generation != _arrResolveGeneration) return;
        setState(() {
          _arrLink = isAdmin && match != null
              ? ArrDeepLink(instanceId: instanceId, series: match)
              : null;
          if (downloadsEnabled && episodes.isNotEmpty) {
            _downloadEpisodes = episodes;
            _downloadSourceSeasons = sourceSeasons;
            _downloadInstanceId = instanceId;
          }
        });
      }
    } catch (_) {
      // File/link discovery is an optional affordance. Keep the safely-cleared
      // state when the active arr is unavailable instead of exposing stale IDs.
    }
  }

  Map<int, List<MediaDownloadChoice>> get _episodeDownloadChoicesBySeason {
    final result = <int, List<MediaDownloadChoice>>{};
    for (final episode in _downloadEpisodes) {
      final sourceSeason =
          _downloadSourceSeasons[episode.seasonNumber] ?? episode.seasonNumber;
      final episodeLabel =
          'S${sourceSeason.toString().padLeft(2, '0')}E${episode.episodeNumber.toString().padLeft(2, '0')}';
      final title = episode.title?.trim();
      final file = episode.episodeFile;
      final details = <String>[
        if (file?.quality?.trim().isNotEmpty ?? false) file!.quality!.trim(),
        if (file != null && file.size > 0) file.sizeFormatted,
      ];
      (result[sourceSeason] ??= []).add(MediaDownloadChoice(
        fileId: episode.episodeFileId,
        label: title == null || title.isEmpty
            ? episodeLabel
            : '$episodeLabel · $title',
        subtitle: details.isEmpty ? null : details.join(' · '),
        reportedPath: file?.path,
      ));
    }
    return result;
  }

  /// Asks the media servers the user can watch on where this title is, once
  /// the request status says it is there to watch (available or partial) and
  /// the TMDB detail is in (the year, the title, and a show's TVDB id narrow
  /// the lookup; the match is by provider id). Best-effort like the arr
  /// link: a failed read clears the links rather than showing stale ones.
  /// Nothing is asked when the user has no media server at all.
  Future<void> _resolveWatchLinks() async {
    final generation = ++_watchGeneration;
    final status = _requestNotifier.state.displayStatus;
    _watchedStatus = status;
    final connection = ref.read(authProvider).valueOrNull?.connection;
    final watchable =
        status == RequestStatus.available || status == RequestStatus.partial;
    final askable = connection?.mediaServerInstances
            .any((server) => server.serviceType != 'audiobookshelf') ??
        false;
    final detail = _detailNotifier.state;
    if (_libraryUnavailable || !watchable || !askable) {
      if (_watchLinks.isNotEmpty) setState(() => _watchLinks = const []);
      return;
    }
    if (detail.movieDetail == null && detail.tvDetail == null) return;
    try {
      final library = _librarySeries?.current;
      final links = <WatchLink>[];
      final sourceIds = <WatchLink, int>{};
      final sources = library?.matches;
      for (final sourceId in sources?.map((m) => m.tmdbId) ?? [widget.id]) {
        final source = sources?.where((m) => m.tmdbId == sourceId).firstOrNull;
        final found = await ref.read(mediaAccessServiceProvider).watchLinks(
              mediaType: widget.mediaType,
              tmdbId: sourceId,
              tvdbId: detail.tvDetail?.externalIds?.tvdbId,
              year: library != null
                  ? null
                  : widget.mediaType == MediaType.movie
                      ? tmdbPremiereYear(detail.movieDetail?.releaseDate)
                      : tmdbPremiereYear(detail.tvDetail?.firstAirDate),
              title: source?.title ?? detail.sourceTitle,
            );
        for (final link in found) {
          // Media servers may also combine these source titles. One verified
          // link to that same native series is enough; separate records stay
          // separate and retain their own canonical action identity.
          if (links.any((other) =>
              other.instanceId == link.instanceId &&
              other.url == link.url &&
              other.state == link.state)) {
            continue;
          }
          links.add(link);
          sourceIds[link] = sourceId;
        }
      }
      if (!mounted || generation != _watchGeneration) return;
      setState(() {
        _watchLinks = links;
        _watchSourceIds = sourceIds;
      });
    } catch (_) {
      if (!mounted || generation != _watchGeneration) return;
      setState(() => _watchLinks = const []);
    }
  }

  /// "Jellyfin" when one server of that type answered, the instance's own
  /// name when two of the same type did.
  String _watchLabel(WatchLink link) {
    final sameType = _watchLinks
        .where((other) => other.serviceType == link.serviceType)
        .length;
    return sameType > 1 ? link.name : mediaServerTypeLabel(link.serviceType);
  }

  String _watchActionLabel(WatchLink link, {bool fallback = false}) {
    if (ref.read(mediaAppLauncherProvider).videoAppFor(link.videoApps) ==
        VideoApp.infuse) {
      final server = _watchLinks.length > 1
          ? ' · ${mediaServerTypeLabel(link.serviceType)} / ${link.name}'
          : '';
      return context.l10n.detailOpenInfuse(server);
    }
    return fallback
        ? context.l10n.detailOpenService(_watchLabel(link))
        : context.l10n.detailWatchOnService(_watchLabel(link));
  }

  /// Prefers the installed media app on mobile, retaining the server's web
  /// link when no app can open. Only a confirmed match carries a title hint.
  Future<void> _openWatchLink(WatchLink link, {bool fallback = false}) async {
    final opened = await ref.read(mediaAppLauncherProvider).open(
          serviceType: link.serviceType,
          apps: link.videoApps,
          tmdbId: !fallback && link.state == WatchLinkState.found
              ? (_watchSourceIds[link] ?? widget.id)
              : null,
          webUrl: fallback ? link.fallbackUrl : link.url,
          mediaType: !fallback && link.state == WatchLinkState.found
              ? widget.mediaType
              : null,
        );
    if (opened || !mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(
      content: Text(context.l10n.detailCouldNotOpenService(_watchLabel(link))),
    ));
  }

  /// Opens the title's own page on an outside site (IMDb, TMDB, Trakt) in
  /// the browser, or the site's app when it claims the address, and says so
  /// when nothing could open it.
  Future<void> _openTitleLink(TitleLink link) async {
    var opened = false;
    try {
      opened = await launchUrl(Uri.parse(link.url),
          mode: LaunchMode.externalApplication);
    } catch (_) {
      opened = false;
    }
    if (opened || !mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(
      content: Text(context.l10n.detailCouldNotOpenLink(link.label)),
    ));
  }

  /// Pushes the matched arr detail screen (movie → Radarr, TV → Sonarr) over
  /// the root navigator, mirroring how the arr home screens open an item.
  void _openInArr() {
    final link = _arrLink;
    if (link == null) return;
    final movie = link.movie;
    final series = link.series;
    final Widget screen;
    if (movie != null) {
      screen =
          RadarrMovieDetailScreen(instanceId: link.instanceId, movie: movie);
    } else if (series != null) {
      screen =
          SonarrSeriesDetailScreen(instanceId: link.instanceId, series: series);
    } else {
      return;
    }
    Navigator.of(context, rootNavigator: true).push(
      AmbientPageRoute(builder: (_) => screen),
    );
  }

  /// Keep the self-scoped inbox separate from the current library selection.
  /// Switching libraries immediately stops showing the previous one's report,
  /// even while a fresh inbox read is in flight.
  List<Issue> _myReports = const [];
  int _reportLoadGeneration = 0;

  int? get _myOpenReportId {
    final instanceId = _reportInstanceId;
    for (final issue in _myReports) {
      if (issue.closedAt == null &&
          issue.mediaType == widget.mediaType.name &&
          (issue.tmdbId == widget.id ||
              (_librarySeries?.current?.matches
                      .any((m) => m.tmdbId == issue.tmdbId) ??
                  false)) &&
          issue.instanceId == instanceId) {
        return issue.id;
      }
    }
    return null;
  }

  Future<void> _loadMyOpenReport() async {
    final generation = ++_reportLoadGeneration;
    try {
      final mine = await ref.read(issuesServiceProvider).listMyIssues();
      if (!mounted || generation != _reportLoadGeneration) return;
      setState(() => _myReports = mine);
    } catch (_) {
      // The shortcut is best-effort; never retain a stale/closed report after
      // a failed refresh. Report submission still has server-side deduplication.
      if (mounted && generation == _reportLoadGeneration) {
        setState(() => _myReports = const []);
      }
    }
  }

  Future<void> _viewReport(int id) async {
    await context.push('/issues/$id');
    if (mounted) await _loadMyOpenReport();
  }

  bool get _reportingAllowed =>
      ref.read(authProvider).valueOrNull?.connection?.allowReporting ?? false;

  bool get _canCorrectTVMatch =>
      widget.mediaType == MediaType.tv &&
      ref.read(tvMatchesAllowedProvider) &&
      !_needsSetup &&
      _reportInstanceId != null;

  /// The same state rule covers one-tap requests, season-table requests and
  /// failures that block either. Admin corrections do not enable reporting.
  bool get _canReport =>
      !_needsSetup &&
      _reportInstanceId != null &&
      (_librarySeries == null ||
          (_requestNotifier.state.hasStatus &&
              (_librarySeries!.current?.matches.isNotEmpty ?? false))) &&
      (_reportingAllowed || _canCorrectTVMatch) &&
      _requestNotifier.state.canReportProblem;

  /// Opens the report flow. For a movie, scopes directly to the movie. For TV,
  /// lets the reporter narrow to a season/episode (reusing the loaded seasons)
  /// or report the whole series.
  Future<void> _onReportProblem(MediaDetailState state) async {
    final instanceId = _reportInstanceId;
    if (instanceId == null) return;
    final canCorrect = _canCorrectTVMatch;
    if (!_reportingAllowed && !canCorrect) return;
    final title = state.title;
    if (widget.mediaType == MediaType.movie) {
      await showReportProblemSheet(
        context,
        scope: ReportScope.movie(
          instanceId: instanceId,
          tmdbId: widget.id,
          title: title,
          sourceTitle: state.sourceTitle,
        ),
        onSubmitted: _loadMyOpenReport,
      );
      return;
    }

    final tvdbId = state.tvDetail?.externalIds?.tvdbId;
    final choice = await _pickTvScope(state, title, tvdbId, instanceId,
        canCorrect: canCorrect,
        allowReporting: _reportingAllowed,
        reportId: _myOpenReportId);
    if (!mounted || instanceId != _reportInstanceId) return;
    switch (choice) {
      case _CorrectTVMatchChoice():
        await _correctTVMatch();
      case _ViewTVReportChoice(:final reportId):
        await _viewReport(reportId);
      case _ReportTVScopeChoice(:final scope):
        if (!_reportingAllowed) return;
        await showReportProblemSheet(context,
            scope: scope, onSubmitted: _loadMyOpenReport);
      case null:
        return;
    }
  }

  /// Presents a small picker for which part of a show the report is about.
  /// Returns null if cancelled.
  Future<_TVProblemChoice?> _pickTvScope(
      MediaDetailState state, String title, int? tvdbId, String instanceId,
      {required bool canCorrect, required bool allowReporting, int? reportId}) {
    // Real seasons only (drop a season 0 / specials placeholder when empty).
    final seasons = state.seasons
        .where((s) =>
            s.seasonNumber > 0 &&
            (_librarySeries == null ||
                _librarySeries!.current?.sourceForSeason(s.seasonNumber) !=
                    null))
        .toList();
    return showAppSheet<_TVProblemChoice>(
      context,
      builder: (sheetContext) {
        return AppSheet(
          padding: EdgeInsets.zero,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: EdgeInsets.fromLTRB(20, 0, 20, 8),
                child: Text(
                  context.l10n.browseReportAProblem,
                  style: TextStyle(
                      color: AppTheme.textPrimary,
                      fontSize: 20,
                      fontWeight: FontWeight.bold),
                ),
              ),
              if (canCorrect)
                ListTile(
                  leading: const Icon(Icons.rule_outlined,
                      color: AppTheme.textSecondary),
                  title: Text(context.l10n.browseCorrectTVMatch,
                      style: TextStyle(color: AppTheme.textPrimary)),
                  onTap: () => Navigator.of(sheetContext)
                      .pop(const _CorrectTVMatchChoice()),
                ),
              if (reportId != null)
                ListTile(
                  leading: const Icon(Icons.flag_outlined,
                      color: AppTheme.textSecondary),
                  title: Text(context.l10n.browseViewYourReport,
                      style: TextStyle(color: AppTheme.textPrimary)),
                  onTap: () => Navigator.of(sheetContext)
                      .pop(_ViewTVReportChoice(reportId)),
                ),
              if (!allowReporting)
                Padding(
                  padding: EdgeInsets.fromLTRB(20, 8, 20, 8),
                  child: Text(
                      context.l10n
                          .browseProblemReportingIsDisabledYouCanStillCorrectThisTVMatch,
                      style: TextStyle(color: AppTheme.textSecondary)),
                ),
              if (allowReporting && reportId == null) ...[
                Padding(
                  padding: EdgeInsets.fromLTRB(20, 12, 20, 8),
                  child: Text(context.l10n.browseWhatSTheProblemWith,
                      style: TextStyle(
                          color: AppTheme.textSecondary, fontSize: 16)),
                ),
                if (_librarySeries == null)
                  ListTile(
                    leading: const Icon(Icons.tv_outlined,
                        color: AppTheme.textSecondary),
                    title: Text(context.l10n.browseTheWholeSeries,
                        style: TextStyle(color: AppTheme.textPrimary)),
                    onTap: () => Navigator.of(sheetContext).pop(
                      _ReportTVScopeChoice(ReportScope.series(
                        instanceId: instanceId,
                        tmdbId: widget.id,
                        tvdbId: tvdbId,
                        title: title,
                        sourceTitle: _detailNotifier.state.sourceTitle,
                      )),
                    ),
                  ),
                for (final s in seasons)
                  ListTile(
                    leading: const Icon(Icons.video_library_outlined,
                        color: AppTheme.textSecondary),
                    title: Text(context.l10n.detailSeasonNumber(s.seasonNumber),
                        style: const TextStyle(color: AppTheme.textPrimary)),
                    trailing: (s.episodeCount ?? 0) > 0
                        ? const Icon(Icons.chevron_right,
                            color: AppTheme.textSecondary, size: 18)
                        : null,
                    onTap: () async {
                      // A season with a known episode list narrows once more —
                      // "wrong episode" deserves an episode-shaped report, and a
                      // tighter scope is a cheaper diagnosis. No count, no
                      // second step.
                      final episodes = s.episodeCount ?? 0;
                      if (episodes <= 0) {
                        Navigator.of(sheetContext).pop(
                          _ReportTVScopeChoice(ReportScope.series(
                            instanceId: instanceId,
                            tmdbId: _reportSourceId(s.seasonNumber),
                            tvdbId: tvdbId,
                            seasonNumber: _reportSourceSeason(s.seasonNumber),
                            title: _reportSourceTitle(s.seasonNumber, title),
                            sourceTitle: _reportSourceTitle(s.seasonNumber,
                                _detailNotifier.state.sourceTitle),
                          )),
                        );
                        return;
                      }
                      final scope = await _pickSeasonScope(
                          sheetContext, s.seasonNumber, episodes,
                          title: title, tvdbId: tvdbId, instanceId: instanceId);
                      if (scope != null && sheetContext.mounted) {
                        Navigator.of(sheetContext)
                            .pop(_ReportTVScopeChoice(scope));
                      }
                    },
                  ),
              ],
              const SizedBox(height: 8),
            ],
          ),
        );
      },
    );
  }

  /// The second picker step for one season: the whole season, or one episode.
  Future<ReportScope?> _pickSeasonScope(
      BuildContext parentContext, int seasonNumber, int episodeCount,
      {required String title, int? tvdbId, required String instanceId}) {
    return showAppSheet<ReportScope>(
      parentContext,
      builder: (sheetContext) {
        return AppSheet(
          padding: EdgeInsets.zero,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(20, 0, 20, 8),
                child: Text(
                  context.l10n.detailSeasonProblemPart(seasonNumber),
                  style: const TextStyle(
                      color: AppTheme.textPrimary,
                      fontSize: 16,
                      fontWeight: FontWeight.bold),
                ),
              ),
              ListTile(
                leading: const Icon(Icons.video_library_outlined,
                    color: AppTheme.textSecondary),
                title: Text(context.l10n.detailWholeSeason(seasonNumber),
                    style: const TextStyle(color: AppTheme.textPrimary)),
                onTap: () => Navigator.of(sheetContext).pop(
                  ReportScope.series(
                    instanceId: instanceId,
                    tmdbId: _reportSourceId(seasonNumber),
                    tvdbId: tvdbId,
                    seasonNumber: _reportSourceSeason(seasonNumber),
                    title: _reportSourceTitle(seasonNumber, title),
                    sourceTitle: _reportSourceTitle(
                        seasonNumber, _detailNotifier.state.sourceTitle),
                  ),
                ),
              ),
              Flexible(
                child: SingleChildScrollView(
                  child: Padding(
                    padding: const EdgeInsets.fromLTRB(20, 4, 20, 8),
                    child: Wrap(
                      spacing: 8,
                      runSpacing: 8,
                      children: [
                        for (var e = 1; e <= episodeCount; e++)
                          ActionChip(
                            label: Text('E$e'),
                            onPressed: () => Navigator.of(sheetContext).pop(
                              ReportScope.episode(
                                instanceId: instanceId,
                                tmdbId: _reportSourceId(seasonNumber),
                                tvdbId: tvdbId,
                                seasonNumber: _reportSourceSeason(seasonNumber),
                                episodeNumber: e,
                                title: _reportSourceTitle(seasonNumber, title),
                                sourceTitle: _reportSourceTitle(seasonNumber,
                                    _detailNotifier.state.sourceTitle),
                              ),
                            ),
                          ),
                      ],
                    ),
                  ),
                ),
              ),
              const SizedBox(height: 8),
            ],
          ),
        );
      },
    );
  }

  int _reportSourceId(int season) =>
      _librarySeries?.current?.sourceForSeason(season)?.tmdbId ?? widget.id;

  int _reportSourceSeason(int season) =>
      _librarySeries?.current
          ?.sourceForSeason(season)
          ?.seasonMap
          .entries
          .where((e) => e.value == season)
          .firstOrNull
          ?.key ??
      season;

  String _reportSourceTitle(int season, String title) =>
      _librarySeries?.current?.sourceForSeason(season)?.title ?? title;

  /// Reports follow the request library, never a stale arr-link read from the
  /// previous selection. A link is only a fallback when no default is known.
  String? get _reportInstanceId {
    final selected = _effectiveLibraryId;
    if (selected != null && selected.isNotEmpty) return selected;

    final instances = ref.read(instanceProvider);
    final connection = ref.read(authProvider).valueOrNull?.connection;
    if (widget.mediaType == MediaType.movie) {
      return instances.activeRadarrInstance?.id ??
          connection?.defaultRadarrInstance?.id ??
          _arrLink?.instanceId;
    }
    return instances.activeSonarrInstance?.id ??
        connection?.defaultSonarrInstance?.id ??
        _arrLink?.instanceId;
  }

  void _showStatusSheet(
      BuildContext context, String title, RequestStatus status) {
    showAppSheet(
      context,
      builder: (_) => RequestStatusSheet(
        title: title,
        status: status,
        seasons: _requestNotifier.state.seasons,
      ),
    );
  }
}

/// The full release schedule for a movie: cinema, digital and disc dates
/// TMDB knows for the resolved region, for any movie whether or not it is in
/// a library. Renders nothing at all — not even a header — when
/// [resolveReleaseSchedule] finds no shown milestone anywhere in the
/// payload, matching the shrink-to-nothing discipline `_PendingReleaseLine`
/// already uses below: the page never asserts a schedule it does not have.
class _ReleaseDatesSection extends StatelessWidget {
  final ReleaseSchedule? schedule;

  const _ReleaseDatesSection({required this.schedule});

  @override
  Widget build(BuildContext context) {
    final schedule = this.schedule;
    if (schedule == null) return const SizedBox.shrink();
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        // The leading gap lives inside the Column, past the early return
        // above, so a movie with no resolvable schedule leaves no dead space
        // between the trailer button and whatever follows.
        const SizedBox(height: 24),
        SectionHeader(
          title: context.l10n.browseReleaseDates,
          trailing: Text(
            schedule.regionCode,
            style: const TextStyle(
              color: AppTheme.textSecondary,
              fontSize: 12,
            ),
          ),
        ),
        const SizedBox(height: 12),
        ...schedule.milestones.map((m) => Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: Row(
                children: [
                  Icon(_iconFor(m.type),
                      size: 18, color: AppTheme.textSecondary),
                  const SizedBox(width: 10),
                  Expanded(
                    child: Text(
                      browseLabel(context, m.label),
                      style: const TextStyle(
                        color: AppTheme.textSecondary,
                        fontSize: 14,
                      ),
                    ),
                  ),
                  Text(
                    DateFormat.yMMMd(context.l10n.dateLocale).format(m.date),
                    style: TextStyle(
                      color:
                          m.isUpcoming ? AppTheme.accent : AppTheme.textPrimary,
                      fontSize: 14,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                ],
              ),
            )),
      ],
    );
  }

  /// Keyed on the TMDB release type, not the display label — rewording a
  /// label must never silently drop a row back to the generic icon.
  IconData _iconFor(int type) {
    switch (type) {
      case 2:
      case 3:
        return Icons.theaters_outlined;
      case 4:
        return Icons.play_circle_outline;
      case 5:
        return Icons.album_outlined;
      default:
        return Icons.event_outlined;
    }
  }
}

/// The release milestones a movie hasn't reached yet, e.g.
/// "In cinemas Jun 12 • Digital Sep 4".
///
/// Renders nothing at all — not even padding — when there is nothing still
/// ahead, so the request dock keeps its current shape for the overwhelmingly
/// common case of an already-released title.
class _PendingReleaseLine extends StatelessWidget {
  final ReleaseSchedule? schedule;
  final RequestStatus status;
  final DateTime now;

  const _PendingReleaseLine({
    required this.schedule,
    required this.status,
    required this.now,
  });

  @override
  Widget build(BuildContext context) {
    final pending = pendingReleases(schedule, status: status, now: now);
    if (pending.isEmpty) return const SizedBox.shrink();
    return _DateStatusLine(
        label: localizedPendingReleases(context, pending, now: now));
  }
}

/// Shared supporting date style for movie milestones and TV schedules.
class _DateStatusLine extends StatelessWidget {
  final String label;
  const _DateStatusLine({required this.label});

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.only(top: 8),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.center,
        children: [
          const Icon(Icons.event_outlined,
              size: 15, color: AppTheme.textSecondary),
          const SizedBox(width: 6),
          Flexible(
            child: Text(
              label,
              textAlign: TextAlign.center,
              style: const TextStyle(
                color: AppTheme.textSecondary,
                fontSize: 13,
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// One chip per granted library, each carrying that library's own status
/// ("Movies · Available", "4K Movies · Not Available"). Renders nothing —
/// not even padding — unless the server reported statuses for more than one
/// library, so single-library users keep today's dock exactly.
class _LibraryStatusChips extends StatelessWidget {
  final Map<String, RequestStatus> statuses;
  final Set<String> unknownIds;
  final List<LibraryChoice> libraries;
  final String? selectedId;
  final ValueChanged<String> onSelect;

  const _LibraryStatusChips({
    required this.unknownIds,
    required this.statuses,
    required this.libraries,
    required this.selectedId,
    required this.onSelect,
  });

  @override
  Widget build(BuildContext context) {
    if (statuses.length + unknownIds.length < 2) return const SizedBox.shrink();
    // Connection order (the admin's sort order); ignore libraries the server
    // reported no status for.
    final chips = libraries
        .where((library) =>
            statuses.containsKey(library.id) || unknownIds.contains(library.id))
        .toList();
    if (chips.length < 2) return const SizedBox.shrink();
    return Padding(
      padding: const EdgeInsets.only(top: 10),
      child: Wrap(
        alignment: WrapAlignment.center,
        spacing: 8,
        runSpacing: 8,
        children: chips.map((library) {
          final selected = library.id == selectedId;
          return ChoiceChip(
            label: Text(
                '${library.name} · ${unknownIds.contains(library.id) ? context.l10n.browseCouldnTCheck : browseLabel(context, statuses[library.id]!.label)}'),
            selected: selected,
            onSelected: (_) => onSelect(library.id),
            showCheckmark: false,
            selectedColor: AppTheme.accent,
            backgroundColor: AppTheme.surfaceVariant,
            labelStyle: TextStyle(
              color: selected ? AppTheme.onAccent : AppTheme.textPrimary,
              fontSize: 12,
            ),
            side: const BorderSide(color: AppTheme.border),
          );
        }).toList(),
      ),
    );
  }
}

class _SectionRow extends StatelessWidget {
  final String title;
  final List<MediaItem> items;

  /// Opens the row's feed as a full grid that pages past this first page.
  final VoidCallback? onSeeAll;

  const _SectionRow({
    required this.title,
    required this.items,
    this.onSeeAll,
  });

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          child: SectionHeader(
            title: title,
            trailing: onSeeAll == null
                ? null
                : SeeAllButton(rowTitle: title, onPressed: onSeeAll!),
          ),
        ),
        const SizedBox(height: 12),
        HorizontalItemRow<MediaItem>(
          items: items,
          isLoading: false,
          itemBuilder: (item) => MediaCard(
            id: item.id,
            title: item.title,
            posterPath: item.posterPath,
            width: 100,
            onTap: () => context.push(
              '/detail/${item.mediaType.name}/${item.id}',
            ),
          ),
        ),
      ],
    );
  }
}

/// The Cast row: billing order, a person sheet per tap, See all for the
/// whole cast and crew. Same footprint as [_SectionRow] so the page keeps
/// one rhythm.
class _CastRow extends StatelessWidget {
  final List<CastMember> cast;
  final VoidCallback onSeeAll;

  /// How much of the billing the row itself carries; the sheet has the rest.
  static const shown = 20;

  const _CastRow({required this.cast, required this.onSeeAll});

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          child: SectionHeader(
            title: context.l10n.browseCast,
            trailing: SeeAllButton(
                rowTitle: context.l10n.browseCast, onPressed: onSeeAll),
          ),
        ),
        const SizedBox(height: 12),
        HorizontalItemRow<CastMember>(
          items: cast.take(shown).toList(),
          isLoading: false,
          itemBuilder: (member) => _CastCard(
            member: member,
            onTap: () => showPersonDetailSheet(
              context,
              personId: member.id,
              personName: member.name,
              profilePath: member.profilePath,
            ),
          ),
        ),
      ],
    );
  }
}

/// One person in the Cast row: a 2:3 headshot (TMDB profiles share the
/// poster ratio), their name, and who they played.
class _CastCard extends StatelessWidget {
  final CastMember member;
  final VoidCallback onTap;

  const _CastCard({required this.member, required this.onTap});

  @override
  Widget build(BuildContext context) {
    final path = member.profilePath;
    return SizedBox(
      width: 100,
      child: InkWell(
        borderRadius: BorderRadius.circular(12),
        onTap: onTap,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            ClipRRect(
              borderRadius: BorderRadius.circular(12),
              child: SizedBox(
                width: 100,
                height: 150,
                child: CachedImage(
                  url: path == null
                      ? null
                      : AppConfig.tmdbPoster(path, width: 185),
                  fit: BoxFit.cover,
                  icon: Icons.person,
                  iconSize: 28,
                ),
              ),
            ),
            const SizedBox(height: 6),
            Text(
              member.name,
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: const TextStyle(
                color: AppTheme.textPrimary,
                fontSize: 13,
                fontWeight: FontWeight.w600,
              ),
            ),
            if (member.character case final character?)
              Text(
                character,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: const TextStyle(
                  color: AppTheme.textSecondary,
                  fontSize: 12,
                ),
              ),
          ],
        ),
      ),
    );
  }
}

/// The Details section: one label/value row per known fact, in the
/// release-dates row style, plus the studios as chips that open the browse
/// grid for that studio.
class _DetailsSection extends StatelessWidget {
  final List<TitleFact> facts;
  final List<TaggedId> studios;
  final ValueChanged<TaggedId> onStudio;
  final List<TitleLink> links;
  final ValueChanged<TitleLink> onLink;

  const _DetailsSection({
    required this.facts,
    required this.studios,
    required this.onStudio,
    required this.links,
    required this.onLink,
  });

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        SectionHeader(title: context.l10n.browseDetails),
        const SizedBox(height: 12),
        for (final fact in facts)
          _row(
            browseLabel(context, fact.label),
            Text(
              fact.label == 'Status'
                  ? browseLabel(context, fact.value)
                  : fact.value,
              style: const TextStyle(
                color: AppTheme.textPrimary,
                fontSize: 14,
                fontWeight: FontWeight.w600,
              ),
            ),
          ),
        if (studios.isNotEmpty)
          _row(
            context.l10n.browseStudio,
            Wrap(
              spacing: 6,
              runSpacing: 6,
              children: [
                for (final studio in studios)
                  ActionChip(
                    label: Text(studio.name!,
                        style: const TextStyle(fontSize: 12)),
                    tooltip: context.l10n.detailBrowseCategory(studio.name!),
                    backgroundColor: AppTheme.surfaceVariant,
                    side: const BorderSide(color: AppTheme.border),
                    materialTapTargetSize: MaterialTapTargetSize.shrinkWrap,
                    visualDensity: VisualDensity.compact,
                    onPressed: () => onStudio(studio),
                  ),
              ],
            ),
          ),
        // Outbound, unlike the studio chips, and marked as such.
        if (links.isNotEmpty)
          _row(
            context.l10n.browseLinks,
            Wrap(
              spacing: 6,
              runSpacing: 6,
              children: [
                for (final link in links)
                  ActionChip(
                    avatar: const Icon(Icons.open_in_new,
                        size: 14, color: AppTheme.textSecondary),
                    label:
                        Text(link.label, style: const TextStyle(fontSize: 12)),
                    tooltip: context.l10n.detailOpenOnService(link.label),
                    backgroundColor: AppTheme.surfaceVariant,
                    side: const BorderSide(color: AppTheme.border),
                    materialTapTargetSize: MaterialTapTargetSize.shrinkWrap,
                    visualDensity: VisualDensity.compact,
                    onPressed: () => onLink(link),
                  ),
              ],
            ),
          ),
      ],
    );
  }

  Widget _row(String label, Widget value) => Padding(
        padding: const EdgeInsets.only(bottom: 8),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SizedBox(
              width: 96,
              child: Text(
                label,
                style: const TextStyle(
                  color: AppTheme.textSecondary,
                  fontSize: 14,
                ),
              ),
            ),
            Expanded(child: value),
          ],
        ),
      );
}
