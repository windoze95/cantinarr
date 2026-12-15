import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:cantinarr/features/request/logic/request_quota_provider.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:cantinarr/features/discover/data/tmdb_models.dart';
import 'package:cantinarr/features/media_detail/ui/season_table.dart';
import 'package:cantinarr/features/request/data/request_service.dart'
    hide RequestOptions;
import 'package:cantinarr/features/request/logic/request_provider.dart';
import 'package:cantinarr/features/request/data/request_destination.dart';
import 'package:cantinarr/features/request/ui/request_options_sheet.dart';

/// The season picker must be request-capable only for users the server allows
/// to choose seasons (can_choose_season). For everyone else the server ignores
/// an explicit season list, so showing checkboxes and a submit button would be
/// a silent no-op.
void main() {
  const seasons = [
    Season(id: 1, seasonNumber: 1, name: 'Season 1', episodeCount: 10),
    Season(id: 2, seasonNumber: 2, name: 'Season 2', episodeCount: 8),
  ];

  RequestNotifier notifier({RequestState? state, _Adapter? adapter, int tmdbId = 123}) =>
      RequestNotifier(
        service: RequestService(backendDio: Dio()
          ..httpClientAdapter = adapter ?? _Adapter()),
        tmdbId: tmdbId,
        mediaType: MediaType.tv,
      )..state = state ?? const RequestState(hasStatus: true);

  Widget host(SeasonTable table) => ProviderScope(overrides: [requestQuotasSupportedProvider.overrideWithValue(false)], child: MaterialApp(
        home: Scaffold(body: SingleChildScrollView(child: table)),
      ));

  testWidgets('playable season counts preserve accepted target work', (tester) async {
    final n = notifier(state: const RequestState(hasStatus: true, status: RequestStatus.requested,
      seasons: [RequestSeasonStatus(seasonNumber: 1, status: RequestStatus.requested)],
      availability: MediaAvailability(status: RequestStatus.partial, seasons: [
        RequestSeasonStatus(seasonNumber: 1, status: RequestStatus.partial, episodeFileCount: 3, episodeCount: 10),
      ])));
    addTearDown(n.dispose);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    expect(find.text('Partial'), findsOneWidget);
    expect(find.text('Request in this library: Requested'), findsOneWidget);
    final first = tester.widget<Checkbox>(find.byType(Checkbox).first);
    expect(first.value, isTrue);
    expect(first.onChanged, isNull);
  });

  testWidgets('season choice allowed: checkboxes, chips and submit render',
      (tester) async {
    await tester.pumpWidget(host(SeasonTable(
      seasons: seasons,
      notifier: notifier(),
    )));

    expect(find.byType(Checkbox), findsNWidgets(2));
    expect(find.text('All'), findsOneWidget);
    expect(find.text('Select seasons to request'), findsOneWidget);
  });

  testWidgets('season choice not allowed: table is status-only',
      (tester) async {
    await tester.pumpWidget(host(SeasonTable(
      seasons: seasons,
      notifier: notifier(),
      canRequest: false,
    )));

    // Season rows still render (status display)...
    expect(find.text('Season 1'), findsOneWidget);
    expect(find.text('Season 2'), findsOneWidget);
    // ...but every request affordance is gone.
    expect(find.byType(Checkbox), findsNothing);
    expect(find.text('All'), findsNothing);
    expect(find.text('Select seasons to request'), findsNothing);
    expect(find.byType(ElevatedButton), findsNothing);
  });

  for (final confirm in [false, true]) {
    testWidgets('season submit waits for destination confirmation: $confirm', (tester) async {
      final adapter = _Adapter();
      final n = notifier(adapter: adapter);
      final confirmation = Completer<RequestOptionsResult?>();
      await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n,
          confirmDestination: () => confirmation.future)));
      await tester.tap(find.text('All'));
      await tester.pump();
      await tester.tap(find.text('Request 2 seasons'));
      await tester.pump();
      expect(adapter.posts, isEmpty);
      if (confirm) {
        n.instanceId = 'confirmed-library';
        n.state = const RequestState(hasStatus: true);
      }
      confirmation.complete(
        confirm ? const RequestOptionsResult(
          instanceId: 'confirmed-library',
          qualityProfileId: 7,
          destination: DestinationSelection('season-revision', key: 'season-root'),
        ) : null,
      );
      await tester.pumpAndSettle();
      if (confirm) {
        expect(adapter.posts.single['instance_id'], 'confirmed-library');
        expect(adapter.posts.single['seasons'], [1, 2]);
        expect(adapter.posts.single['quality_profile_id'], 7);
        expect(adapter.posts.single['destination_key'], 'season-root');
        expect(adapter.posts.single['destination_revision'], 'season-revision');
      } else {
        expect(adapter.posts, isEmpty);
      }
    });
  }

  testWidgets('new destination status blocks covered seasons before writing', (tester) async {
    final adapter = _Adapter();
    final n = notifier(adapter: adapter);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n,
        confirmDestination: () async {
          n.instanceId = 'covered-library';
          n.state = const RequestState(hasStatus: true, status: RequestStatus.available);
           return const RequestOptionsResult();
        })));
    await tester.tap(find.text('All'));
    await tester.pump();
    await tester.tap(find.text('Request 2 seasons'));
    await tester.pumpAndSettle();
    expect(adapter.posts, isEmpty);
  });

  testWidgets('unverified seasons are unknown, unchecked and never selected', (tester) async {
    final n = notifier(state: RequestState(hasStatus: true, seasons: [
      RequestSeasonStatus.fromJson({'season_number': 1, 'status_known': false}),
      const RequestSeasonStatus(seasonNumber: 2),
    ]));
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    expect(find.text('Unknown'), findsOneWidget);
    expect(find.text('Not added'), findsOneWidget);
    var boxes = tester.widgetList<Checkbox>(find.byType(Checkbox)).toList();
    expect(boxes.first.value, isFalse);
    expect(boxes.first.onChanged, isNull);
    await tester.tap(find.text('All'));
    await tester.pump();
    boxes = tester.widgetList<Checkbox>(find.byType(Checkbox)).toList();
    expect(boxes.map((b) => b.value), [false, true]);
  });

  testWidgets('a newly blocked match clears selection before an old submit can run', (tester) async {
    final adapter = _Adapter();
    final n = notifier(adapter: adapter);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    await tester.tap(find.text('All'));
    await tester.pump();
    final submit = tester.widget<ElevatedButton>(find.byType(ElevatedButton)).onPressed!;
    n.state = const RequestState(hasStatus: true, seasons: [
      RequestSeasonStatus(seasonNumber: 1, requestBlockedReason: 'tv_match_paused'),
      RequestSeasonStatus(seasonNumber: 2, requestBlockedReason: 'tv_seasons_unmapped'),
    ]);
    submit();
    await tester.pumpAndSettle();
    expect(adapter.posts, isEmpty);
    expect(tester.widgetList<Checkbox>(find.byType(Checkbox))
        .every((b) => b.value == false && b.onChanged == null), isTrue);
  });

  testWidgets('the only unreleased, requested season cannot be selected',
      (tester) async {
    final adapter = _Adapter();
    final n = notifier(adapter: adapter, state: const RequestState(
      hasStatus: true,
      status: RequestStatus.requested,
      seasons: [RequestSeasonStatus(
        seasonNumber: 1, status: RequestStatus.requested,
      )],
    ));
    await tester.pumpWidget(host(SeasonTable(
      seasons: const [Season(
        id: 1, seasonNumber: 1, name: 'Season 1',
        episodeCount: 8, airDate: '2026-12-01',
      )],
      notifier: n,
    )));

    expect(find.text('Requested'), findsOneWidget);
    final checkbox = tester.widget<Checkbox>(find.byType(Checkbox));
    expect(checkbox.value, isTrue);
    expect(checkbox.onChanged, isNull);
    expect(find.byType(ActionChip), findsNothing);
    expect(find.byType(ElevatedButton), findsNothing);
    await tester.tap(find.text('Season 1 · 2026'));
    await tester.pump();
    expect(adapter.posts, isEmpty);
  });

  for (final status in [RequestStatus.available, RequestStatus.requested,
      RequestStatus.downloading, RequestStatus.pending]) {
    testWidgets('${status.name} without a breakdown is status-only',
        (tester) async {
      await tester.pumpWidget(host(SeasonTable(
        seasons: seasons,
        notifier: notifier(state: RequestState(hasStatus: true, status: status)),
      )));
      expect(tester.widgetList<Checkbox>(find.byType(Checkbox))
          .every((c) => c.value == true && c.onChanged == null), isTrue);
      expect(find.byType(ActionChip), findsNothing);
      expect(find.byType(ElevatedButton), findsNothing);
    });
  }

  testWidgets('pending approval also blocks a stale season breakdown',
      (tester) async {
    await tester.pumpWidget(host(SeasonTable(
      seasons: seasons,
      notifier: notifier(state: const RequestState(
        hasStatus: true, status: RequestStatus.pending,
        seasons: [RequestSeasonStatus(seasonNumber: 1)],
      )),
    )));
    expect(find.text('Pending'), findsNWidgets(2));
    expect(find.byType(ElevatedButton), findsNothing);
  });

  for (final playback in [false, true]) {
    for (final sparse in [false, true]) {
      testWidgets('pending [1, 3] stays scoped (playback: $playback, sparse: $sparse)',
          (tester) async {
        final refresh = Completer<ResponseBody>();
        final adapter = _Adapter()
          ..postStatus = 'pending'
          ..statusGate = refresh;
        final n = notifier(adapter: adapter, tmdbId: 70102)
          ..instanceId = 'tv-default'
          ..state = const RequestState(hasStatus: true);
        addTearDown(n.dispose);
        await tester.pumpWidget(host(SeasonTable(
          seasons: lanternSeasons,
          notifier: n,
          title: 'Lantern Station',
          tvdbId: 71002,
          usePlaybackAvailability: playback,
          confirmDestination: () async => const RequestOptionsResult(
            instanceId: 'tv-default',
            destination: DestinationSelection('tv-default-r1', key: 'archive-folder'),
          ),
        )));

        await tester.tap(find.text('Season 1'));
        await tester.tap(find.text('Season 3'));
        await tester.pump();
        final oldQuickSelect = tester.widget<ActionChip>(
          find.widgetWithText(ActionChip, 'All'),
        ).onPressed!;
        final oldSubmit = tester.widget<ElevatedButton>(
          find.widgetWithText(ElevatedButton, 'Request 2 seasons'),
        ).onPressed!;
        await tester.tap(find.text('Request 2 seasons'));
        await tester.pumpAndSettle();
        expect(adapter.postPaths, ['/api/requests']);
        expect(adapter.posts, [
          {
            'tmdb_id': 70102,
            'media_type': 'tv',
            'title': 'Lantern Station',
            'tvdb_id': 71002,
            'instance_id': 'tv-default',
            'destination_key': 'archive-folder',
            'destination_revision': 'tv-default-r1',
            'seasons': [1, 3],
          },
        ]);
        expect(adapter.readPaths, ['/api/requests/70102/status']);
        expect(n.state.isCheckingStatus, isTrue);

        refresh.complete(_response({
          'status': 'pending',
          'seasons': [
            {'season_number': 1, 'status': 'pending'},
            if (!sparse) {'season_number': 2, 'status': 'unavailable'},
            {'season_number': 3, 'status': 'pending'},
          ],
          if (playback)
            'availability': {
              'status': 'unavailable',
              'seasons': [
                for (final number in [1, 2, 3])
                  {'season_number': number, 'status': 'unavailable'},
              ],
            },
        }));
        await tester.pumpAndSettle();
        expect(n.state.hasStatus, isTrue);
        expect(n.state.status, RequestStatus.pending);

        final pendingLabel =
            playback ? 'Request in this library: Pending Approval' : 'Pending';
        for (final number in [2, 1, 3]) {
          final row = tester.widget<InkWell>(lanternRow(number));
          final box = tester.widget<Checkbox>(
            find.descendant(of: lanternRow(number), matching: find.byType(Checkbox)),
          );
          expect(row.onTap, isNull);
          expect(box.onChanged, isNull);
          expect(box.value, number != 2, reason: 'Season $number');
          expect(
            find.descendant(of: lanternRow(number), matching: find.text(pendingLabel)),
            number == 2 ? findsNothing : findsOneWidget,
          );
        }
        expect(find.descendant(of: lanternRow(2), matching: find.text('Pending')), findsNothing);
        expect(
          find.descendant(
            of: lanternRow(2),
            matching: find.text(sparse && !playback ? 'Unknown' : 'Not added'),
          ),
          findsOneWidget,
        );
        await tester.tap(find.text('Season 2'));
        oldQuickSelect();
        oldSubmit();
        await tester.pumpAndSettle();
        expect(find.byType(ActionChip), findsNothing);
        expect(find.byType(ElevatedButton), findsNothing);
        expect(adapter.posts, hasLength(1));
      });
    }
  }

  for (final stale in [false, true]) {
    testWidgets('pending keeps its fallback with ${stale ? 'stale' : 'ambiguous'} rows',
        (tester) async {
      final n = notifier(state: RequestState(
        hasStatus: !stale,
        status: RequestStatus.pending,
        seasons: [
          const RequestSeasonStatus(seasonNumber: 1, status: RequestStatus.pending),
          if (!stale) const RequestSeasonStatus(seasonNumber: 1),
        ],
      ));
      addTearDown(n.dispose);
      await tester.pumpWidget(host(SeasonTable(seasons: lanternSeasons, notifier: n)));
      expect(find.text('Pending'), findsNWidgets(3));
      expect(tester.widgetList<Checkbox>(find.byType(Checkbox))
          .every((box) => box.value == true && box.onChanged == null), isTrue);
      expect(find.byType(ActionChip), findsNothing);
    });
  }

  testWidgets('pending preserves playback counts, blockers and partial eligibility',
      (tester) async {
    final n = notifier(state: const RequestState(
      hasStatus: true,
      status: RequestStatus.pending,
      seasons: [
        RequestSeasonStatus(seasonNumber: 1, status: RequestStatus.pending),
        RequestSeasonStatus(seasonNumber: 2),
        RequestSeasonStatus(seasonNumber: 4, requestBlockedReason: 'tv_match_paused'),
      ],
      availability: MediaAvailability(status: RequestStatus.partial, seasons: [
        RequestSeasonStatus(seasonNumber: 1, status: RequestStatus.available,
            episodeFileCount: 10, episodeCount: 10),
        RequestSeasonStatus(seasonNumber: 2, status: RequestStatus.partial,
            episodeFileCount: 3, episodeCount: 10),
        RequestSeasonStatus(seasonNumber: 3, status: RequestStatus.partial,
            episodeFileCount: 4, episodeCount: 10),
      ]),
    ));
    addTearDown(n.dispose);
    await tester.pumpWidget(host(SeasonTable(
      seasons: const [...lanternSeasons, Season(id: 4, seasonNumber: 4, name: 'Season 4')],
      notifier: n,
    )));
    expect(find.text('Available'), findsOneWidget);
    expect(find.text('Request in this library: Pending Approval'), findsOneWidget);
    expect(find.text('Partial'), findsNWidgets(2));
    for (final ratio in ['10/10', '3/10', '4/10']) {
      expect(find.textContaining(ratio), findsOneWidget);
    }
    final boxes = tester.widgetList<Checkbox>(find.byType(Checkbox)).toList();
    expect(boxes.map((box) => box.value), [true, false, false, false]);
    expect(boxes.map((box) => box.onChanged != null), [false, true, false, false]);
    expect(find.textContaining('Could not verify this season'), findsOneWidget);
    await tester.tap(find.text('All'));
    await tester.pump();
    expect(find.text('Request 1 season'), findsOneWidget);
  });

  testWidgets('quick selection and submission include only actionable seasons',
      (tester) async {
    final statuses = [RequestStatus.available, RequestStatus.requested,
      RequestStatus.downloading, RequestStatus.pending, RequestStatus.partial,
      RequestStatus.unavailable, RequestStatus.denied];
    final adapter = _Adapter();
    await tester.pumpWidget(host(SeasonTable(
      // Season 8 is newly announced and absent from Sonarr's breakdown.
      seasons: [for (var i = 1; i <= 8; i++) Season(
        id: i, seasonNumber: i, name: 'Season $i', airDate: '2100-01-01',
      )],
      notifier: notifier(adapter: adapter, state: RequestState(
        hasStatus: true, status: RequestStatus.requested,
        seasons: [for (var i = 0; i < statuses.length; i++)
          RequestSeasonStatus(seasonNumber: i + 1, status: statuses[i])],
      )),
    )));
    List<int> selected() {
      final boxes = tester.widgetList<Checkbox>(find.byType(Checkbox)).toList();
      return [for (var i = 0; i < boxes.length; i++)
        if (boxes[i].onChanged != null && boxes[i].value == true) i + 1];
    }
    await tester.tap(find.text('First'));
    await tester.pump();
    expect(selected(), [5]);
    await tester.tap(find.text('Latest'));
    await tester.pump();
    expect(selected(), [8]);
    await tester.tap(find.text('All'));
    await tester.pump();
    expect(selected(), [5, 6, 7, 8]);
    await tester.ensureVisible(find.text('Request 4 seasons'));
    await tester.tap(find.text('Request 4 seasons'));
    await tester.pumpAndSettle();
    expect(adapter.posts.single['seasons'], [5, 6, 7, 8]);
  });

  testWidgets('status changes remove selections and guard an old submit callback',
      (tester) async {
    final adapter = _Adapter();
    final n = notifier(adapter: adapter);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    await tester.tap(find.text('All'));
    await tester.pump();
    final submit = tester.widget<ElevatedButton>(find.byType(ElevatedButton))
        .onPressed!;
    n.state = const RequestState(hasStatus: true, status: RequestStatus.requested);
    submit(); // A tap may arrive before the next frame paints the new status.
    await tester.pumpAndSettle();
    expect(adapter.posts, isEmpty);
    n.state = const RequestState(hasStatus: true);
    await tester.pump();
    expect(find.text('Select seasons to request'), findsOneWidget);
    expect(tester.widgetList<Checkbox>(find.byType(Checkbox))
        .every((c) => c.value == false), isTrue);
  });

  testWidgets('library changes clear selection and ignore an old status read',
      (tester) async {
    final adapter = _Adapter();
    final n = notifier(adapter: adapter);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    await tester.tap(find.text('All'));
    await tester.pump();
    adapter.statusGate = Completer<ResponseBody>();
    final oldRead = n.checkStatus();
    await tester.pump();
    n.instanceId = 'sonarr-4k';
    final oldGate = adapter.statusGate!;
    adapter.statusGate = null;
    adapter.detail = {'status': 'unavailable'};
    final newRead = n.checkStatus();
    await tester.pumpAndSettle();
    await newRead;
    oldGate.complete(_response({'status': 'requested'}));
    await oldRead;
    await tester.pumpAndSettle();
    expect(n.state.status, RequestStatus.unavailable);
    expect(find.text('Select seasons to request'), findsOneWidget);
    expect(tester.widgetList<Checkbox>(find.byType(Checkbox))
        .every((c) => c.value == false), isTrue);
    await tester.tap(find.text('First'));
    await tester.pump();
    await tester.tap(find.text('Request 1 season'));
    await tester.pumpAndSettle();
    expect(adapter.posts.single['instance_id'], 'sonarr-4k');
    expect(adapter.posts.single['seasons'], [1]);
  });

  testWidgets('submission stays blocked through readback and a failed refresh',
      (tester) async {
    final adapter = _Adapter()..statusGate = Completer<ResponseBody>();
    final n = notifier(adapter: adapter);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    await tester.tap(find.text('All'));
    await tester.pump();
    final submit = tester.widget<ElevatedButton>(find.byType(ElevatedButton))
        .onPressed!;
    submit();
    await tester.pumpAndSettle();
    expect(n.state.isCheckingStatus, isTrue);
    submit();
    expect(adapter.posts, hasLength(1));
    expect(tester.widgetList<Checkbox>(find.byType(Checkbox))
        .every((c) => c.onChanged == null), isTrue);
    adapter.statusGate!.complete(_response({'error': 'offline'}, code: 503));
    await tester.pumpAndSettle();
    expect(n.state.error, 'Could not check status');
    expect(n.state.hasStatus, isFalse);
    submit();
    await tester.pump();
    expect(adapter.posts, hasLength(1));
  });

  testWidgets('quota refusal preserves seasons until the user reduces them', (tester) async {
    final adapter = _Adapter()..quotaRefusal = true;
    final n = notifier(adapter: adapter);
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    await tester.tap(find.text('All'));
    await tester.pump();
    await tester.tap(find.text('Request 2 seasons'));
    await tester.pumpAndSettle();
    expect(n.state.error, isNull);
    expect(n.state.canReportProblem, isFalse);
    expect(find.descendant(of: find.byType(SnackBar),
        matching: find.text('TV season request limit reached.')), findsOneWidget);
    expect(find.textContaining('remaining'), findsNothing);
    expect(tester.widgetList<Checkbox>(find.byType(Checkbox)).every((c) => c.value == true), isTrue);
    await tester.tap(find.text('First'));
    await tester.pump();
    expect(find.text('Request 1 season'), findsOneWidget);
    expect(adapter.posts.single['seasons'], [1, 2]);
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
    expect(find.text('TV season request limit reached.'), findsNothing);
  });

  testWidgets('a coarse request also refreshes existing season rows',
      (tester) async {
    final adapter = _Adapter()..detail = {
      'status': 'requested',
      'seasons': [
        {'season_number': 1, 'status': 'requested'},
        {'season_number': 2, 'status': 'unavailable'},
      ],
    };
    final n = notifier(adapter: adapter, state: const RequestState(
      hasStatus: true, seasons: [RequestSeasonStatus(seasonNumber: 1)],
    ));
    await tester.pumpWidget(host(SeasonTable(seasons: seasons, notifier: n)));
    final request = n.request(seasonScope: 'first');
    await tester.pumpAndSettle();
    expect(await request, isTrue);
    final boxes = tester.widgetList<Checkbox>(find.byType(Checkbox)).toList();
    expect(boxes[0].value, isTrue);
    expect(boxes[0].onChanged, isNull);
    expect(boxes[1].onChanged, isNotNull);
    expect(adapter.posts, hasLength(1));
    expect(adapter.posts.single['season_scope'], 'first');
  });
}

ResponseBody _response(Map<String, dynamic> body, {int code = 200}) =>
    ResponseBody.fromString(jsonEncode(body), code,
      headers: {'content-type': ['application/json']});

const lanternSeasons = [
  Season(id: 1, seasonNumber: 1, name: 'Season 1'),
  Season(id: 2, seasonNumber: 2, name: 'Season 2'),
  Season(id: 3, seasonNumber: 3, name: 'Season 3'),
];

Finder lanternRow(int number) => find.widgetWithText(InkWell, 'Season $number');

class _Adapter implements HttpClientAdapter {
  final posts = <Map<String, dynamic>>[];
  final postPaths = <String>[];
  final readPaths = <String>[];
  String postStatus = 'requested';
  Map<String, dynamic> detail = {'status': 'requested'};
  Completer<ResponseBody>? statusGate;
  bool quotaRefusal = false;

  @override
  Future<ResponseBody> fetch(RequestOptions options, Stream<Uint8List>? stream,
      Future<void>? cancelFuture) async {
    if (options.method == 'POST') {
      postPaths.add(options.path);
      posts.add(Map<String, dynamic>.from(options.data as Map));
      if (quotaRefusal) {
        return _response({'code': 'request_quota_exceeded',
          'error': 'TV seasons: 2 requested, 1 remaining.',
          'allowances': [{'media_type': 'tv', 'count': 3, 'used': 2, 'requested_units': 2}]}, code: 429);
      }
      return _response({'status': postStatus});
    }
    readPaths.add(options.path);
    return statusGate?.future ?? Future.value(_response(detail));
  }

  @override
  void close({bool force = false}) {}
}
