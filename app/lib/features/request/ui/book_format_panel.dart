import 'package:cantinarr/features/discover/ui/browse_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'dart:async';

import 'package:flutter/material.dart';

import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/phone_apps_sheet.dart';
import '../../../core/widgets/status_pill.dart';
import '../data/book_ownership.dart';
import '../data/request_service.dart';
import 'request_library_picker.dart';
import 'book_narrations.dart';
import 'request_options_sheet.dart';

/// The requester's per-format surface for one book: an eBook row and an
/// Audiobook row that each carry that format's live state *and* are the request
/// action for it. Tapping a still-open row submits exactly that format, so the
/// row a requester reads is the row they tap — there is no separate picker
/// restating the choice the rows already present.
class BookFormatPanel extends StatefulWidget {
  final String foreignId;
  final String title;
  final String? instanceId;
  final List<LibraryChoice> requestLibraries;
  final String? defaultRequestLibraryId;
  final bool chooseRequestLibrary;

  /// The search text that surfaced this book, when it came from a search. The
  /// server needs it to re-find the exact metadata record at add time; a
  /// notification or deep-link arrival simply has none.
  final String? searchTerm;
  final RequestService service;
  final BookOwnership? ownership;
  final bool ownershipStatusKnown;
  final bool identityAmbiguous;
  final int refreshTick;

  /// Per-format download actions, supplied only for formats whose files the
  /// current user may pull. An available format is never requestable, so a
  /// download action and a request action never share a row.
  final Widget? ebookDownload;
  final Widget? audiobookDownload;
  final Widget? audiobookListen;

  final FutureOr<void> Function()? onRequestCompleted;

  /// Reports the library's own foreignBookId when the server resolved this
  /// book's request through a record Chaptarr filed under a different id.
  /// The owner may use it to refresh ownership; submission keeps the selected ID.
  final ValueChanged<String>? onCanonicalForeignId;

  const BookFormatPanel({
    super.key,
    required this.foreignId,
    required this.title,
    this.instanceId,
    this.requestLibraries = const [],
    this.defaultRequestLibraryId,
    this.chooseRequestLibrary = false,
    this.searchTerm,
    required this.service,
    this.ownership,
    this.ownershipStatusKnown = true,
    this.identityAmbiguous = false,
    this.refreshTick = 0,
    this.ebookDownload,
    this.audiobookDownload,
    this.audiobookListen,
    this.onRequestCompleted,
    this.onCanonicalForeignId,
  });

  @override
  State<BookFormatPanel> createState() => _BookFormatPanelState();
}

class _BookFormatPanelState extends State<BookFormatPanel> {
  String? _requestLibraryId;
  bool _choosingLibrary = false;
  String? get _instanceId => _requestLibraryId ?? widget.instanceId;
  bool get _sameLibrary => _instanceId == widget.instanceId;

  // The async-loaded request state (no ownership). Ownership is layered on in
  // [_detail] on every read, so the rows reflect the owned-books digest even
  // when it loads AFTER this panel was first built — otherwise an owned-but-
  // unrequested format would offer a duplicate request action.
  BookRequestStatusDetail _serverDetail =
      const BookRequestStatusDetail(isKnown: false);
  bool _loading = true;
  bool _hasLiveDetail = false;
  bool _refreshFailed = false;
  bool _savedRefreshFailed = false;
  List<Map<String, dynamic>> _delivery = const [];
  bool _hasNarrationRequests = false;
  int _savedGeneration = 0;
  final Set<int> _actions = {};

  /// Formats with a request currently in flight. Kept per format — the eBook
  /// and Audiobook rows are independent actions, so submitting one must not
  /// dead-zone the other. Concurrent submissions for one title are safe: the
  /// server serializes them per canonical book behind its own lock.
  final Set<BookRequestFormat> _inFlight = {};
  String? _reportedCanonicalId;
  int _activeChecks = 0;
  int _checkGeneration = 0;
  Timer? _pendingRecheckTimer;

  /// Formats this panel submitted and the server confirmed, kept for as long as
  /// this book is on screen or until confirmed ended. The wait rides along with
  /// the status: a submission
  /// that came back waiting must not decay into a bare "Requested" while the
  /// status re-read is still in flight — that is the exact wording this panel
  /// exists to stop showing.
  final Map<
      BookRequestFormat,
      ({
        RequestStatus status,
        BookFormatWait? wait,
        int? requestId,
        Set<int> supersededCancellationIds
      })> _submitted = {};

  bool get _checking => _activeChecks > 0;

  /// Server truth with two layers on top: the owned-books digest, and this
  /// panel's own confirmed submissions.
  ///
  /// A request Cantinarr accepted seconds ago can still read back as "not
  /// requested" until the arr record materialises, and re-offering Request there
  /// invites a duplicate request and reads as if the tap failed. A confirmed
  /// submission therefore outranks a later *unavailable* — but nothing else, so
  /// an admin's denial and every live state (downloading, available) still win.
  BookRequestStatusDetail get _detail {
    final detail = _serverDetail.withOwnership(
      _sameLibrary ? widget.ownership : null,
      ownershipStatusKnown: !_sameLibrary || widget.ownershipStatusKnown,
      identityAmbiguous: _sameLibrary && widget.identityAmbiguous,
    );
    final formats = {...detail.formats};
    final monitoredOnly = {...detail.monitoredOnly};
    final waits = {...detail.formatWaits};
    for (final d in _delivery) {
      final format =
          BookRequestFormat.tryFromValue(d['format'] as String? ?? '');
      if (format == null || format == BookRequestFormat.both) continue;
      final state = d['state'];
      if (state == 'complete') continue; // availability is read separately
      if (state == 'cancelled') {
        // A newer successful submission supersedes an older cancellation.
        if (_isSupersededCancellation(format, d)) continue;
        // Preserve explicit live proof that a monitored record has no
        // current reader interest, rather than treating ended history as
        // an active subscription.
        if (monitoredOnly.contains(format)) {
          waits.remove(format);
          continue;
        }
      }
      monitoredOnly.remove(format);
      if ({RequestStatus.available, RequestStatus.downloading}
          .contains(detail.statusFor(format))) {
        continue;
      }
      if (state == 'cancelled') {
        formats[format] = RequestStatus.denied;
        waits.remove(format);
      } else if (state == 'approval') {
        formats[format] = RequestStatus.pending;
        waits.remove(format);
      } else {
        formats[format] = RequestStatus.requested;
        waits[format] = BookFormatWait(
            reason: BookWaitReason.fromValue(state == 'waiting_library'
                ? 'author_import'
                : state as String?));
      }
    }
    for (final entry in _submitted.entries) {
      final status = formats[entry.key];
      final ended = _delivery.any((d) =>
          d['format'] == entry.key.value &&
          d['state'] == 'cancelled' &&
          !_isSupersededCancellation(entry.key, d));
      if (ended) continue;
      final wasMonitoredOnly = monitoredOnly.remove(entry.key);
      if (!wasMonitoredOnly &&
          status != null &&
          status != RequestStatus.unavailable) {
        continue;
      }
      formats[entry.key] = entry.value.status;
      if (entry.value.wait != null) waits[entry.key] = entry.value.wait!;
    }
    return BookRequestStatusDetail(
      status: detail.status,
      formats: formats,
      monitoredOnly: monitoredOnly,
      formatWaits: waits,
      ownership: detail.ownership,
      isKnown: detail.isKnown,
      unknownReason: detail.unknownReason,
    );
  }

  bool _isSupersededCancellation(
      BookRequestFormat format, Map<String, dynamic> delivery) {
    final submission = _submitted[format];
    final cancelledId = (delivery['request_id'] as num?)?.toInt();
    if (submission == null ||
        cancelledId == null ||
        submission.requestId == cancelledId) return false;
    // A rejoin can return the older shared request ID, so the known ended
    // rows at the time of acceptance are obsolete even when their ID is
    // greater. A subsequent cancellation is not obsolete.
    return submission.supersededCancellationIds.contains(cancelledId) ||
        (submission.requestId != null && submission.requestId! > cancelledId);
  }

  @override
  void initState() {
    super.initState();
    _refresh();
  }

  @override
  void didUpdateWidget(covariant BookFormatPanel oldWidget) {
    super.didUpdateWidget(oldWidget);
    // If this panel got reused for a different book, re-fetch its request state.
    if (oldWidget.foreignId != widget.foreignId ||
        oldWidget.instanceId != widget.instanceId) {
      _requestLibraryId = null;
      _loading = true;
      _hasLiveDetail = false;
      _reportedCanonicalId = null;
      _serverDetail = const BookRequestStatusDetail(isKnown: false);
      // Another book (or library) knows nothing about what was requested here.
      _submitted.clear();
      _delivery = const [];
      _hasNarrationRequests = false;
      _refresh();
    } else if (oldWidget.refreshTick != widget.refreshTick &&
        _inFlight.isEmpty &&
        !_checking) {
      _refresh();
    } else if (oldWidget.ownership != widget.ownership ||
        oldWidget.ownershipStatusKnown != widget.ownershipStatusKnown) {
      _syncPendingRecheck();
    }
  }

  @override
  void dispose() {
    _pendingRecheckTimer?.cancel();
    super.dispose();
  }

  Future<void> _check({bool fresh = false}) async {
    _activeChecks++;
    final foreignId = widget.foreignId;
    final generation = ++_checkGeneration;
    try {
      final detail = await widget.service.checkBookStatusDetail(
        foreignId,
        instanceId: _instanceId,
        title: widget.title,
        searchTerm: widget.searchTerm,
        fresh: fresh,
      );
      if (!mounted ||
          generation != _checkGeneration ||
          foreignId != widget.foreignId) {
        return;
      }
      setState(() {
        _refreshFailed = !detail.isKnown;
        if (detail.isKnown ||
            !_hasLiveDetail ||
            detail.effectiveUnknownReason !=
                BookStatusUnknownReason.transient) {
          _serverDetail = detail;
          _hasLiveDetail = true;
        }
        _loading = false;
      });
      _syncPendingRecheck();
      final canonical = detail.canonicalForeignId ?? '';
      if (detail.isKnown ||
          detail.effectiveUnknownReason ==
              BookStatusUnknownReason.identityNeedsAttention) {
        final nextId =
            !detail.isKnown || canonical.isEmpty ? widget.foreignId : canonical;
        if (nextId != (_reportedCanonicalId ?? widget.foreignId)) {
          _reportedCanonicalId = nextId;
          if (_sameLibrary) widget.onCanonicalForeignId?.call(nextId);
        }
      }
    } finally {
      _activeChecks--;
    }
  }

  void _refresh() {
    unawaited(_checkSaved());
    unawaited(_check());
  }

  Future<bool> _checkSaved({bool requireCurrentPermission = false}) async {
    final generation = ++_savedGeneration;
    Map<String, dynamic>? data;
    try {
      data = await widget.service.bookDeliveryStatus(widget.foreignId,
          instanceId: _instanceId,
          requireCurrentPermission: requireCurrentPermission);
    } on RequestSubmissionException {
      if (mounted && generation == _savedGeneration) {
        setState(() {
          _savedRefreshFailed = true;
          _refreshFailed = true;
        });
      }
      return false;
    }
    if (!mounted || generation != _savedGeneration) return false;
    if (data == null) {
      setState(() => _savedRefreshFailed = true);
      return true;
    }
    final saved = data;
    setState(() {
      _savedRefreshFailed = false;
      _hasNarrationRequests = saved['has_narration_requests'] == true;
      _delivery = ((saved['delivery'] as List?) ?? [])
          .map((d) => Map<String, dynamic>.from(d as Map))
          .toList();
      for (final d in _delivery) {
        final format =
            BookRequestFormat.tryFromValue(d['format'] as String? ?? '');
        if (format != null &&
            (d['state'] == 'cancelled' &&
                    !_isSupersededCancellation(format, d) ||
                d['state'] == 'complete' &&
                    _submitted[format]?.requestId == d['request_id'])) {
          _submitted.remove(format);
        }
      }
      _loading = !_hasLiveDetail;
    });
    _syncPendingRecheck();
    return true;
  }

  Future<void> _deliveryAction(int id, String action, {String? format}) async {
    if (!_actions.add(id)) return;
    setState(() {});
    try {
      final data =
          await widget.service.bookDeliveryAction(id, action, format: format);
      if (!mounted) return;
      _savedGeneration++;
      setState(() {
        final updated = ((data['delivery'] as List?) ?? [])
            .map((d) => Map<String, dynamic>.from(d as Map))
            .toList();
        _delivery = [
          ..._delivery.where((d) => d['request_id'] != id),
          ...updated
        ];
        if (action == 'cancel') {
          for (final d in updated) {
            final format =
                BookRequestFormat.tryFromValue(d['format'] as String? ?? '');
            if (format != null && d['state'] == 'cancelled') {
              _submitted.remove(format);
            }
          }
        }
      });
      _announce(action == 'cancel'
          ? context.l10n.browseRequestCancelled
          : context.l10n.browseYourRequestIsSavedForAnotherDeliveryAttempt);
      _refresh();
    } on RequestSubmissionException catch (e) {
      if (mounted) _announce(e.message);
    } finally {
      if (mounted) setState(() => _actions.remove(id));
    }
  }

  void _syncPendingRecheck() {
    // A wait polls on the same timer as an approval: both end without the
    // requester doing anything, and a waiting row is the only notice the owner
    // gets that the library caught up — a system completion deliberately sends
    // them no push, because nobody decided anything.
    final hasPending = _detail.hasFormatWait ||
        [
          BookRequestFormat.ebook,
          BookRequestFormat.audiobook,
        ].any((format) => _detail.statusFor(format) == RequestStatus.pending);
    if (!hasPending) {
      _pendingRecheckTimer?.cancel();
      _pendingRecheckTimer = null;
      return;
    }
    _pendingRecheckTimer ??= Timer.periodic(
      const Duration(seconds: 30),
      (_) {
        if (mounted && _inFlight.isEmpty && !_checking) _refresh();
      },
    );
  }

  /// Submits exactly the tapped [format]. Every outcome is named back to the
  /// requester: a tap that changed nothing visible would leave them guessing
  /// whether it registered at all.
  Future<void> _request(BookRequestFormat format) async {
    final selected = format == BookRequestFormat.both
        ? [BookRequestFormat.ebook, BookRequestFormat.audiobook]
        : [format];
    if (_choosingLibrary ||
        selected.any(_inFlight.contains) ||
        !_canRequest(_detail, format) ||
        (widget.chooseRequestLibrary &&
            widget.requestLibraries.length > 1 &&
            _inFlight.isNotEmpty)) {
      return;
    }
    final requestKey = (widget.foreignId, widget.instanceId);
    String? target;
    if (widget.chooseRequestLibrary) {
      setState(() => _choosingLibrary = true);
      try {
        target = await confirmRequestLibrary(context,
            libraries: widget.requestLibraries,
            defaultLibraryId: widget.defaultRequestLibraryId);
      } finally {
        if (mounted) setState(() => _choosingLibrary = false);
      }
      if (!mounted ||
          requestKey != (widget.foreignId, widget.instanceId) ||
          target == null) return;
    }
    _savedGeneration++; // ignore reads started before this submission
    _checkGeneration++;
    setState(() => _inFlight.addAll(selected));
    try {
      if (target != null) {
        final needsRevalidation =
            target != _instanceId || widget.requestLibraries.length > 1;
        if (target != _instanceId) {
          _checkGeneration++;
          _savedGeneration++;
          setState(() {
            _requestLibraryId = target;
            _hasNarrationRequests = false;
            _reportedCanonicalId = null;
            _serverDetail = const BookRequestStatusDetail(isKnown: false);
            _hasLiveDetail = false;
            _submitted.clear();
            _delivery = const [];
          });
        }
        // The chooser was opened against an earlier status/grant snapshot.
        // Revalidate even when the selected library did not change.
        if (needsRevalidation) await _check(fresh: true);
        final permissionCurrent = !needsRevalidation ||
            await _checkSaved(requireCurrentPermission: true);
        if (!mounted || requestKey != (widget.foreignId, widget.instanceId)) {
          return;
        }
        if (!permissionCurrent ||
            !widget.requestLibraries.any((library) => library.id == target) ||
            !_canRequest(_detail, format)) {
          _announce(_formatOutcome(format, RequestStatus.unavailable));
          return;
        }
      }
      BookRequestSubmission? submission;
      String? failureMessage;
      var definitiveFailure = false;
      try {
        submission = await widget.service.requestBook(
          foreignId: widget.foreignId,
          title: widget.title,
          format: format,
          instanceId: _instanceId,
          searchTerm: widget.searchTerm,
        );
      } on RequestSubmissionException catch (e) {
        if (e.quotaExceeded) {
          if (mounted) _announce(e.message);
          return;
        }
        failureMessage = e.message;
        definitiveFailure = e.definitive;
      }
      if (!mounted || requestKey != (widget.foreignId, widget.instanceId))
        return;
      if (submission == null) {
        await _refreshAfterSubmission();
        if (!mounted) return;
        // The refresh just told us whether the tapped format landed despite the
        // failed call (a server error can postdate a durable add). When it did,
        // announce that truth — the rows already show it, and a failure toast
        // beside a Requested row would contradict the screen.
        final landed = _detail.statusFor(format);
        final covered = landed == RequestStatus.requested ||
            landed == RequestStatus.downloading ||
            landed == RequestStatus.available ||
            landed == RequestStatus.pending;
        if (covered) {
          _announce(_formatOutcome(format, landed));
          return;
        }
        _announce(definitiveFailure && failureMessage != null
            ? failureMessage
            : context.l10n.requestOutcomeUnconfirmedRefreshed);
        return;
      }
      if (!submission.isKnown) {
        await _refreshAfterSubmission();
        if (!mounted) return;
        _announce(
          context.l10n.requestSentUnconfirmedRefreshed,
        );
        return;
      }
      final resolved = submission.formats[format] ?? submission.status;
      // A server explanation outranks the generic status line: "pending
      // approval" would read as a policy hold when the real reason is that the
      // book couldn't be matched and is waiting on an admin to add it.
      final outcome = submission.message.isNotEmpty
          ? submission.message
          : _formatOutcome(format, resolved);
      for (final selectedFormat in selected) {
        // Request both can join one existing request and create another.
        // The aggregate ID is only the newest request, not both formats' ID.
        final formatIds = {
          for (final d in submission.delivery)
            if (d['format'] == selectedFormat.value &&
                d['state'] != 'cancelled' &&
                d['request_id'] is num)
              (d['request_id'] as num).toInt(),
        };
        final requestId = formatIds.length == 1
            ? formatIds.single
            : _submitted[selectedFormat]?.requestId ??
                (selected.length == 1 ? submission.requestId : null);
        _rememberSubmission(
            selectedFormat,
            submission.formats[selectedFormat] ??
                (selected.length == 1 ? resolved : null),
            submission.formatWaits[selectedFormat],
            requestId);
      }
      setState(() {
        final ids = submission!.delivery.map((d) => d['request_id']).toSet();
        _delivery = [
          ..._delivery.where((d) => !ids.contains(d['request_id'])),
          ...submission.delivery
        ];
      });
      _announce(outcome);
      _syncPendingRecheck();
      _refresh();
      unawaited(Future<void>.sync(() async {
        await widget.onRequestCompleted?.call();
      }));
      if (submission.succeeded(format)) {
        unawaited(maybeShowPhoneAppsPrompt(context));
      }
    } finally {
      if (mounted) {
        setState(() => _inFlight.removeAll(selected));
      } else {
        _inFlight.removeAll(selected);
      }
    }
  }

  Future<void> _refreshAfterSubmission() async {
    // Re-pull per-format truth before re-enabling the rows so a fast second tap
    // cannot submit the same format against stale pre-request state.
    await _check();
    if (!mounted) return;
    // Parent ownership/live-record invalidation can change [refreshTick]. The
    // submitting format stays in [_inFlight] while it runs; didUpdateWidget
    // suppresses a redundant status check until this accepted refresh has
    // fully completed.
    await widget.onRequestCompleted?.call();
  }

  /// Records a submission the server confirmed. An outcome that did not land —
  /// a denial, or a format the server refused — is never recorded, so it stays
  /// retryable.
  void _rememberSubmission(
    BookRequestFormat format,
    RequestStatus? status,
    BookFormatWait? wait,
    int? requestId,
  ) {
    if (status == null ||
        status == RequestStatus.unavailable ||
        status == RequestStatus.denied) {
      return;
    }
    setState(() {
      _submitted[format] = (
        status:
            status == RequestStatus.partial ? RequestStatus.requested : status,
        wait: wait,
        requestId: requestId,
        supersededCancellationIds: {
          for (final d in _delivery)
            if (d['format'] == format.value &&
                d['state'] == 'cancelled' &&
                d['request_id'] is num)
              (d['request_id'] as num).toInt(),
        },
      );
    });
  }

  void _announce(String message) {
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(content: Text(browseLabel(context, message))),
    );
  }

  String _formatOutcome(BookRequestFormat format, RequestStatus? status) =>
      switch (status) {
        RequestStatus.available => context.l10n
            .requestFormatAvailable(browseLabel(context, format.label)),
        RequestStatus.downloading => context.l10n
            .requestFormatDownloading(browseLabel(context, format.label)),
        RequestStatus.requested || RequestStatus.partial => context.l10n
            .requestFormatRequested(browseLabel(context, format.label)),
        RequestStatus.pending =>
          context.l10n.requestFormatPending(browseLabel(context, format.label)),
        RequestStatus.denied =>
          context.l10n.requestFormatDenied(browseLabel(context, format.label)),
        RequestStatus.unavailable ||
        null =>
          context.l10n.requestFormatFailed(browseLabel(context, format.label)),
      };

  bool _canRequest(BookRequestStatusDetail detail, BookRequestFormat format) {
    if (_refreshFailed || !detail.isKnown) return false;
    if (format != BookRequestFormat.both) return detail.isRequestable(format);
    // One owned or already requested format does not block requesting the pair.
    // The worker leaves that format alone and delivers the missing one.
    const formats = [BookRequestFormat.ebook, BookRequestFormat.audiobook];
    return formats.any(detail.isRequestable) &&
        formats.every((f) =>
            detail.isRequestable(f) ||
            {
              RequestStatus.available,
              RequestStatus.downloading,
              RequestStatus.requested,
              RequestStatus.pending
            }.contains(detail.statusFor(f)));
  }

  @override
  Widget build(BuildContext context) {
    final detail = _detail;
    final narrationBook =
        detail.isKnown && !_refreshFailed && !widget.identityAmbiguous
            ? _serverDetail.narrationBookId
            : null;
    final cancellable = <int>{
      for (final d in _delivery)
        if (!{'complete', 'cancelled'}.contains(d['state']) &&
            d['can_cancel'] != false)
          d['request_id'] as int,
    };
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (widget.chooseRequestLibrary && _requestLibraryId != null)
          Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: Text(context.l10n.requestLibraryName(requestLibraryName(
                  context, widget.requestLibraries, _instanceId)))),

        // A Material (not a decorated box) so a row tap paints its ripple on
        // top of the card instead of behind its opaque surface colour.
        Material(
          color: AppTheme.surface,
          clipBehavior: Clip.antiAlias,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(AppTheme.radiusMedium),
            side: const BorderSide(color: AppTheme.border),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 14, 16, 10),
                child: Text(context.l10n.browseFormats,
                    style: Theme.of(context).textTheme.titleSmall),
              ),
              const Divider(height: 1, color: AppTheme.border),
              _row(
                detail,
                format: BookRequestFormat.ebook,
                icon: Icons.menu_book,
                download: _sameLibrary ? widget.ebookDownload : null,
              ),
              const Divider(height: 1, indent: 52, color: AppTheme.border),
              _row(
                detail,
                format: BookRequestFormat.audiobook,
                icon: Icons.headphones,
                download: _sameLibrary ? widget.audiobookDownload : null,
              ),
              if (_sameLibrary &&
                  widget.audiobookListen != null &&
                  detail.isKnown &&
                  !widget.identityAmbiguous &&
                  !_refreshFailed &&
                  detail.statusFor(BookRequestFormat.audiobook) ==
                      RequestStatus.available)
                Padding(
                    padding:
                        const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
                    child: widget.audiobookListen),
              const Divider(height: 1, color: AppTheme.border),
              Align(
                  alignment: Alignment.centerLeft,
                  child: TextButton.icon(
                    key: const ValueKey('book-request-both'),
                    onPressed: !_loading &&
                            _inFlight.isEmpty &&
                            _canRequest(detail, BookRequestFormat.both)
                        ? () => _request(BookRequestFormat.both)
                        : null,
                    icon: const Icon(Icons.add),
                    label: Text(context.l10n.browseRequestBoth),
                  )),
              if (_instanceId != null &&
                  (_hasNarrationRequests || narrationBook != null))
                BookNarrations(
                    key: ValueKey((
                      'narrations',
                      _instanceId,
                      widget.foreignId,
                      narrationBook
                    )),
                    service: widget.service,
                    instanceId: _instanceId!,
                    libraryName: widget.requestLibraries.length > 1
                        ? requestLibraryName(
                            context, widget.requestLibraries, _instanceId)
                        : null,
                    work: widget.foreignId,
                    book: narrationBook ?? 0,
                    refreshTick: widget.refreshTick),
              for (final d in _delivery)
                if (!{'complete', 'cancelled'}.contains(d['state']))
                  Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 16),
                      child: Wrap(spacing: 12, children: [
                        if ({'attention', 'retry'}.contains(d['state']) &&
                            d['can_manage'] != false &&
                            d['code'] != 'catalog_retired')
                          TextButton(
                              onPressed: _actions.contains(d['request_id']) ||
                                      _refreshFailed ||
                                      _savedRefreshFailed ||
                                      !detail.isKnown
                                  ? null
                                  : () => _deliveryAction(
                                      d['request_id'] as int, 'retry',
                                      format: d['format'] as String),
                              child: Text(context.l10n.requestRetryFormat(
                                  d['format'] == 'ebook'
                                      ? context.l10n.browseEBook
                                      : context.l10n.browseAudiobook))),
                      ])),
              for (final id in cancellable)
                Padding(
                    padding: const EdgeInsets.symmetric(horizontal: 16),
                    child: Align(
                        alignment: Alignment.centerLeft,
                        child: TextButton(
                            onPressed: _actions.contains(id)
                                ? null
                                : () => _deliveryAction(id, 'cancel'),
                            child: Text(cancellable.length > 1
                                ? '${context.l10n.browseCancelRequest} (${_cancelFormats(context, id)})'
                                : context.l10n.browseCancelRequest)))),
            ],
          ),
        ),
        // Stated in full, every time, not as a one-shot toast at submission.
        // The toast is what the requester in the original report saw and could
        // not get back; "Requested" was all the app said from then on.
        if (_waitExplanation(detail) case final explanation?)
          Padding(
            padding: const EdgeInsets.only(top: 10, left: 4, right: 4),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const Icon(Icons.schedule_rounded,
                    size: 18, color: AppTheme.requested),
                const SizedBox(width: 6),
                Expanded(
                  child: Text(
                    explanation,
                    style: const TextStyle(
                      color: AppTheme.textSecondary,
                      fontSize: 12,
                      height: 1.35,
                    ),
                  ),
                ),
              ],
            ),
          ),
        if (detail.effectiveUnknownReason ==
                BookStatusUnknownReason.formatNeedsAttention ||
            detail.effectiveUnknownReason ==
                BookStatusUnknownReason.identityNeedsAttention)
          Padding(
            padding: const EdgeInsets.only(top: 10, left: 4, right: 4),
            child: Row(
              children: [
                const Icon(Icons.warning_amber_rounded,
                    size: 18, color: AppTheme.requested),
                const SizedBox(width: 6),
                Flexible(
                  child: Text(
                    detail.effectiveUnknownReason ==
                            BookStatusUnknownReason.identityNeedsAttention
                        ? context
                            .l10n.browseAskAnAdminToCheckThisBookSLibraryMatch
                        : context.l10n.browseAskAnAdminToCheckThisBookSFormat,
                    style: const TextStyle(
                      color: AppTheme.requested,
                      fontSize: 12,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                ),
              ],
            ),
          )
        // The initial unknown status is still being checked, not a failure.
        else if (!_loading &&
            (_refreshFailed ||
                detail.effectiveUnknownReason ==
                    BookStatusUnknownReason.transient))
          Align(
            alignment: Alignment.centerLeft,
            child: TextButton.icon(
              onPressed: _inFlight.isNotEmpty || _checking ? null : _refresh,
              icon: const Icon(Icons.refresh_rounded, size: 18),
              label: Text(context.l10n.browseCouldnTCheckRetry),
            ),
          ),
      ],
    );
  }

  String _cancelFormats(BuildContext context, int id) => _delivery
      .where((d) =>
          d['request_id'] == id &&
          !{'complete', 'cancelled'}.contains(d['state']))
      .map((d) => d['format'] == 'ebook'
          ? context.l10n.browseEBook
          : context.l10n.browseAudiobook)
      .toSet()
      .join(' / ');

  /// One explanation for the panel, not one per row: both formats of a book
  /// wait on the same author import, and saying it twice reads as two problems.
  /// Two genuinely different reasons are named separately.
  String? _waitExplanation(BookRequestStatusDetail detail) {
    final reasons = <BookWaitReason, String>{};
    for (final format in [
      BookRequestFormat.ebook,
      BookRequestFormat.audiobook,
    ]) {
      final wait = detail.waitFor(format);
      if (wait != null)
        reasons[wait.reason] = browseLabel(context, wait.explanation);
    }
    if (reasons.isEmpty) return null;
    return reasons.values.join('\n\n');
  }

  Widget _row(
    BookRequestStatusDetail detail, {
    required BookRequestFormat format,
    required IconData icon,
    required Widget? download,
  }) {
    // A waiting format is covered, so isRequestable already refuses it: the
    // request is saved and re-requesting would only make a second row for the
    // same wait.
    final requestable = !_loading && _canRequest(detail, format);
    // A denied format keeps its verdict visible; any other requestable row is
    // fully described by its action, so it carries no status pill as well.
    final denied = detail.statusFor(format) == RequestStatus.denied;
    return _FormatRow(
      rowKey: ValueKey('book-format-row:${format.value}'),
      icon: icon,
      label: browseLabel(context, format.label),
      state: requestable && !denied
          ? null
          : _formatState(context, detail, format, !_loading),
      action: _inFlight.contains(format)
          ? const _SubmittingIndicator()
          : requestable
              ? _RequestAction(denied
                  ? context.l10n.browseRequestAgain
                  : context.l10n.browseRequest)
              : null,
      download: download,
      onTap: requestable && !_choosingLibrary && !_inFlight.contains(format)
          ? () => _request(format)
          : null,
    );
  }
}

class _FormatRow extends StatelessWidget {
  final Key rowKey;
  final IconData icon;
  final String label;
  final ({String label, Color color})? state;
  final Widget? action;
  final Widget? download;
  final VoidCallback? onTap;

  const _FormatRow({
    required this.rowKey,
    required this.icon,
    required this.label,
    required this.state,
    required this.action,
    required this.download,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final status = state;
    // Long status text, narrow screens, and large accessibility text all lose
    // the single-line layout; stack the state under the format name instead of
    // squeezing both onto one line.
    final stack = MediaQuery.textScalerOf(context).scale(1) > 1.3 ||
        MediaQuery.sizeOf(context).width < 360 ||
        (status != null && status.label.length > 18);
    final pill = status == null
        ? null
        : StatusPill(text: status.label, color: status.color);
    final heading = Row(
      children: [
        Icon(icon, color: AppTheme.accent, size: 20),
        const SizedBox(width: 12),
        Expanded(
          child: Text(label, style: Theme.of(context).textTheme.titleSmall),
        ),
      ],
    );
    return InkWell(
      key: rowKey,
      onTap: onTap,
      child: MergeSemantics(
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
          child: stack
              ? Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    heading,
                    const SizedBox(height: 8),
                    Padding(
                      padding: const EdgeInsets.only(left: 28),
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          if (pill != null || download != null)
                            Row(
                              children: [
                                // Bounded so a long state wraps instead of
                                // running off a narrow or scaled-up row.
                                if (pill != null) Flexible(child: pill),
                                if (download != null) ...[
                                  const SizedBox(width: 4),
                                  download!,
                                ],
                              ],
                            ),
                          if (action != null) ...[
                            if (pill != null || download != null)
                              const SizedBox(height: 8),
                            action!,
                          ],
                        ],
                      ),
                    ),
                  ],
                )
              : Row(
                  children: [
                    Expanded(child: heading),
                    if (pill != null) pill,
                    if (action != null) ...[
                      if (pill != null) const SizedBox(width: 8),
                      action!,
                    ],
                    if (download != null) ...[
                      const SizedBox(width: 4),
                      download!,
                    ],
                  ],
                ),
        ),
      ),
    );
  }
}

/// The call to action a still-open format row carries. It is painted, not
/// tapped: the whole row is the target, so the label and the gesture agree.
class _RequestAction extends StatelessWidget {
  final String label;

  const _RequestAction(this.label);

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.fromLTRB(8, 5, 10, 5),
      decoration: BoxDecoration(
        color: AppTheme.accent.withValues(alpha: 0.14),
        borderRadius: BorderRadius.circular(999),
        border: Border.all(color: AppTheme.accent.withValues(alpha: 0.45)),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          const Icon(Icons.add_rounded, size: 15, color: AppTheme.accent),
          const SizedBox(width: 4),
          Flexible(
            child: Text(
              label,
              style: const TextStyle(
                color: AppTheme.accent,
                fontSize: 12,
                fontWeight: FontWeight.w700,
              ),
            ),
          ),
        ],
      ),
    );
  }
}

class _SubmittingIndicator extends StatelessWidget {
  const _SubmittingIndicator();

  @override
  Widget build(BuildContext context) {
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        SizedBox(
          width: 14,
          height: 14,
          child:
              CircularProgressIndicator(strokeWidth: 2, color: AppTheme.accent),
        ),
        SizedBox(width: 8),
        Flexible(
          child: Text(
            context.l10n.browseRequesting,
            style: TextStyle(
              color: AppTheme.accent,
              fontSize: 12,
              fontWeight: FontWeight.w600,
            ),
          ),
        ),
      ],
    );
  }
}

({String label, Color color}) _formatState(
  BuildContext context,
  BookRequestStatusDetail detail,
  BookRequestFormat format,
  bool statusLoaded,
) {
  final ownership = detail.ownership;
  final owned = switch (format) {
    BookRequestFormat.ebook => ownership?.ebook,
    BookRequestFormat.audiobook => ownership?.audiobook,
    BookRequestFormat.both => null,
  };
  if (owned?.downloaded ?? false) {
    return (label: context.l10n.browseAvailable, color: AppTheme.available);
  }

  if (detail.monitoredOnly.contains(format) && detail.isRequestable(format)) {
    return (label: context.l10n.adminMonitored, color: AppTheme.textSecondary);
  }

  // Checked before the plain status words below, because the server hands this
  // state over as "requested" for the benefit of clients that know no other
  // word. Requested claims a monitored library record; this row has none yet.
  final wait = detail.waitFor(format);
  if (wait != null) {
    return (label: browseLabel(context, wait.label), color: AppTheme.requested);
  }

  final status = detail.statusFor(format);
  if (status != null && status != RequestStatus.unavailable) {
    return switch (status) {
      RequestStatus.available => (
          label: context.l10n.browseAvailable,
          color: AppTheme.available
        ),
      RequestStatus.pending => (
          label: context.l10n.browsePendingApproval,
          color: AppTheme.requested
        ),
      RequestStatus.requested => (
          label: context.l10n.browseRequested,
          color: AppTheme.requested
        ),
      RequestStatus.downloading => (
          label: context.l10n.browseDownloading,
          color: AppTheme.downloading
        ),
      RequestStatus.partial => (
          label: context.l10n.browseRequested,
          color: AppTheme.requested
        ),
      RequestStatus.denied => (
          label: context.l10n.browseRequestDenied,
          color: AppTheme.error
        ),
      RequestStatus.unavailable => throw StateError('unreachable'),
    };
  }

  // Until request history resolves, an empty ownership row does not prove the
  // format was never requested. Keep the neutral loading state instead of
  // briefly claiming "Not requested" for a pending or denied request.
  if (!statusLoaded) {
    return (label: context.l10n.browseChecking, color: AppTheme.textSecondary);
  }

  if (!detail.isKnown) {
    if (detail.effectiveUnknownReason ==
        BookStatusUnknownReason.identityNeedsAttention) {
      return (
        label: context.l10n.browseLibraryMatchNeedsAttention,
        color: AppTheme.requested
      );
    }
    return detail.effectiveUnknownReason ==
            BookStatusUnknownReason.formatNeedsAttention
        ? (
            label: context.l10n.browseFormatNeedsAttention,
            color: AppTheme.requested
          )
        : (label: context.l10n.browseCouldnTCheck, color: AppTheme.error);
  }
  if (status == RequestStatus.unavailable) {
    return (
      label: context.l10n.browseNotRequested,
      color: AppTheme.textSecondary
    );
  }
  return (label: context.l10n.browseCouldnTCheck, color: AppTheme.error);
}
