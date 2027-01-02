import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/features/request/data/request_service.dart'
    hide RequestOptions;
import 'package:cantinarr/features/request/ui/book_format_panel.dart';
import 'package:cantinarr/features/request/ui/request_options_sheet.dart' show LibraryChoice;
import 'package:cantinarr/features/request/data/book_ownership.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:cantinarr/features/request/logic/request_quota_provider.dart';
import 'package:flutter_test/flutter_test.dart';

/// Minimal GET adapter returning a canned book-status JSON body.
class _GetAdapter implements HttpClientAdapter {
  _GetAdapter(this.responseJson);
  final Map<String, dynamic> responseJson;
  RequestOptions? lastOptions;
  int requestCount = 0;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    lastOptions = options;
    requestCount++;
    return ResponseBody.fromString(
      jsonEncode(responseJson),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

class _DeferredStatusAdapter implements HttpClientAdapter {
  _DeferredStatusAdapter({this.delivery});

  final List<Map<String, dynamic>>? delivery;
  final responses = <String, Completer<ResponseBody>>{};

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString(
        jsonEncode({'success': true, 'delivery': delivery}),
        delivery == null ? 404 : 200,
        headers: {
          'content-type': ['application/json']
        },
      );
    }
    final foreignId = options.queryParameters['foreign_id'] as String;
    final completer = Completer<ResponseBody>();
    responses[foreignId] = completer;
    return completer.future;
  }

  void complete(String foreignId, Map<String, dynamic> body) {
    responses.remove(foreignId)!.complete(
          ResponseBody.fromString(
            jsonEncode(body),
            200,
            headers: {
              'content-type': ['application/json'],
            },
          ),
        );
  }

  @override
  void close({bool force = false}) {}
}

class _PartialRequestAdapter implements HttpClientAdapter {
  _PartialRequestAdapter({this.ebookStatus = 'requested'});

  final String ebookStatus;
  var submitted = false;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    final Map<String, dynamic> body;
    if (options.method == 'POST') {
      submitted = true;
      body = {
        'status': 'partial',
        'book_formats': {
          'ebook': ebookStatus,
          'audiobook': 'unavailable',
        },
      };
    } else if (submitted) {
      body = {
        'status': 'partial',
        'book_formats': {
          'ebook': ebookStatus,
          'audiobook': 'unavailable',
        },
      };
    } else {
      body = {'status': 'unavailable'};
    }
    return ResponseBody.fromString(
      jsonEncode(body),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

class _FailedPostAfterMutationAdapter implements HttpClientAdapter {
  var mutated = false;
  var statusChecks = 0;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    if (options.method == 'POST') {
      mutated = true;
      return ResponseBody.fromString(
        jsonEncode({'error': 'upstream response was lost'}),
        500,
        headers: {
          'content-type': ['application/json'],
        },
      );
    }
    statusChecks++;
    final body = mutated
        ? {
            'status': 'requested',
            'book_formats': {'ebook': 'requested'},
          }
        : {'status': 'unavailable'};
    return ResponseBody.fromString(
      jsonEncode(body),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

// _RejectedPostAdapter answers every status check with "not requested" and
// rejects the POST outright with an error the app has no specific label for —
// the shape of a live arr-side validation refusal that mutated nothing.
class _RejectedPostAdapter implements HttpClientAdapter {
  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    if (options.method == 'POST') {
      return ResponseBody.fromString(
        jsonEncode({
          'error': 'chaptarr add book: chaptarr POST returned status 400',
        }),
        500,
        headers: {
          'content-type': ['application/json'],
        },
      );
    }
    return ResponseBody.fromString(
      jsonEncode({'status': 'unavailable'}),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

class _DeferredPostRefreshAdapter implements HttpClientAdapter {
  final refreshResponse = Completer<ResponseBody>();
  var statusChecks = 0;
  var postCount = 0;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    if (options.method == 'POST') {
      postCount++;
      return _jsonResponse({
        'status': 'requested',
        'book_formats': {'ebook': 'requested'},
      });
    }
    statusChecks++;
    if (statusChecks == 1) {
      return _jsonResponse({'status': 'unavailable'});
    }
    return refreshResponse.future;
  }

  void completeRefresh() {
    refreshResponse.complete(_jsonResponse({
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
    }));
  }

  ResponseBody _jsonResponse(Map<String, dynamic> body) =>
      ResponseBody.fromString(
        jsonEncode(body),
        200,
        headers: {
          'content-type': ['application/json'],
        },
      );

  @override
  void close({bool force = false}) {}
}

/// Accepts one request per format and then serves that format back as live
/// truth, so a row's post-request state is the server's answer, not a local
/// guess.
class _RequestFlowAdapter implements HttpClientAdapter {
  final requestBodies = <Map<String, dynamic>>[];
  final _requested = <String, String>{};

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    if (options.method == 'POST') {
      final body = Map<String, dynamic>.from(options.data as Map);
      requestBodies.add(body);
      final format = body['book_format'] as String;
      _requested[format] = 'requested';
      return _json({
        'status': 'requested',
        'book_formats': {format: 'requested'},
      });
    }
    return _json({
      'status': _requested.isEmpty ? 'unavailable' : 'requested',
      'book_formats': _requested,
    });
  }

  ResponseBody _json(Map<String, dynamic> body) => ResponseBody.fromString(
        jsonEncode(body),
        200,
        headers: {
          'content-type': ['application/json'],
        },
      );

  @override
  void close({bool force = false}) {}
}

/// Accepts a request and then serves a status read that has not caught up (or
/// has moved on), reproducing Chaptarr truth that lags a just-accepted add.
class _LaggingStatusAdapter implements HttpClientAdapter {
  _LaggingStatusAdapter({required this.postBody, required this.afterBody,
    this.beforeBody = const {'status': 'unavailable'}});

  final Map<String, dynamic> postBody;
  final Map<String, dynamic> afterBody;
  final Map<String, dynamic> beforeBody;
  List<Map<String, dynamic>>? delivery;
  var posts = 0;
  var _submitted = false;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return delivery == null ? ResponseBody.fromString('{}', 404) : _json({'success': true, 'delivery': delivery});
    }
    if (options.method == 'POST') {
      posts++;
      _submitted = true;
      return _json(postBody);
    }
    return _json(_submitted ? afterBody : beforeBody);
  }

  ResponseBody _json(Map<String, dynamic> body) => ResponseBody.fromString(
        jsonEncode(body),
        200,
        headers: {
          'content-type': ['application/json'],
        },
      );

  @override
  void close({bool force = false}) {}
}

RequestService _service(Map<String, dynamic> resp) {
  final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
    ..httpClientAdapter = _GetAdapter(resp);
  return RequestService(backendDio: dio);
}

Future<void> _waitForRequest(
  WidgetTester tester,
  _DeferredStatusAdapter adapter,
  String foreignId,
) async {
  for (var attempt = 0;
      attempt < 100 && !adapter.responses.containsKey(foreignId);
      attempt++) {
    await tester.pump(const Duration(milliseconds: 1));
    await tester.runAsync(() async {
      await Future<void>.delayed(const Duration(milliseconds: 1));
    });
  }
  expect(adapter.responses, contains(foreignId));
}

class _SameScreenAdapter implements HttpClientAdapter {
  ResponseBody _jsonResponse(Map<String, dynamic> body) =>
      ResponseBody.fromString(jsonEncode(body), 200, headers: {
        'content-type': ['application/json']
      });
  _SameScreenAdapter(this.first);
  final String first;
  String get other => first == 'ebook' ? 'audiobook' : 'ebook';
  int posts = 0;
  bool denied = false;
  bool failed = false;
  List<Map<String, dynamic>> get delivery => [
        if (posts > 0)
          {
            'request_id': 1,
            'format': first,
            'state': denied ? 'cancelled' : 'approval'
          },
        if (posts > 1) {'request_id': 2, 'format': other, 'state': 'approval'},
      ];
  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    if (options.method == 'POST') {
      posts++;
      return _jsonResponse({
        'success': true,
        'request_id': posts,
        'status': 'pending',
        'book_formats': {
          for (final d in delivery) d['format'] as String: 'pending'
        },
        'delivery': delivery
      });
    }
    if (options.path == '/api/requests/delivery-status') {
      return _jsonResponse({'success': true, 'delivery': delivery});
    }
    if (failed) return ResponseBody.fromString('{}', 403);
    return _jsonResponse({
      'status': 'requested',
      'book_formats': {'ebook': 'requested', 'audiobook': 'requested'},
      'book_monitored_only': {
        if (posts == 0 || denied) first: true,
        if (posts < 2) other: true
      }
    });
  }

  @override
  void close({bool force = false}) {}
}

void main() {
  for (final format in ['ebook', 'audiobook']) {
    for (final denied in [false, true]) {
      testWidgets('shared rejoin terminal outcome $format denied=$denied', (
        tester,
      ) async {
        final other = format == 'ebook' ? 'audiobook' : 'ebook';
        final state = <String, dynamic>{
          'status': 'requested',
          'book_formats': {format: 'requested', other: 'requested'},
          'book_monitored_only': {format: true},
        };
        final adapter =
            _LaggingStatusAdapter(
                beforeBody: state,
                afterBody: state,
                postBody: {
                  'request_id': 1,
                  'status': 'pending',
                  'book_formats': {format: 'pending'},
                  'delivery': [
                    {'request_id': 1, 'format': format, 'state': 'approval'},
                  ],
                },
              )
              ..delivery = [
                {'request_id': 2, 'format': format, 'state': 'cancelled'},
                {'request_id': 4, 'format': other, 'state': 'complete'},
              ];
        final service = RequestService(
          backendDio: Dio(BaseOptions(baseUrl: 'http://localhost'))
            ..httpClientAdapter = adapter,
        );
        var tick = 0;
        Widget panel() => ProviderScope(
          overrides: [requestQuotasSupportedProvider.overrideWithValue(false)],
          child: MaterialApp(
            home: Scaffold(
              body: BookFormatPanel(
                foreignId: 'fb',
                title: 'Fixture',
                service: service,
                refreshTick: tick,
              ),
            ),
          ),
        );
        await tester.pumpWidget(panel());
        await tester.pumpAndSettle();
        await tester.tap(_row(format));
        await tester.pumpAndSettle();
        expect(adapter.posts, 1);
        expect(tester.widget<InkWell>(_row(format)).onTap, isNull);
        state['book_monitored_only'] = denied
            ? {format: true}
            : <String, bool>{};
        adapter.delivery = [
          {
            'request_id': 1,
            'format': format,
            'state': denied ? 'cancelled' : 'complete',
          },
          {'request_id': 4, 'format': other, 'state': 'complete'},
        ];
        tick++;
        await tester.pumpWidget(panel());
        await tester.pumpAndSettle();
        expect(
          tester.widget<InkWell>(_row(format)).onTap,
          denied ? isNotNull : isNull,
        );
        expect(tester.widget<InkWell>(_row(other)).onTap, isNull);
        expect(
          find.descendant(
            of: _row(format),
            matching: find.text('Pending Approval'),
          ),
          findsNothing,
        );
      });
    }
  }

  for (final both in [false, true]) {
    for (final failure in ['status403', 'ambiguous', 'saved403']) {
      final ambiguous = failure == 'ambiguous';
      testWidgets(
        'chooser revalidates original target both=$both failure=$failure',
        (tester) async {
          final adapter = _ChooserGateAdapter(
            ambiguous,
            savedForbidden: failure == 'saved403',
          );
          final service = RequestService(
            backendDio: Dio(BaseOptions(baseUrl: 'http://localhost'))
              ..httpClientAdapter = adapter,
          );
          await tester.pumpWidget(
            ProviderScope(
              overrides: [
                requestQuotasSupportedProvider.overrideWithValue(false),
              ],
              child: MaterialApp(
                home: Scaffold(
                  body: BookFormatPanel(
                    foreignId: 'fb',
                    title: 'Fixture',
                    instanceId: 'one',
                    chooseRequestLibrary: true,
                    defaultRequestLibraryId: 'one',
                    requestLibraries: const [
                      LibraryChoice(id: 'one', name: 'One'),
                      LibraryChoice(id: 'two', name: 'Two'),
                    ],
                    service: service,
                  ),
                ),
              ),
            ),
          );
          await tester.pumpAndSettle();
          await tester.tap(
            both
                ? find.byKey(const ValueKey('book-request-both'))
                : _row('ebook'),
          );
          await tester.pumpAndSettle();
          expect(
            find.widgetWithText(ElevatedButton, 'Request'),
            findsOneWidget,
          );
          adapter.blocked = true;
          await tester.tap(find.widgetWithText(ElevatedButton, 'Request'));
          await tester.pumpAndSettle();
          expect(adapter.posts, 0);
          expect(adapter.checks, greaterThanOrEqualTo(2));
          expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
        },
      );
    }
  }

  for (final first in ['ebook', 'audiobook']) {
    testWidgets(
        'same-screen request both preserves original per-format ID: $first',
        (tester) async {
      final adapter = _SameScreenAdapter(first);
      final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
        ..httpClientAdapter = adapter;
      final service = RequestService(backendDio: dio);
      var tick = 0;
      Widget panel() => ProviderScope(
          overrides: [requestQuotasSupportedProvider.overrideWithValue(false)],
          child: MaterialApp(
              home: Scaffold(
                  body: BookFormatPanel(
            foreignId: 'fb',
            title: 'Fixture',
            service: service,
            refreshTick: tick,
            ownership: const BookOwnership(
                ebook: FormatOwnership(monitored: true),
                audiobook: FormatOwnership(monitored: true)),
          ))));
      await tester.pumpWidget(panel());
      await tester.pumpAndSettle();
      await tester.tap(_row(first));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('book-request-both')));
      await tester.pumpAndSettle();
      expect(adapter.posts, 2);
      expect(find.descendant(of: _row(first), matching: find.text('Pending Approval')), findsOneWidget);
      expect(find.descendant(of: _row(adapter.other), matching: find.text('Pending Approval')), findsOneWidget);
      expect(find.text('Cancel request (eBook)'), findsOneWidget);
      expect(find.text('Cancel request (Audiobook)'), findsOneWidget);
      adapter.denied = true;
      tick++;
      await tester.pumpWidget(panel());
      await tester.pumpAndSettle();
      expect(tester.widget<InkWell>(_row(first)).onTap, isNotNull);
      expect(tester.widget<InkWell>(_row(adapter.other)).onTap, isNull);
      adapter.failed = true;
      tick++;
      await tester.pumpWidget(panel());
      await tester.pumpAndSettle();
      expect(tester.widget<InkWell>(_row(first)).onTap, isNull);
      expect(
          tester
              .widget<TextButton>(
                  find.byKey(const ValueKey('book-request-both')))
              .onPressed,
          isNull);
      adapter.failed = false;
      tick++;
      await tester.pumpWidget(panel());
      await tester.pumpAndSettle();
      expect(tester.widget<InkWell>(_row(first)).onTap, isNotNull);
      expect(tester.widget<InkWell>(_row(adapter.other)).onTap, isNull);
    });
  }


  for (final first in ['ebook', 'audiobook']) {
    final other = first == 'ebook' ? 'audiobook' : 'ebook';
    for (final state in ['approval', 'cancelled']) {
      testWidgets(
          '$first $state preserves other-format interest and permits rejoining ended requests',
          (tester) async {
        final adapter = _DeferredStatusAdapter(delivery: [
          {
            'request_id': 1,
            'format': first,
            'state': state,
            'can_cancel': state == 'approval'
          }
        ]);
        final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
          ..httpClientAdapter = adapter;
        await tester.pumpWidget(_panel(RequestService(backendDio: dio),
            ownership: const BookOwnership(
                ebook: FormatOwnership(monitored: true),
                audiobook: FormatOwnership(monitored: true))));
        await _waitForRequest(tester, adapter, 'fb');
        adapter.complete('fb', {
          'status': 'requested',
          'book_formats': {'ebook': 'requested', 'audiobook': 'requested'},
          'book_monitored_only': {
            other: true,
            if (state == 'cancelled') first: true
          },
        });
        await tester.pumpAndSettle();
        expect(tester.widget<InkWell>(_row(other)).onTap, isNotNull);
        if (state == 'cancelled') {
          expect(tester.widget<InkWell>(_row(first)).onTap, isNotNull);
        } else {
          expect(tester.widget<InkWell>(_row(first)).onTap, isNull);
        }
      });
    }
  }
  for (final denialId in [1, 3]) {
  testWidgets('rejoining an older shared request supersedes withdrawal history, then denial $denialId', (tester) async {
    const monitored = {
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
      'book_monitored_only': {'ebook': true},
    };
    final adapter = _LaggingStatusAdapter(
      beforeBody: monitored,
      afterBody: monitored,
      postBody: {
        'request_id': 1,
        'status': 'pending',
        'book_formats': {'ebook': 'pending'},
      },
    )..delivery = [
        {'request_id': 2, 'format': 'ebook', 'state': 'cancelled'}
      ];
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    final service = RequestService(backendDio: dio);
    var tick = 0;
    Widget panel() => ProviderScope(
      overrides: [requestQuotasSupportedProvider.overrideWithValue(false)],
      child: MaterialApp(home: Scaffold(body: BookFormatPanel(
        foreignId: 'fb', title: 'Fixture', service: service, refreshTick: tick,
        ownership: const BookOwnership(ebook: FormatOwnership(monitored: true)),
      ))),
    );
    await tester.pumpWidget(panel());
    await tester.pumpAndSettle();
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();
    expect(adapter.posts, 1);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    adapter.delivery = [
      {'request_id': denialId, 'format': 'ebook', 'state': 'cancelled'}
    ];
    tick++;
    await tester.pumpWidget(panel());
    await tester.pumpAndSettle();
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);
  });

  }

  testWidgets('monitored-only ebook can register reader interest exactly once',
      (tester) async {
    const monitored = {
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
      'book_monitored_only': {'ebook': true},
    };
    final adapter = _LaggingStatusAdapter(
      beforeBody: monitored,
      afterBody: monitored, // stale read after the request was accepted
      postBody: {
        'status': 'requested',
        'book_formats': {'ebook': 'requested'},
      },
    );
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio),
      ownership: const BookOwnership(ebook: FormatOwnership(monitored: true))));
    await tester.pumpAndSettle();
    expect(find.descendant(of: _row('ebook'), matching: find.text('Monitored')), findsNothing);
    expect(find.descendant(of: _row('ebook'), matching: find.text('Request')), findsOneWidget);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();
    expect(adapter.posts, 1);
    expect(find.descendant(of: _row('ebook'), matching: find.text('Requested')), findsOneWidget);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();
    expect(adapter.posts, 1);
  });

  test('monitored-only proof does not reopen an unresolved or downloaded format', () async {
    final service = _service({
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
      'book_monitored_only': {'ebook': true},
    });
    final detail = await service.checkBookStatusDetail('fixture-book');
    expect(detail.isRequestable(BookRequestFormat.ebook), isTrue);
    expect(detail.withOwnership(const BookOwnership(ebook: FormatOwnership(downloaded: true))).isRequestable(BookRequestFormat.ebook), isFalse);
    expect(detail.withOwnership(const BookOwnership(ebook: FormatOwnership(monitored: true)), ownershipStatusKnown: false).isRequestable(BookRequestFormat.ebook), isFalse);
  });

  for (final audioStatus in ['available', 'requested', 'unavailable']) {
    testWidgets('listening requires available audio ($audioStatus)',
        (tester) async {
      await tester.pumpWidget(ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: BookFormatPanel(
            foreignId: 'hc:1',
            title: 'The Book',
            instanceId: 'books',
            service: _service({
              'status': 'available',
              'book_formats': {'ebook': 'available', 'audiobook': audioStatus},
            }),
            audiobookListen: const Text('Listening action'),
          ),
        ),
      )));
      await tester.pumpAndSettle();
      expect(find.text('Listening action'),
          audioStatus == 'available' ? findsOneWidget : findsNothing);
    });
  }

  _concurrencyTests();
  group('checkBookStatusDetail', () {
    test('one requested format leaves the other requestable', () async {
      final d = await _service({
        'status': 'requested',
        'book_formats': {'ebook': 'requested'},
      }).checkBookStatusDetail('fb');

      expect(d.status, RequestStatus.requested);
      expect(d.isCovered(BookRequestFormat.ebook), isTrue);
      expect(d.isCovered(BookRequestFormat.audiobook), isFalse);
    });

    test('both formats covered', () async {
      final d = await _service({
        'status': 'requested',
        'book_formats': {'ebook': 'requested', 'audiobook': 'pending'},
      }).checkBookStatusDetail('fb');

      expect(d.isCovered(BookRequestFormat.ebook), isTrue);
      expect(d.isCovered(BookRequestFormat.audiobook), isTrue);
    });

    test('denied stays requestable (not covered)', () async {
      final d = await _service({
        'status': 'denied',
        'book_formats': {'ebook': 'denied'},
      }).checkBookStatusDetail('fb');

      expect(d.isCovered(BookRequestFormat.ebook), isFalse);
    });

    test('no book_formats means nothing is covered', () async {
      final d =
          await _service({'status': 'unavailable'}).checkBookStatusDetail('fb');

      expect(d.isCovered(BookRequestFormat.ebook), isFalse);
      expect(d.isCovered(BookRequestFormat.audiobook), isFalse);
      expect(d.isRequestable(BookRequestFormat.ebook), isTrue);
    });

    test('aggregate requested without format truth blocks duplicate actions',
        () async {
      final d =
          await _service({'status': 'requested'}).checkBookStatusDetail('fb');

      expect(d.isKnown, isFalse);
      expect(d.statusFor(BookRequestFormat.ebook), isNull);
      expect(d.isRequestable(BookRequestFormat.ebook), isFalse);
      expect(d.isRequestable(BookRequestFormat.audiobook), isFalse);
    });

    test('a legacy both status expands to both concrete formats', () async {
      final d = await _service({
        'status': 'requested',
        'book_formats': {'both': 'requested'},
      }).checkBookStatusDetail('fb');

      expect(d.statusFor(BookRequestFormat.ebook), RequestStatus.requested);
      expect(d.statusFor(BookRequestFormat.audiobook), RequestStatus.requested);
    });

    test('an unknown server status is not treated as requestable', () async {
      final d = await _service({
        'status': 'future-status',
        'book_formats': {'ebook': 'future-status'},
      }).checkBookStatusDetail('fb');

      expect(d.isKnown, isFalse);
      expect(d.statusFor(BookRequestFormat.ebook), isNull);
      expect(d.isRequestable(BookRequestFormat.ebook), isFalse);
      expect(d.effectiveUnknownReason, BookStatusUnknownReason.transient);
    });

    test('explicit unresolved format truth carries an admin-fixable reason',
        () async {
      final d = await _service({
        'status': 'unavailable',
        'status_known': false,
        'book_formats': const <String, dynamic>{},
      }).checkBookStatusDetail('fb');

      expect(d.isKnown, isFalse);
      expect(
        d.effectiveUnknownReason,
        BookStatusUnknownReason.formatNeedsAttention,
      );
    });

    test('an unknown format key blocks uncovered format actions', () async {
      final d = await _service({
        'status': 'requested',
        'book_formats': {
          'ebook': 'requested',
          'future-audio': 'requested',
        },
      }).checkBookStatusDetail('fb');

      expect(d.isKnown, isFalse);
      expect(d.statusFor(BookRequestFormat.ebook), RequestStatus.requested);
      expect(d.statusFor(BookRequestFormat.audiobook), isNull);
      expect(d.isRequestable(BookRequestFormat.audiobook), isFalse);
    });

    test('a canonical foreign id is surfaced and survives ownership overlay',
        () async {
      final d = await _service({
        'status': 'requested',
        'book_formats': {'ebook': 'requested'},
        'canonical_foreign_id': '  canon-9  ',
      }).checkBookStatusDetail('fb');

      expect(d.canonicalForeignId, 'canon-9');
      expect(d.withOwnership(null).canonicalForeignId, 'canon-9');
    });

    test('status lookup is pinned to the selected Chaptarr instance', () async {
      final adapter = _GetAdapter({'status': 'unavailable'});
      final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
        ..httpClientAdapter = adapter;

      await RequestService(backendDio: dio).checkBookStatusDetail(
        'fb',
        instanceId: 'books-two',
      );

      expect(adapter.lastOptions?.queryParameters['instance_id'], 'books-two');
    });
  });

  testWidgets('tapping a format row requests exactly that format',
      (tester) async {
    final adapter = _RequestFlowAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();

    // A still-open format offers its own action instead of a bare state label.
    expect(find.text('Request'), findsNWidgets(2));
    expect(find.text('Not requested'), findsNothing);

    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    expect(adapter.requestBodies, hasLength(1));
    expect(adapter.requestBodies.single['book_format'], 'ebook');
    expect(adapter.requestBodies.single['foreign_id'], 'fb');
    // The tap is confirmed twice: the row's own state, and a named outcome.
    expect(find.text('Requested'), findsOneWidget);
    expect(find.text('eBook requested.'), findsOneWidget);
    // The untouched format stays actionable, and the requested one does not.
    expect(find.text('Request'), findsOneWidget);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);
  });

  for (final status in ['available', 'unavailable']) {
    testWidgets(
        'a delayed $status check never shows a failure or resets the panel',
        (tester) async {
      final adapter = _DeferredStatusAdapter(delivery: []);
      final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
        ..httpClientAdapter = adapter;
      await tester.pumpWidget(ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: Column(
            children: [
              BookFormatPanel(
                foreignId: 'fb',
                title: 'Harry Potter',
                service: RequestService(backendDio: dio),
              ),
              const Text('About this book'),
            ],
          ),
        ),
      )));
      expect(find.text('Couldn’t check · Retry'), findsNothing);
      final panelState = tester.state(find.byType(BookFormatPanel));
      final synopsisPosition = tester.getTopLeft(find.text('About this book'));

      await _waitForRequest(tester, adapter, 'fb');
      await tester.pump(const Duration(seconds: 5));
      expect(find.text('Checking…'), findsNWidgets(2));
      expect(find.text('Couldn’t check · Retry'), findsNothing);
      expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
      expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);
      expect(tester.getTopLeft(find.text('About this book')), synopsisPosition);

      adapter.complete('fb', {
        'status': status,
        'book_formats': {'ebook': status, 'audiobook': status},
      });
      await tester.pumpAndSettle();
      expect(find.text('Checking…'), findsNothing);
      expect(find.text('Couldn’t check · Retry'), findsNothing);
      expect(find.text(status == 'available' ? 'Available' : 'Request'),
          findsNWidgets(2));
      expect(tester.state(find.byType(BookFormatPanel)), same(panelState));
    });
  }

  testWidgets('a failed availability check offers a working retry',
      (tester) async {
    final adapter = _DeferredStatusAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await _waitForRequest(tester, adapter, 'fb');
    expect(find.text('Couldn’t check · Retry'), findsNothing);

    adapter.complete('fb', {
      'status': 'unavailable',
      'status_known': false,
      'status_unknown_reason': 'library_unavailable',
    });
    await tester.pumpAndSettle();
    expect(find.text('Couldn’t check · Retry'), findsOneWidget);
    expect(find.text('Request'), findsNothing);

    await tester.tap(find.text('Couldn’t check · Retry'));
    await _waitForRequest(tester, adapter, 'fb');
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);

    adapter.complete('fb', {'status': 'unavailable'});
    await tester.pumpAndSettle();
    expect(find.text('Couldn’t check · Retry'), findsNothing);
    expect(find.text('Request'), findsNWidgets(2));
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);
  });

  testWidgets('a reused panel does not show the previous book’s check failure',
      (tester) async {
    final adapter = _DeferredStatusAdapter(delivery: []);
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    final service = RequestService(backendDio: dio);
    await tester.pumpWidget(_panel(service));
    await _waitForRequest(tester, adapter, 'fb');
    adapter.complete('fb', {
      'status': 'unavailable',
      'status_known': false,
      'status_unknown_reason': 'library_unavailable',
    });
    await tester.pumpAndSettle();
    expect(find.text('Couldn’t check · Retry'), findsOneWidget);

    await tester.pumpWidget(_panel(service, foreignId: 'new-book'));
    await _waitForRequest(tester, adapter, 'new-book');
    await tester.pumpAndSettle();
    expect(find.text('Checking…'), findsNWidgets(2));
    expect(find.text('Couldn’t check · Retry'), findsNothing);

    adapter.complete('new-book', {'status': 'unavailable'});
    await tester.pumpAndSettle();
    expect(find.text('Couldn’t check · Retry'), findsNothing);
    expect(find.text('Request'), findsNWidgets(2));
  });

  for (final savedApproval in [false, true]) {
    testWidgets(
        'saved delivery does not enable requests before live availability '
        '(approval: $savedApproval)', (tester) async {
      final adapter = _DeferredStatusAdapter(delivery: [
        if (savedApproval)
          {
            'request_id': 1,
            'format': 'ebook',
            'state': 'approval',
            'can_cancel': false,
          },
      ]);
      final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
        ..httpClientAdapter = adapter;
      await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
      await _waitForRequest(tester, adapter, 'fb');
      await tester.pumpAndSettle();

      expect(find.text('Request'), findsNothing);
      expect(find.text('Checking…'), findsNWidgets(savedApproval ? 1 : 2));
      expect(find.text('Couldn’t check · Retry'), findsNothing);
      expect(find.text('Pending Approval'),
          savedApproval ? findsOneWidget : findsNothing);
      expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
      expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);

      adapter.complete('fb', {
        'status': 'unavailable',
        'status_known': false,
        'status_unknown_reason': 'library_unavailable',
      });
      await tester.pumpAndSettle();
      expect(find.text('Checking…'), findsNothing);
      expect(find.text('Couldn’t check · Retry'), findsOneWidget);
      expect(find.text('Request'), findsNothing);
      expect(find.text('Pending Approval'),
          savedApproval ? findsOneWidget : findsNothing);
      expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
      expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);
    });
  }

  testWidgets('an ambiguous refresh clears a previously verified library link',
      (tester) async {
    final ids = <String>[];
    final body = <String, dynamic>{
      'status': 'available',
      'book_formats': {'ebook': 'available', 'audiobook': 'available'},
      'canonical_foreign_id': 'canon-1',
    };
    final service = _service(body);
    Widget panel(int tick) => ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
          home: Scaffold(
            body: BookFormatPanel(
              foreignId: 'fb',
              title: 'Flock',
              service: service,
              refreshTick: tick,
              onCanonicalForeignId: ids.add,
            ),
          ),
        ));
    await tester.pumpWidget(panel(0));
    await tester.pumpAndSettle();
    expect(ids, ['canon-1']);

    body
      ..clear()
      ..addAll({
        'status': 'unavailable',
        'status_known': false,
        'status_unknown_reason': 'identity_ambiguous',
        'canonical_foreign_id': 'canon-1',
      });
    await tester.pumpWidget(panel(1));
    await tester.pumpAndSettle();
    expect(ids, ['canon-1', 'fb']);
    expect(find.text('Available'), findsNothing);
    expect(find.text('Library match needs attention'), findsNWidgets(2));
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);
  });

  testWidgets('a re-keyed record reports its canonical id to the panel owner',
      (tester) async {
    final ids = <String>[];
    await tester.pumpWidget(
      ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: BookFormatPanel(
            foreignId: 'fb',
            title: 'Flock',
            service: _service({
              'status': 'requested',
              'book_formats': {'audiobook': 'requested'},
              'canonical_foreign_id': 'canon-1',
            }),
            onCanonicalForeignId: ids.add,
          ),
        ),
      )),
    );
    await tester.pumpAndSettle();

    expect(ids, ['canon-1']);
  });

  testWidgets('a canonical id equal to the panel id is not reported',
      (tester) async {
    final ids = <String>[];
    await tester.pumpWidget(
      ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: BookFormatPanel(
            foreignId: 'fb',
            title: 'Flock',
            service: _service({
              'status': 'requested',
              'book_formats': {'audiobook': 'requested'},
              'canonical_foreign_id': 'fb',
            }),
            onCanonicalForeignId: ids.add,
          ),
        ),
      )),
    );
    await tester.pumpAndSettle();

    expect(ids, isEmpty);
  });

  testWidgets('a confirmed request is not re-offered when live truth lags',
      (tester) async {
    // Chaptarr has not materialised the record yet, so the status read after the
    // accepted POST still reports the format as never requested.
    final adapter = _LaggingStatusAdapter(
      postBody: {
        'status': 'requested',
        'book_formats': {'audiobook': 'requested'},
      },
      afterBody: {'status': 'unavailable'},
    );
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();

    await tester.tap(_row('audiobook'));
    await tester.pumpAndSettle();

    expect(find.text('Audiobook requested.'), findsOneWidget);
    expect(find.text('Requested'), findsOneWidget);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);
    // Only the untouched format is still on offer.
    expect(find.text('Request'), findsOneWidget);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);

    await tester.tap(_row('audiobook'));
    await tester.pumpAndSettle();
    expect(adapter.posts, 1);
  });

  testWidgets('an admin denial still overrides a confirmed request',
      (tester) async {
    final adapter = _LaggingStatusAdapter(
      postBody: {
        'status': 'pending',
        'book_formats': {'ebook': 'pending'},
      },
      afterBody: {
        'status': 'denied',
        'book_formats': {'ebook': 'denied'},
      },
    );
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();

    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    // Remembering the submission must never hide a decision made about it.
    expect(find.text('Request Denied'), findsOneWidget);
    expect(find.text('Request again'), findsOneWidget);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);
  });

  testWidgets('a request the server holds for approval says so',
      (tester) async {
    final adapter = _GetAdapter({
      'status': 'pending',
      'book_formats': {'audiobook': 'pending'},
    });
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();

    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    expect(find.text('eBook is pending approval.'), findsOneWidget);
    // The requested format holds the approval state the server reported, even
    // though this stub's status read only ever mentions the other format.
    expect(find.text('Pending Approval'), findsNWidgets(2));
    expect(find.text('Request'), findsNothing);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
  });

  testWidgets(
      'a request the library has not taken yet says what it is waiting on',
      (tester) async {
    await tester.pumpWidget(_panel(_service({
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
      'book_format_waits': {
        'ebook': {
          'reason': 'author_import',
          'waiting_since': '2026-08-14T20:27:36Z',
        },
      },
    })));
    await tester.pumpAndSettle();

    // "Requested" is what this row said before, and it claims a library record
    // that does not exist. One word is the whole defect.
    expect(find.text('Waiting for library'), findsOneWidget);
    expect(find.text('Requested'), findsNothing);
    // Durable, not a toast: it is on screen without anyone having just tapped.
    expect(
      find.textContaining('The library is still adding this author'),
      findsOneWidget,
    );
    expect(find.textContaining('no action is needed'), findsOneWidget);
    // Nothing to press on the waiting row. No retry, no ETA, no second ask.
    expect(
      find.descendant(of: _row('ebook'), matching: find.text('Request')),
      findsNothing,
    );
    expect(find.text('Couldn’t check · Retry'), findsNothing);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    // The format nobody asked for is untouched and still offerable.
    expect(
      find.descendant(of: _row('audiobook'), matching: find.text('Request')),
      findsOneWidget,
    );
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);
  });

  testWidgets('one wait, one explanation, even when both formats wait',
      (tester) async {
    await tester.pumpWidget(_panel(_service({
      'status': 'requested',
      'book_formats': {'ebook': 'requested', 'audiobook': 'requested'},
      'book_format_waits': {
        'ebook': {'reason': 'author_import'},
        'audiobook': {'reason': 'author_import'},
      },
    })));
    await tester.pumpAndSettle();

    expect(find.text('Waiting for library'), findsNWidgets(2));
    // Both rows wait on the same import; saying it twice would read as two
    // separate problems.
    expect(
      find.textContaining('The library is still adding this author'),
      findsOneWidget,
    );
  });

  testWidgets('a submitted wait survives a status read that has not caught up',
      (tester) async {
    final adapter = _WaitingSubmitAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();

    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    // The status re-read still reports nothing (the row exists, but the live
    // projection has no record to show). Falling back to a bare "Requested"
    // here would put the original wrong word back on screen at exactly the
    // moment the requester is looking.
    expect(find.text('Waiting for library'), findsOneWidget);
    expect(
      find.textContaining('The library is still adding this author'),
      findsOneWidget,
    );
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
  });

  // Pins the arrangement deterministically instead of by pixels. A golden of
  // this scene sat at 1.01% against the tolerant comparator's 1.00% budget on
  // the Linux CI renderer — glyph-box edges shifting, no structural difference
  // — and test/flutter_test_config.dart says to keep golden scenes text-light
  // for exactly that reason. Here the text IS the feature, so the scene can
  // never be text-light, and a golden a hair from failing on rasterisation
  // would flake on the next engine bump while proving nothing this doesn't.
  testWidgets('the explanation sits under the whole panel, not inside a row',
      (tester) async {
    tester.view.physicalSize = const Size(402, 874);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(_panel(_service({
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
      'book_format_waits': {
        'ebook': {'reason': 'author_import'},
      },
    })));
    await tester.pumpAndSettle();

    final explanation =
        find.textContaining('The library is still adding this author');
    final pill = find.text('Waiting for library');

    // The pill belongs to the row it describes; the explanation belongs to the
    // panel, below both rows, so it reads as one wait rather than as a caption
    // on the eBook line.
    expect(
      find.descendant(of: _row('ebook'), matching: pill),
      findsOneWidget,
    );
    expect(find.descendant(of: _row('ebook'), matching: explanation),
        findsNothing);
    expect(
      tester.getRect(explanation).top,
      greaterThan(tester.getRect(_row('audiobook')).bottom),
    );
    // And it is inside the panel's own column, so it travels with the panel.
    expect(
      find.descendant(of: find.byType(BookFormatPanel), matching: explanation),
      findsOneWidget,
    );
  });

  testWidgets('the wait survives 320px at double text size', (tester) async {
    // The narrowest screen the app targets, at 200% text. "Waiting for library"
    // is longer than the "Requested" it replaces, so the row has to stack
    // rather than run off the edge — and the explanation is a paragraph.
    tester.view.physicalSize = const Size(320, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    await tester.pumpWidget(ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
      home: Scaffold(
        body: MediaQuery(
          data: const MediaQueryData(textScaler: TextScaler.linear(2.0)),
          // The real screen hosts this panel in a ListView, so a tall
          // accessibility layout scrolls; the failure worth catching is a row
          // that cannot fit horizontally.
          child: ListView(
            padding: const EdgeInsets.all(16),
            children: [
              BookFormatPanel(
                foreignId: 'fb',
                title: 'The Body Keeps the Score',
                service: _service({
                  'status': 'requested',
                  'book_formats': {'ebook': 'requested'},
                  'book_format_waits': {
                    'ebook': {'reason': 'author_import'},
                  },
                }),
              ),
            ],
          ),
        ),
      ),
    )));
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.text('Waiting for library'), findsOneWidget);
    expect(
      find.textContaining('The library is still adding this author'),
      findsOneWidget,
    );
  });

  testWidgets('waiting formats keep rechecking so the wait can end on its own',
      (tester) async {
    final adapter = _GetAdapter({
      'status': 'requested',
      'book_formats': {'ebook': 'requested'},
      'book_format_waits': {
        'ebook': {'reason': 'author_import'},
      },
    });
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();

    final initial = adapter.requestCount;
    // The owner gets no push when the server completes a park — nobody decided
    // anything — so this poll is the only way the screen ever stops saying
    // "waiting".
    await tester.pump(const Duration(seconds: 31));
    await tester.pumpAndSettle();
    expect(adapter.requestCount, greaterThan(initial));
  });

  testWidgets('unknown book truth is visible and blocks request mutation',
      (tester) async {
    await tester.pumpWidget(_panel(_service({'status': 'future-status'})));
    await tester.pumpAndSettle();

    expect(find.text('Couldn’t check · Retry'), findsOneWidget);
    expect(find.text('Couldn’t check'), findsNWidgets(2));
    expect(find.text('Request'), findsNothing);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNull);
  });

  testWidgets('unresolved book format gives guidance without a retry action',
      (tester) async {
    await tester.pumpWidget(_panel(
      _service({'status': 'unavailable'}),
      ownershipStatusKnown: false,
    ));
    await tester.pumpAndSettle();

    expect(
      find.text('Ask an admin to check this book’s format'),
      findsOneWidget,
    );
    expect(find.text('Couldn’t check · Retry'), findsNothing);
    expect(find.text('Request'), findsNothing);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
  });

  testWidgets('a partial response names the requested format’s own outcome',
      (tester) async {
    final adapter = _PartialRequestAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    expect(find.text('eBook requested.'), findsOneWidget);
    expect(find.text('Request'), findsOneWidget);
  });

  testWidgets('a partial response distinguishes an already available format',
      (tester) async {
    final adapter = _PartialRequestAdapter(ebookStatus: 'available');
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    expect(find.text('eBook is available.'), findsOneWidget);
    expect(find.text('Available'), findsOneWidget);
  });

  testWidgets('a format the server would not take reports its own failure',
      (tester) async {
    final adapter = _PartialRequestAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();
    await tester.tap(_row('audiobook'));
    await tester.pumpAndSettle();

    expect(
      find.text('Audiobook could not be requested. Try again.'),
      findsOneWidget,
    );
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);
  });

  testWidgets('a failed POST refreshes truth before exposing another action',
      (tester) async {
    final adapter = _FailedPostAfterMutationAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    expect(adapter.statusChecks, 2);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);
    expect(find.text('Request'), findsOneWidget);
    // The refresh proved the tapped format landed despite the failed call, so
    // the announcement matches the row instead of disowning the outcome.
    expect(find.text('eBook requested.'), findsOneWidget);
  });

  testWidgets('an answered rejection that changed nothing names the failure',
      (tester) async {
    final adapter = _RejectedPostAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();
    await tester.tap(_row('ebook'));
    await tester.pumpAndSettle();

    // The server answered, so the outcome is a confirmed failure — not the
    // hedged couldn't-confirm line — and the row stays requestable.
    expect(
      find.text(
          'The library could not complete this request. Try again later.'),
      findsOneWidget,
    );
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNotNull);
  });

  testWidgets(
      'a successful POST acknowledges while refreshed truth is still waiting',
      (tester) async {
    final adapter = _DeferredPostRefreshAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    final parentRefresh = Completer<void>();
    var refreshTick = 0;
    await tester.pumpWidget(
      ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: StatefulBuilder(
            builder: (context, rebuild) => BookFormatPanel(
              foreignId: 'fb',
              title: 'Flock',
              service: RequestService(backendDio: dio),
              refreshTick: refreshTick,
              onRequestCompleted: () async {
                rebuild(() => refreshTick++);
                await parentRefresh.future;
              },
            ),
          ),
        ),
      )),
    );
    await tester.pumpAndSettle();
    await tester.tap(_row('ebook'));

    for (var attempt = 0; attempt < 50 && adapter.statusChecks < 2; attempt++) {
      await tester.pump(const Duration(milliseconds: 1));
    }
    expect(adapter.postCount, 1);
    expect(refreshTick, 1);
    expect(adapter.statusChecks, 2);
    // The in-flight format says so on its own row and cannot double-submit;
    // the other row stays live — the two formats are independent actions.
    expect(find.text('Requesting…'), findsNothing);
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);

    adapter.completeRefresh();
    for (var attempt = 0; attempt < 50 && refreshTick == 0; attempt++) {
      await tester.pump(const Duration(milliseconds: 1));
    }
    expect(refreshTick, 1);
    expect(adapter.statusChecks, greaterThanOrEqualTo(2));
    // The submitted format itself stays held until the parent refresh lands,
    // but the other format was never part of this flight.
    expect(tester.widget<InkWell>(_row('ebook')).onTap, isNull);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);

    parentRefresh.complete();
    await tester.pumpAndSettle();
    expect(find.text('Requesting…'), findsNothing);
    expect(tester.widget<InkWell>(_row('audiobook')).onTap, isNotNull);
    expect(adapter.postCount, 1);
  });

  testWidgets('pending formats recheck periodically and stop after disposal',
      (tester) async {
    final adapter = _GetAdapter({
      'status': 'pending',
      'book_formats': {'ebook': 'pending'},
    });
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(_panel(RequestService(backendDio: dio)));
    await tester.pumpAndSettle();
    expect(adapter.requestCount, 1);

    await tester.pump(const Duration(seconds: 29));
    expect(adapter.requestCount, 1);
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(adapter.requestCount, 2);

    await tester.pumpWidget(const MaterialApp(home: SizedBox.shrink()));
    await tester.pump(const Duration(seconds: 60));
    expect(adapter.requestCount, 2);
  });

  testWidgets('a late status response cannot overwrite a reused book panel',
      (tester) async {
    final adapter = _DeferredStatusAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    final service = RequestService(backendDio: dio);
    var foreignId = 'old-book';
    late StateSetter rebuild;

    await tester.pumpWidget(
      ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: StatefulBuilder(
            builder: (context, setState) {
              rebuild = setState;
              return BookFormatPanel(
                foreignId: foreignId,
                title: foreignId,
                service: service,
              );
            },
          ),
        ),
      )),
    );
    await _waitForRequest(tester, adapter, 'old-book');

    rebuild(() => foreignId = 'new-book');
    await _waitForRequest(tester, adapter, 'new-book');

    adapter.complete('new-book', {
      'status': 'requested',
      'book_formats': {
        'ebook': 'requested',
        'audiobook': 'requested',
      },
    });
    await tester.pumpAndSettle();
    expect(find.text('Requested'), findsNWidgets(2));

    adapter.complete('old-book', {'status': 'unavailable'});
    await tester.pumpAndSettle();
    expect(find.text('Requested'), findsNWidgets(2));
    expect(find.text('Request'), findsNothing);
  });
}

/// The panel under test, with only the book identity every case shares.
Widget _panel(
  RequestService service, {
  bool ownershipStatusKnown = true,
  String foreignId = 'fb',
  BookOwnership? ownership,
}) =>
    ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
      home: Scaffold(
        body: BookFormatPanel(
          foreignId: foreignId,
          title: 'Flock',
          service: service,
          ownershipStatusKnown: ownershipStatusKnown,
          ownership: ownership,
        ),
      ),
    ));

Finder _row(String format) => find.byKey(ValueKey('book-format-row:$format'));

/// Accepts a request as a wait, then keeps answering status reads with nothing
/// — the real sequence while the library is still importing the author, since
/// there is no record for the live projection to find.
class _WaitingSubmitAdapter implements HttpClientAdapter {
  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      return ResponseBody.fromString('{}', 404);
    }
    final body = options.method == 'POST'
        ? {
            'status': 'requested',
            'book_formats': {'ebook': 'requested'},
            'message':
                'This book’s author is still being added to the library.',
            'book_format_waits': {
              'ebook': {'reason': 'author_import'},
            },
          }
        : {'status': 'unavailable'};
    return ResponseBody.fromString(
      jsonEncode(body),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

/// Holds each POST open per book_format so a test can interleave taps with
/// in-flight submissions; GETs (status checks) answer immediately.
class _HeldSubmitAdapter implements HttpClientAdapter {
  final submissionOrder = <String>[];
  bool holdSaved = false;
  final saved = Completer<void>();
  final _held = <String, Completer<void>>{};

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    if (options.path == '/api/requests/delivery-status') {
      if (holdSaved) await saved.future;
      return ResponseBody.fromString('{}', 404);
    }
    if (options.method != 'POST') {
      return ResponseBody.fromString(
        jsonEncode({'status': 'unavailable', 'book_formats': {}}),
        200,
        headers: {
          'content-type': ['application/json'],
        },
      );
    }
    final bytes = <int>[];
    if (requestStream != null) {
      await for (final chunk in requestStream) {
        bytes.addAll(chunk);
      }
    }
    final decoded = jsonDecode(utf8.decode(bytes)) as Map<String, dynamic>;
    final format = decoded['book_format'] as String;
    submissionOrder.add(format);
    final gate = _held[format] = Completer<void>();
    await gate.future;
    return ResponseBody.fromString(
      jsonEncode({
        'status': 'requested',
        'book_formats': {format: 'requested'},
      }),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  void release(String format) => _held[format]!.complete();

  @override
  void close({bool force = false}) {}
}

void _concurrencyTests() {
  for (final first in ['ebook', 'audiobook']) {
    testWidgets('single checked library allows independent taps $first',
        (tester) async {
      final adapter = _HeldSubmitAdapter();
      final second = first == 'ebook' ? 'audiobook' : 'ebook';
      final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
        ..httpClientAdapter = adapter;
      await tester.pumpWidget(ProviderScope(
        overrides: [requestQuotasSupportedProvider.overrideWithValue(false)],
        child: MaterialApp(home: Scaffold(body: BookFormatPanel(
          foreignId: 'fb', title: 'Fixture', instanceId: 'one',
          chooseRequestLibrary: true,
          requestLibraries: const [LibraryChoice(id: 'one', name: 'One')],
          service: RequestService(backendDio: dio),
        ))),
      ));
      await tester.pumpAndSettle();
      adapter.holdSaved = true;
      await tester.tap(_row(first));
      for (var n = 0; n < 50 && adapter.submissionOrder.isEmpty; n++) {
        await tester.pump(const Duration(milliseconds: 1));
      }
      expect(adapter.submissionOrder, [first]);
      await tester.tap(_row(first), warnIfMissed: false);
      await tester.tap(_row(second));
      for (var n = 0; n < 50 && adapter.submissionOrder.length < 2; n++) {
        await tester.pump(const Duration(milliseconds: 1));
      }
      expect(adapter.submissionOrder, [first, second]);
      adapter.release(first);
      adapter.release(second);
      adapter.saved.complete();
      await tester.pumpAndSettle();
    });
  }


  testWidgets(
      'submitting one format leaves the other row tappable and both requests fly',
      (tester) async {
    final adapter = _HeldSubmitAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(
      ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: BookFormatPanel(
            foreignId: 'fb',
            title: 'Flock',
            service: RequestService(backendDio: dio),
          ),
        ),
      )),
    );
    await tester.pumpAndSettle();

    // Fire the eBook request and leave it in flight.
    await tester.tap(_row('ebook'));
    for (var attempt = 0;
        attempt < 50 && adapter.submissionOrder.isEmpty;
        attempt++) {
      await tester.pump(const Duration(milliseconds: 1));
    }
    expect(adapter.submissionOrder, ['ebook']);

    // The audiobook row must still act immediately — a shared busy flag here
    // used to swallow this tap without any feedback.
    await tester.tap(_row('audiobook'));
    for (var attempt = 0;
        attempt < 50 && adapter.submissionOrder.length < 2;
        attempt++) {
      await tester.pump(const Duration(milliseconds: 1));
    }
    expect(adapter.submissionOrder, ['ebook', 'audiobook'],
        reason: 'the second format must submit while the first is in flight');

    adapter.release('ebook');
    adapter.release('audiobook');
    await tester.pumpAndSettle();

    // Both rows settled into their post-request state.
    expect(
      find.descendant(of: _row('ebook'), matching: find.text('Requested')),
      findsOneWidget,
    );
    expect(
      find.descendant(of: _row('audiobook'), matching: find.text('Requested')),
      findsOneWidget,
    );
  });

  testWidgets('a second tap on the in-flight format itself is ignored',
      (tester) async {
    final adapter = _HeldSubmitAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(
      ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(
          body: BookFormatPanel(
            foreignId: 'fb',
            title: 'Flock',
            service: RequestService(backendDio: dio),
          ),
        ),
      )),
    );
    await tester.pumpAndSettle();

    await tester.tap(_row('ebook'));
    for (var attempt = 0;
        attempt < 50 && adapter.submissionOrder.isEmpty;
        attempt++) {
      await tester.pump(const Duration(milliseconds: 1));
    }
    await tester.tap(_row('ebook'), warnIfMissed: false);
    await tester.pump(const Duration(milliseconds: 5));
    expect(adapter.submissionOrder, ['ebook'],
        reason: 'the same format must never double-submit');

    adapter.release('ebook');
    await tester.pumpAndSettle();
  });
}

class _ChooserGateAdapter implements HttpClientAdapter {
  _ChooserGateAdapter(this.ambiguous, {this.savedForbidden = false});
  final bool ambiguous, savedForbidden;
  bool blocked = false;
  int posts = 0, checks = 0;
  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    ResponseBody json(Map<String, dynamic> body) => ResponseBody.fromString(
      jsonEncode(body),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
    if (options.method == 'POST') {
      posts++;
      return json({'success': true, 'status': 'pending'});
    }
    if (options.path == '/api/requests/delivery-status') {
      if (blocked && savedForbidden) return ResponseBody.fromString('{}', 403);
      return json({'success': true, 'delivery': []});
    }
    checks++;
    if (blocked && savedForbidden) {
      return json({
        'status': 'unavailable',
        'book_formats': {'ebook': 'unavailable', 'audiobook': 'unavailable'},
      });
    }
    if (blocked && !ambiguous) return ResponseBody.fromString('{}', 403);
    if (blocked) {
      return json({
        'status': 'unavailable',
        'status_known': false,
        'status_unknown_reason': 'identity_ambiguous',
      });
    }
    return json({
      'status': 'unavailable',
      'book_formats': {'ebook': 'unavailable', 'audiobook': 'unavailable'},
    });
  }

  @override
  void close({bool force = false}) {}
}
