import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:intl/intl.dart';
import '../../../core/layout/adaptive.dart';
import '../../../core/network/backend_client.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/error_banner.dart';
import '../../../navigation/ambient_page_route.dart';
import '../../auth/logic/auth_provider.dart';
import '../../media_download/data/media_download_models.dart';
import '../../media_download/ui/media_download_button.dart';
import '../data/chaptarr_api_service.dart';
import '../data/chaptarr_models.dart';
import '../data/book_format_links.dart';
import 'chaptarr_book_detail_sheet.dart';
import 'chaptarr_releases_screen.dart';
import 'widgets/book_status.dart';
import 'book_link_controls.dart';
import 'widgets/format_badge.dart';
import 'widgets/format_picker.dart';
import 'widgets/search_actions.dart';

/// One title's formats. Chaptarr stores a title's ebook and audiobook as
/// separate book records (same foreignBookId); [records] holds the 1–2 records.
/// Shows a section per format with its availability + matched file, and an
/// action bar whose Automatic/Interactive searches prompt for the format when
/// the title has both. Mirrors [SonarrSeasonScreen].
class ChaptarrBookScreen extends ConsumerStatefulWidget {
  final String instanceId;
  final List<ChaptarrBook> records;
  final String? bookTitle;
  final bool exactCopy;

  const ChaptarrBookScreen({
    super.key,
    required this.instanceId,
    required this.records,
    this.bookTitle,
    this.exactCopy = false,
  });

  @override
  ConsumerState<ChaptarrBookScreen> createState() => _ChaptarrBookScreenState();
}

class _ChaptarrBookScreenState extends ConsumerState<ChaptarrBookScreen> {
  late final ChaptarrApiService _service;
  late List<ChaptarrBook> _liveRecords;
  // Downloaded files keyed by record (book) id.
  Map<int, List<ChaptarrBookFile>> _filesByBook = {};
  bool _isLoading = true;
  String? _error;

  List<ChaptarrBook> get _records => _liveRecords;

  @override
  void initState() {
    super.initState();
    _service = ChaptarrApiService(
      backendDio: ref.read(backendClientProvider),
      instanceId: widget.instanceId,
    );
    _liveRecords = List<ChaptarrBook>.from(widget.records);
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  Future<void> _load() async {
    setState(() => _isLoading = true);
    try {
      final seed = _records.first;
      final library = seed.authorId > 0
          ? await _service.getBooks(authorId: seed.authorId)
          : await Future.wait(_records.map((r) => _service.getBookById(r.id)));
      final refreshed = library
          .where((book) => widget.exactCopy
              ? seed.sameCopy(book)
              : book.groupKey == seed.groupKey)
          .toList()
        ..sort((a, b) => a.format.index.compareTo(b.format.index));
      if (widget.exactCopy &&
          (refreshed.length != 1 || !refreshed.single.reviewable)) {
        if (mounted) {
          setState(() {
            _error = context.l10n.bookLinkStale;
            _isLoading = false;
          });
        }
        return;
      }
      final records = refreshed.isEmpty ? _records : refreshed;
      final results = await Future.wait(
        records.map((r) => _service.getBookFiles(bookId: r.id)),
      );
      if (!mounted) return;
      final map = <int, List<ChaptarrBookFile>>{};
      for (var i = 0; i < records.length; i++) {
        final id = records[i].id;
        map[id] = widget.exactCopy
            ? results[i].where((file) => file.bookId == id).toList()
            : results[i];
      }
      setState(() {
        _liveRecords = records;
        _filesByBook = map;
        _isLoading = false;
        _error = null;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _isLoading = false;
        _error = context.l10n.adminFailedToLoadBook((e).toString());
      });
    }
  }

  Future<void> _automaticSearch() async {
    final chosen = await pickFormatRecords(context, _records);
    if (chosen == null || !mounted) return;
    if (widget.exactCopy && (!await _verifyCopy() || !mounted)) return;
    final primary = chosen.first;
    try {
      await _service.searchBook(chosen.map((record) => record.id).toList());
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(context.l10n.adminSearchingFor(
              (chaptarrFormatLabel(primary.format, strings: context.l10n))
                  .toString(),
              (primary.title).toString()))));
    } catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(context.l10n.adminSearchFailed((e).toString()))));
    }
  }

  Future<void> _interactiveSearch() async {
    final chosen = await pickInteractiveFormatRecord(context, _records);
    if (chosen == null || !mounted) return;
    if (widget.exactCopy && (!await _verifyCopy() || !mounted)) return;
    Navigator.of(context, rootNavigator: true).push(
      AmbientPageRoute(
        builder: (_) => ChaptarrReleasesScreen(
          instanceId: widget.instanceId,
          bookId: chosen.id,
          bookTitle: chosen.title,
        ),
      ),
    );
  }

  Future<void> _openDetail() async {
    final changed = await showChaptarrBookDetailSheet(
      context,
      instanceId: widget.instanceId,
      records: _records,
      bookTitle: widget.bookTitle,
      verifyCopy: widget.exactCopy ? _verifyCopy : null,
    );
    // The sheet returns true after an Automatic/Interactive search.
    if (changed == true && mounted) _load();
  }

  Future<bool> _verifyCopy() async {
    final seed = widget.records.single;
    try {
      final live = await _service.getBookById(seed.id);
      if (live.reviewable && seed.sameCopy(live)) return true;
    } catch (_) {
      // A failed identity read cannot authorize an action on a numeric ID.
    }
    if (mounted) setState(() => _error = context.l10n.bookLinkUnavailable);
    return false;
  }

  @override
  Widget build(BuildContext context) {
    final primary = _records.first;
    final title = primary.title.isNotEmpty
        ? primary.title
        : (widget.bookTitle ?? context.l10n.adminBook);
    final author = primary.author?.authorName;

    return Scaffold(
      backgroundColor: AppTheme.background,
      appBar: AppBar(
        backgroundColor: AppTheme.background,
        title: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(title, maxLines: 1, overflow: TextOverflow.ellipsis),
            if (author != null && author.isNotEmpty)
              Text(
                author,
                style: const TextStyle(
                    color: AppTheme.textSecondary,
                    fontSize: 12,
                    fontWeight: FontWeight.w400),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
              ),
          ],
        ),
      ),
      body: CenteredContent(
          child: Column(
        children: [
          Expanded(child: _buildBody()),
          if (!widget.exactCopy || (!_isLoading && _error == null))
            _ActionBar(
              onAutomatic: _automaticSearch,
              onInteractive: _interactiveSearch,
            ),
        ],
      )),
    );
  }

  Widget _buildBody() {
    if (widget.exactCopy && _isLoading)
      return const Center(child: CircularProgressIndicator());
    if (_error != null) {
      return FullScreenError(message: _error!, onRetry: _load);
    }
    return RefreshIndicator(
      onRefresh: _load,
      color: AppTheme.accent,
      child: ListView(
        padding: const EdgeInsets.symmetric(vertical: 8),
        children: [
          if (widget.exactCopy)
            ListTile(
                title: Text(copyLabel(context, _records.single)),
                subtitle: Text(copyState(context, _records.single)),
                onTap: _openDetail)
          else
            _BookHeader(records: _records, onTap: _openDetail),
          const Divider(color: AppTheme.border, height: 1),
          for (final r in _records)
            _FormatSection(
              instanceId: widget.instanceId,
              record: r,
              exactCopy: widget.exactCopy,
              files: _filesByBook[r.id] ?? const [],
              loading: _isLoading,
              onTap: _openDetail,
            ),
        ],
      ),
    );
  }
}

/// The book summary header — title, release date, availability line. Tapping it
/// opens the detail sheet.
class _BookHeader extends StatelessWidget {
  final List<ChaptarrBook> records;
  final VoidCallback onTap;

  const _BookHeader({required this.records, required this.onTap});

  @override
  Widget build(BuildContext context) {
    final book = records.first;
    final status = groupedBookStatusLine(records, strings: context.l10n);
    final release = book.releaseDate;
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(book.title,
                      style: const TextStyle(
                          color: AppTheme.textPrimary,
                          fontSize: 16,
                          fontWeight: FontWeight.w600)),
                  if (release != null) ...[
                    const SizedBox(height: 2),
                    Text(DateFormat('MMMM d, yyyy').format(release),
                        style: const TextStyle(
                            color: AppTheme.textSecondary, fontSize: 12)),
                  ],
                  const SizedBox(height: 4),
                  Text(
                    status.text,
                    style: TextStyle(
                        color: status.color,
                        fontSize: 13,
                        fontWeight: FontWeight.w500),
                  ),
                ],
              ),
            ),
            const Icon(Icons.chevron_right, color: AppTheme.textSecondary),
          ],
        ),
      ),
    );
  }
}

/// One format (ebook or audiobook) of a title: a format badge, this record's
/// availability/file line, and a read-only monitor indicator (the toggle lives
/// on the author screen's card).
class _FormatSection extends ConsumerWidget {
  final bool exactCopy;
  final String instanceId;
  final ChaptarrBook record;
  final List<ChaptarrBookFile> files;
  final bool loading;
  final VoidCallback onTap;

  const _FormatSection({
    required this.exactCopy,
    required this.instanceId,
    required this.record,
    required this.files,
    required this.loading,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final status = bookFileStatusLine(record, strings: context.l10n);
    final file = files.isNotEmpty ? files.first : null;
    final hasFile = file != null;
    final line = hasFile
        ? '${file.qualityName ?? context.l10n.adminDownloaded} — ${file.sizeFormatted}'
        : (loading
            ? context.l10n.adminChecking
            : exactCopy
                ? copyState(context, record)
                : status.text);
    final connection = ref.watch(authProvider).valueOrNull?.connection;
    final downloadsEnabled =
        connection?.mediaDownloadsEnabledFor(instanceId) ?? false;
    final choices = [
      for (var i = 0; i < files.length; i++)
        if (files[i].id > 0)
          MediaDownloadChoice(
            fileId: files[i].id,
            label: _chaptarrFileLabel(files[i], i, strings: context.l10n),
            subtitle: _chaptarrFileSubtitle(files[i]),
            reportedPath: files[i].path,
          ),
    ];
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      ChaptarrFormatBadge(format: record.format),
                      if (record.format == BookFormat.unknown)
                        Text(context.l10n.adminBook,
                            style: TextStyle(
                                color: AppTheme.textPrimary,
                                fontSize: 14,
                                fontWeight: FontWeight.w500)),
                    ],
                  ),
                  const SizedBox(height: 4),
                  Text(
                    line,
                    style: TextStyle(
                        color: hasFile ? AppTheme.available : status.color,
                        fontSize: 13,
                        fontWeight: FontWeight.w500),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                ],
              ),
            ),
            if (downloadsEnabled && choices.isNotEmpty)
              MediaDownloadChoiceButton(
                instanceId: instanceId,
                choices: choices,
                label: context.l10n.adminDownload(
                    (chaptarrFormatLabel(record.format, strings: context.l10n))
                        .toString()),
                sheetTitle: context.l10n.adminDownload(
                    (chaptarrFormatLabel(record.format, strings: context.l10n))
                        .toString()),
                iconOnly: true,
              ),
            Tooltip(
              message: record.monitored
                  ? context.l10n.adminTracked((chaptarrFormatLabel(
                          record.format,
                          strings: context.l10n))
                      .toString())
                  : context.l10n.adminNotTracked((chaptarrFormatLabel(
                          record.format,
                          strings: context.l10n))
                      .toString()),
              child: SizedBox(
                width: 48,
                height: 48,
                child: Icon(
                  record.monitored ? Icons.bookmark : Icons.bookmark_border,
                  size: 20,
                  color: record.monitored
                      ? AppTheme.accent
                      : AppTheme.textSecondary,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

String _chaptarrFileLabel(ChaptarrBookFile file, int index,
    {AppLocalizations? strings}) {
  final path = file.path?.replaceAll('\\', '/') ?? '';
  final parts = path.split('/').where((part) => part.isNotEmpty).toList();
  return parts.isEmpty
      ? (strings ?? lookupAppLocalizations(const Locale('en')))
          .adminFile((index + 1).toString())
      : parts.last;
}

String? _chaptarrFileSubtitle(ChaptarrBookFile file) {
  final details = [
    if (file.qualityName?.isNotEmpty ?? false) file.qualityName!,
    if (file.size > 0) file.sizeFormatted,
  ];
  return details.isEmpty ? null : details.join(' · ');
}

class _ActionBar extends StatelessWidget {
  final VoidCallback onAutomatic;
  final VoidCallback onInteractive;

  const _ActionBar({required this.onAutomatic, required this.onInteractive});

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: EdgeInsets.fromLTRB(
          12, 10, 12, 10 + MediaQuery.of(context).padding.bottom),
      decoration: const BoxDecoration(
        color: AppTheme.surface,
        border: Border(top: BorderSide(color: AppTheme.border, width: 0.5)),
      ),
      child: ChaptarrSearchActions(
        onFindAutomatically: onAutomatic,
        onChooseDownload: onInteractive,
      ),
    );
  }
}
