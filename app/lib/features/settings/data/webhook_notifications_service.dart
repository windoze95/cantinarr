import 'dart:convert';
import 'dart:math';

import 'package:dio/dio.dart';

import 'discord_notifications_service.dart';

/// Server webhook settings. The URL and signing secret are write-only and
/// reported only as [hasUrl] and [hasSecret].
class WebhookNotificationSettings {
  final bool enabled;
  final bool hasUrl;
  final bool hasSecret;
  final bool useProxy;
  final Map<String, bool> events;
  final int groupingMinutes;
  final List<DiscordDelivery> recent;
  final String? error;

  WebhookNotificationSettings.fromJson(Map<String, dynamic> json)
      : enabled = json['enabled'] == true,
        hasUrl = json['has_url'] == true,
        hasSecret = json['has_secret'] == true,
        useProxy = json['use_proxy'] == true,
        events = notificationEventMap(json['events']),
        groupingMinutes = json['grouping_minutes'] as int? ?? 1,
        recent = [
          for (final row in (json['recent'] as List? ?? []))
            DiscordDelivery.fromJson(Map<String, dynamic>.from(row as Map)),
        ],
        error = json['error'] as String?;
}

/// A Standard Webhooks signing secret: `whsec_` and the base64 of 32 bytes
/// from the platform's secure generator. It is made on this device and sent
/// to the server once; the server never returns it.
String generateWebhookSecret([Random? random]) {
  final source = random ?? Random.secure();
  return 'whsec_${base64.encode([for (var i = 0; i < 32; i++) source.nextInt(256)])}';
}

class WebhookNotificationsService {
  WebhookNotificationsService(this._dio);
  final Dio _dio;
  static const path = '/api/admin/webhook-notifications';

  Future<WebhookNotificationSettings> get() async =>
      WebhookNotificationSettings.fromJson(
          (await _dio.get<Map<String, dynamic>>(path)).data!);

  /// Omitted fields keep their saved values; `enabled` is always sent.
  Future<WebhookNotificationSettings> save(
          Map<String, dynamic> changes) async =>
      WebhookNotificationSettings.fromJson(
          (await _dio.put<Map<String, dynamic>>(path, data: changes)).data!);

  Future<WebhookNotificationSettings> remove({bool reset = false}) async {
    if (reset) {
      await _dio.delete<void>(path, queryParameters: {'reset': 'true'});
      return get();
    }
    return WebhookNotificationSettings.fromJson(
        (await _dio.delete<Map<String, dynamic>>(path)).data!);
  }

  Future<DiscordDelivery> test(Map<String, dynamic> values) async =>
      DiscordDelivery.fromJson(
          (await _dio.post<Map<String, dynamic>>('$path/test', data: values))
              .data!);
}
