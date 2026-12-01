import 'dart:convert';

import 'settings_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/network/backend_client.dart';
import '../../../core/widgets/unsaved_changes_guard.dart';
import '../../../core/widgets/settings_save_action.dart';
import '../data/discord_notifications_service.dart';
import '../data/webhook_notifications_service.dart';
import 'notification_destination_widgets.dart';

/// The server's format: `whsec_` and the base64 of 24 to 64 bytes.
bool _validSecret(String secret) {
  if (!secret.startsWith('whsec_')) return false;
  try {
    final length = base64.decode(secret.substring(6)).length;
    return length >= 24 && length <= 64;
  } on FormatException {
    return false;
  }
}

bool _validUrl(String url) {
  final uri = Uri.tryParse(url);
  return uri != null &&
      (uri.isScheme('http') || uri.isScheme('https')) &&
      uri.host.isNotEmpty &&
      !url.contains('#');
}

class WebhookNotificationsScreen extends ConsumerStatefulWidget {
  const WebhookNotificationsScreen({super.key});

  @override
  ConsumerState<WebhookNotificationsScreen> createState() =>
      _WebhookNotificationsScreenState();
}

class _WebhookNotificationsScreenState
    extends ConsumerState<WebhookNotificationsScreen> {
  final _url = TextEditingController();
  final _secret = TextEditingController();
  Map<String, bool> _events = {};
  bool _enabled = false;
  bool _includeAutoApproved = false;
  bool _useProxy = false;
  bool _generated = false;
  int _grouping = 1;
  final _draft = SettingsDraft();
  Map<String, dynamic> _savedValues = {};
  WebhookNotificationSettings? _settings;
  DiscordDelivery? _testResult;
  bool _busy = false;
  bool _canReset = false;
  String? _error;

  /// Every visible choice. The URL and secret are write-only and sent only
  /// when entered.
  Map<String, dynamic> get _values => {
        'enabled': _enabled,
        'use_proxy': _useProxy,
        'events': {..._events, 'request_auto_approved': _includeAutoApproved},
        'grouping_minutes': _grouping,
      };
  Map<String, String> get _entered => {
        if (_url.text.trim().isNotEmpty) 'url': _url.text.trim(),
        if (_secret.text.trim().isNotEmpty)
          'signing_secret': _secret.text.trim(),
      };

  /// A save sends only what changed, so it never resets choices another
  /// administrator saved meanwhile. The server requires `enabled`.
  Map<String, dynamic> get _changes => {
        for (final entry in _values.entries)
          if (entry.key == 'enabled' ||
              jsonEncode(entry.value) != jsonEncode(_savedValues[entry.key]))
            entry.key: entry.value,
        ..._entered,
      };
  Object get _draftValues => [_values, _url.text, _secret.text];
  WebhookNotificationsService get _service =>
      WebhookNotificationsService(ref.read(backendClientProvider));

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  @override
  void dispose() {
    _url.dispose();
    _secret.dispose();
    super.dispose();
  }

  void _apply(WebhookNotificationSettings settings) {
    _canReset = false;
    _settings = settings;
    _enabled = settings.enabled;
    _includeAutoApproved = settings.events['request_auto_approved'] == true;
    _events = {
      for (final key in {...discordEventLabels.keys, ...settings.events.keys})
        key: settings.events[key] == true,
    };
    _url.clear();
    _secret.clear();
    _generated = false;
    _useProxy = settings.useProxy;
    _grouping = settings.groupingMinutes;
    _savedValues = _values;
    _draft.markSaved(_draftValues);
  }

  Future<void> _load() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final settings = await _service.get();
      if (!mounted) return;
      setState(() {
        if (_settings == null) {
          _apply(settings);
        } else {
          _settings = settings;
        }
      });
    } catch (e) {
      if (mounted) {
        setState(() {
          _canReset = destinationNeedsReset(e);
          if (_canReset) _settings = null;
          _error = e is DioException && e.response?.statusCode == 404
              ? context.l10n.settingsWebhooksNeedANewerServerUpdateCantinarr
              : context.l10n.settingsCouldNotReadWebhookSettingsAndDeliveryStatus;
        });
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  String? _problem({required bool saving}) {
    final url = _url.text.trim(), secret = _secret.text.trim();
    if (secret.isNotEmpty && !_validSecret(secret)) {
      return context.l10n.settingsEnterAWhsecSecretOf24To64Bytes;
    }
    if (url.isNotEmpty && !_validUrl(url)) {
      return context.l10n.settingsEnterAnHttpOrHttpsUrl;
    }
    if (saving && _enabled && url.isEmpty && _settings?.hasUrl != true) {
      return context.l10n.settingsAddAWebhookUrlBeforeEnablingNotifications;
    }
    return null;
  }

  void _generate() => setState(() {
        _secret.text = generateWebhookSecret();
        _generated = true;
        _testResult = null;
      });

  Future<void> _copySecret() async {
    await Clipboard.setData(ClipboardData(text: _secret.text));
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(
        content: Text(context.l10n
            .settingsMessageValue1Copied(context.l10n.settingsSigningSecret))));
  }

  Future<void> _save({bool remove = false}) async {
    if (_busy) return;
    final problem = remove ? null : _problem(saving: true);
    if (problem != null) {
      setState(() => _error = problem);
      return;
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final settings = remove
          ? await _service.remove(reset: _canReset)
          : await _service.save(_changes);
      if (!mounted) return;
      setState(() {
        _apply(settings);
        _testResult = null;
      });
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(remove
              ? context.l10n.settingsWebhookRemoved
              : context.l10n.settingsSaved)));
    } catch (_) {
      if (mounted) {
        setState(() => _error =
            context.l10n.settingsCouldNotSaveWebhookSettingsCheckTheUrl);
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _test() async {
    if (_busy) return;
    final problem = _problem(saving: false);
    setState(() {
      _error = problem;
      _testResult = null;
    });
    if (problem != null) return;
    setState(() => _busy = true);
    try {
      final result = await _service.test({..._values, ..._entered});
      if (mounted) setState(() => _testResult = result);
    } catch (_) {
      if (mounted) {
        setState(() =>
            _error = context.l10n.settingsCouldNotTestTheWebhookCheckTheUrl);
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) => UnsavedChangesGuard(
        hasChanges: () => _draft.hasChanges(_draftValues),
        isSaving: _busy,
        child: Scaffold(
          appBar: AppBar(title: Text(context.l10n.settingsWebhooks), actions: [
            IconButton(
                tooltip: context.l10n.settingsRefreshDeliveryStatus,
                onPressed: _busy ? null : _load,
                icon: const Icon(Icons.refresh)),
          ]),
          body: Align(
            alignment: Alignment.topCenter,
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 700),
              child: SettingsSaveAction(
                  hasChanges: () =>
                      _settings != null && _draft.hasChanges(_draftValues),
                  feedback: _settings != null && _error != null
                      ? Padding(
                          padding: const EdgeInsets.only(bottom: 12),
                          child: Text(_error!,
                              style: TextStyle(
                                  color: Theme.of(context).colorScheme.error)))
                      : null,
                  button: (focus) => FilledButton(
                        focusNode: focus,
                        onPressed: _busy ? null : () => _save(),
                        child: Text(context.l10n.settingsSave),
                      ),
                  content: (save) =>
                      ListView(padding: const EdgeInsets.all(20), children: [
                        if (_busy) const LinearProgressIndicator(),
                        if (_error != null && _settings == null)
                          Padding(
                              padding: const EdgeInsets.symmetric(vertical: 12),
                              child: Text(_error!,
                                  style: TextStyle(
                                      color: Theme.of(context).colorScheme.error))),
                        if (_canReset)
                          NotificationResetButton(
                              onReset: _busy ? null : () => _save(remove: true)),
                        if (_settings != null) ...[
                          Text(context.l10n.settingsChooseWhichUpdatesAreSentAsJson),
                          const SizedBox(height: 12),
                          Text(context
                              .l10n.settingsEnablingThisSharesMediaTitlesWithTheReceiver),
                          SwitchListTile.adaptive(
                            contentPadding: EdgeInsets.zero,
                            title:
                                Text(context.l10n.settingsSendNotificationsToTheWebhook),
                            value: _enabled,
                            onChanged: _busy
                                ? null
                                : (value) => setState(() => _enabled = value),
                          ),
                          const SizedBox(height: 16),
                          TextField(
                            controller: _url,
                            enabled: !_busy,
                            obscureText: true,
                            autocorrect: false,
                            enableSuggestions: false,
                            onChanged: (_) => setState(() => _testResult = null),
                            decoration: InputDecoration(
                              labelText: _settings!.hasUrl
                                  ? context.l10n.settingsReplaceWebhookUrl
                                  : context.l10n.settingsWebhookUrl,
                              helperText: _settings!.hasUrl
                                  ? context.l10n.settingsAWebhookIsSavedLeaveBlankToKeep
                                  : context.l10n.settingsAnHttpOrHttpsUrlKeptSecret,
                              helperMaxLines: 3,
                              border: const OutlineInputBorder(),
                            ),
                          ),
                          const SizedBox(height: 16),
                          TextField(
                            controller: _secret,
                            enabled: !_busy,
                            obscureText: !_generated,
                            autocorrect: false,
                            enableSuggestions: false,
                            onChanged: (_) => setState(() {
                              _generated = false;
                              _testResult = null;
                            }),
                            decoration: InputDecoration(
                              labelText: _settings!.hasSecret
                                  ? context.l10n.settingsReplaceSigningSecret
                                  : context.l10n.settingsSigningSecret,
                              helperText: _generated
                                  ? context.l10n.settingsCopyThisSecretIntoYourReceiver
                                  : _settings!.hasSecret
                                      ? context
                                          .l10n.settingsASigningSecretIsSavedLeaveBlankToKeep
                                      : context
                                          .l10n.settingsGenerateASecretOrPasteAWhsecSecret,
                              helperMaxLines: 3,
                              border: const OutlineInputBorder(),
                              suffixIcon: _generated
                                  ? IconButton(
                                      tooltip: context.l10n.settingsCopySigningSecret,
                                      onPressed: _copySecret,
                                      icon: const Icon(Icons.copy))
                                  : null,
                            ),
                          ),
                          Align(
                            alignment: Alignment.centerLeft,
                            child: TextButton.icon(
                                onPressed: _busy ? null : _generate,
                                icon: const Icon(Icons.key_outlined),
                                label: Text(context.l10n.settingsGenerate)),
                          ),
                          SwitchListTile.adaptive(
                            contentPadding: EdgeInsets.zero,
                            title: Text(context.l10n.settingsRouteThroughTheOutboundProxy),
                            subtitle: Text(context.l10n
                                .settingsMessageTurnThisOnWhenTheEndpointIsOn(context
                                    .l10n.settingsAServerOnYourOwnNetworkIsAlways)),
                            value: _useProxy,
                            onChanged: _busy
                                ? null
                                : (value) => setState(() => _useProxy = value),
                          ),
                          NotificationEventsTile(
                            storageKey: 'webhook-events',
                            events: _events,
                            includeAutoApproved: _includeAutoApproved,
                            availabilityHint: context
                                .l10n.settingsTvEpisodesAreGroupedOverTheGroupingTime,
                            onChanged: _busy || !_enabled
                                ? null
                                : (event, value) => setState(() {
                                      if (event == 'request_auto_approved') {
                                        _includeAutoApproved = value;
                                      } else {
                                        _events = {..._events, event: value};
                                      }
                                    }),
                          ),
                          NotificationGroupingField(
                            minutes: _grouping,
                            onChanged: _busy
                                ? null
                                : (value) => setState(() => _grouping = value),
                          ),
                          const SizedBox(height: 16),
                          Wrap(spacing: 12, runSpacing: 12, children: [
                            save,
                            OutlinedButton(
                                onPressed: _busy ||
                                        (!_settings!.hasUrl && _url.text.trim().isEmpty)
                                    ? null
                                    : _test,
                                child: Text(context.l10n.settingsSendTestMessage)),
                            if (_settings!.hasUrl)
                              TextButton(
                                  onPressed: _busy ? null : () => _save(remove: true),
                                  child: Text(context.l10n.settingsRemoveWebhook)),
                          ]),
                          const SizedBox(height: 12),
                          Text(context.l10n.settingsWebhookTestSendsANotificationTestEvent),
                          if (_testResult != null)
                            ListTile(
                                contentPadding: EdgeInsets.zero,
                                title: Text(context.l10n.settingsMessageTestValue1(
                                    settingsModelLabel(context, _testResult!.label))),
                                subtitle: Text(_testResult!.detail)),
                          const SizedBox(height: 28),
                          NotificationDeliveries(
                            note: context
                                .l10n.settingsWebhookFailuresDoNotAffectMediaRequests,
                            recent: _settings!.recent,
                            error: _settings!.error,
                          ),
                        ],
                      ])),
            ),
          ),
        ),
      );
}
