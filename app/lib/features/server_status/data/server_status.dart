import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/network/backend_client.dart';

/// How one service, or everything together, is doing. A newer server's
/// unfamiliar word reads as [unknown], never as working.
enum ServerHealth {
  up,
  checking,
  maintenance,
  partial,
  down,
  unknown;

  static ServerHealth parse(Object? raw) => values.firstWhere(
        (health) => health.name == raw,
        orElse: () => unknown,
      );
}

class ServerStatusService {
  final String name;
  final ServerHealth health;

  const ServerStatusService({required this.name, required this.health});
}

/// Something the owner posted about the server on the status page.
/// [content] may hold Markdown.
class ServerIncident {
  final int id;
  final String title;
  final String content;
  final String style;
  final DateTime? createdAt;
  final DateTime? updatedAt;

  const ServerIncident({
    required this.id,
    required this.title,
    this.content = '',
    this.style = 'info',
    this.createdAt,
    this.updatedAt,
  });

  /// Identifies this exact text, so an edited incident shows again after
  /// an earlier version was dismissed.
  String get noticeKey =>
      '$id|${(updatedAt ?? createdAt)?.toUtc().toIso8601String() ?? ''}';
}

class ServerMaintenance {
  final String title;
  final String description;
  final DateTime? endsAt;

  const ServerMaintenance({
    required this.title,
    this.description = '',
    this.endsAt,
  });
}

/// What the connected Uptime Kuma status page says right now.
class ServerStatus {
  final bool configured;
  final ServerHealth health;
  final List<ServerStatusService> services;
  final List<ServerIncident> incidents;
  final List<ServerMaintenance> maintenance;

  const ServerStatus({
    this.configured = true,
    this.health = ServerHealth.unknown,
    this.services = const [],
    this.incidents = const [],
    this.maintenance = const [],
  });

  List<ServerStatusService> get downServices => services
      .where((service) => service.health == ServerHealth.down)
      .toList(growable: false);

  factory ServerStatus.fromJson(Map<String, dynamic> json) => ServerStatus(
        configured: json['configured'] == true,
        health: ServerHealth.parse(json['state']),
        services: [
          for (final item in _maps(json['services']))
            ServerStatusService(
              name: item['name'] as String? ?? '',
              health: ServerHealth.parse(item['state']),
            ),
        ],
        incidents: [
          for (final item in _maps(json['incidents']))
            ServerIncident(
              id: (item['id'] as num?)?.toInt() ?? 0,
              title: item['title'] as String? ?? '',
              content: item['content'] as String? ?? '',
              style: item['style'] as String? ?? 'info',
              createdAt: _time(item['created_at']),
              updatedAt: _time(item['updated_at']),
            ),
        ],
        maintenance: [
          for (final item in _maps(json['maintenance']))
            ServerMaintenance(
              title: item['title'] as String? ?? '',
              description: item['description'] as String? ?? '',
              endsAt: _time(item['ends_at']),
            ),
        ],
      );

  static Iterable<Map<String, dynamic>> _maps(Object? raw) =>
      (raw as List? ?? const []).whereType<Map<String, dynamic>>();

  static DateTime? _time(Object? raw) =>
      raw is String ? DateTime.tryParse(raw)?.toLocal() : null;
}

class ServerStatusApi {
  final Dio _dio;

  ServerStatusApi({required Dio backendDio}) : _dio = backendDio;

  Future<ServerStatus> fetch() async {
    final response = await _dio.get('/api/server-status');
    return ServerStatus.fromJson(response.data as Map<String, dynamic>);
  }
}

final serverStatusApiProvider = Provider<ServerStatusApi>(
  (ref) => ServerStatusApi(backendDio: ref.watch(backendClientProvider)),
);
