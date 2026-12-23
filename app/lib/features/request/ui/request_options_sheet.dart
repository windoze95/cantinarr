import 'package:cantinarr/features/discover/ui/browse_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/app_sheet.dart';
import '../data/request_service.dart';
import '../data/request_destination.dart';

/// The user's picks from [RequestOptionsSheet]. Null fields mean "use the
/// server default".
class RequestOptionsResult {
  final String? seasonScope;
  final int? qualityProfileId;
  final String? instanceId;
  final DestinationSelection? destination;
  final RequestOptions? resolvedOptions;
  const RequestOptionsResult({
    this.seasonScope,
    this.qualityProfileId,
    this.instanceId,
    this.destination,
    this.resolvedOptions,
  });
}

/// One library the requester may aim this request at, labeled by the
/// admin-chosen instance name (never a host or URL).
class LibraryChoice {
  final String id;
  final String name;
  const LibraryChoice({required this.id, required this.name});
}

/// Pre-submit sheet that lets a permitted user choose request options
/// (target library, TV season scope, and/or quality profile). Only shown when
/// there is something to choose; popping with a result submits, popping with
/// null cancels.
class RequestOptionsSheet extends StatefulWidget {
  final RequestOptions? options;
  final RequestOptionsResult? initialSelection;

  /// The libraries this user may choose between; the section renders only
  /// when there is more than one.
  final List<LibraryChoice> libraries;

  /// The library preselected when the sheet opens (defaults to the first).
  final String? selectedLibraryId;
  final bool showLibrary;
  final bool showSeasonScope;
  final bool restrictedQualityOnly;
  final bool requireSeasonChoice;
  final String? libraryNote;

  /// Refetches the option set for a newly selected library, since quality
  /// profiles live inside an instance and a sibling's ids are meaningless.
  /// Null keeps the initial options for every library.
  final Future<RequestOptions?> Function(String libraryId)? onLibraryOptions;

  const RequestOptionsSheet({
    super.key,
    required this.options,
    this.initialSelection,
    this.libraries = const [],
    this.selectedLibraryId,
    this.showLibrary = false,
    this.showSeasonScope = true,
    this.restrictedQualityOnly = false,
    this.requireSeasonChoice = false,
    this.libraryNote,
    this.onLibraryOptions,
  });

  @override
  State<RequestOptionsSheet> createState() => _RequestOptionsSheetState();
}

class _RequestOptionsSheetState extends State<RequestOptionsSheet> {
  late String _seasonScope;
  int? _qualityProfileId;
  RequestOptions? _options;
  String? _libraryId;
  String? _destinationKey;
  bool _loadingOptions = false;
  int _optionsVersion = 0;

  @override
  void initState() {
    super.initState();
    _options = widget.options;
    _seasonScope = widget.initialSelection?.seasonScope ??
        widget.options?.defaultSeasonScope ??
        SeasonScope.all;
    final savedProfile = widget.initialSelection?.qualityProfileId;
    if (_options?.canChooseQuality == true &&
        _options!.qualityProfiles
            .any((profile) => profile.id == savedProfile)) {
      _qualityProfileId = savedProfile;
    }
    _libraryId = widget.libraries
            .any((library) => library.id == widget.selectedLibraryId)
        ? widget.selectedLibraryId
        : (widget.libraries.isNotEmpty ? widget.libraries.first.id : null);
  }

  Future<void> _selectLibrary(String libraryId, {bool reload = false}) async {
    if (_libraryId == libraryId && !reload) return;
    final version = ++_optionsVersion;
    final refetch = widget.onLibraryOptions;
    setState(() {
      _libraryId = libraryId;
      // Profile ids are per-library; a kept selection would silently name a
      // different profile (or nothing) on the new library.
      _qualityProfileId = null;
      _destinationKey = null;
      _loadingOptions = refetch != null;
      if (_loadingOptions) _options = null;
    });
    if (refetch == null) return;
    RequestOptions? refreshed;
    try {
      refreshed = await refetch(libraryId);
    } catch (_) {
      // Keep submission disabled until a later read succeeds.
    }
    if (!mounted || version != _optionsVersion) return;
    setState(() {
      _options = refreshed;
      _seasonScope = refreshed?.defaultSeasonScope ?? SeasonScope.all;
      _loadingOptions = false;
    });
  }

  @override
  Widget build(BuildContext context) {
    final o = _options;
    final destination = o?.destinations;
    final revision =
        destination?.applicable == true ? destination?.revision : null;
    final blocked = destination?.blocker != null && _destinationKey == null;
    final defaultLabel = destination?.defaultChoice?.label;
    final seasonBlocked =
        widget.requireSeasonChoice && o?.canChooseSeason == false;
    return AppSheet(
      padding: const EdgeInsets.fromLTRB(
        AppTheme.spaceXl,
        0,
        AppTheme.spaceXl,
        AppTheme.spaceXl,
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            context.l10n.browseRequestOptions,
            style: TextStyle(
              color: AppTheme.textPrimary,
              fontSize: 20,
              fontWeight: FontWeight.bold,
            ),
          ),
          const SizedBox(height: 16),
          if (widget.libraries.length > 1 || widget.showLibrary) ...[
            _SectionLabel(context.l10n.browseLibrary),
            const SizedBox(height: 8),
            Wrap(
              spacing: 8,
              runSpacing: 8,
              children: widget.libraries
                  .map((library) => ChoiceChip(
                        label: Text(library.name),
                        selected: _libraryId == library.id,
                        onSelected: (_) => _selectLibrary(library.id),
                        showCheckmark: false,
                        selectedColor: AppTheme.accent,
                        backgroundColor: AppTheme.surfaceVariant,
                        labelStyle: TextStyle(
                          color: _libraryId == library.id
                              ? AppTheme.onAccent
                              : AppTheme.textPrimary,
                          fontSize: 13,
                        ),
                        side: const BorderSide(color: AppTheme.border),
                      ))
                  .toList(),
            ),
            if (widget.libraryNote != null) ...[
              const SizedBox(height: 8),
              Text(widget.libraryNote!,
                  style: Theme.of(context).textTheme.bodySmall),
            ],
            const SizedBox(height: 16),
          ],
          if (_loadingOptions) ...[
            const LinearProgressIndicator(),
            const SizedBox(height: 16),
          ],
          if (!_loadingOptions && seasonBlocked)
            Text(context.l10n
                .browseSeasonSelectionIsUnavailableForThisLibraryUseTheMainRequestButton),
          if (!_loadingOptions &&
              (o == null || destination?.blocker != null)) ...[
            Text(o == null
                ? context.l10n.destinationLoadFailed
                : context.l10n.destinationUnavailableDefault),
            if (_libraryId case final id? when widget.onLibraryOptions != null)
              TextButton(
                onPressed: () => _selectLibrary(id, reload: true),
                child: Text(context.l10n.destinationRefresh),
              ),
          ],
          if (!_loadingOptions &&
              revision != null &&
              destination!.canChoose &&
              destination.choices.isNotEmpty) ...[
            _SectionLabel(context.l10n.requestDestination),
            const SizedBox(height: 8),
            DropdownButtonFormField<String>(
              key: ValueKey('destination-$_optionsVersion'),
              initialValue: '',
              isExpanded: true,
              decoration: const InputDecoration(border: OutlineInputBorder()),
              items: [
                DropdownMenuItem(
                  value: '',
                  child: Text(defaultLabel == null
                      ? context.l10n.destinationAutomatic
                      : '${context.l10n.destinationAutomatic} · $defaultLabel'),
                ),
                for (final root in destination.choices)
                  DropdownMenuItem(value: root.key, child: Text(root.label)),
              ],
              onChanged: (value) => setState(() {
                _destinationKey = value == '' ? null : value;
              }),
            ),
            const SizedBox(height: 16),
          ],
          if (!_loadingOptions &&
              widget.showSeasonScope &&
              o?.canChooseSeason == true) ...[
            _SectionLabel(context.l10n.browseSeasons),
            const SizedBox(height: 8),
            Wrap(
              spacing: 8,
              runSpacing: 8,
              children: SeasonScope.choices
                  .map((c) => ChoiceChip(
                        label: Text(browseLabel(context, c.label)),
                        selected: _seasonScope == c.value,
                        onSelected: (_) =>
                            setState(() => _seasonScope = c.value),
                        showCheckmark: false,
                        selectedColor: AppTheme.accent,
                        backgroundColor: AppTheme.surfaceVariant,
                        labelStyle: TextStyle(
                          color: _seasonScope == c.value
                              ? AppTheme.onAccent
                              : AppTheme.textPrimary,
                          fontSize: 13,
                        ),
                        side: const BorderSide(color: AppTheme.border),
                      ))
                  .toList(),
            ),
            const SizedBox(height: 16),
          ],
          if (!_loadingOptions &&
              o != null &&
              o.canChooseQuality &&
              (!widget.restrictedQualityOnly || o.tvProfileRestricted) &&
              o.qualityProfiles.isNotEmpty) ...[
            _SectionLabel(context.l10n.browseQuality),
            const SizedBox(height: 8),
            DropdownButtonFormField<int?>(
              // Re-key per library: the form field caches its own selection,
              // and a kept value could name a profile the new library's item
              // list no longer contains.
              key: ValueKey('quality-${_libraryId ?? 'default'}'),
              initialValue: _qualityProfileId,
              isExpanded: true,
              dropdownColor: AppTheme.surfaceVariant,
              decoration: InputDecoration(
                contentPadding:
                    const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
                border: OutlineInputBorder(
                  borderRadius: BorderRadius.circular(12),
                ),
              ),
              items: [
                DropdownMenuItem<int?>(
                  value: null,
                  child: Text(context.l10n.browseDefault),
                ),
                ...o.qualityProfiles.map(
                  (p) => DropdownMenuItem<int?>(
                    value: p.id,
                    child: Text(p.name),
                  ),
                ),
              ],
              onChanged: (v) => setState(() => _qualityProfileId = v),
            ),
            const SizedBox(height: 16),
          ],
          const SizedBox(height: 8),
          Row(
            children: [
              Expanded(
                child: OutlinedButton(
                  onPressed: () => Navigator.of(context).pop(),
                  style: OutlinedButton.styleFrom(
                    foregroundColor: AppTheme.textPrimary,
                    side: const BorderSide(color: AppTheme.border),
                    shape: RoundedRectangleBorder(
                      borderRadius: BorderRadius.circular(12),
                    ),
                  ),
                  child: Text(context.l10n.browseCancel),
                ),
              ),
              const SizedBox(width: 12),
              Expanded(
                child: ElevatedButton(
                  onPressed: _loadingOptions ||
                          o == null ||
                          blocked ||
                          seasonBlocked
                      ? null
                      : () => Navigator.of(context).pop(
                            RequestOptionsResult(
                              seasonScope:
                                  widget.showSeasonScope && o.canChooseSeason
                                      ? _seasonScope
                                      : null,
                              qualityProfileId: _qualityProfileId,
                              instanceId: revision != null ||
                                      widget.libraries.length > 1 ||
                                      widget.showLibrary
                                  ? _libraryId
                                  : null,
                              destination:
                                  revision != null && _destinationKey != null
                                      ? DestinationSelection(revision,
                                          key: _destinationKey)
                                      : o.automaticDestination,
                              resolvedOptions: o,
                            ),
                          ),
                  style: ElevatedButton.styleFrom(
                    backgroundColor: AppTheme.accent,
                    foregroundColor: AppTheme.onAccent,
                    shape: RoundedRectangleBorder(
                      borderRadius: BorderRadius.circular(12),
                    ),
                  ),
                  child: Text(context.l10n.browseRequest),
                ),
              ),
            ],
          ),
        ],
      ),
    );
  }
}

class _SectionLabel extends StatelessWidget {
  final String text;
  const _SectionLabel(this.text);

  @override
  Widget build(BuildContext context) => Text(
        text,
        style: const TextStyle(
          color: AppTheme.textSecondary,
          fontSize: 13,
          fontWeight: FontWeight.w600,
        ),
      );
}
