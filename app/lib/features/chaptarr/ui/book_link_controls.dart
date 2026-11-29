import 'package:flutter/material.dart';
import '../../../core/widgets/action_sheet.dart';
import '../../../l10n/l10n.dart';
import '../data/book_format_links.dart';
import '../data/chaptarr_models.dart';
import 'widgets/format_picker.dart';

String copyLabel(BuildContext context, ChaptarrBook b) =>
    '${chaptarrFormatLabel(b.format, strings: context.l10n)} · ${b.foreignBookId} · #${b.id}';

String copyState(BuildContext context, ChaptarrBook b) =>
    '${b.monitored ? context.l10n.bookLinkTracked : context.l10n.bookLinkUntracked} · '
    '${context.l10n.bookLinkFiles(b.statistics!.bookFileCount)}';

Future<Map<String, dynamic>?> reviewBookLink(
    BuildContext context, List<ChaptarrBook> books, BookLinkView view) async {
  final blocked = {
    for (final b in books)
      if (!b.reviewable) b.foreignBookId,
    for (final link in view.links) ...[link.ebook, link.audio],
  };
  final candidates = books.where((b) => !blocked.contains(b.foreignBookId));
  final audioChoices = candidates.where((b) => b.mediaType == 'audiobook');
  final audioKeys = audioChoices.map((b) => b.foreignBookId).toSet();
  final ebookChoices = candidates.where((b) =>
      b.mediaType == 'ebook' &&
      (audioKeys.length > 1 || audioKeys.any((key) => b.foreignBookId != key)));
  if (ebookChoices.isEmpty) {
    ScaffoldMessenger.of(context)
        .showSnackBar(SnackBar(content: Text(context.l10n.bookLinkNoPair)));
    return null;
  }
  Future<ChaptarrBook?> pick(String label, Iterable<ChaptarrBook> choices) =>
      showActionSheet(context, title: label, actions: [
        for (final b in choices)
          SheetAction(
              b, Icons.book_outlined, '${b.title}\n${copyLabel(context, b)}'),
      ]);
  final ebook = await pick(context.l10n.browseEBook, ebookChoices);
  if (ebook == null || !context.mounted) return null;
  final audio = await pick(context.l10n.browseAudiobook,
      audioChoices.where((b) => b.foreignBookId != ebook.foreignBookId));
  if (audio == null || !context.mounted) return null;
  final copies = books
      .where((b) =>
          b.foreignBookId == ebook.foreignBookId ||
          b.foreignBookId == audio.foreignBookId)
      .toList();
  final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
            title: Text(ctx.l10n.bookLinkConfirm),
            content: SingleChildScrollView(
                child: Text([
              for (final b in copies)
                '${b.title}\n${copyLabel(ctx, b)}\n${copyState(ctx, b)}'
            ].join('\n\n'))),
            actions: [
              TextButton(
                  onPressed: () => Navigator.pop(ctx),
                  child: Text(ctx.l10n.commonCancel)),
              FilledButton(
                  onPressed: () => Navigator.pop(ctx, true),
                  child: Text(ctx.l10n.bookLinkFormats)),
            ],
          ));
  if (confirmed != true) return null;
  return {
    'revision': view.revision,
    'ebook': ebook.foreignBookId,
    'ebook_id': ebook.id,
    'audiobook': audio.foreignBookId,
    'audio_id': audio.id,
    'copies': [for (final b in copies) b.linkIdentity],
  };
}
