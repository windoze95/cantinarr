import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/theme/app_theme.dart';
import 'package:cantinarr/core/widgets/unsaved_changes_guard.dart';
import 'package:cantinarr/features/settings/ui/telegram_notifications_screen.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

const _token = '123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw';

class _Adapter implements HttpClientAdapter {
  bool fail = false;
  bool notFound = false;
  bool unreadable = false;
  int saves = 0;
  Map<String, dynamic>? saved;
  Map<String, dynamic>? tested;
  int removes = 0;
  Map<String, dynamic> settings = {
    'enabled': false,
    'has_bot_token': true,
    'chat_id': '-1001234567890',
    'topic_id': '',
    'silent': false,
    'poster': false,
    'events': {'request_pending': true},
    'grouping_minutes': 1,
    'recent': <dynamic>[],
  };

  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    if (fail) return ResponseBody.fromString(_token, 503);
    if (notFound) return ResponseBody.fromString('', 404);
    if (unreadable && options.method == 'GET') {
      return ResponseBody.fromString('{"code":"destination_unreadable"}', 409,
          headers: {Headers.contentTypeHeader: [Headers.jsonContentType]});
    }
    Map<String, dynamic> body = {};
    if (requestStream != null) {
      final bytes = await requestStream.expand((c) => c).toList();
      if (bytes.isNotEmpty) body = jsonDecode(utf8.decode(bytes));
    }
    if (options.method == 'PUT') {
      saves++;
      saved = body;
      settings = {
        ...settings,
        for (final entry in body.entries)
          if (entry.key != 'bot_token') entry.key: entry.value,
        'has_bot_token':
            settings['has_bot_token'] == true || body.containsKey('bot_token'),
      };
    }
    if (options.method == 'DELETE') {
      removes++;
      settings = {...settings, 'enabled': false, 'has_bot_token': false};
      if (options.queryParameters['reset'] == 'true') {
        unreadable = false;
        return ResponseBody.fromString('', 204);
      }
    }
    if (options.method == 'POST') {
      tested = body;
      return _json({'status': 'sent', 'detail': 'Delivered to Telegram.'});
    }
    return _json(settings);
  }

  ResponseBody _json(Map<String, dynamic> data) =>
      ResponseBody.fromString(jsonEncode(data), 200, headers: {
        Headers.contentTypeHeader: [Headers.jsonContentType]
      });

  @override
  void close({bool force = false}) {}
}

Future<void> _pump(WidgetTester tester, _Adapter adapter) async {
  final dio = Dio(BaseOptions(baseUrl: 'https://cantinarr.test'))
    ..httpClientAdapter = adapter;
  await tester.pumpWidget(ProviderScope(
    overrides: [backendClientProvider.overrideWithValue(dio)],
    child: MaterialApp(
        theme: AppTheme.dark, home: const TelegramNotificationsScreen()),
  ));
  await tester.pumpAndSettle();
}

final _tokenField =
    find.byWidgetPredicate((widget) => widget is TextField && widget.obscureText);
Finder _field(String label) => find.byWidgetPredicate(
    (widget) => widget is TextField && widget.decoration?.labelText == label);

Future<void> _show(WidgetTester tester, Finder finder) async {
  tester.state<ScrollableState>(find.byType(Scrollable).first).position.jumpTo(0);
  await tester.pumpAndSettle();
  await tester.scrollUntilVisible(finder, 160, scrollable: find.byType(Scrollable).first);
  await Scrollable.ensureVisible(tester.element(finder), alignment: 0.4);
  await tester.pumpAndSettle();
}

/// Taps the copy a person can reach: Save stays pinned while there are edits.
/// The previous save's snack bar is dismissed first, as it covers the footer.
Future<void> _tap(WidgetTester tester, String title) async {
  await tester.pump(const Duration(seconds: 5));
  await tester.pumpAndSettle();
  var finder = find.text(title).hitTestable();
  if (finder.evaluate().isEmpty) {
    await _show(tester, find.text(title));
    finder = find.text(title).hitTestable();
  }
  await tester.tap(finder.first);
  await tester.pumpAndSettle();
}

bool _changed(WidgetTester tester) => tester
    .widget<UnsavedChangesGuard>(find.byType(UnsavedChangesGuard))
    .hasChanges();

void main() {
  testWidgets('first enable saves availability only in one request',
      (tester) async {
    final adapter = _Adapter()
      ..settings['has_bot_token'] = false
      ..settings['chat_id'] = '';
    await _pump(tester, adapter);
    await _show(tester, _tokenField);
    await tester.enterText(_tokenField, _token);
    await tester.enterText(_field('Chat ID'), '@cantinarr_alerts');
    await _tap(tester, 'Send notifications to Telegram');
    await _tap(tester, 'Events');
    await _tap(tester, 'Request awaiting approval');
    await _tap(tester, 'Requested content available');
    expect(adapter.saves, 0);
    await _tap(tester, 'Save');
    expect(adapter.saves, 1);
    expect(adapter.saved!['enabled'], isTrue);
    expect(adapter.saved!['bot_token'], _token);
    final events = adapter.saved!['events'] as Map;
    expect(events.keys.where((key) => events[key] == true),
        ['request_available']);
  });

  testWidgets('unreadable settings can be reset only after confirmation',
      (tester) async {
    final adapter = _Adapter()..unreadable = true;
    await _pump(tester, adapter);
    const reset = 'Reset and disable';
    await _tap(tester, reset);
    await _tap(tester, 'Cancel');
    expect(adapter.removes, 0);
    await _tap(tester, reset);
    await tester.tap(find.widgetWithText(FilledButton, reset));
    await tester.pumpAndSettle();
    expect(adapter.removes, 1);
    expect(find.text(reset), findsNothing);
    await _show(tester, _tokenField);
    expect(tester.widget<TextField>(_tokenField).decoration!.labelText,
        'Bot token');
  });

  testWidgets('loads saved settings and keeps the bot token write-only',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    expect(find.textContaining('no personal mentions'), findsOneWidget);
    expect(find.textContaining('everyone who can read the chat'),
        findsOneWidget);
    final token = tester.widget<TextField>(_tokenField);
    expect(token.obscureText, isTrue);
    expect(token.controller!.text, isEmpty);
    expect(token.decoration!.labelText, 'Replace bot token');
    expect(find.text('A bot token is saved. Leave blank to keep it.'),
        findsOneWidget);
    expect(tester.widget<TextField>(_field('Chat ID')).controller!.text,
        '-1001234567890');
    expect(_changed(tester), isFalse);
  });

  testWidgets('saving sends only changed fields', (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _tap(tester, 'Send notifications to Telegram');
    await _tap(tester, 'Save');
    expect(adapter.saved, {'enabled': true});
    expect(_changed(tester), isFalse);
    await _show(tester, _field('Topic ID'));
    await tester.enterText(_field('Topic ID'), '42');
    await _tap(tester, 'Send silently');
    await _show(tester, _tokenField);
    await tester.enterText(_tokenField, _token);
    await _tap(tester, 'Save');
    expect(adapter.saved,
        {'enabled': true, 'topic_id': '42', 'silent': true, 'bot_token': _token});
    await _show(tester, _tokenField);
    expect(tester.widget<TextField>(_tokenField).controller!.text, isEmpty);
    expect(find.text(_token), findsNothing);
  });

  testWidgets('validation messages explain what to fix', (tester) async {
    final adapter = _Adapter()..settings['has_bot_token'] = false;
    await _pump(tester, adapter);
    await _tap(tester, 'Send notifications to Telegram');
    await _tap(tester, 'Save');
    expect(find.text('Add a bot token and chat ID before enabling notifications.'),
        findsOneWidget);
    await _show(tester, _tokenField);
    await tester.enterText(_tokenField, _token);
    await tester.enterText(_field('Chat ID'), 'my group');
    await _tap(tester, 'Save');
    expect(find.text('Enter a numeric chat ID or a public @channelname.'),
        findsOneWidget);
    await _show(tester, _field('Chat ID'));
    await tester.enterText(_field('Chat ID'), '@cantinarr_alerts');
    await tester.enterText(_field('Topic ID'), 'general');
    await _tap(tester, 'Save');
    expect(find.text('Enter a numeric topic ID, or leave it blank.'),
        findsOneWidget);
    expect(adapter.saved, isNull);
    await _show(tester, _field('Topic ID'));
    await tester.enterText(_field('Topic ID'), '');
    adapter.fail = true;
    await _tap(tester, 'Save');
    expect(
        tester
            .widget<Text>(find.textContaining('Could not save Telegram settings.'))
            .data,
        isNot(contains(_token)));
  });

  testWidgets('test uses the unsaved values without saving them',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _show(tester, _tokenField);
    await tester.enterText(_tokenField, _token);
    await tester.enterText(_field('Chat ID'), '@cantinarr_alerts');
    await _tap(tester, 'Send test message');
    expect(adapter.tested!['bot_token'], _token);
    expect(adapter.tested!['chat_id'], '@cantinarr_alerts');
    expect(adapter.tested!['events'], isNotEmpty);
    expect(adapter.saved, isNull);
    expect(find.text('Test: Delivered'), findsOneWidget);
    expect(_changed(tester), isTrue);
  });

  testWidgets('grouping time is chosen from the supported windows',
      (tester) async {
    final adapter = _Adapter()..settings['enabled'] = true;
    await _pump(tester, adapter);
    await _show(tester, find.text('1 minute'));
    await tester.tap(find.text('1 minute'));
    await tester.pumpAndSettle();
    for (final label in ['2 minutes', '5 minutes', '15 minutes', '30 minutes', '60 minutes']) {
      expect(find.text(label), findsWidgets);
    }
    await tester.tap(find.text('10 minutes').last);
    await tester.pumpAndSettle();
    await _tap(tester, 'Save');
    expect(adapter.saved, {'enabled': true, 'grouping_minutes': 10});
  });

  testWidgets('remove forgets the bot token', (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _tap(tester, 'Remove bot token');
    expect(adapter.removes, 1);
    await _show(tester, _tokenField);
    expect(tester.widget<TextField>(_tokenField).decoration!.labelText,
        'Bot token');
  });

  testWidgets('phone layout lists recent deliveries', (tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final adapter = _Adapter()
      ..settings['recent'] = [
        {
          'request_id': 42,
          'event': 'request_pending',
          'status': 'failed',
          'detail': 'Telegram refused the message (Bad Request: chat not found).',
          'updated_at': 1800000000
        }
      ];
    await _pump(tester, adapter);
    await _show(tester, find.text('Request awaiting approval · Failed'));
    expect(find.textContaining('chat not found'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('Save stays reachable while the form is scrolled to an edit',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _show(tester, _field('Chat ID'));
    await tester.enterText(_field('Chat ID'), '@cantinarr_alerts');
    tester.state<ScrollableState>(find.byType(Scrollable).first).position.jumpTo(0);
    await tester.pumpAndSettle();
    final save = find.text('Save').hitTestable();
    expect(save, findsOneWidget);
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(adapter.saved, {'enabled': false, 'chat_id': '@cantinarr_alerts'});
  });

  testWidgets('an older server is named', (tester) async {
    await _pump(tester, _Adapter()..notFound = true);
    expect(find.textContaining('need a newer server'), findsOneWidget);
    expect(find.text('Reset and disable'), findsNothing);
  });
}
