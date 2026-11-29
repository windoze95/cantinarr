import 'package:cantinarr/features/discover/ui/browse_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import '../../../navigation/back_destination.dart';

import '../../../core/layout/adaptive.dart';
import '../../../core/network/backend_client.dart';
import '../../../core/providers/instance_provider.dart';
import '../../../core/providers/library_refresh_provider.dart';
import '../../../core/providers/realtime_provider.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/app_sheet.dart';
import '../../../core/widgets/cached_image.dart';
import '../../../navigation/ambient_page_route.dart';
import '../../auth/logic/auth_provider.dart';
import '../../discover/data/book_discovery_service.dart';
import '../../discover/ui/catalog_setup_button.dart';
import '../../discover/ui/book_browse_screen.dart';
import '../../chaptarr/data/chaptarr_api_service.dart';
import '../../chaptarr/data/chaptarr_image.dart';
import '../../chaptarr/data/chaptarr_models.dart';
import '../../chaptarr/data/book_format_links.dart';
import '../../chaptarr/ui/book_link_controls.dart';
import '../../chaptarr/logic/book_links.dart';
import '../../chaptarr/logic/book_identity.dart';
import '../../chaptarr/logic/book_publication.dart';
import '../../chaptarr/ui/chaptarr_book_screen.dart';
import '../../chaptarr/ui/widgets/book_link_chips.dart';
import '../../issues/ui/report_problem_sheet.dart';
import '../../media_detail/logic/title_links.dart';
import '../../media_access/ui/book_listen_actions.dart';
import '../../media_download/data/media_download_models.dart';
import '../../media_download/ui/media_download_button.dart';
import '../../request/data/book_ownership.dart';
import '../../request/data/request_service.dart';
import '../../request/ui/request_library_picker.dart';
import '../../request/ui/book_format_panel.dart';
import '../data/book_library_service.dart';

/// Requester-facing detail for one book, addressed by its Chaptarr/Readarr
/// foreignBookId. Search navigation supplies [initialBook] for an immediate,
/// metadata-rich presentation; the Books tab rows and notification/deep links
/// carry only the id and a title, so the page resolves the same data by the
/// exact foreign id first and by the title hint's search only when the id
/// names nothing, and the owned-books digest remains the live source of
/// per-format ownership.
class RequesterBookDetailScreen extends ConsumerStatefulWidget {
  final String foreignId;
  final String? linkId, copyId;
  final String? titleHint;
  final ChaptarrBook? initialBook;
  final String? instanceId;
  final DiscoveryBook? discoveryBook;
  final bool discovery;

  /// The term the requester searched to reach this book, when they arrived from
  /// search. Requesting an untracked book makes the server find this exact
  /// metadata record again, and this is the search already proven to return it.
  final String? searchTerm;

  const RequesterBookDetailScreen({
    super.key,
    required this.foreignId,
    this.linkId,
    this.copyId,
    this.titleHint,
    this.initialBook,
    this.instanceId,
    this.searchTerm,
    this.discoveryBook,
    this.discovery = false,
  });

  @override
  ConsumerState<RequesterBookDetailScreen> createState() =>
      _RequesterBookDetailScreenState();
}

class _RequesterBookDetailScreenState
    extends ConsumerState<RequesterBookDetailScreen>
    with WidgetsBindingObserver {
  late final RequestService _requestService;
  ChaptarrBook? _metadata;
  List<ChaptarrBook> _chaptarrRecords = const [];
  Map<int, List<ChaptarrBookFile>> _filesByBook = const {};
  bool _metadataLoading = false;
  int _loadGeneration = 0;
  int _recordsLoadGeneration = 0;
  String? _instanceId;
  bool get _isDiscovery => widget.discovery || widget.discoveryBook != null;
  bool get _copyRoute => widget.linkId != null || widget.copyId != null;
  LinkScope get _linkScope => (
        instance: _instanceId!,
        author: null,
        foreign: widget.foreignId,
        admin: false
      );

  ChaptarrBook? _selected(BookLinkView? view) {
    for (final link in view?.links ?? const <BookFormatLink>[]) {
      if ('${link.id}' != widget.linkId) continue;
      for (final copy in link.copies) {
        if ('${copy.id}' == widget.copyId &&
            copy.foreignBookId == widget.foreignId) {
          return copy;
        }
      }
    }
    return null;
  }

  /// The foreignBookId the library files this book under, when the server
  /// reported it differs from [widget.foreignId] (Chaptarr re-keys created
  /// records to its own canonical ids). Ownership and library actions follow
  /// this binding; the format panel keeps the selected ID.
  String? _canonicalForeignId;

  String get _effectiveForeignId => _canonicalForeignId ?? widget.foreignId;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _requestService =
        RequestService(backendDio: ref.read(backendClientProvider));
    _startLoads();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) _refreshBookTruth();
  }

  @override
  void didUpdateWidget(covariant RequesterBookDetailScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.foreignId != widget.foreignId ||
        oldWidget.linkId != widget.linkId ||
        oldWidget.copyId != widget.copyId ||
        // A route refresh can drop its navigation-only search payload. Keep
        // the loaded record; an explicitly supplied new selection replaces it.
        (widget.initialBook != null &&
            oldWidget.initialBook != widget.initialBook) ||
        oldWidget.titleHint != widget.titleHint ||
        oldWidget.instanceId != widget.instanceId ||
        oldWidget.discovery != widget.discovery ||
        oldWidget.discoveryBook != widget.discoveryBook) {
      _startLoads();
    }
  }

  void _startLoads() {
    final generation = ++_loadGeneration;
    _recordsLoadGeneration++;
    _instanceId = widget.instanceId ??
        ref.read(instanceProvider).activeChaptarrInstance?.id;
    _metadata = _copyRoute ? null : widget.initialBook;
    _chaptarrRecords = const [];
    _filesByBook = const {};
    _canonicalForeignId = null;
    // The id fetch runs whenever no record rode along, so the page waits on
    // it rather than flashing "not found" at a book only that fetch can name.
    _metadataLoading = !_copyRoute && widget.initialBook == null;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || generation != _loadGeneration || _isDiscovery) return;
      if (!_copyRoute) _resolveMetadata(generation);
      _resolveChaptarrRecords(generation);
    });
  }

  ChaptarrApiService? _chaptarrService() {
    final instanceId = _instanceId;
    if (instanceId == null) return null;
    return ChaptarrApiService(
      backendDio: ref.read(backendClientProvider),
      instanceId: instanceId,
    );
  }

  /// Cold native links load metadata by ID, then title. Only the selected
  /// native ID can supply metadata; a similar title is a different result.
  Future<void> _resolveMetadata(int generation) async {
    if (_metadata != null) return;
    final service = _chaptarrService();
    if (service == null) {
      if (mounted && generation == _loadGeneration) {
        setState(() => _metadataLoading = false);
      }
      return;
    }
    ChaptarrBook? match;
    if (widget.foreignId.trim().isNotEmpty) {
      try {
        match = _exactMatch(await service.lookupBook(widget.foreignId));
      } catch (_) {
        // An unreadable id fetch is not an answer; the title search below
        // still gets its turn.
      }
    }
    final term = widget.titleHint?.trim() ?? '';
    if (match == null && term.isNotEmpty) {
      try {
        final results = await service.lookupBook(term);
        match = _exactMatch(results);
      } catch (_) {
        // The title hint still gives the requester a useful fallback.
      }
    }
    if (!mounted || generation != _loadGeneration) return;
    setState(() {
      _metadata = match;
      _metadataLoading = false;
    });
  }

  /// The one result that is this page's own record, never a substitute.
  ChaptarrBook? _exactMatch(List<ChaptarrBook> results) {
    for (final book in results) {
      if (book.foreignBookId == widget.foreignId) return book;
    }
    return null;
  }

  /// Resolve exact live Chaptarr records. Lookup records and the requester
  /// digest intentionally lack trustworthy numeric library/file ids, so only
  /// this live list may back admin navigation or requester downloads.
  Future<void> _resolveChaptarrRecords(int generation) async {
    if (_isDiscovery) return;
    final auth = ref.read(authProvider).valueOrNull;
    final isAdmin = auth?.user?.isAdmin ?? false;
    final downloadsEnabled =
        auth?.connection?.mediaDownloadsEnabledFor(_instanceId) ?? false;
    if (!isAdmin && !downloadsEnabled) return;
    final service = _chaptarrService();
    if (service == null) return;
    final recordsGeneration = ++_recordsLoadGeneration;
    try {
      final ChaptarrBook? copy;
      if (_copyRoute) {
        if (widget.instanceId == null) return;
        final view = await ref.read(bookLinksProvider(_linkScope).future);
        if (!mounted ||
            generation != _loadGeneration ||
            recordsGeneration != _recordsLoadGeneration) return;
        copy = _selected(view);
        if (copy == null) return;
      } else {
        copy = null;
      }
      final books = copy == null
          ? await service.getBooks()
          : [await service.getBookById(copy.id)];
      final matches = books
          .where((book) =>
              book.id > 0 &&
              book.foreignBookId == _effectiveForeignId &&
              (copy == null || copy.sameCopy(book)))
          .toList(growable: false)
        ..sort((a, b) => a.format.index.compareTo(b.format.index));
      final filesByBook = <int, List<ChaptarrBookFile>>{};
      if (downloadsEnabled) {
        final results = await Future.wait(matches.map((book) async {
          try {
            return await service.getBookFiles(bookId: book.id);
          } catch (_) {
            return const <ChaptarrBookFile>[];
          }
        }));
        for (var i = 0; i < matches.length; i++) {
          filesByBook[matches[i].id] =
              results[i].where((file) => file.id > 0).toList(growable: false);
        }
      }
      if (!mounted ||
          generation != _loadGeneration ||
          recordsGeneration != _recordsLoadGeneration) {
        return;
      }
      setState(() {
        _chaptarrRecords = matches;
        _filesByBook = filesByBook;
      });
    } catch (_) {
      if (_copyRoute &&
          mounted &&
          generation == _loadGeneration &&
          recordsGeneration == _recordsLoadGeneration) {
        setState(() {
          _chaptarrRecords = const [];
          _filesByBook = const {};
        });
      }
      // A transient Chaptarr failure keeps the optional link hidden.
    }
  }

  /// Follows a verified library binding for files and actions. Metadata and
  /// request submission keep the original selected ID.
  void _onCanonicalForeignId(String canonical) {
    if (!mounted || canonical.isEmpty || canonical == _effectiveForeignId) {
      return;
    }
    setState(() {
      _canonicalForeignId = canonical == widget.foreignId ? null : canonical;
      // Files and admin actions belong to the previous binding. Retire them
      // immediately, including when the follow-up library read fails.
      _chaptarrRecords = const [];
      _filesByBook = const {};
      _recordsLoadGeneration++;
    });
    _resolveChaptarrRecords(_loadGeneration);
  }

  Future<void> _onRequestCompleted() async {
    // The request may have created the live Chaptarr records immediately.
    // Refresh both the ownership digest and the admin destination in place.
    ref.invalidate(ownedBooksForInstanceProvider(_instanceId));
    ref.invalidate(bookLibraryDigestProvider(_instanceId));
    ref.read(libraryRefreshTickProvider.notifier).state++;
    await _resolveChaptarrRecords(_loadGeneration);
  }

  Future<void> _refreshBookTruth() async {
    if (_instanceId != null) ref.invalidate(bookLinksProvider(_linkScope));
    ref.invalidate(bookLibraryDigestProvider(_instanceId));
    ref.invalidate(ownedBooksForInstanceProvider(_instanceId));
    ref.read(libraryRefreshTickProvider.notifier).state++;
    await _resolveChaptarrRecords(_loadGeneration);
  }

  /// The formats a reporter can flag. Live Chaptarr records are the richest
  /// truth but resolve only for admins/download-enabled users; plain requesters
  /// fall back to the requester-visible ownership digest (owned = monitored or
  /// downloaded, which includes a stuck download — exactly what reports are
  /// for), failing closed while the digest is still unknown.
  List<BookFormat> _reportableFormats(OwnedTitle? owned) {
    final live = _chaptarrRecords
        .where((record) => record.id > 0)
        .map((record) => record.format)
        .where((format) => format != BookFormat.unknown)
        .toSet()
        .toList();
    if (live.isNotEmpty) return live;
    if (owned == null || !owned.statusKnown) return const [];
    return [
      if (owned.ownership.ebook.owned) BookFormat.ebook,
      if (owned.ownership.audiobook.owned) BookFormat.audiobook,
    ];
  }

  /// A book is reportable once the library tracks it in some form (a live
  /// Chaptarr record, or an owned format in the requester digest) and the
  /// server allows reporting — mirroring the movie/TV gate, which also derives
  /// from requester-visible library truth.
  bool _canReportBook(OwnedTitle? owned) {
    final allow =
        ref.watch(authProvider).valueOrNull?.connection?.allowReporting ??
            false;
    if (!allow || _instanceId == null) return false;
    if (_chaptarrRecords.any((record) => record.id > 0)) return true;
    return _reportableFormats(owned).isNotEmpty;
  }

  /// Opens the report flow. An ebook and audiobook of the same title are
  /// distinct Chaptarr records, so when both exist the reporter picks which
  /// format the problem is about — never a silent merge. With no format
  /// knowledge at all the report goes up format-less and the server resolves
  /// (or asks for the format via its ambiguity error).
  Future<void> _onReportProblem(String title, OwnedTitle? owned) async {
    final instanceId = _instanceId;
    if (instanceId == null) return;
    final formats = _reportableFormats(owned);
    String? format;
    if (formats.length == 1) {
      format = formats.first == BookFormat.audiobook ? 'audiobook' : 'ebook';
    } else if (formats.length > 1) {
      final picked = await showAppSheet<BookFormat>(
        context,
        builder: (sheetContext) => AppSheet(
          padding: EdgeInsets.zero,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Padding(
                padding: EdgeInsets.fromLTRB(24, 0, 24, 6),
                child: Text(context.l10n.browseWhichFormatIsTheProblemWith),
              ),
              ListTile(
                leading: const Icon(Icons.menu_book_outlined),
                title: Text(context.l10n.browseEBook),
                onTap: () => Navigator.of(sheetContext).pop(BookFormat.ebook),
              ),
              ListTile(
                leading: const Icon(Icons.headphones_outlined),
                title: Text(context.l10n.browseAudiobook),
                onTap: () =>
                    Navigator.of(sheetContext).pop(BookFormat.audiobook),
              ),
            ],
          ),
        ),
      );
      if (picked == null) return;
      format = picked == BookFormat.audiobook ? 'audiobook' : 'ebook';
    }
    if (!mounted) return;
    await showReportProblemSheet(
      context,
      scope: ReportScope.book(
        instanceId: instanceId,
        foreignId: _effectiveForeignId,
        format: format,
        title: title,
      ),
      onSubmitted: _refreshBookTruth,
    );
  }

  Future<void> _openInChaptarr() async {
    if (_chaptarrRecords.isEmpty) return;
    final instanceId = _instanceId;
    if (instanceId == null) return;
    await Navigator.of(context, rootNavigator: true).push(
      AmbientPageRoute(
        builder: (_) => ChaptarrBookScreen(
          instanceId: instanceId,
          records: _chaptarrRecords,
          bookTitle: _chaptarrRecords.first.title,
        ),
      ),
    );
    if (mounted) await _refreshBookTruth();
  }

  @override
  Widget build(BuildContext context) {
    if (_isDiscovery) {
      return BookCatalogRetiredScreen(
        title: widget.discoveryBook?.title ?? widget.titleHint ?? '',
        instanceId: _instanceId,
      );
    }
    ref.listen(libraryChangedEventsProvider, (_, next) {
      if (next.hasValue) _refreshBookTruth();
    });
    // A config refresh can enable downloads for this exact Chaptarr instance
    // while the detail page remains open. Re-resolve its live file records so
    // the newly available actions do not require reopening the screen.
    ref.listen(authProvider, (_, __) {
      _resolveChaptarrRecords(_loadGeneration);
    });
    ref.listen(
      instanceProvider.select((state) => state.activeChaptarrInstance?.id),
      (previous, next) {
        if (previous == next || widget.instanceId != null) return;
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (mounted) setState(_startLoads);
        });
      },
    );
    final linkState =
        _instanceId == null ? null : ref.watch(bookLinksProvider(_linkScope));
    final view =
        linkState?.isLoading == false ? linkState?.asData?.value : null;
    final selected = _selected(view);
    final digest = _instanceId == null
        ? const AsyncData(<OwnedTitle>[])
        : ref.watch(ownedBooksForInstanceProvider(_instanceId));
    return Scaffold(
      appBar: AppBar(
        leading:
            BackButton(onPressed: () => backFromMediaDetail(context, 'book')),
        title: Text(context.l10n.browseBookDetails),
      ),
      // Metadata renders immediately; ownership and request truth resolve in
      // their own rows instead of blanking the whole page behind one digest.
      body: _copyRoute && (selected == null || widget.instanceId == null)
          ? Center(
              child: linkState?.isLoading == true
                  ? const CircularProgressIndicator()
                  : TextButton(
                      onPressed: _refreshBookTruth,
                      child: Text(context.l10n.bookLinkUnavailable)))
          : _resolved(digest.valueOrNull ?? const [], view, selected,
              linkState?.hasError == true),
    );
  }

  Widget _resolved(List<OwnedTitle> titles, BookLinkView? view,
      ChaptarrBook? selected, bool linkError) {
    final libraryMatch = matchBookToLibrary(
      _canonicalForeignId != null
          ? ChaptarrBook(id: 0, title: '', foreignBookId: _effectiveForeignId)
          : _metadata ??
              ChaptarrBook(id: 0, title: '', foreignBookId: widget.foreignId),
      titles,
    );
    final owned = selected != null &&
            libraryMatch.title?.foreignBookId != widget.foreignId
        ? null
        : libraryMatch.title;

    final live = selected == null
        ? _chaptarrRecords.firstOrNull
        : _chaptarrRecords.where(selected.sameCopy).firstOrNull ?? selected;
    final hintedTitle = widget.titleHint?.trim() ?? '';
    final title = _firstText([
      selected?.title,
      _metadata?.title,
      live?.title,
      owned?.title,
      hintedTitle,
      view?.links
          .expand((l) => l.copies)
          .where((b) => b.foreignBookId == widget.foreignId)
          .firstOrNull
          ?.title,
    ]);
    if (title.isEmpty) {
      return _metadataLoading
          ? const Center(
              child: CircularProgressIndicator(color: AppTheme.accent),
            )
          : _notFound();
    }

    final author = _firstText([
      _metadata?.author?.authorName,
      live?.author?.authorName,
      owned?.author,
    ]);
    // Navigation is gated on the digest for the same reason the series line is:
    // /detail/author/{id} resolves the LIBRARY's author identity, and the
    // digest is the only source stamped from the library's own author record.
    // A name that came from a metadata lookup or a live record may belong to a
    // different provider's idea of this author, so it renders as plain,
    // untappable text rather than pointing at a page that cannot resolve it.
    final authorNavigableId = owned?.authorForeignId.trim() ?? '';
    // Navigation is gated on the digest specifically (D-06): only the
    // digest's series name was produced by parseSeriesTitle against this
    // library, so only it is guaranteed to address
    // /api/requests/book-series-detail. A label sourced from a live Chaptarr
    // record or from metadata always renders as plain, untappable text.
    final seriesNavigableName = owned?.series.trim() ?? '';
    // The digest's assembled "Name #Position" label leads, and a live/
    // metadata record's raw seriesTitle is only a display fallback for a book
    // whose digest row hasn't resolved yet (admin / downloads-enabled path).
    // This deliberately inverts the _metadata-first order the neighbouring
    // title/author/overview derivations use: the series page shows the
    // library's own run, and the digest is the one value that was parsed
    // against it, so the label and the tap target always agree on source
    // (D-06). The navigable name above stays the digest's alone regardless.
    final seriesLabel = _firstText([
      _seriesLabel(seriesNavigableName, owned?.seriesPosition ?? ''),
      live?.seriesTitle,
      _metadata?.seriesTitle,
    ]);
    final libraryPublication = live == null
        ? BookPublication(year: owned?.year ?? 0)
        : BookPublication.fromBook(live, fallbackYear: owned?.year ?? 0);
    final publication = _metadata == null
        ? libraryPublication
        : BookPublication.fromBook(_metadata!,
            fallbackYear: libraryPublication.year);
    final overview = _firstText([
      _metadata?.displayOverview,
      live?.displayOverview,
    ]);
    final genres = _metadata?.genres.isNotEmpty ?? false
        ? _metadata!.genres
        : (live?.genres ?? const <String>[]);
    // The lookup record leads, as it does for every line above; a live
    // library record fills in only when the lookup named no outside page.
    final metadataLinks =
        _metadata == null ? const <TitleLink>[] : bookLinks(_metadata!);
    final links = metadataLinks.isNotEmpty
        ? metadataLinks
        : (live == null ? const <TitleLink>[] : bookLinks(live));
    final ownership = owned?.ownership;
    final auth = ref.watch(authProvider).valueOrNull;
    final instanceId = _instanceId;
    final downloadsEnabled =
        auth?.connection?.mediaDownloadsEnabledFor(instanceId) ?? false;
    final ebookFiles = _downloadChoicesFor(BookFormat.ebook, selected);
    final audiobookFiles = _downloadChoicesFor(BookFormat.audiobook, selected);
    final isAdmin = auth?.user?.isAdmin ?? false;

    final requestRefreshTick = ref.watch(libraryRefreshTickProvider);
    ChaptarrImageSource? cover;
    if (instanceId != null) {
      final rawOwnedCover = owned?.cover.trim() ?? '';
      final ownedCover =
          rawOwnedCover.toLowerCase().startsWith('http') ? '' : rawOwnedCover;
      final remoteCover = _firstText([
        _metadata?.remoteCoverUrl,
        live?.remoteCoverUrl,
      ]);
      // Live Chaptarr book covers are safe only when relative and routed back
      // through Cantinarr. An absolute arr-origin URL is never surfaced.
      final liveCover = live?.coverUrl ?? '';
      final safeLiveCover =
          liveCover.toLowerCase().startsWith('http') ? '' : liveCover;
      cover = chaptarrImageSource(
        ref,
        _firstText([ownedCover, remoteCover, safeLiveCover]),
        instanceId,
      );
    }

    return CenteredContent(
      // Keep the document and its request state mounted while reading a long
      // synopsis, without lazy-list offset estimates or repeated status reads.
      child: SingleChildScrollView(
        padding: const EdgeInsets.fromLTRB(24, 20, 24, 32),
        child:
            Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
          Center(
            child: ClipRRect(
              borderRadius: BorderRadius.circular(AppTheme.radiusMedium),
              child: CachedImage(
                url: cover?.url,
                headers: cover?.headers,
                width: 132,
                height: 198,
                icon: Icons.menu_book,
                iconSize: 36,
              ),
            ),
          ),
          const SizedBox(height: 20),
          Semantics(
            header: true,
            child: Text(
              title,
              textAlign: TextAlign.center,
              style: Theme.of(context).textTheme.headlineSmall,
            ),
          ),
          if (author.isNotEmpty) ...[
            const SizedBox(height: 6),
            authorNavigableId.isEmpty
                ? Text(
                    author,
                    textAlign: TextAlign.center,
                    style: Theme.of(context).textTheme.bodyLarge?.copyWith(
                          color: AppTheme.textSecondary,
                        ),
                  )
                : InkWell(
                    key: const ValueKey('book-author-link'),
                    onTap: () {
                      final instanceId = _instanceId;
                      context.push(
                        '/detail/author/${Uri.encodeComponent(authorNavigableId)}'
                        '?name=${Uri.encodeQueryComponent(author)}'
                        '${instanceId == null ? '' : '&instance_id=${Uri.encodeQueryComponent(instanceId)}'}',
                      );
                    },
                    child: Text(
                      author,
                      textAlign: TextAlign.center,
                      style: Theme.of(context).textTheme.bodyLarge?.copyWith(
                            color: AppTheme.accent,
                          ),
                    ),
                  ),
          ],
          if (seriesLabel.isNotEmpty) ...[
            const SizedBox(height: 6),
            seriesNavigableName.isEmpty
                ? Text(
                    seriesLabel,
                    textAlign: TextAlign.center,
                    style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                          color: AppTheme.textSecondary,
                        ),
                  )
                : InkWell(
                    key: const ValueKey('book-series-link'),
                    onTap: () {
                      final instanceId = _instanceId;
                      context.push(
                        '/detail/series/${Uri.encodeComponent(seriesNavigableName)}'
                        '${instanceId == null ? '' : '?instance_id=${Uri.encodeQueryComponent(instanceId)}'}',
                      );
                    },
                    child: Text(
                      seriesLabel,
                      textAlign: TextAlign.center,
                      style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                            color: AppTheme.accent,
                          ),
                    ),
                  ),
          ],
          if (publication.summary.isNotEmpty) ...[
            const SizedBox(height: 6),
            Text(
              localizedBookPublicationSummary(context, publication),
              textAlign: TextAlign.center,
              style: Theme.of(context).textTheme.bodySmall,
            ),
          ],
          if (publication.editionLabel.isNotEmpty) ...[
            const SizedBox(height: 4),
            Text(publication.editionLabel,
                textAlign: TextAlign.center,
                style: Theme.of(context).textTheme.bodySmall),
          ],
          const SizedBox(height: 24),
          if (linkError)
            TextButton(
                onPressed: _refreshBookTruth,
                child: Text(context.l10n.bookLinkUnavailable)),
          if (selected != null) ...[
            Text(copyLabel(context, selected)),
            Text(copyState(context, selected)),
            Text(context.l10n.bookLinkRequestScope),
          ],
          for (final link in view?.links ?? const <BookFormatLink>[])
            ExpansionTile(
                key: PageStorageKey('copies:$instanceId:${link.id}'),
                title: Text(context.l10n.bookLinkedCopies),
                children: [
                  for (final b in link.copies)
                    ListTile(
                        title: Text(copyLabel(context, b)),
                        subtitle: Text('${b.title}\n${copyState(context, b)}'),
                        enabled: selected?.id != b.id,
                        onTap: () => context.push(Uri(pathSegments: [
                              '',
                              'detail',
                              'book',
                              b.foreignBookId!
                            ], queryParameters: {
                              'source': 'chaptarr',
                              'instance_id': instanceId!,
                              'book_link': '${link.id}',
                              'copy': '${b.id}'
                            }).toString())),
                ]),
          if (instanceId == null)
            const CatalogSetupButton(serviceType: 'chaptarr')
          else
            BookFormatPanel(
              key: ValueKey(
                  'book-formats:${widget.foreignId}:$instanceId:${widget.copyId}'),
              foreignId: widget.foreignId,
              title: title,
              instanceId: instanceId,
              requestLibraries: requestLibraries(auth?.connection, 'chaptarr'),
              defaultRequestLibraryId:
                  defaultRequestLibrary(auth?.connection, 'chaptarr'),
              chooseRequestLibrary: selected == null,
              onlyFormat: selected == null
                  ? null
                  : BookRequestFormat.tryFromValue(selected.mediaType!),
              verifySelection: selected == null
                  ? null
                  : () async {
                      final scope = _linkScope;
                      try {
                        final fresh = await loadBookLinks(
                            ref.read(backendClientProvider), scope);
                        final current = _selected(fresh);
                        if (mounted &&
                            current != null &&
                            selected.sameCopy(current) &&
                            _linkScope == scope) {
                          return true;
                        }
                      } catch (_) {
                        // Discard the selection on provider or access failures.
                      }
                      if (mounted) ref.invalidate(bookLinksProvider(scope));
                      return false;
                    },
              searchTerm: widget.searchTerm,
              service: _requestService,
              ownership: ownership,
              ownershipStatusKnown: owned?.statusKnown ?? true,
              identityAmbiguous: libraryMatch.ambiguous,
              refreshTick: requestRefreshTick,
              onCanonicalForeignId:
                  selected == null ? _onCanonicalForeignId : null,
              audiobookListen: selected != null &&
                      (selected.mediaType != 'audiobook' ||
                          view!.links
                                  .expand((l) => l.copies)
                                  .where((b) =>
                                      b.foreignBookId ==
                                          selected.foreignBookId &&
                                      b.mediaType == 'audiobook')
                                  .length !=
                              1)
                  ? null
                  : BookListenActions(
                      instanceId: instanceId,
                      foreignBookId: _effectiveForeignId,
                      refreshTick: requestRefreshTick),
              ebookDownload: !downloadsEnabled || ebookFiles.isEmpty
                  ? null
                  : MediaDownloadChoiceButton(
                      instanceId: instanceId,
                      choices: ebookFiles,
                      label: context.l10n.browseDownloadEBook,
                      sheetTitle: context.l10n.browseDownloadEBook,
                      iconOnly: true,
                    ),
              audiobookDownload: !downloadsEnabled || audiobookFiles.isEmpty
                  ? null
                  : MediaDownloadChoiceButton(
                      instanceId: instanceId,
                      choices: audiobookFiles,
                      label: context.l10n.browseDownloadAudiobook,
                      sheetTitle: context.l10n.browseDownloadAudiobook,
                      iconOnly: true,
                    ),
              onRequestCompleted: _onRequestCompleted,
            ),
          // Optional library actions and genres follow the synopsis so late
          // library responses cannot move it while someone is reading.
          if (overview.isNotEmpty) ...[
            const SizedBox(height: 24),
            Text(context.l10n.browseAboutThisBook,
                style: Theme.of(context).textTheme.titleMedium),
            const SizedBox(height: 8),
            Text(
              overview,
              style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                    color: AppTheme.textPrimary,
                  ),
            ),
          ],
          if (selected == null && _canReportBook(owned)) ...[
            const SizedBox(height: 18),
            // Mirrors the shared ReportProblemButton, but routes through the
            // format picker: an ebook and audiobook are distinct records.
            OutlinedButton.icon(
              onPressed: () => _onReportProblem(title, owned),
              icon: const Icon(Icons.flag_outlined,
                  size: 18, color: AppTheme.textSecondary),
              label: Text(context.l10n.browseReportAProblem,
                  style: TextStyle(color: AppTheme.textPrimary)),
              style: OutlinedButton.styleFrom(
                side: const BorderSide(color: AppTheme.border),
                shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(10)),
                padding: const EdgeInsets.symmetric(vertical: 12),
              ),
            ),
          ],
          if (selected == null && isAdmin && _chaptarrRecords.isNotEmpty) ...[
            const SizedBox(height: 18),
            Center(
              child: OutlinedButton.icon(
                onPressed: _openInChaptarr,
                icon: const Icon(Icons.open_in_new_rounded, size: 17),
                label: Text(context.l10n.browseManageBook),
              ),
            ),
          ],
          if (genres.isNotEmpty) ...[
            const SizedBox(height: 22),
            Wrap(
              alignment: WrapAlignment.center,
              spacing: 6,
              runSpacing: 6,
              children: genres
                  .map((genre) => Chip(
                        label: Text(genre),
                        backgroundColor: AppTheme.surfaceVariant,
                        side: const BorderSide(color: AppTheme.border),
                        materialTapTargetSize: MaterialTapTargetSize.shrinkWrap,
                        visualDensity: VisualDensity.compact,
                      ))
                  .toList(),
            ),
          ],
          // Outbound, and marked as such. Shown with or without an overview:
          // the page is the reader's route to the book's own page elsewhere.
          if (links.isNotEmpty) ...[
            const SizedBox(height: 24),
            Text(context.l10n.browseLinks,
                style: Theme.of(context).textTheme.titleMedium),
            const SizedBox(height: 8),
            Center(child: BookLinkChips(links)),
          ],
        ]),
      ),
    );
  }

  List<MediaDownloadChoice> _downloadChoicesFor(
      BookFormat format, ChaptarrBook? selected) {
    final choices = <MediaDownloadChoice>[];
    for (final record in _chaptarrRecords) {
      if (record.format != format) continue;
      if (selected != null && !selected.sameCopy(record)) continue;
      final files = _filesByBook[record.id] ?? const [];
      for (var i = 0; i < files.length; i++) {
        final file = files[i];
        if (selected != null && file.bookId != selected.id) continue;
        final details = [
          if (file.qualityName?.isNotEmpty ?? false) file.qualityName!,
          if (file.size > 0) file.sizeFormatted,
        ].join(' · ');
        choices.add(MediaDownloadChoice(
          fileId: file.id,
          label: _bookFileLabel(context, file, i),
          subtitle: details.isEmpty ? null : details,
          reportedPath: file.path,
        ));
      }
    }
    return choices;
  }

  Widget _notFound() {
    return Center(
      child: Padding(
        padding: const EdgeInsets.all(32),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            const Icon(Icons.menu_book,
                size: 48, color: AppTheme.textSecondary),
            const SizedBox(height: 12),
            Text(
              context.l10n
                  .browseThisBookCouldNotBeFoundItMayHaveBeenRemovedFromBrowseTheLibrary,
              textAlign: TextAlign.center,
              style: TextStyle(color: AppTheme.textSecondary),
            ),
            const SizedBox(height: 16),
            OutlinedButton(
              onPressed: () => context.go('/dashboard/books'),
              child: Text(context.l10n.browseBrowseBooks),
            ),
          ],
        ),
      ),
    );
  }
}

String _bookFileLabel(BuildContext context, ChaptarrBookFile file, int index) {
  final path = file.path?.replaceAll('\\', '/') ?? '';
  final parts = path.split('/').where((part) => part.isNotEmpty).toList();
  return parts.isEmpty ? context.l10n.detailFileNumber(index + 1) : parts.last;
}

/// Combines a series name and its position into one display label
/// ("Name #Position"). This is the single place that assembly happens, so an
/// empty position can never produce a trailing separator, and a blank name
/// always yields a blank label.
String _seriesLabel(String name, String position) {
  final trimmedName = name.trim();
  if (trimmedName.isEmpty) return '';
  final trimmedPosition = position.trim();
  return trimmedPosition.isEmpty
      ? trimmedName
      : '$trimmedName #$trimmedPosition';
}

String _firstText(Iterable<String?> values) {
  for (final value in values) {
    final text = value?.trim() ?? '';
    if (text.isNotEmpty) return text;
  }
  return '';
}
