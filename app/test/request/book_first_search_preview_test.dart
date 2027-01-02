import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/features/request/data/book_ownership.dart';
import 'package:cantinarr/features/request/data/request_service.dart'
    hide RequestOptions;
import 'package:cantinarr/features/request/ui/book_format_panel.dart';
import 'package:cantinarr/features/request/ui/request_options_sheet.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

class _Books implements HttpClientAdapter {
  final bool monitored;
  bool free;
  bool pendingOther = false;
  bool priceBoth = false;
  int ebookCost = 0;
  final bool refused;
  _Books({this.monitored = false, this.free = false, this.refused = false});
  final previews = <Map<String, dynamic>>[];
  final submissions = <Map<String, dynamic>>[];
  @override
  Future<ResponseBody> fetch(RequestOptions options, Stream<Uint8List>? body,
      Future<void>? cancel) async {
    Map<String, dynamic> data;
    if (options.path == '/api/requests/preview') {
      final payload = Map<String, dynamic>.from(options.data as Map);
      previews.add(payload);
      data = {
        'fits': true,
        'allowances': [
          {
            'media_type': 'book',
            'book_format': 'ebook',
            if (priceBoth)
              'requested_units': ebookCost
            else if (!free)
              'requested_units': 1
          },
          {
            'media_type': 'book',
            'book_format': 'audiobook',
            if (priceBoth) 'requested_units': 1
          },
        ],
      };
    } else if (options.path == '/api/requests' && options.method == 'POST') {
      submissions.add(Map<String, dynamic>.from(options.data as Map));
      data = {
        'status': 'requested',
        'success': !refused,
        'book_formats': {'ebook': 'requested'}
      };
    } else {
      data = {
        'success': true,
        'status': monitored ? 'requested' : 'unavailable',
        'book_formats': {
          'ebook': monitored ? 'requested' : 'unavailable',
          'audiobook': 'unavailable',
        },
        'delivery': [
          if (pendingOther && options.queryParameters['instance_id'] == 'other')
            {
              'request_id': 30,
              'format': 'ebook',
              'state': 'attention',
              'code': 'book_search_uncertain'
            }
        ],
      };
    }
    return ResponseBody.fromString(jsonEncode(data), 200, headers: {
      'content-type': ['application/json']
    });
  }

  @override
  void close({bool force = false}) {}
}

void main() {
  Future<void> mount(WidgetTester tester, _Books adapter,
      {bool choose = false, bool supported = true}) async {
    final service = RequestService(
        backendDio: Dio(BaseOptions(baseUrl: 'http://localhost'))
          ..httpClientAdapter = adapter);
    await tester.pumpWidget(MaterialApp(
        home: Scaffold(
            body: SingleChildScrollView(
      child: BookFormatPanel(
          foreignId: 'fixture',
          title: 'Fixture',
          instanceId: 'library',
          service: service,
          previewAllowance: true,
          firstSearchSupported: supported,
          chooseRequestLibrary: choose,
          requestLibraries: const [
            LibraryChoice(id: "library", name: "Library A"),
            LibraryChoice(id: "other", name: "Library B")
          ],
          defaultRequestLibraryId: "other",
          ownership: adapter.monitored
              ? const BookOwnership(ebook: FormatOwnership(monitored: true))
              : null),
    ))));
    await tester.pumpAndSettle();
  }

  testWidgets('positive preview is shown before submission and pins cost',
      (tester) async {
    final adapter = _Books();
    await mount(tester, adapter);
    await tester.tap(find.text('Request').first);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));
    expect(adapter.submissions, isEmpty);
    expect(adapter.previews.single['instance_id'], 'library');
    expect(find.text('eBook: 1'), findsOneWidget);
    await tester.tap(find.descendant(
        of: find.byType(AlertDialog), matching: find.text('Request')));
    await tester.pumpAndSettle();
    expect(adapter.submissions.single['book_quota_max'],
        {'ebook': 1, 'audiobook': 0});
    expect(
        adapter.submissions.single.containsKey('book_first_search'), isFalse);
  });

  testWidgets('free interest preview submits without cost prompt',
      (tester) async {
    final adapter = _Books(free: true);
    await mount(tester, adapter);
    await tester.tap(find.text('Request').first);
    await tester.pumpAndSettle();
    expect(find.byType(AlertDialog), findsNothing);
    expect(adapter.submissions.single['book_quota_max'],
        {'ebook': 0, 'audiobook': 0});
  });

  testWidgets('monitored format first search is a distinct explicit action',
      (tester) async {
    final adapter = _Books(monitored: true);
    await mount(tester, adapter);
    await tester.tap(find.byKey(const ValueKey('book-first-search:ebook')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));
    expect(adapter.previews.single['book_first_search'], true);
    expect(adapter.submissions, isEmpty);
    await tester.tap(find.descendant(
        of: find.byType(AlertDialog), matching: find.text('Request')));
    await tester.pumpAndSettle();
    expect(adapter.submissions.single['book_first_search'], true);
    expect(adapter.submissions.single['book_quota_max'],
        {'ebook': 1, 'audiobook': 0});
  });

  testWidgets(
      'explicit search changes library and previews the selected target',
      (tester) async {
    final adapter = _Books(monitored: true);
    await mount(tester, adapter, choose: true);
    await tester.tap(find.byKey(const ValueKey('book-first-search:ebook')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Request').last);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));
    expect(adapter.previews.single['instance_id'], 'other');
    expect(adapter.submissions, isEmpty);
    await tester.tap(find.descendant(
        of: find.byType(AlertDialog), matching: find.text('Request')));
    await tester.pumpAndSettle();
    expect(adapter.submissions.single['instance_id'], 'other');
  });
  testWidgets('general quotas alone do not advertise explicit search',
      (tester) async {
    final adapter = _Books(monitored: true);
    await mount(tester, adapter, supported: false);
    expect(find.byKey(const ValueKey('book-first-search:ebook')), findsNothing);
    expect(adapter.submissions, isEmpty);
  });
  testWidgets(
      'refused explicit search never reports existing monitored state as success',
      (tester) async {
    final adapter = _Books(monitored: true, refused: true);
    await mount(tester, adapter);
    await tester.tap(find.byKey(const ValueKey('book-first-search:ebook')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));
    await tester.tap(find.descendant(
        of: find.byType(AlertDialog), matching: find.text('Request')));
    await tester.pumpAndSettle();
    expect(find.text('The library refused this request.'), findsOneWidget);
    expect(find.text('eBook requested.'), findsNothing);
  });
  testWidgets('legacy mixed quote must be refreshed and refuse higher cost',
      (tester) async {
    final adapter = _Books(monitored: true)..priceBoth = true;
    await mount(tester, adapter, supported: false);
    await tester.tap(find.byKey(const ValueKey('book-request-both')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));
    expect(adapter.previews.single['book_format'], 'both');
    expect(find.textContaining('eBook: 0'), findsOneWidget);
    adapter.ebookCost = 1;
    await tester.tap(find.descendant(
        of: find.byType(AlertDialog), matching: find.text('Request')));
    await tester.pumpAndSettle();
    expect(adapter.previews, hasLength(2));
    expect(adapter.submissions, isEmpty);
  });
  testWidgets('monitored format offers free Request independently of Search',
      (tester) async {
    final adapter = _Books(monitored: true, free: true);
    await mount(tester, adapter);
    expect(
        find.byKey(const ValueKey('book-first-search:ebook')), findsOneWidget);
    final row = find.byKey(const ValueKey('book-format-row:ebook'));
    await tester.tap(row);
    await tester.pumpAndSettle();
    expect(adapter.submissions.single['book_format'], 'ebook');
    expect(
        adapter.submissions.single.containsKey('book_first_search'), isFalse);
  });
  testWidgets('selected other library with uncertain format does not search',
      (tester) async {
    final adapter = _Books(monitored: true)..pendingOther = true;
    await mount(tester, adapter, choose: true);
    await tester.tap(find.byKey(const ValueKey('book-first-search:ebook')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Request').last);
    await tester.pumpAndSettle();
    expect(adapter.submissions, isEmpty);
    expect(adapter.previews, isEmpty);
  });
}
