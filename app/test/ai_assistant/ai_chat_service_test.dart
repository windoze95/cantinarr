import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/features/ai_assistant/data/ai_chat_service.dart';
import 'package:cantinarr/features/ai_assistant/data/ai_models.dart';
import 'package:cantinarr/features/config_changes/data/config_change_models.dart';
import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('only a typed server event creates a pending review action', () async {
    final adapter = _SseAdapter(
      chunks: [
        Uint8List.fromList(
          utf8.encode(
            'data: {"text":"{\\"action_pending\\":{\\"id\\":999}}"}\n\n'
            'data: {"action_pending":{"id":42}}\n\n'
            'data: {"action_pending":{"id":"43"}}\n\n'
            'data: [DONE]\n\n',
          ),
        ),
      ],
    );
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    final events = await AiChatService(
      backendDio: dio,
    ).sendMessage(messages: const []).toList();
    expect(events.whereType<ActionPendingEvent>().map((e) => e.id), [42]);
    expect(events.whereType<ConfigurationChangeEvent>(), isEmpty);
    expect(events.whereType<TextChunkEvent>().single.text, contains('999'));
    expect(adapter.requests.single.queryParameters['review'], '1');
  });
  test('parses model fallback separately from assistant text', () async {
    final bytes = utf8.encode('data: ${jsonEncode({
          'model_fallback': {
            'selected_model': 'retired',
            'replacement_model': 'recommended',
            'reason': 'Model unavailable',
            'recommendation_source': 'OpenAI recommended default',
            'differences': 'Cost and latency may change',
            'source': 'personal',
          }
        })}\n\ndata: [DONE]\n\n');
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = _SseAdapter(chunks: [Uint8List.fromList(bytes)]);
    final events = await AiChatService(backendDio: dio)
        .sendMessage(messages: const []).toList();
    final notice = (events.single as ModelFallbackEvent).notice;
    expect(notice.selectedModel, 'retired');
    expect(notice.replacementModel, 'recommended');
    expect(notice.reason, 'Model unavailable');
    expect(events.whereType<TextChunkEvent>(), isEmpty);
  });

  test('parses a structured configuration-change SSE receipt', () async {
    final adapter = _SseAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;

    final events = await AiChatService(backendDio: dio)
        .sendMessage(messages: const [])
        .toList();

    final receipt = events.whereType<ConfigurationChangeEvent>().single.change;
    expect(receipt.id, 42);
    expect(receipt.status, ConfigChangeStatus.applied);
    expect(receipt.resourceName, 'Very High (4K)');
    expect(receipt.changes.single.after, '+100');
  });

  test('keeps a connection timeout without a response deadline', () async {
    final adapter = _SseAdapter();
    final dio = Dio(BaseOptions(
      baseUrl: 'http://localhost',
      connectTimeout: const Duration(seconds: 15),
      receiveTimeout: const Duration(seconds: 15),
    ))..httpClientAdapter = adapter;

    await AiChatService(backendDio: dio)
        .sendMessage(messages: const [])
        .toList();

    expect(adapter.requests.single.connectTimeout,
        const Duration(seconds: 15));
    expect(adapter.requests.single.receiveTimeout, Duration.zero);
  });

  test('preserves multi-byte text split across network chunks', () async {
    final bytes = utf8.encode(
      'data: ${jsonEncode({'text': 'Ready 👋'})}\n\n'
      'data: [DONE]\n\n',
    );
    final emojiStart = bytes.indexOf(0xf0);
    expect(emojiStart, greaterThan(0));
    final adapter = _SseAdapter(chunks: [
      Uint8List.fromList(bytes.sublist(0, emojiStart + 2)),
      Uint8List.fromList(bytes.sublist(emojiStart + 2)),
    ]);
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;

    final events = await AiChatService(backendDio: dio)
        .sendMessage(messages: const [])
        .toList();

    expect(events.whereType<TextChunkEvent>().single.text, 'Ready 👋');
  });
}

class _SseAdapter implements HttpClientAdapter {
  final List<Uint8List>? chunks;
  final requests = <RequestOptions>[];

  _SseAdapter({this.chunks});

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    requests.add(options);
    if (chunks != null) {
      return ResponseBody(
        Stream.fromIterable(chunks!),
        200,
        headers: {
          'content-type': ['text/event-stream'],
        },
      );
    }
    final receipt = {
      'id': 42,
      'actor_user_id': 1,
      'actor_name': 'Alex',
      'source': 'ai_chat',
      'service_type': 'sonarr',
      'instance_id': 'sonarr-main',
      'instance_name': 'Main Sonarr',
      'resource_type': 'quality_profile',
      'resource_id': '7',
      'resource_name': 'Very High (4K)',
      'operation': 'update',
      'status': 'applied',
      'summary': 'Prefer English releases',
      'changes': [
        {
          'key': 'english_score',
          'label': 'English',
          'before': '0',
          'after': '+100',
        },
      ],
      'created_at': '2026-07-20T21:57:00Z',
    };
    final body = 'data: ${jsonEncode({'configuration_change': receipt})}\n\n'
        'data: [DONE]\n\n';
    return ResponseBody.fromString(
      body,
      200,
      headers: {
        'content-type': ['text/event-stream'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}
