import 'dart:convert';

import 'settings_labels.dart';
import 'package:cantinarr/l10n/l10n.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/network/backend_client.dart';
import '../../../core/widgets/unsaved_changes_guard.dart';
import '../../../core/widgets/settings_save_action.dart';
import '../data/discord_notifications_service.dart';
import '../data/telegram_notifications_service.dart';
import 'notification_destination_widgets.dart';

/// A numeric chat ID (groups and channels are negative) or a public channel.
final _chatId = RegExp(r'^(-?[0-9]+|@[A-Za-z][A-Za-z0-9_]{4,31})$');

class TelegramNotificationsScreen extends ConsumerStatefulWidget {
  const TelegramNotificationsScreen({super.key});

  @override
  ConsumerState<TelegramNotificationsScreen> createState() =>
      _TelegramNotificationsScreenState();
}

class _TelegramNotificationsScreenState
    extends ConsumerState<TelegramNotificationsScreen> {
  final _token = TextEditingController();
  final _chat = TextEditingController();
  final _topic = TextEditingController();
  Map<String, bool> _events = {};
  bool _enabled = false;
  bool _includeAutoApproved = false;
  bool _silent = false;
  bool _poster = false;
  int _grouping = 1;
  final _draft = SettingsDraft();
  Map<String, dynamic> _savedValues = {};
  TelegramNotificationSettings? _settings;
  DiscordDelivery? _testResult;
  bool _busy = false;
  bool _canReset = false;
  String? _error;

  /// Every visible choice. The bot token is write-only and sent only when
  /// entered.
  Map<String, dynamic> get _values => {
        'enabled': _enabled,
        'chat_id': _chat.text.trim(),
        'topic_id': _topic.text.trim(),
        'silent': _silent,
        'poster': _poster,
        'events': {..._events, 'request_auto_approved': _includeAutoApproved},
        'grouping_minutes': _grouping,
      };
  String get _entered => _token.text.trim();

  /// A save sends only what changed, so it never resets choices another
  /// administrator saved meanwhile. The server requires `enabled`.
  Map<String, dynamic> get _changes => {
        for (final entry in _values.entries)
          if (entry.key == 'enabled' ||
              jsonEncode(entry.value) != jsonEncode(_savedValues[entry.key]))
            entry.key: entry.value,
        if (_entered.isNotEmpty) 'bot_token': _entered,
      };
  Object get _draftValues => [_values, _token.text];
  TelegramNotificationsService get _service =>
      TelegramNotificationsService(ref.read(backendClientProvider));

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  @override
  void dispose() {
    for (final controller in [_token, _chat, _topic]) {
      controller.dispose();
    }
    super.dispose();
  }

  void _apply(TelegramNotificationSettings settings) {
    _canReset = false;
    _settings = settings;
    _enabled = settings.enabled;
    _includeAutoApproved = settings.events['request_auto_approved'] == true;
    _events = {
      for (final key in {...discordEventLabels.keys, ...settings.events.keys})
        key: settings.events[key] == true,
    };
    _token.clear();
    _chat.text = settings.chatId;
    _topic.text = settings.topicId;
    _silent = settings.silent;
    _poster = settings.poster;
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
              ? context.l10n
                  .settingsTelegramNotificationsNeedANewerServerUpdateCantinarr
              : context.l10n.settingsCouldNotReadTelegramSettingsAndDeliveryStatus;
        });
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  String? _problem({required bool saving}) {
    final chat = _chat.text.trim();
    if (saving &&
        _enabled &&
        (chat.isEmpty || (_entered.isEmpty && _settings?.hasBotToken != true))) {
      return context.l10n.settingsAddABotTokenAndChatIdBeforeEnabling;
    }
    if (chat.isNotEmpty && !_chatId.hasMatch(chat)) {
      return context.l10n.settingsEnterANumericChatIdOrAPublicChannelName;
    }
    if (!RegExp(r'^[0-9]*$').hasMatch(_topic.text.trim())) {
      return context.l10n.settingsEnterANumericTopicIdOrLeaveItBlank;
    }
    return null;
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
              ? context.l10n.settingsBotTokenRemoved
              : context.l10n.settingsSaved)));
    } catch (_) {
      if (mounted) {
        setState(() => _error =
            context.l10n.settingsCouldNotSaveTelegramSettingsCheckTheBotToken);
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
      final result = await _service.test(
          {..._values, if (_entered.isNotEmpty) 'bot_token': _entered});
      if (mounted) setState(() => _testResult = result);
    } catch (_) {
      if (mounted) {
        setState(() => _error = context.l10n.settingsCouldNotSendTheTelegramTest);
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Widget _field(TextEditingController controller, String label, String hint) =>
      Padding(
        padding: const EdgeInsets.symmetric(vertical: 8),
        child: TextField(
          key: PageStorageKey('telegram-field-$label'),
          controller: controller,
          enabled: !_busy,
          autocorrect: false,
          onChanged: (_) => setState(() => _testResult = null),
          decoration: InputDecoration(
              labelText: label,
              helperText: hint,
              helperMaxLines: 3,
              border: const OutlineInputBorder()),
        ),
      );

  @override
  Widget build(BuildContext context) => UnsavedChangesGuard(
        hasChanges: () => _draft.hasChanges(_draftValues),
        isSaving: _busy,
        child: Scaffold(
          appBar: AppBar(
              title: Text(context.l10n.settingsTelegramNotifications),
              actions: [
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
                          Text(context
                              .l10n.settingsChooseWhichUpdatesAppearInYourTelegramChat),
                          const SizedBox(height: 12),
                          Text(context
                              .l10n.settingsEnablingThisSharesMediaTitlesWithTelegram),
                          SwitchListTile.adaptive(
                            contentPadding: EdgeInsets.zero,
                            title:
                                Text(context.l10n.settingsSendNotificationsToTelegram),
                            value: _enabled,
                            onChanged: _busy
                                ? null
                                : (value) => setState(() => _enabled = value),
                          ),
                          const SizedBox(height: 12),
                          Text(context.l10n.settingsCreateABotWithBotFather),
                          const SizedBox(height: 16),
                          TextField(
                            controller: _token,
                            enabled: !_busy,
                            obscureText: true,
                            autocorrect: false,
                            enableSuggestions: false,
                            onChanged: (_) => setState(() => _testResult = null),
                            decoration: InputDecoration(
                              labelText: _settings!.hasBotToken
                                  ? context.l10n.settingsReplaceBotToken
                                  : context.l10n.settingsBotToken,
                              helperText: _settings!.hasBotToken
                                  ? context.l10n.settingsABotTokenIsSavedLeaveBlankToKeep
                                  : context.l10n.settingsPasteTheTokenFromBotFather,
                              helperMaxLines: 2,
                              border: const OutlineInputBorder(),
                            ),
                          ),
                          const SizedBox(height: 8),
                          _field(_chat, context.l10n.settingsChatId,
                              context.l10n.settingsAGroupOrChannelIdOrAPublicChannelName),
                          _field(_topic, context.l10n.settingsTopicId,
                              context.l10n.settingsOptionalPostToOneTopicOfAForumGroup),
                          NotificationEventsTile(
                            storageKey: 'telegram-events',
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
                          SwitchListTile.adaptive(
                            contentPadding: EdgeInsets.zero,
                            title: Text(context.l10n.settingsSendSilently),
                            subtitle: Text(context
                                .l10n.settingsChatMembersGetTheMessageWithoutASound),
                            value: _silent,
                            onChanged: _busy
                                ? null
                                : (value) => setState(() => _silent = value),
                          ),
                          SwitchListTile.adaptive(
                            contentPadding: EdgeInsets.zero,
                            title: Text(context.l10n.settingsIncludePosters),
                            subtitle: Text(
                                context.l10n.settingsSendMovieAndTvArtworkAsAPhoto),
                            value: _poster,
                            onChanged: _busy
                                ? null
                                : (value) => setState(() => _poster = value),
                          ),
                          const SizedBox(height: 16),
                          Wrap(spacing: 12, runSpacing: 12, children: [
                            save,
                            OutlinedButton(
                                onPressed: _busy ||
                                        (!_settings!.hasBotToken && _entered.isEmpty)
                                    ? null
                                    : _test,
                                child: Text(context.l10n.settingsSendTestMessage)),
                            if (_settings!.hasBotToken)
                              TextButton(
                                  onPressed: _busy ? null : () => _save(remove: true),
                                  child: Text(context.l10n.settingsRemoveBotToken)),
                          ]),
                          const SizedBox(height: 12),
                          Text(context.l10n.settingsTelegramTestSendsASampleMessage),
                          if (_testResult != null)
                            ListTile(
                                contentPadding: EdgeInsets.zero,
                                title: Text(context.l10n.settingsMessageTestValue1(
                                    settingsModelLabel(context, _testResult!.label))),
                                subtitle: Text(_testResult!.detail)),
                          const SizedBox(height: 28),
                          NotificationDeliveries(
                            note: context
                                .l10n.settingsTelegramFailuresDoNotAffectMediaRequests,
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
