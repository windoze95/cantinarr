import 'package:flutter/material.dart';
import 'package:cantinarr/l10n/l10n.dart';

import '../data/request_service.dart';

/// Separate from the format buttons: this action always addresses one
/// native catalog in one library, including when a default audiobook exists.
class BookNarrations extends StatefulWidget {
  final RequestService service;
  final String instanceId;
  final String? libraryName;
  final String work;
  final int book;
  final int refreshTick;

  const BookNarrations(
      {super.key,
      required this.service,
      required this.instanceId,
      this.libraryName,
      required this.work,
      required this.book,
      required this.refreshTick});

  @override
  State<BookNarrations> createState() => _BookNarrationsState();
}

class _BookNarrationsState extends State<BookNarrations> {
  List<BookNarration> choices = [];
  String? error;
  bool busy = false;
  int generation = 0;

  @override
  void initState() {
    super.initState();
    load();
  }

  @override
  void didUpdateWidget(BookNarrations oldWidget) {
    super.didUpdateWidget(oldWidget);
    if ((widget.refreshTick != oldWidget.refreshTick ||
            widget.book != oldWidget.book) &&
        !busy) load();
  }

  Future<void> load({String? actionError}) async {
    final current = ++generation;
    try {
      final list = await widget.service
          .bookNarrations(widget.instanceId, widget.work, widget.book);
      if (!mounted || current != generation) return;
      setState(() {
        choices = list;
        error = actionError;
      });
    } catch (_) {
      if (!mounted || current != generation) return;
      setState(() {
        choices = [];
        error = actionError ?? context.l10n.narrationsLoadFailed;
      });
    }
  }

  Future<void> act(BookNarration choice, String action) async {
    if (busy) return;
    setState(() {
      busy = true;
      error = null;
    });
    String? failure;
    try {
      if (action == 'request') {
        await widget.service.requestNarration(
            widget.instanceId, widget.work, widget.book, choice.key!);
      } else {
        await widget.service
            .bookDeliveryAction(choice.receipt!['request_id'] as int, action);
      }
    } on RequestSubmissionException catch (e) {
      failure = e.message;
    } catch (_) {
      if (mounted) failure = context.l10n.narrationsLoadFailed;
    }
    if (!mounted) return;
    await load(actionError: failure);
    if (mounted) setState(() => busy = false);
  }

  Widget row(BookNarration item) {
    final text = context.l10n;
    final receipt = item.receipt;
    final state = receipt?['state'];
    final active =
        receipt != null && state != 'cancelled' && state != 'complete';
    final canRequest = !active &&
        item.key != null &&
        (item.status == 'requestable' ||
            (item.status == 'requested' && state != 'complete'));
    final subtitle = switch (item.status) {
      'available' => text.browseAvailable,
      'unsupported' => text.narrationsUnsupported,
      'unchecked' => text.narrationsLoadFailed,
      'requested' => text.narrationsTracked,
      _ => '',
    };
    return Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text(item.label, style: Theme.of(context).textTheme.titleSmall),
          if (subtitle.isNotEmpty) Text(subtitle),
          if (receipt != null &&
              (state != 'complete' || item.status == 'requested'))
            Semantics(
                liveRegion: true, child: Text(receipt['message'] as String)),
          Wrap(spacing: 8, children: [
            if (canRequest)
              Semantics(
                  label: item.label,
                  child: TextButton(
                      onPressed: busy ? null : () => act(item, 'request'),
                      child: Text(text.narrationsRequest))),
            if (active &&
                receipt['can_manage'] == true &&
                {'attention', 'retry'}.contains(state))
              TextButton(
                  onPressed: busy ? null : () => act(item, 'retry'),
                  child: Text(text.commonRetry)),
            if (active && receipt['can_cancel'] == true)
              TextButton(
                  onPressed: busy ? null : () => act(item, 'cancel'),
                  child: Text(text.browseCancelRequest)),
          ]),
        ]));
  }

  @override
  Widget build(BuildContext context) {
    if (error == null &&
        !choices.any((c) =>
            c.receipt != null ||
            (c.key != null &&
                c.status != 'unsupported' &&
                choices.length > 1))) {
      return const SizedBox.shrink();
    }
    return ExpansionTile(
        title: Text(context.l10n.narrationsChoose),
        subtitle: widget.libraryName == null
            ? null
            : Text(context.l10n.requestLibraryName(widget.libraryName!)),
        childrenPadding: const EdgeInsets.only(bottom: 8),
        expandedCrossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (error != null)
            Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16),
                child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Semantics(liveRegion: true, child: Text(error!)),
                      TextButton(
                          onPressed: busy ? null : load,
                          child: Text(context.l10n.commonRetry)),
                    ])),
          for (final item in choices) row(item),
        ]);
  }
}
