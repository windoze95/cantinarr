import 'dart:convert';
import 'dart:math';

import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/theme/app_theme.dart';
import 'package:cantinarr/core/widgets/unsaved_changes_guard.dart';
import 'package:cantinarr/features/settings/data/webhook_notifications_service.dart';
import 'package:cantinarr/features/settings/ui/webhook_notifications_screen.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

const _url = 'https://example.com/hook?token=secret_hook_token';

class _Adapter implements HttpClientAdapter {
  bool fail = false;
  bool notFound = false;
  bool unreadable = false;
  Map<String, dynamic>? saved;
  Map<String, dynamic>? tested;
  int removes = 0;
  Map<String, dynamic> settings = {
    'enabled': true,
    'has_url': true,
    'has_secret': true,
    'use_proxy': false,
    'events': {'request_pending': true},
    'grouping_minutes': 1,
    'recent': <dynamic>[],
  };

  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    if (fail) return ResponseBody.fromString('secret_hook_token', 503);
    if (notFound) return ResponseBody.fromString('', 404);
    if (unreadable) {
      return ResponseBody.fromString('{"code":"destination_unreadable"}', 409,
          headers: {Headers.contentTypeHeader: [Headers.jsonContentType]});
    }
    Map<String, dynamic> body = {};
    if (requestStream != null) {
      final bytes = await requestStream.expand((c) => c).toList();
      if (bytes.isNotEmpty) body = jsonDecode(utf8.decode(bytes));
    }
    if (options.method == 'PUT') {
      saved = body;
      settings = {
        ...settings,
        for (final entry in body.entries)
          if (entry.key != 'url' && entry.key != 'signing_secret')
            entry.key: entry.value,
        'has_url': settings['has_url'] == true || body.containsKey('url'),
        'has_secret':
            settings['has_secret'] == true || body.containsKey('signing_secret'),
      };
    }
    if (options.method == 'DELETE') {
      removes++;
      settings = {
        ...settings,
        'enabled': false,
        'has_url': false,
        'has_secret': false
      };
    }
    if (options.method == 'POST') {
      tested = body;
      return _json({'status': 'sent', 'detail': 'Delivered to the webhook.'});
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
        theme: AppTheme.dark, home: const WebhookNotificationsScreen()),
  ));
  await tester.pumpAndSettle();
}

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
  test('generated secrets follow Standard Webhooks', () {
    final secrets = {for (var i = 0; i < 20; i++) generateWebhookSecret()};
    expect(secrets, hasLength(20));
    for (final secret in secrets) {
      expect(secret, startsWith('whsec_'));
      expect(base64.decode(secret.substring(6)), hasLength(32));
    }
    expect(generateWebhookSecret(Random(1)), generateWebhookSecret(Random(1)));
  });

  testWidgets('loads saved settings without revealing the URL or secret',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    expect(find.textContaining('external IDs'), findsOneWidget);
    for (final label in ['Replace webhook URL', 'Replace signing secret']) {
      final field = tester.widget<TextField>(_field(label));
      expect(field.obscureText, isTrue);
      expect(field.controller!.text, isEmpty);
    }
    expect(find.text('A signing secret is saved. Leave blank to keep it.'),
        findsOneWidget);
    expect(_changed(tester), isFalse);
  });

  testWidgets('generate makes a secret to copy and saves it once',
      (tester) async {
    final copied = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform, (call) async {
      if (call.method == 'Clipboard.setData') {
        copied.add((call.arguments as Map)['text'] as String);
      }
      return null;
    });
    addTearDown(() => tester.binding.defaultBinaryMessenger
        .setMockMethodCallHandler(SystemChannels.platform, null));
    final adapter = _Adapter()..settings['has_secret'] = false;
    await _pump(tester, adapter);
    expect(find.textContaining('cannot verify'), findsOneWidget);
    await _tap(tester, 'Generate');
    final field = tester.widget<TextField>(_field('Signing secret'));
    final secret = field.controller!.text;
    expect(field.obscureText, isFalse);
    expect(secret, startsWith('whsec_'));
    expect(base64.decode(secret.substring(6)), hasLength(32));
    expect(find.textContaining('Copy this secret into your receiver'),
        findsOneWidget);
    await tester.tap(find.byTooltip('Copy signing secret'));
    await tester.pumpAndSettle();
    expect(copied, [secret]);
    await _tap(tester, 'Save');
    expect(adapter.saved, {'enabled': true, 'signing_secret': secret});
    await _show(tester, _field('Replace signing secret'));
    expect(
        tester
            .widget<TextField>(_field('Replace signing secret'))
            .controller!
            .text,
        isEmpty);
    expect(find.text(secret), findsNothing);
  });

  testWidgets('saving sends only changed fields and validates the format',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _show(tester, _field('Replace signing secret'));
    await tester.enterText(_field('Replace signing secret'), 'not-a-secret');
    await _tap(tester, 'Save');
    expect(find.text('Enter a whsec_ secret of 24 to 64 bytes, or generate one.'),
        findsOneWidget);
    await _show(tester, _field('Replace signing secret'));
    await tester.enterText(_field('Replace signing secret'), '');
    await _show(tester, _field('Replace webhook URL'));
    await tester.enterText(_field('Replace webhook URL'), 'example.com/hook');
    await _tap(tester, 'Save');
    expect(find.text('Enter an http or https URL.'), findsOneWidget);
    expect(adapter.saved, isNull);
    await _show(tester, _field('Replace webhook URL'));
    await tester.enterText(_field('Replace webhook URL'), _url);
    await _tap(tester, 'Route through the outbound proxy');
    await _tap(tester, 'Save');
    expect(adapter.saved, {'enabled': true, 'url': _url, 'use_proxy': true});
    expect(find.textContaining('secret_hook_token'), findsNothing);
    expect(_changed(tester), isFalse);
  });

  testWidgets('test uses the unsaved values without saving them',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _show(tester, _field('Replace webhook URL'));
    await tester.enterText(_field('Replace webhook URL'), _url);
    await _tap(tester, 'Send test message');
    expect(adapter.tested!['url'], _url);
    expect(adapter.tested!['use_proxy'], isFalse);
    expect(adapter.saved, isNull);
    expect(find.text('Test: Delivered'), findsOneWidget);
    expect(_changed(tester), isTrue);
  });

  testWidgets('failures and removal never show the URL', (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _show(tester, _field('Replace webhook URL'));
    await tester.enterText(_field('Replace webhook URL'), _url);
    adapter.fail = true;
    await _tap(tester, 'Save');
    expect(
        tester
            .widget<Text>(find.textContaining('Could not save webhook settings.'))
            .data,
        isNot(contains('secret_hook_token')));
    await _show(tester, _field('Replace webhook URL'));
    expect(
        tester.widget<TextField>(_field('Replace webhook URL')).controller!.text,
        _url);
    adapter.fail = false;
    await _tap(tester, 'Remove webhook');
    expect(adapter.removes, 1);
    await _show(tester, _field('Webhook URL'));
  });

  testWidgets('phone layout fits a generated secret and recent deliveries',
      (tester) async {
    tester.view.physicalSize = const Size(320, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final adapter = _Adapter()
      ..settings['has_secret'] = false
      ..settings['recent'] = [
        {
          'event': 'request_available',
          'status': 'pending',
          'detail': 'The webhook answered HTTP 503. It will be tried again.',
          'updated_at': 1800000000
        }
      ];
    await _pump(tester, adapter);
    await _tap(tester, 'Generate');
    await _show(tester, find.byTooltip('Copy signing secret'));
    await _show(tester, find.text('Requested content available · Waiting to send'));
    expect(find.textContaining('HTTP 503'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('Save stays reachable while the form is scrolled to an edit',
      (tester) async {
    final adapter = _Adapter();
    await _pump(tester, adapter);
    await _show(tester, _field('Replace webhook URL'));
    await tester.enterText(_field('Replace webhook URL'), _url);
    tester.state<ScrollableState>(find.byType(Scrollable).first).position.jumpTo(0);
    await tester.pumpAndSettle();
    final save = find.text('Save').hitTestable();
    expect(save, findsOneWidget);
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(adapter.saved, {'enabled': true, 'url': _url});
  });

  testWidgets('an older server is named', (tester) async {
    await _pump(tester, _Adapter()..notFound = true);
    expect(find.textContaining('need a newer server'), findsOneWidget);
    expect(find.text('Reset and disable'), findsNothing);
  });

  testWidgets('unreadable webhook settings offer recovery', (tester) async {
    await _pump(tester, _Adapter()..unreadable = true);
    expect(find.text('Reset and disable'), findsOneWidget);
    expect(find.text('Generate'), findsNothing);
  });
}
