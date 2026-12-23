import 'package:flutter/material.dart';

import '../../../l10n/l10n.dart';
import '../data/request_settings_service.dart';

class RequestProfileDialog extends StatefulWidget {
  const RequestProfileDialog({
    super.key,
    required this.name,
    required this.isTv,
    required this.load,
    required this.save,
    required this.errorMessage,
  });

  final String name;
  final bool isTv;
  final Future<RequestProfileSettings> Function() load;
  final Future<void> Function(Set<int>) save;
  final String Function(Object) errorMessage;

  @override
  State<RequestProfileDialog> createState() => _RequestProfileDialogState();
}

class _RequestProfileDialogState extends State<RequestProfileDialog> {
  RequestProfileSettings? _settings;
  final Set<int> _selected = {};
  bool _limited = false;
  bool _saving = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    setState(() => _error = null);
    try {
      final settings = await widget.load();
      if (!mounted) return;
      setState(() {
        _settings = settings;
        _limited = settings.allowedProfileIds.isNotEmpty;
        _selected
          ..clear()
          ..addAll(settings.profiles
              .map((p) => p.id)
              .where(settings.allowedProfileIds.contains));
      });
    } catch (e) {
      if (mounted) setState(() => _error = widget.errorMessage(e));
    }
  }

  Future<void> _save() async {
    setState(() {
      _saving = true;
      _error = null;
    });
    try {
      await widget.save(_limited ? Set.of(_selected) : {});
      if (mounted) Navigator.of(context).pop();
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _error = widget.errorMessage(e);
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final settings = _settings;
    return PopScope(
      canPop: !_saving,
      child: AlertDialog(
        scrollable: true,
        title: Text(widget.name),
        content: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            if (settings == null && _error == null)
              const Center(child: CircularProgressIndicator()),
            if (settings != null) ...[
              SwitchListTile(
                contentPadding: EdgeInsets.zero,
                title: Text(widget.isTv
                    ? l10n.settingsTvLimitProfiles
                    : l10n.settingsMovieLimitProfiles),
                subtitle: Text(widget.isTv
                    ? l10n.settingsTvLimitProfilesHelp
                    : l10n.settingsMovieLimitProfilesHelp),
                value: _limited,
                onChanged: _saving
                    ? null
                    : (value) => setState(() => _limited = value),
              ),
              if (_limited) ...[
                if (settings.profiles.isEmpty)
                  Text(l10n.settingsMovieNoProfiles),
                for (final profile in settings.profiles)
                  CheckboxListTile(
                    contentPadding: EdgeInsets.zero,
                    controlAffinity: ListTileControlAffinity.leading,
                    title: Text(profile.name),
                    value: _selected.contains(profile.id),
                    onChanged: _saving
                        ? null
                        : (value) => setState(() {
                              if (value == true) {
                                _selected.add(profile.id);
                              } else {
                                _selected.remove(profile.id);
                              }
                            }),
                  ),
              ],
            ],
            if (_error case final message?)
              Text(message,
                  style: TextStyle(color: Theme.of(context).colorScheme.error)),
          ],
        ),
        actions: [
          TextButton(
            onPressed: _saving ? null : () => Navigator.of(context).pop(),
            child: Text(l10n.settingsCancel),
          ),
          if (settings == null && _error != null)
            TextButton(onPressed: _load, child: Text(l10n.settingsRetry)),
          if (settings != null)
            FilledButton(
              onPressed:
                  _saving || (_limited && _selected.isEmpty) ? null : _save,
              child: Text(l10n.settingsSave),
            ),
        ],
      ),
    );
  }
}
