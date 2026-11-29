import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import '../../../core/layout/adaptive.dart';
import '../../../core/network/backend_client.dart';
import '../../../core/network/library_settings_service.dart';
import 'author_actions.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/cached_image.dart';
import '../../../core/widgets/error_banner.dart';
import '../../../core/widgets/section_header.dart';
import '../../../navigation/ambient_page_route.dart';
import '../data/chaptarr_add_payload.dart';
import '../data/chaptarr_api_service.dart';
import '../data/chaptarr_image.dart';
import '../data/chaptarr_models.dart';
import '../data/book_format_links.dart';
import '../../auth/logic/auth_provider.dart';
import 'book_link_controls.dart';
import 'chaptarr_book_screen.dart';
import 'widgets/book_status.dart';
import 'widgets/format_picker.dart';

/// Author detail: an author summary plus the author's books, each with its
/// format badges, availability line and a monitor toggle. Tapping a book drills
/// into its editions/files. Mirrors [SonarrSeriesDetailScreen].
class ChaptarrAuthorDetailScreen extends ConsumerStatefulWidget {
  final String instanceId;
  final int authorId;
  final String? authorName;

  const ChaptarrAuthorDetailScreen({
    super.key,
    required this.instanceId,
    required this.authorId,
    this.authorName,
  });

  @override
  ConsumerState<ChaptarrAuthorDetailScreen> createState() =>
      _ChaptarrAuthorDetailScreenState();
}

class _ChaptarrAuthorDetailScreenState
    extends ConsumerState<ChaptarrAuthorDetailScreen> {
  late ChaptarrApiService _service;
  int _generation = 0;
  ChaptarrAuthor? _author;
  List<ChaptarrBook> _books = [];
  bool _isLoading = true;
  String? _error;
  final Set<int> _togglingBooks = {};
  // Keys ("<groupKey>:<format index>") of format records currently being added.
  final Set<String> _addingFormats = {};

  @override
  void initState() {
    super.initState();
    _start();
  }

  @override
  void didUpdateWidget(covariant ChaptarrAuthorDetailScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.instanceId != widget.instanceId ||
        oldWidget.authorId != widget.authorId) {
      _generation++;
      _author = null;
      _books = [];
      _start();
    }
  }

  void _start() {
    _service = ChaptarrApiService(
      backendDio: ref.read(backendClientProvider),
      instanceId: widget.instanceId,
    );
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _load();
    });
  }

  Future<void> _load() async {
    final generation = ++_generation;
    ref.invalidate(bookLinksProvider(_scope));
    setState(() => _isLoading = true);
    try {
      // Kick off both requests, then await — effectively parallel without the
      // heterogeneous Future.wait cast.
      final authorFuture = _service.getAuthorById(widget.authorId);
      final booksFuture = _service.getBooks(authorId: widget.authorId);
      final author = await authorFuture;
      final books = await booksFuture;
      if (!mounted || generation != _generation) return;
      books.sort((a, b) => (b.releaseDate ?? DateTime(0))
          .compareTo(a.releaseDate ?? DateTime(0)));
      setState(() {
        _author = author;
        _books = books;
        _isLoading = false;
        _error = null;
      });
    } catch (e) {
      if (!mounted || generation != _generation) return;
      _books = [];
      setState(() {
        _isLoading = false;
        _error = context.l10n.adminFailedToLoadAuthor((e).toString());
      });
    }
  }

  Future<void> _toggleBooksMonitored(List<ChaptarrBook> records) async {
    if (records.isEmpty) return;
    final target = !records.any((book) => book.monitored);
    final ids = records.map((book) => book.id).toSet();
    final primary = records.first;
    setState(() => _togglingBooks.addAll(ids));
    try {
      await _service.setBookMonitored(ids.toList(), target);
      if (!mounted) return;
      // Reflect the change locally without a full reload.
      var movedSections = false;
      setState(() {
        final wasMonitored = _books.any((candidate) =>
            candidate.groupKey == primary.groupKey && candidate.monitored);
        _books = _books
            .map((book) =>
                ids.contains(book.id) ? _withMonitored(book, target) : book)
            .toList();
        final isMonitored = _books.any((candidate) =>
            candidate.groupKey == primary.groupKey && candidate.monitored);
        movedSections = wasMonitored != isMonitored;
      });
      final format = chaptarrFormatLabel(primary.format, strings: context.l10n);
      final message = movedSections
          ? target
              ? context.l10n
                  .adminMovedToTrackedBooks((primary.title).toString())
              : context.l10n
                  .adminMovedOutOfTrackedBooks((primary.title).toString())
          : target
              ? context.l10n.adminTrackingFor(
                  (format).toString(), (primary.title).toString())
              : context.l10n.adminStoppedTrackingFor(
                  (format).toString(), (primary.title).toString());
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(message)));
    } catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content:
              Text(context.l10n.adminCouldNotChangeTracking((e).toString()))));
    } finally {
      if (mounted) setState(() => _togglingBooks.removeAll(ids));
    }
  }

  void _openBookGroup(List<ChaptarrBook> records, {bool exactCopy = false}) {
    Navigator.of(context, rootNavigator: true).push(
      AmbientPageRoute(
        builder: (_) => ChaptarrBookScreen(
          instanceId: widget.instanceId,
          records: records,
          exactCopy: exactCopy,
          bookTitle: records.first.title,
        ),
      ),
    );
  }

  /// Groups the flat book list into one entry per title: Chaptarr stores a
  /// title's ebook and audiobook as separate records sharing a foreignBookId.
  /// Insertion order (already release-date sorted) is preserved; within a group
  /// ebook is ordered before audiobook.
  List<List<ChaptarrBook>> _groupedBooks() {
    final groups = <String, List<ChaptarrBook>>{};
    for (final b in _books) {
      (groups[b.groupKey] ??= []).add(b);
    }
    for (final records in groups.values) {
      records.sort((a, b) => a.format.index.compareTo(b.format.index));
    }
    return groups.values.toList();
  }

  Widget _bookCard(List<ChaptarrBook> records) => _BookCard(
        key: ValueKey('book:${records.first.groupKey}'),
        records: records,
        cover:
            chaptarrImageSource(ref, records.first.coverUrl, widget.instanceId),
        togglingIds: _togglingBooks,
        addingKeys: _addingFormats,
        onTap: () => _openBookGroup(records),
        onToggleRecords: _toggleBooksMonitored,
        onAddFormat: (format) => _addFormat(records, format),
      );

  String _addKey(List<ChaptarrBook> records, BookFormat format) =>
      '${records.first.groupKey}:${format.index}';

  /// Starts monitoring a format the title doesn't have a record for yet, by
  /// creating a monitored Chaptarr record sharing the title's foreignBookId.
  /// Format is never pre-determined — this is just the unmonitored bookmark for
  /// that format being switched on, the same as monitoring any record. The
  /// author already exists here, so the record stays monitored (no editions
  /// needed) and searchForNewBook starts a download search.
  Future<void> _addFormat(List<ChaptarrBook> records, BookFormat format) async {
    final primary = records.first;
    final foreignBookId = primary.foreignBookId;
    if (foreignBookId == null || foreignBookId.isEmpty) return;
    final label = chaptarrFormatLabel(format, strings: context.l10n);
    final key = _addKey(records, format);
    setState(() => _addingFormats.add(key));
    try {
      final author = _author;
      final authorPath = author?.path?.trim() ?? '';
      if (author == null ||
          author.qualityProfileId <= 0 ||
          author.metadataProfileId <= 0 ||
          authorPath.isEmpty) {
        if (!mounted) return;
        ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(
            context.l10n.adminCouldNotTrackCheckThisAuthorS((label).toString()),
          ),
        ));
        return;
      }
      await _service.addBook(chaptarrAddFormatBody(
        foreignBookId: foreignBookId,
        title: primary.title,
        titleSlug: primary.titleSlug,
        format: format,
        authorName: author.authorName,
        foreignAuthorId:
            author.foreignAuthorId ?? primary.author?.foreignAuthorId,
        qualityProfileId: author.qualityProfileId,
        metadataProfileId: author.metadataProfileId,
        rootFolderPath: authorPath,
      ));
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(context.l10n.adminTrackingSearchingFor(
              (label).toString(), (primary.title).toString()))));
      await _load();
    } catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(context.l10n
              .adminCouldNotTrack((label).toString(), (e).toString()))));
    } finally {
      if (mounted) setState(() => _addingFormats.remove(key));
    }
  }

  LinkScope get _scope => (
        instance: widget.instanceId,
        author: widget.authorId,
        foreign: null,
        admin: ref.read(authProvider).asData?.value.user?.isAdmin == true
      );

  Future<void> _editLink(BookLinkView view, {BookFormatLink? unlink}) async {
    final scope = _scope;
    if (!scope.admin || view.revision == null) return;
    final dio = ref.read(backendClientProvider);
    final user = ref.read(authProvider).asData?.value.user?.id;
    bool stillReviewing() =>
        mounted &&
        scope == _scope &&
        ref.read(authProvider).asData?.value.user?.id == user &&
        identical(ref.read(backendClientProvider), dio);
    try {
      if (unlink == null) {
        final edit = await reviewBookLink(context, _books, view);
        if (edit == null || !stillReviewing()) return;
        await dio.post(authorLinksPath(scope), data: edit);
      } else {
        final confirmed = await showDialog<bool>(
            context: context,
            builder: (ctx) => AlertDialog(
                  title: Text(ctx.l10n.bookLinkRemoveConfirm),
                  content: Text('${unlink.ebook}\n${unlink.audio}'),
                  actions: [
                    TextButton(
                        onPressed: () => Navigator.pop(ctx),
                        child: Text(ctx.l10n.commonCancel)),
                    FilledButton(
                        onPressed: () => Navigator.pop(ctx, true),
                        child: Text(ctx.l10n.bookLinkUnlink)),
                  ],
                ));
        if (confirmed != true || !stillReviewing()) return;
        await dio.delete('${authorLinksPath(scope)}/${unlink.id}',
            data: {'revision': view.revision});
      }
    } catch (_) {
      if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(content: Text(context.l10n.bookLinkChanged)));
      }
    }
    if (mounted && scope == _scope) {
      ref.read(bookLinksChanged(scope.instance).notifier).state++;
      await _load();
    }
  }

  void _showActions(BookLinkView view) {
    final author = _author;
    if (author == null) return;
    showAuthorActions(context,
        onLinkFormats: view.revision == null ? null : () => _editLink(view),
        service: _service,
        settings: LibrarySettingsService(
            dio: ref.read(backendClientProvider),
            instanceId: widget.instanceId,
            kind: LibrarySettingsKind.author,
            id: author.id),
        instanceId: widget.instanceId,
        author: author, onChanged: () {
      if (mounted) _load();
    }, onRemoved: () {
      if (mounted) Navigator.of(context).pop();
    });
  }

  @override
  Widget build(BuildContext context) {
    ref.watch(
        authProvider.select((state) => state.asData?.value.user?.isAdmin));
    final links = ref.watch(bookLinksProvider(_scope));
    final view = !links.isLoading
        ? links.asData?.value ?? const BookLinkView()
        : const BookLinkView();
    final linked = <String, BookFormatLink>{};
    for (final link in view.links.where((l) => l.matches(_books))) {
      linked[link.ebook] = link;
      linked[link.audio] = link;
    }
    final title =
        _author?.authorName ?? widget.authorName ?? context.l10n.adminAuthor;
    final groupedBooks = _groupedBooks();
    final monitoredBooks = <List<ChaptarrBook>>[];
    final otherBooks = <List<ChaptarrBook>>[];
    // A title belongs up top when either of its format records is monitored.
    // Append into each bucket so the existing newest-first order stays stable.
    final shown = <int>{};
    for (var records in groupedBooks) {
      final link = linked[records.first.groupKey];
      if (link != null) {
        if (!shown.add(link.id)) continue;
        records = link.copies;
      }
      if (records.any((book) => book.monitored)) {
        monitoredBooks.add(records);
      } else {
        otherBooks.add(records);
      }
    }

    Widget card(List<ChaptarrBook> records) {
      final link = linked[records.first.groupKey];
      if (link == null) return _bookCard(records);
      return ExpansionTile(
        key: PageStorageKey('linked:${widget.instanceId}:${link.id}'),
        title: Text(records.first.title),
        subtitle: Text(context.l10n.bookLinkedCopies),
        children: [
          for (final b in records)
            ListTile(
                title: Text(copyLabel(context, b)),
                subtitle: Text('${b.title}\n${copyState(context, b)}'),
                onTap: () => _openBookGroup([b], exactCopy: true)),
          if (view.revision != null)
            TextButton(
                onPressed: () => _editLink(view, unlink: link),
                child: Text(context.l10n.bookLinkUnlink)),
        ],
      );
    }

    return Scaffold(
      backgroundColor: AppTheme.background,
      appBar: AppBar(
        backgroundColor: AppTheme.background,
        title: Text(title, maxLines: 1, overflow: TextOverflow.ellipsis),
        actions: [
          IconButton(
              onPressed: _author == null ? null : () => _showActions(view),
              icon: const Icon(Icons.more_vert),
              tooltip: context.l10n.adminAuthorActions),
          IconButton(
            icon: const Icon(Icons.refresh, color: AppTheme.textPrimary),
            tooltip: context.l10n.adminRefresh,
            onPressed: _isLoading ? null : _load,
          ),
        ],
      ),
      body: CenteredContent(
          child: _error != null && _author == null
              ? FullScreenError(message: _error!, onRetry: _load)
              : RefreshIndicator(
                  onRefresh: _load,
                  color: AppTheme.accent,
                  child: ListView(
                    padding: const EdgeInsets.symmetric(vertical: 12),
                    children: [
                      if (_error != null)
                        ErrorBanner(message: _error!, onRetry: _load),
                      if (links.hasError)
                        ErrorBanner(
                            message: context.l10n.bookLinkUnavailable,
                            onRetry: _load),
                      if (view.revision != null && !_isLoading)
                        for (final link in view.links
                            .where((l) => !linked.containsValue(l)))
                          ListTile(
                              title: Text(context.l10n.bookLinkStale),
                              subtitle: Text('${link.ebook} · ${link.audio}'),
                              trailing: IconButton(
                                  tooltip: context.l10n.bookLinkUnlink,
                                  icon: const Icon(Icons.link_off),
                                  onPressed: () =>
                                      _editLink(view, unlink: link))),
                      if (_author != null) _AuthorSummaryCard(author: _author!),
                      const SizedBox(height: 4),
                      if (monitoredBooks.isNotEmpty) ...[
                        _BookSectionHeading(
                            title: context.l10n.adminTrackedBooks),
                        ...monitoredBooks.map(card),
                      ],
                      if (otherBooks.isNotEmpty) ...[
                        if (monitoredBooks.isNotEmpty)
                          _BookSectionHeading(
                              title: context.l10n.adminOtherBooks),
                        ...otherBooks.map(card),
                      ],
                      if (_books.isEmpty && !_isLoading)
                        Padding(
                          padding: EdgeInsets.all(32),
                          child: Center(
                            child: Text(context.l10n.adminNoBooks,
                                style:
                                    TextStyle(color: AppTheme.textSecondary)),
                          ),
                        ),
                    ],
                  ),
                )),
    );
  }
}

class _BookSectionHeading extends StatelessWidget {
  final String title;

  const _BookSectionHeading({required this.title});

  @override
  Widget build(BuildContext context) {
    return Semantics(
      header: true,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 16, 16, 4),
        child: SectionHeader(title: title),
      ),
    );
  }
}

/// Rebuilds a [ChaptarrBook] with a new monitored flag (the model is immutable
/// and exposes no copyWith).
ChaptarrBook _withMonitored(ChaptarrBook b, bool monitored) => ChaptarrBook(
      id: b.id,
      title: b.title,
      authorId: b.authorId,
      foreignBookId: b.foreignBookId,
      foreignEditionId: b.foreignEditionId,
      added: b.added,
      linkStateKnown: b.linkStateKnown,
      titleSlug: b.titleSlug,
      overview: b.overview,
      releaseDate: b.releaseDate,
      monitored: monitored,
      mediaType: b.mediaType,
      anyEditionOk: b.anyEditionOk,
      pageCount: b.pageCount,
      author: b.author,
      statistics: b.statistics,
      editions: b.editions,
      images: b.images,
      genres: b.genres,
    );

/// "X/Y Books Available" with a colour: green at 100%, red otherwise.
class _AvailabilityLine extends StatelessWidget {
  final ChaptarrAuthorStatistics? stats;
  const _AvailabilityLine({required this.stats});

  @override
  Widget build(BuildContext context) {
    final s = stats;
    if (s == null || s.bookCount == 0) {
      return Text(context.l10n.admin000BooksAvailable,
          style: TextStyle(color: AppTheme.textSecondary, fontSize: 13));
    }
    final pct = (s.bookFileCount / s.bookCount * 100).round();
    final complete = s.bookFileCount >= s.bookCount;
    return Text(
      context.l10n.adminBooksAvailable((pct).toString(),
          (s.bookFileCount).toString(), (s.bookCount).toString()),
      style: TextStyle(
        color: complete ? AppTheme.available : AppTheme.error,
        fontSize: 13,
        fontWeight: FontWeight.w500,
      ),
    );
  }
}

class _AuthorSummaryCard extends StatelessWidget {
  final ChaptarrAuthor author;
  const _AuthorSummaryCard({required this.author});

  @override
  Widget build(BuildContext context) {
    final stats = author.statistics;
    return Container(
      margin: const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: AppTheme.surface,
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: AppTheme.border, width: 0.5),
      ),
      child: Row(
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(author.authorName,
                    style: const TextStyle(
                        color: AppTheme.textPrimary,
                        fontSize: 17,
                        fontWeight: FontWeight.bold)),
                if (stats != null && stats.sizeOnDisk > 0) ...[
                  const SizedBox(height: 4),
                  Text(stats.sizeFormatted,
                      style: const TextStyle(
                          color: AppTheme.textSecondary, fontSize: 13)),
                ],
                const SizedBox(height: 6),
                _AvailabilityLine(stats: stats),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// One card per title. Chaptarr stores a title's ebook and audiobook as
/// separate records (same foreignBookId); [records] holds every matching record
/// so the card shows a single entry with one reduced control per format. That
/// control updates all duplicate same-format records together.
class _BookCard extends StatelessWidget {
  final List<ChaptarrBook> records;
  final ChaptarrImageSource? cover;
  final Set<int> togglingIds;
  final Set<String> addingKeys;
  final VoidCallback onTap;
  final void Function(List<ChaptarrBook> records) onToggleRecords;
  final void Function(BookFormat format) onAddFormat;

  const _BookCard({
    super.key,
    required this.records,
    required this.cover,
    required this.togglingIds,
    required this.addingKeys,
    required this.onTap,
    required this.onToggleRecords,
    required this.onAddFormat,
  });

  @override
  Widget build(BuildContext context) {
    final primary = records.first;
    final status = groupedBookStatusLine(records, strings: context.l10n);
    return InkWell(
      onTap: onTap,
      child: Container(
        margin: const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
        padding: const EdgeInsets.all(14),
        decoration: BoxDecoration(
          color: AppTheme.surface,
          borderRadius: BorderRadius.circular(10),
          border: Border.all(color: AppTheme.border, width: 0.5),
        ),
        child: Row(
          children: [
            ClipRRect(
              borderRadius: BorderRadius.circular(6),
              child: SizedBox(
                width: 44,
                height: 60,
                child: CachedImage(
                  url: cover?.url,
                  headers: cover?.headers,
                  fit: BoxFit.cover,
                  icon: Icons.menu_book_outlined,
                  iconSize: 22,
                ),
              ),
            ),
            const SizedBox(width: 14),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(primary.title,
                      style: const TextStyle(
                          color: AppTheme.textPrimary,
                          fontSize: 16,
                          fontWeight: FontWeight.w600),
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis),
                  const SizedBox(height: 6),
                  Text(
                    status.text,
                    style: TextStyle(
                        color: status.color,
                        fontSize: 13,
                        fontWeight: FontWeight.w500),
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                  ),
                ],
              ),
            ),
            const SizedBox(width: 8),
            Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                _formatControl(context, BookFormat.ebook),
                _formatControl(context, BookFormat.audiobook),
              ],
            ),
          ],
        ),
      ),
    );
  }

  Widget _formatControl(BuildContext context, BookFormat format) {
    final formatRecords =
        records.where((record) => record.format == format).toList();
    final blockedByUnknown = formatRecords.isEmpty &&
        records.any((record) => record.format == BookFormat.unknown);
    final foreignBookId = records.first.foreignBookId?.trim() ?? '';
    final blockedReason = blockedByUnknown
        ? context.l10n.adminFixUnknownBookFormatInChaptarrFirst
        : formatRecords.isEmpty && foreignBookId.isEmpty
            ? context.l10n.adminThisBookHasNoMetadataIDFix(
                chaptarrFormatLabel(format, strings: context.l10n))
            : null;
    final busy =
        formatRecords.any((record) => togglingIds.contains(record.id)) ||
            addingKeys.contains('${records.first.groupKey}:${format.index}');
    return _FormatControl(
      format: format,
      records: formatRecords,
      blockedReason: blockedReason,
      busy: busy,
      onToggle: onToggleRecords,
      onAdd: () => onAddFormat(format),
    );
  }
}

/// A per-format monitoring bookmark on the right of a book card. Format is never
/// pre-determined: every title shows both an ebook and an audiobook bookmark,
/// filled when that format is monitored and empty otherwise. Tapping an empty
/// bookmark monitors that format — creating the record if the title doesn't have
/// one yet — and tapping a filled one stops monitoring it.
class _FormatControl extends StatelessWidget {
  final BookFormat format;
  final List<ChaptarrBook> records;
  final String? blockedReason;
  final bool busy;
  final void Function(List<ChaptarrBook> records) onToggle;
  final VoidCallback onAdd;

  const _FormatControl({
    required this.format,
    required this.records,
    required this.blockedReason,
    required this.busy,
    required this.onToggle,
    required this.onAdd,
  });

  @override
  Widget build(BuildContext context) {
    final label = chaptarrFormatLabel(format, strings: context.l10n);
    final monitored = records.any((record) => record.monitored);
    final blocked = blockedReason != null;
    return Tooltip(
      message: blocked
          ? blockedReason!
          : monitored
              ? context.l10n.adminStopTracking((label).toString())
              : context.l10n.adminTrack((label).toString()),
      // Tap an existing record to toggle its monitoring; tap an empty bookmark
      // with no record to start monitoring that format (which creates it).
      child: InkWell(
        onTap: busy || blocked
            ? null
            : (records.isNotEmpty ? () => onToggle(records) : onAdd),
        borderRadius: BorderRadius.circular(8),
        child: ConstrainedBox(
          constraints: const BoxConstraints(minWidth: 56, minHeight: 48),
          child: Center(
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                Icon(chaptarrFormatIcon(format),
                    size: 14, color: AppTheme.textSecondary),
                const SizedBox(width: 4),
                busy
                    ? const SizedBox(
                        width: 18,
                        height: 18,
                        child: CircularProgressIndicator(
                            strokeWidth: 2, color: AppTheme.accent),
                      )
                    : Icon(
                        blocked
                            ? Icons.warning_amber_rounded
                            : monitored
                                ? Icons.bookmark
                                : Icons.bookmark_border,
                        size: 20,
                        color: blocked
                            ? AppTheme.requested
                            : monitored
                                ? AppTheme.accent
                                : AppTheme.textSecondary,
                      ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
