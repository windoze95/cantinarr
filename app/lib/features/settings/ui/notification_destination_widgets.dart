import 'package:cantinarr/l10n/l10n.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';

import '../data/discord_notifications_service.dart';
import 'settings_labels.dart';

/// The availability windows a server accepts, in minutes.
const notificationGroupingMinutes = [1, 2, 5, 10, 15, 30, 60];

bool destinationNeedsReset(Object error) {
  if (error is! DioException || error.response?.statusCode != 409) return false;
  final body = error.response?.data;
  return body is Map && body['code'] == 'destination_unreadable';
}

class NotificationResetButton extends StatelessWidget {
  const NotificationResetButton({super.key, required this.onReset});

  final VoidCallback? onReset;

  @override
  Widget build(BuildContext context) {
    final label = context.l10n.settingsResetAndDisableDestination;
    return OutlinedButton(
      onPressed: onReset == null
          ? null
          : () async {
              final confirmed = await showDialog<bool>(
                context: context,
                builder: (context) => AlertDialog(
                  title: Text(label),
                  content: Text(context.l10n.settingsResetDestinationWarning),
                  actions: [
                    TextButton(
                      onPressed: () => Navigator.pop(context, false),
                      child: Text(context.l10n.settingsCancel),
                    ),
                    FilledButton(
                      onPressed: () => Navigator.pop(context, true),
                      child: Text(label),
                    ),
                  ],
                ),
              );
              if (confirmed == true && context.mounted) onReset?.call();
            },
      child: Text(label),
    );
  }
}

/// Event categories, shared by every notification destination.
class NotificationEventsTile extends StatelessWidget {
  const NotificationEventsTile({
    super.key,
    required this.storageKey,
    required this.events,
    required this.includeAutoApproved,
    required this.availabilityHint,
    required this.onChanged,
  });

  final String storageKey;
  final Map<String, bool> events;
  final bool includeAutoApproved;
  final String availabilityHint;

  /// Null while the destination is off or busy.
  final void Function(String event, bool value)? onChanged;

  @override
  Widget build(BuildContext context) => ExpansionTile(
        key: PageStorageKey(storageKey),
        tilePadding: EdgeInsets.zero,
        title: Text(context.l10n.settingsEvents),
        subtitle: Text(context.l10n.settingsMessageValue1EventCategoriesSelected(
            ({...events, 'request_auto_approved': includeAutoApproved}
                    .values
                    .where((value) => value)
                    .length)
                .toString())),
        children: [
          for (final event in discordEventLabels.keys)
            SwitchListTile.adaptive(
              contentPadding: EdgeInsets.zero,
              title: Text(event == 'request_auto_approved'
                  ? context.l10n.settingsIncludeAutomaticallyApprovedRequests
                  : settingsDiscordEventLabel(context, event)),
              subtitle:
                  event == 'request_available' ? Text(availabilityHint) : null,
              value: event == 'request_auto_approved'
                  ? includeAutoApproved
                  : events[event] == true,
              onChanged: onChanged == null
                  ? null
                  : (value) => onChanged!(event, value),
            ),
        ],
      );
}

/// How long the first availability arrival waits for others about the same
/// title before it is posted.
class NotificationGroupingField extends StatelessWidget {
  const NotificationGroupingField(
      {super.key, required this.minutes, required this.onChanged});

  final int minutes;
  final ValueChanged<int>? onChanged;

  @override
  Widget build(BuildContext context) => Padding(
        padding: const EdgeInsets.symmetric(vertical: 8),
        child: DropdownButtonFormField<int>(
          key: ValueKey('grouping-$minutes'),
          initialValue: minutes,
          isExpanded: true,
          decoration: InputDecoration(
            labelText: context.l10n.settingsGroupingTime,
            helperText:
                context.l10n.settingsAvailabilityPostsWaitThisLongToGroup,
            helperMaxLines: 3,
            border: const OutlineInputBorder(),
          ),
          items: [
            for (final choice in notificationGroupingMinutes)
              DropdownMenuItem(
                  value: choice,
                  child: Text(context.l10n.settingsGroupingMinutes(choice))),
          ],
          onChanged: onChanged == null
              ? null
              : (value) {
                  if (value != null) onChanged!(value);
                },
        ),
      );
}

/// Recent receipts, newest first. [note] explains the destination's
/// delivery guarantees.
class NotificationDeliveries extends StatelessWidget {
  const NotificationDeliveries(
      {super.key, required this.note, required this.recent, this.error});

  final String note;
  final List<DiscordDelivery> recent;
  final String? error;

  @override
  Widget build(BuildContext context) => Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(context.l10n.settingsRecentDeliveries,
              style: Theme.of(context).textTheme.titleLarge),
          const SizedBox(height: 8),
          Text(note),
          if (error != null)
            Text(error!,
                style: TextStyle(color: Theme.of(context).colorScheme.error)),
          if (recent.isEmpty)
            Padding(
                padding: const EdgeInsets.symmetric(vertical: 16),
                child: Text(context.l10n
                    .settingsNoNotificationsHaveBeenQueuedOnlySelectedEvents)),
          for (final delivery in recent)
            ListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(
                  '${settingsDiscordSubject(context, delivery)} · ${settingsModelLabel(context, delivery.label)}'),
              subtitle: Text(
                  '${delivery.detail}${delivery.updatedAt == null ? '' : '\n${delivery.updatedAt}'}'),
            ),
        ],
      );
}
