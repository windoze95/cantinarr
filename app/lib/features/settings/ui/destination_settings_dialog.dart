import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';

import '../../../core/models/backend_connection.dart';
import '../data/request_settings_service.dart';

class DestinationSettingsTile extends StatelessWidget {
  const DestinationSettingsTile({
    super.key,
    required this.instance,
    required this.service,
    this.userId,
    this.enabled = true,
  });

  final ServiceInstance instance;
  final RequestSettingsService service;
  final int? userId;
  final bool enabled;

  @override
  Widget build(BuildContext context) => ListTile(
        title: Text(context.l10n.requestDestinations),
        subtitle: Text(instance.name),
        trailing: const Icon(Icons.chevron_right),
        onTap: enabled
            ? () => showDialog<void>(
                  context: context,
                  barrierDismissible: false,
                  builder: (_) => DestinationSettingsDialog(
                    name: instance.name,
                    isPolicy: userId != null,
                    load: () => service.getDestinationSettings(
                        instance.serviceType, instance.id,
                        userId: userId),
                    saveDefault: (revision, key) =>
                        service.updateDestinationDefault(
                            instance.serviceType, instance.id, revision, key),
                    savePolicy: (revision, scope, choice, keys) =>
                        service.updateDestinationPolicy(
                            instance.serviceType,
                            instance.id,
                            userId!,
                            revision,
                            scope,
                            choice,
                            keys),
                  ),
                )
            : null,
      );
}

class DestinationSettingsDialog extends StatefulWidget {
  const DestinationSettingsDialog({
    super.key,
    required this.name,
    required this.isPolicy,
    required this.load,
    required this.saveDefault,
    required this.savePolicy,
  });

  final String name;
  final bool isPolicy;
  final Future<DestinationSettings> Function() load;
  final Future<void> Function(String revision, String? key) saveDefault;
  final Future<void> Function(String revision, DestinationScope scope,
      bool allowChoice, Set<String>? keys) savePolicy;

  @override
  State<DestinationSettingsDialog> createState() =>
      _DestinationSettingsDialogState();
}

class _DestinationSettingsDialogState extends State<DestinationSettingsDialog> {
  DestinationSettings? _settings;
  String? _defaultKey;
  DestinationScope _scope = DestinationScope.defaultOnly;
  bool _allowChoice = false;
  final _selected = <String>{};
  bool _editedRoots = false;
  bool _loading = true;
  bool _saving = false;
  bool _failed = false;

  static const _staleDefault = 'stale';

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    setState(() {
      _settings = null;
      _loading = true;
      _failed = false;
    });
    try {
      final settings = await widget.load();
      if (!mounted) return;
      setState(() {
        _settings = settings;
        final configured = settings.configuredDefault;
        _defaultKey =
            configured?.available == false ? _staleDefault : configured?.key;
        _scope = settings.scope ?? DestinationScope.defaultOnly;
        _allowChoice = settings.options.canChoose;
        _selected
          ..clear()
          ..addAll(settings.saved
              .where((root) => root.available == true)
              .map((root) => root.key));
        _editedRoots = false;
        _loading = false;
      });
    } catch (_) {
      if (mounted) setState(() => _loading = false);
    }
  }

  Future<void> _save(DestinationSettings settings) async {
    setState(() => _saving = true);
    try {
      final revision = settings.options.revision!;
      if (widget.isPolicy) {
        await widget.savePolicy(
          revision,
          _scope,
          _scope != DestinationScope.defaultOnly && _allowChoice,
          _scope == DestinationScope.restricted &&
                  (_editedRoots ||
                      settings.scope != DestinationScope.restricted)
              ? _selected
              : null,
        );
      } else {
        await widget.saveDefault(revision, _defaultKey);
      }
      if (mounted) Navigator.of(context).pop();
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _failed = true;
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final settings = _settings;
    final needsSelection = widget.isPolicy &&
        _scope == DestinationScope.restricted &&
        _selected.isEmpty;
    final canSave = settings != null &&
        !_saving &&
        !_failed &&
        !needsSelection &&
        _defaultKey != _staleDefault;
    return PopScope(
      canPop: !_saving,
      child: AlertDialog(
        scrollable: true,
        title: Text('${l10n.requestDestinations} · ${widget.name}'),
        content: SizedBox(
          width: 420,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              if (_loading || _saving) const LinearProgressIndicator(),
              if (!_loading && settings == null)
                Text(l10n.destinationLoadFailed),
              if (_failed) Text(l10n.destinationChanged),
              if (!_loading && (settings == null || _failed))
                TextButton(
                    onPressed: _load, child: Text(l10n.destinationRefresh)),
              if (settings != null)
                IgnorePointer(
                  ignoring: _saving || _failed,
                  child: widget.isPolicy
                      ? _policy(context, settings)
                      : _default(context, settings),
                ),
              if (needsSelection) Text(l10n.destinationChooseOne),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: _saving ? null : () => Navigator.of(context).pop(),
            child: Text(l10n.settingsCancel),
          ),
          ElevatedButton(
            onPressed: canSave ? () => _save(settings) : null,
            child: Text(l10n.settingsSave),
          ),
        ],
      ),
    );
  }

  Widget _default(BuildContext context, DestinationSettings settings) {
    final l10n = context.l10n;
    final stale = settings.configuredDefault;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (stale?.available == false)
          Text('${stale!.displayName} (${l10n.destinationUnavailable})'),
        DropdownButtonFormField<String>(
          initialValue: _defaultKey ?? '',
          isExpanded: true,
          decoration:
              InputDecoration(labelText: l10n.destinationDefaultForRequests),
          items: [
            if (stale?.available == false)
              DropdownMenuItem(
                value: _staleDefault,
                enabled: false,
                child: Text(l10n.destinationUnavailable),
              ),
            DropdownMenuItem(value: '', child: Text(l10n.destinationAutomatic)),
            for (final root in settings.options.choices)
              DropdownMenuItem(
                  value: root.key,
                  child:
                      Text(root.displayName, overflow: TextOverflow.ellipsis)),
          ],
          onChanged: (key) =>
              setState(() => _defaultKey = key == '' ? null : key),
        ),
        if (settings.options.defaultChoice case final root?)
          Text('${l10n.destinationDefaultForRequests}: ${root.displayName}'),
      ],
    );
  }

  Widget _policy(BuildContext context, DestinationSettings settings) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Wrap(
          spacing: 8,
          children: [
            for (final (scope, label) in [
              (DestinationScope.defaultOnly, l10n.destinationDefaultOnly),
              (DestinationScope.all, l10n.destinationAllFolders),
              (DestinationScope.restricted, l10n.destinationSelectedFolders),
            ])
              ChoiceChip(
                label: Text(label),
                selected: scope == _scope,
                onSelected: (_) {
                  if (_scope == scope) return;
                  setState(() {
                    if (_scope == DestinationScope.defaultOnly) {
                      _allowChoice = settings.scope == scope
                          ? settings.options.canChoose
                          : true;
                    }
                    _scope = scope;
                  });
                },
              ),
          ],
        ),
        if (_scope != DestinationScope.defaultOnly)
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            value: _allowChoice,
            title: Text(l10n.destinationAllowPicker),
            onChanged: (enabled) => setState(() => _allowChoice = enabled),
          ),
        if (_scope == DestinationScope.restricted) ...[
          for (final root in settings.options.choices)
            CheckboxListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(root.displayName),
              value: _selected.contains(root.key),
              onChanged: (on) => setState(() {
                _editedRoots = true;
                if (on == true) {
                  _selected.add(root.key);
                } else {
                  _selected.remove(root.key);
                }
              }),
            ),
          for (final root
              in settings.saved.where((root) => root.available == false))
            ListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(root.displayName),
              subtitle: Text(l10n.destinationUnavailable),
            ),
        ],
        if (settings.options.defaultChoice case final root?)
          Text('${l10n.destinationDefaultForRequests}: ${root.displayName}')
        else if (settings.options.blocker != null)
          Text(l10n.destinationUnavailableDefault),
      ],
    );
  }
}
