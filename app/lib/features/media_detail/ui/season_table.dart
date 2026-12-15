import 'package:cantinarr/features/discover/ui/browse_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import '../../../core/theme/app_theme.dart';
import '../../discover/data/tmdb_models.dart';
import '../../media_download/data/media_download_models.dart';
import '../../media_download/ui/media_download_button.dart';
import '../../request/data/request_service.dart';
import '../../request/logic/request_provider.dart';
import '../../request/ui/request_options_sheet.dart';

/// Interactive per-season request table (Overseerr-style): one row per season
/// with a checkbox, "Season N" (with its first-air year when TMDB knows one),
/// an "x/y eps" availability count, and a status badge. Available, requested,
/// downloading and pending seasons are checked + disabled. All / First / Latest
/// bulk-select. Submitting sends the chosen season numbers to the request
/// service.
///
/// The table reads live per-season status from [notifier] and drives its
/// submit through it, so it stays in sync with the request button above it.
class SeasonTable extends StatefulWidget {
  /// TMDB seasons for the title (canonical season list + names). Specials
  /// (season 0) are filtered out, matching the rest of the app.
  final List<Season> seasons;
  final RequestNotifier notifier;
  final String? title;
  final String? sourceTitle;
  final int? tvdbId;

  /// Whether the current user may pick specific seasons (the server's
  /// can_choose_season option). When false the table is status-only — no
  /// checkboxes, chips, or submit button — because the server ignores an
  /// explicit season list from a user who isn't allowed to choose, which would
  /// make the picker a silent no-op.
  final bool canRequest;
  final bool usePlaybackAvailability;

  /// Called after a season request is accepted, so the caller can nudge
  /// stale-by-design surfaces (the shell's search-chip snapshot).
  final VoidCallback? onRequested;
  final Future<RequestOptionsResult?> Function()? confirmDestination;

  /// Exact episode files currently present in Sonarr, grouped per season.
  /// A season with multiple files opens a picker so one browser gesture starts
  /// one download instead of attempting a blocked batch launch.
  final String? downloadInstanceId;
  final Map<int, List<MediaDownloadChoice>> downloadChoicesBySeason;

  const SeasonTable({
    super.key,
    required this.seasons,
    required this.notifier,
    this.usePlaybackAvailability = true,
    this.title,
    this.sourceTitle,
    this.tvdbId,
    this.canRequest = true,
    this.onRequested,
    this.confirmDestination,
    this.downloadInstanceId,
    this.downloadChoicesBySeason = const <int, List<MediaDownloadChoice>>{},
  });

  @override
  State<SeasonTable> createState() => _SeasonTableState();
}

class _SeasonTableState extends State<SeasonTable> {
  /// Only actionable seasons belong to the selection, never accepted work.
  final Set<int> _selected = {};
  bool _submitting = false;
  bool _confirming = false;
  String? _selectionInstanceId;

  @override
  void initState() {
    super.initState();
    _selectionInstanceId = widget.notifier.instanceId;
    widget.notifier.addListener(_syncSelection);
  }

  @override
  void didUpdateWidget(covariant SeasonTable oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.notifier != widget.notifier) {
      oldWidget.notifier.removeListener(_syncSelection);
      widget.notifier.addListener(_syncSelection);
      _selected.clear();
    }
    _syncSelection();
  }

  @override
  void dispose() {
    widget.notifier.removeListener(_syncSelection);
    super.dispose();
  }

  // ListenableBuilder rebuilds after this listener reconciles the selection.
  void _syncSelection() {
    if (_selectionInstanceId != widget.notifier.instanceId) {
      _selectionInstanceId = widget.notifier.instanceId;
      _selected.clear();
    }
    _selected.retainAll(_selectableNumbers);
  }

  bool get _busy =>
      _submitting ||
      widget.notifier.state.isRequesting ||
      widget.notifier.state.isCheckingStatus ||
      !widget.notifier.state.hasStatus;

  List<Season> get _realSeasons =>
      widget.seasons.where((s) => s.seasonNumber > 0).toList()
        ..sort((a, b) => a.seasonNumber.compareTo(b.seasonNumber));

  /// Live per-season status keyed by season number, from the backend.
  Map<int, RequestSeasonStatus> get _statusBySeason => {
        for (final s in widget.usePlaybackAvailability
            ? widget.notifier.state.displaySeasons
            : widget.notifier.state.seasons)
          s.seasonNumber: s,
      };

  bool _hasScopedPendingRows(List<Season> seasons) {
    final state = widget.notifier.state;
    if (state.status != RequestStatus.pending ||
        !state.hasStatus ||
        state.isCheckingStatus ||
        state.isRequesting) {
      return false;
    }
    final seen = <int>{};
    final pending = <int>{};
    for (final row in state.seasons) {
      if (!seen.add(row.seasonNumber)) return false;
      if (row.status != RequestStatus.pending) continue;
      if (row.hasRequestIssue) return false;
      pending.add(row.seasonNumber);
    }
    return seasons.any((season) => pending.contains(season.seasonNumber));
  }

  RequestSeasonStatus _statusFor(
    int seasonNumber, {
    bool scopedPending = false,
  }) {
    final state = widget.notifier.state;
    final season = _statusBySeason[seasonNumber];
    if (scopedPending) {
      return season ??
          state.seasons
              .where((s) => s.seasonNumber == seasonNumber)
              .firstOrNull ??
          RequestSeasonStatus(seasonNumber: seasonNumber, isKnown: false);
    }
    // A title-wide pending badge must not erase an explicit mapping/status
    // problem on one native library season.
    if (season?.hasRequestIssue ?? false) return season!;
    if (season?.isAvailable == true) return season!;
    // Keep the title-level hold when there is no reliable row breakdown.
    if (state.status == RequestStatus.pending &&
        season?.status != RequestStatus.partial) {
      return RequestSeasonStatus(
          seasonNumber: seasonNumber, status: RequestStatus.pending);
    }
    return season ??
        RequestSeasonStatus(
          seasonNumber: seasonNumber,
          // A title without a breakdown must not turn accepted work into missing
          // seasons. With a breakdown, a newly announced season may still be new.
          status: state.seasons.isEmpty && state.status != RequestStatus.partial
              ? state.status
              : RequestStatus.unavailable,
        );
  }

  RequestStatus? _targetStatusFor(
    int seasonNumber, {
    bool scopedPending = false,
  }) {
    final state = widget.notifier.state;
    if (!widget.usePlaybackAvailability ||
        state.availability?.seasons.isNotEmpty != true) return null;
    final target = state.seasons
        .where((s) => s.seasonNumber == seasonNumber)
        .firstOrNull
        ?.status;
    final status = target ??
        (!scopedPending && state.status == RequestStatus.pending
            ? state.status
            : null);
    return switch (status) {
      RequestStatus.pending ||
      RequestStatus.requested ||
      RequestStatus.downloading =>
        status,
      _ => null,
    };
  }

  // Explicit pending rows narrow the display only. Missing rows do not lift
  // the existing hold, including its exceptions for requestable partial rows.
  bool _canRequestSeason(int seasonNumber) =>
      widget.canRequest &&
      _statusFor(seasonNumber).isRequestable &&
      _targetStatusFor(seasonNumber) == null;

  void _toggle(int seasonNumber, bool? value) {
    if (_busy || !_canRequestSeason(seasonNumber)) return;
    setState(() {
      if (value ?? false) {
        _selected.add(seasonNumber);
      } else {
        _selected.remove(seasonNumber);
      }
    });
  }

  /// Selectable season numbers, shared by every selection and submit path.
  List<int> get _selectableNumbers =>
      _realSeasons.map((s) => s.seasonNumber).where(_canRequestSeason).toList();

  void _selectAll() {
    if (_busy) return;
    setState(() => _selected
      ..clear()
      ..addAll(_selectableNumbers));
  }

  void _selectFirst() {
    if (_busy) return;
    final first =
        _selectableNumbers.isNotEmpty ? _selectableNumbers.first : null;
    setState(() {
      _selected.clear();
      if (first != null) _selected.add(first);
    });
  }

  void _selectLatest() {
    if (_busy) return;
    final latest =
        _selectableNumbers.isNotEmpty ? _selectableNumbers.last : null;
    setState(() {
      _selected.clear();
      if (latest != null) _selected.add(latest);
    });
  }

  Future<void> _submit() async {
    if (_busy) return;
    _syncSelection();
    if (_selected.isEmpty) return;
    final seasons = _selected.toList()..sort();
    final notifier = widget.notifier;
    setState(() {
      _submitting = true;
      _confirming = widget.confirmDestination != null;
    });
    try {
      final confirm = widget.confirmDestination;
      final selection =
          confirm == null ? const RequestOptionsResult() : await confirm();
      if (selection == null) return;
      if (!mounted || notifier != widget.notifier) return;
      setState(() => _confirming = false);
      // The destination's refreshed status may cover or block these seasons.
      seasons.retainWhere(_canRequestSeason);
      if (seasons.isEmpty || !notifier.state.hasStatus) return;
      final instanceId = notifier.instanceId;
      if (selection.instanceId != null && selection.instanceId != instanceId) {
        return;
      }
      final accepted = await notifier.request(
        title: widget.sourceTitle ?? widget.title,
        tvdbId: widget.tvdbId,
        seasons: seasons,
        qualityProfileId: selection.qualityProfileId,
        destination: selection.destination,
      );
      if (!mounted ||
          notifier != widget.notifier ||
          instanceId != notifier.instanceId) {
        return;
      }
      if (!accepted) {
        if (notifier.lastDestinationError != null) {
          ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(content: Text(context.l10n.destinationChanged)),
          );
          return;
        }
        final quotaMessage = notifier.state.quotaMessage;
        if (quotaMessage != null) {
          ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(content: Text(browseLabel(context, quotaMessage))),
          );
        }
        return;
      }
      widget.onRequested?.call();
      setState(() => _selected.clear());
    } finally {
      if (mounted) {
        setState(() {
          _submitting = false;
          _confirming = false;
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: widget.notifier,
      builder: (context, _) {
        final seasons = _realSeasons;
        final scopedPending = _hasScopedPendingRows(seasons);
        final hasSelectable =
            widget.notifier.state.hasStatus && _selectableNumbers.isNotEmpty;
        return Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              if (hasSelectable) ...[
                Wrap(
                  spacing: 8,
                  children: [
                    _QuickChip(
                        label: context.l10n.browseAll,
                        onTap: _busy ? null : _selectAll),
                    _QuickChip(
                        label: context.l10n.browseFirst,
                        onTap: _busy ? null : _selectFirst),
                    _QuickChip(
                        label: context.l10n.browseLatest,
                        onTap: _busy ? null : _selectLatest),
                  ],
                ),
                const SizedBox(height: 8),
              ],
              Container(
                decoration: BoxDecoration(
                  color: AppTheme.surface,
                  borderRadius: BorderRadius.circular(12),
                  border: Border.all(color: AppTheme.border),
                ),
                child: Column(
                  children: [
                    for (var i = 0; i < seasons.length; i++) ...[
                      if (i > 0)
                        const Divider(height: 1, color: AppTheme.border),
                      _SeasonRow(
                        season: seasons[i],
                        status: _statusFor(seasons[i].seasonNumber,
                            scopedPending: scopedPending),
                        targetStatus: _targetStatusFor(seasons[i].seasonNumber,
                            scopedPending: scopedPending),
                        selected: _selected.contains(seasons[i].seasonNumber),
                        showCheckbox: widget.canRequest,
                        enabled: !_busy &&
                            _canRequestSeason(seasons[i].seasonNumber),
                        onChanged: (v) => _toggle(seasons[i].seasonNumber, v),
                        downloadInstanceId: widget.downloadInstanceId,
                        downloadChoices: widget.downloadChoicesBySeason[
                                seasons[i].seasonNumber] ??
                            const [],
                      ),
                    ],
                  ],
                ),
              ),
              if (hasSelectable) ...[
                const SizedBox(height: 12),
                SizedBox(
                  width: double.infinity,
                  child: ElevatedButton.icon(
                    onPressed: (_selected.isEmpty || _busy) ? null : _submit,
                    icon: _busy && !_confirming
                        ? const SizedBox(
                            width: 16,
                            height: 16,
                            child: CircularProgressIndicator(
                                strokeWidth: 2, color: AppTheme.onAccent),
                          )
                        : const Icon(Icons.add, size: 18),
                    label: Text(
                      _selected.isEmpty
                          ? context.l10n.browseSelectSeasonsToRequest
                          : context.l10n
                              .requestSelectedSeasons(_selected.length),
                    ),
                    style: ElevatedButton.styleFrom(
                      backgroundColor: AppTheme.accent,
                      foregroundColor: AppTheme.onAccent,
                      disabledBackgroundColor:
                          AppTheme.accent.withValues(alpha: 0.3),
                      disabledForegroundColor: AppTheme.onAccent,
                      shape: RoundedRectangleBorder(
                        borderRadius: BorderRadius.circular(12),
                      ),
                    ),
                  ),
                ),
              ],
            ],
          ),
        );
      },
    );
  }
}

class _SeasonRow extends StatelessWidget {
  final Season season;
  final RequestSeasonStatus status;
  final RequestStatus? targetStatus;
  final bool selected;
  final bool showCheckbox;
  final bool enabled;
  final ValueChanged<bool?> onChanged;
  final String? downloadInstanceId;
  final List<MediaDownloadChoice> downloadChoices;

  const _SeasonRow({
    required this.season,
    required this.status,
    this.targetStatus,
    required this.selected,
    required this.showCheckbox,
    required this.enabled,
    required this.onChanged,
    required this.downloadInstanceId,
    required this.downloadChoices,
  });

  @override
  Widget build(BuildContext context) {
    final accepted = status.isKnown &&
        switch (status.status) {
          RequestStatus.available ||
          RequestStatus.requested ||
          RequestStatus.downloading ||
          RequestStatus.pending =>
            true,
          _ => false,
        };
    final checked = accepted || selected || targetStatus != null;
    return InkWell(
      onTap: enabled ? () => onChanged(!selected) : null,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
        child: Row(
          children: [
            if (showCheckbox)
              Checkbox(
                value: checked,
                onChanged: enabled ? onChanged : null,
                activeColor: AppTheme.accent,
                checkColor: AppTheme.onAccent,
                side: const BorderSide(color: AppTheme.textSecondary),
              )
            else
              const SizedBox(width: 12),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    localizedSeasonRowLabel(context, season),
                    style: const TextStyle(
                        color: AppTheme.textPrimary, fontSize: 14),
                  ),
                  if (status.episodeCount > 0)
                    Text(
                      context.l10n.detailEpisodeRatio(status.episodesLabel),
                      style: const TextStyle(
                          color: AppTheme.textSecondary, fontSize: 12),
                    )
                  else if (season.episodeCount != null)
                    Text(
                      context.l10n.detailEpisodeCount(season.episodeCount!),
                      style: const TextStyle(
                          color: AppTheme.textSecondary, fontSize: 12),
                    ),
                  if (status.hasRequestIssue)
                    Padding(
                      padding: const EdgeInsets.only(top: 4, right: 8),
                      child: Text(
                          status.requestBlockedMessage ??
                              context.l10n
                                  .browseCouldNotVerifyThisSeasonRetryBeforeRequesting,
                          style: const TextStyle(
                              color: AppTheme.textSecondary, fontSize: 12)),
                    ),
                  if (targetStatus != null && targetStatus != status.status)
                    Text(
                        context.l10n.availabilityLibraryRequest(
                            browseLabel(context, targetStatus!.label)),
                        style: const TextStyle(
                            color: AppTheme.textSecondary, fontSize: 12)),
                ],
              ),
            ),
            _SeasonStatusBadge(status: status.isKnown ? status.status : null),
            if (downloadInstanceId != null && downloadChoices.isNotEmpty) ...[
              const SizedBox(width: 4),
              MediaDownloadChoiceButton(
                instanceId: downloadInstanceId!,
                choices: downloadChoices,
                label: context.l10n
                    .detailDownloadSeasonEpisodes(season.seasonNumber),
                sheetTitle:
                    context.l10n.detailDownloadSeason(season.seasonNumber),
                iconOnly: true,
              ),
            ],
          ],
        ),
      ),
    );
  }
}

/// A compact status pill for a season, e.g. "Available" / "Downloading".
class _SeasonStatusBadge extends StatelessWidget {
  final RequestStatus? status;
  const _SeasonStatusBadge({required this.status});

  @override
  Widget build(BuildContext context) {
    final (label, color) = switch (status) {
      null => (context.l10n.browseUnknown, AppTheme.textSecondary),
      RequestStatus.available => (
          context.l10n.browseAvailable,
          AppTheme.available
        ),
      RequestStatus.partial => (context.l10n.browsePartial, AppTheme.requested),
      RequestStatus.downloading => (
          context.l10n.browseDownloading,
          AppTheme.downloading
        ),
      RequestStatus.requested => (
          context.l10n.browseRequested,
          AppTheme.requested
        ),
      RequestStatus.pending => (context.l10n.browsePending, AppTheme.requested),
      _ => (context.l10n.browseNotAdded, AppTheme.unavailable),
    };
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.15),
        borderRadius: BorderRadius.circular(8),
      ),
      child: Text(
        label,
        style:
            TextStyle(color: color, fontSize: 11, fontWeight: FontWeight.w600),
      ),
    );
  }
}

class _QuickChip extends StatelessWidget {
  final String label;
  final VoidCallback? onTap;
  const _QuickChip({required this.label, required this.onTap});

  @override
  Widget build(BuildContext context) {
    return ActionChip(
      label: Text(label),
      onPressed: onTap,
      backgroundColor: AppTheme.surfaceVariant,
      labelStyle: const TextStyle(color: AppTheme.textPrimary, fontSize: 13),
      side: const BorderSide(color: AppTheme.border),
    );
  }
}
