import 'package:dio/dio.dart';

import 'discord_notifications_service.dart';

/// Server Telegram settings. The bot token is write-only and reported only as
/// [hasBotToken].
class TelegramNotificationSettings {
  final bool enabled;
  final bool hasBotToken;
  final String chatId;
  final String topicId;
  final bool silent;
  final bool poster;
  final Map<String, bool> events;
  final int groupingMinutes;
  final List<DiscordDelivery> recent;
  final String? error;

  TelegramNotificationSettings.fromJson(Map<String, dynamic> json)
      : enabled = json['enabled'] == true,
        hasBotToken = json['has_bot_token'] == true,
        chatId = json['chat_id'] as String? ?? '',
        topicId = json['topic_id'] as String? ?? '',
        silent = json['silent'] == true,
        poster = json['poster'] == true,
        events = notificationEventMap(json['events']),
        groupingMinutes = json['grouping_minutes'] as int? ?? 1,
        recent = [
          for (final row in (json['recent'] as List? ?? []))
            DiscordDelivery.fromJson(Map<String, dynamic>.from(row as Map)),
        ],
        error = json['error'] as String?;
}

class TelegramNotificationsService {
  TelegramNotificationsService(this._dio);
  final Dio _dio;
  static const path = '/api/admin/telegram-notifications';

  Future<TelegramNotificationSettings> get() async =>
      TelegramNotificationSettings.fromJson(
          (await _dio.get<Map<String, dynamic>>(path)).data!);

  /// Omitted fields keep their saved values; `enabled` is always sent.
  Future<TelegramNotificationSettings> save(
          Map<String, dynamic> changes) async =>
      TelegramNotificationSettings.fromJson(
          (await _dio.put<Map<String, dynamic>>(path, data: changes)).data!);

  Future<TelegramNotificationSettings> remove({bool reset = false}) async {
    if (reset) {
      await _dio.delete<void>(path, queryParameters: {'reset': 'true'});
      return get();
    }
    return TelegramNotificationSettings.fromJson(
        (await _dio.delete<Map<String, dynamic>>(path)).data!);
  }

  Future<DiscordDelivery> test(Map<String, dynamic> values) async =>
      DiscordDelivery.fromJson(
          (await _dio.post<Map<String, dynamic>>('$path/test', data: values))
              .data!);
}
