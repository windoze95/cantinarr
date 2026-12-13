import 'dart:async';

import 'package:cantinarr/features/request/data/request_service.dart';
import 'package:cantinarr/features/request/ui/request_options_sheet.dart';
import 'package:cantinarr/l10n/app_localizations.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import '../support/destination_evidence.dart';

/// The request sheet's Library section: shown only for multi-library users,
/// switching libraries refetches that library's own quality profiles (and
/// drops a stale profile pick), and the submitted result names the library.
void main() {
  const options = RequestOptions(
    canChooseSeason: false,
    canChooseQuality: true,
    defaultSeasonScope: SeasonScope.all,
    qualityProfiles: [
      QualityProfileOption(id: 6, name: 'HD-720p'),
      QualityProfileOption(id: 7, name: 'HD-1080p'),
    ],
  );
  const twoLibraries = [
    LibraryChoice(id: 'radarr-main', name: 'Movies'),
    LibraryChoice(id: 'radarr-4k', name: '4K Movies'),
  ];

  // Opens the sheet and returns a getter for the awaited pop result (the
  // result only materializes once the sheet closes, so a plain return value
  // captured at open time would always be null).
  Future<RequestOptionsResult? Function()> openSheet(
    WidgetTester tester, {
    RequestOptions? initialOptions = options,
    List<LibraryChoice> libraries = twoLibraries,
    String selectedLibraryId = 'radarr-main',
    Future<RequestOptions?> Function(String libraryId)? onLibraryOptions,
    Locale? locale,
  }) async {
    RequestOptionsResult? result;
    await loadDestinationEvidenceFont(tester);
    await tester.pumpWidget(
      destinationEvidenceFrame(MaterialApp(
        theme: destinationEvidenceTheme(),
        debugShowCheckedModeBanner: false,
        locale: locale,
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Builder(
            builder: (context) => Center(
              child: ElevatedButton(
                onPressed: () async {
                  result = await showModalBottomSheet<RequestOptionsResult>(
                    context: context,
                    builder: (_) => RequestOptionsSheet(
                      options: initialOptions,
                      libraries: libraries,
                      selectedLibraryId: selectedLibraryId,
                      onLibraryOptions: onLibraryOptions,
                    ),
                  );
                },
                child: const Text('open'),
              ),
            ),
          ),
        ),
      )),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    return () => result;
  }

  RequestOptions destinationOptions(
          String instance, String revision, String label) =>
      RequestOptions.fromJson({
        'request_destinations': true,
        'destination_applicable': true,
        'can_choose_destination': true,
        'destination_instance_id': instance,
        'destination_revision': revision,
        'default_destination_key': 'default',
        'destinations': [
          {'key': 'default', 'label': label},
          {'key': '$revision-archive', 'label': 'Archive'},
        ],
      });

  testWidgets('new titles show the permitted folder independently of quality',
      (tester) async {
    final result = await openSheet(tester,
        initialOptions:
            destinationOptions('radarr-main', 'first-review', 'Family'));
    expect(find.text('Destination'), findsOneWidget);
    await tester.tap(find.byType(DropdownButtonFormField<String>));
    await tester.pumpAndSettle();
    expect(find.text('Archive'), findsOneWidget);
    await captureDestinationEvidence(tester, '04-requester-picker');
    await tester.tap(find.text('Archive'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Request'));
    await tester.pumpAndSettle();
    expect(result()?.destination?.toJson(), {
      'destination_revision': 'first-review',
      'destination_key': 'first-review-archive',
    });
  });

  testWidgets(
      'A to B to A clears folder, blocks on failure and ignores late reads',
      (tester) async {
    final reads = <Completer<RequestOptions?>>[];
    final result = await openSheet(tester,
        initialOptions: destinationOptions('radarr-main', 'old-a', 'Family'),
        onLibraryOptions: (_) {
      final read = Completer<RequestOptions?>();
      reads.add(read);
      return read.future;
    });
    await tester.tap(find.byType(DropdownButtonFormField<String>));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Archive'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('4K Movies'));
    await tester.pump(const Duration(milliseconds: 150));
    expect(find.text('Archive'), findsNothing);
    await captureDestinationEvidence(tester, '05-library-reset-loading');
    await tester.tap(find.text('Movies'));
    await tester.pump();
    reads[1].complete(null);
    await tester.pumpAndSettle();
    final request = find.widgetWithText(ElevatedButton, 'Request');
    expect(tester.widget<ElevatedButton>(request).onPressed, isNull);
    await captureDestinationEvidence(tester, '06-options-unverified');
    await tester.tap(find.text('Reload options'));
    await tester.pump();
    reads[2]
        .complete(destinationOptions('radarr-main', 'new-a', 'Family again'));
    reads[0]
        .complete(destinationOptions('radarr-4k', 'late-b', 'Wrong sibling'));
    await tester.pumpAndSettle();
    expect(find.text('Wrong sibling'), findsNothing);
    expect(find.textContaining('Family again'), findsOneWidget);
    expect(find.text('Archive'), findsNothing);
    await captureDestinationEvidence(tester, '07-options-reloaded');
    await tester.tap(request);
    await tester.pumpAndSettle();
    expect(result()?.destination?.toJson(), {'destination_revision': 'new-a'});
  });

  testWidgets('French options show the failure and recovery controls',
      (tester) async {
    await openSheet(
      tester,
      locale: const Locale('fr'),
      initialOptions: null,
      onLibraryOptions: (id) async =>
          destinationOptions(id, 'fresh', 'Famille'),
    );
    expect(
      find.text(
          'Impossible de vérifier les options de demande pour cette bibliothèque.'),
      findsOneWidget,
    );
    await tester.tap(find.text('Recharger les options'));
    await tester.pumpAndSettle();
    expect(find.text('Automatique · Famille'), findsOneWidget);
  });

  testWidgets(
      'multi-library sheet offers the Library section and submits the '
      'selected library', (tester) async {
    final result = await openSheet(tester);

    expect(find.text('Library'), findsOneWidget);
    expect(find.text('Movies'), findsOneWidget);
    expect(find.text('4K Movies'), findsOneWidget);

    await tester.tap(find.text('4K Movies'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Request'));
    await tester.pumpAndSettle();

    expect(result()?.instanceId, 'radarr-4k');
  });

  testWidgets(
      'selecting a library refetches its own quality profiles and drops the '
      'stale pick', (tester) async {
    final requestedLibraries = <String>[];
    final result = await openSheet(
      tester,
      onLibraryOptions: (libraryId) async {
        requestedLibraries.add(libraryId);
        return const RequestOptions(
          canChooseSeason: false,
          canChooseQuality: true,
          defaultSeasonScope: SeasonScope.all,
          qualityProfiles: [
            QualityProfileOption(id: 7, name: '4K Remux'),
          ],
        );
      },
    );

    await tester.tap(find.byType(DropdownButtonFormField<int?>));
    await tester.pumpAndSettle();
    expect(find.text('HD-720p'), findsOneWidget);
    expect(find.text('4K Remux'), findsNothing);
    await tester.tap(find.text('HD-1080p'));
    await tester.pumpAndSettle();

    await tester.tap(find.text('4K Movies'));
    await tester.pumpAndSettle();
    expect(requestedLibraries, ['radarr-4k']);

    // The refetched library's profile list replaced the original.
    await tester.tap(find.byType(DropdownButtonFormField<int?>));
    await tester.pumpAndSettle();
    expect(find.text('4K Remux'), findsOneWidget);
    expect(find.text('HD-1080p'), findsNothing);
    expect(find.text('HD-720p'), findsNothing);
    await tester.tap(find.text('Default').last);
    await tester.pumpAndSettle();

    await tester.tap(find.text('Request'));
    await tester.pumpAndSettle();
    expect(result()?.instanceId, 'radarr-4k');
    expect(result()?.qualityProfileId, isNull);
  });

  testWidgets('a single-library user never sees the Library section',
      (tester) async {
    await openSheet(
      tester,
      libraries: const [LibraryChoice(id: 'radarr-main', name: 'Movies')],
    );

    expect(find.text('Library'), findsNothing);
    expect(find.text('Movies'), findsNothing);
  });

  testWidgets('TV picker clears a profile ID also allowed by a sibling',
      (tester) async {
    final result = await openSheet(
      tester,
      libraries: const [
        LibraryChoice(id: 'sonarr-main', name: 'TV'),
        LibraryChoice(id: 'sonarr-remux', name: 'TV Remux'),
      ],
      selectedLibraryId: 'sonarr-main',
      onLibraryOptions: (id) async {
        expect(id, 'sonarr-remux');
        return const RequestOptions(
          canChooseSeason: false,
          canChooseQuality: true,
          defaultSeasonScope: SeasonScope.all,
          qualityProfiles: [QualityProfileOption(id: 7, name: 'Sibling 1080p')],
        );
      },
    );
    final quality = find.byType(DropdownButtonFormField<int?>);
    await tester.tap(quality);
    await tester.pumpAndSettle();
    expect(find.text('4K'), findsNothing);
    await tester.tap(find.text('HD-1080p'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('TV Remux'));
    await tester.pumpAndSettle();
    expect(tester.widget<DropdownButtonFormField<int?>>(quality).initialValue,
        isNull);
    expect(find.text('HD-1080p'), findsNothing);
    await tester.tap(find.text('Request'));
    await tester.pumpAndSettle();
    expect(result()?.instanceId, 'sonarr-remux');
    expect(result()?.qualityProfileId, isNull);
  });

  testWidgets('switching libraries waits for options and discards late reads',
      (tester) async {
    final pending = <Completer<RequestOptions?>>[];
    final result = await openSheet(tester, onLibraryOptions: (_) {
      final completer = Completer<RequestOptions?>();
      pending.add(completer);
      return completer.future;
    });
    await tester.tap(find.text('4K Movies'));
    await tester.pump();
    expect(
        tester
            .widget<ElevatedButton>(
                find.widgetWithText(ElevatedButton, 'Request'))
            .onPressed,
        isNull);
    expect(find.byType(DropdownButtonFormField<int?>), findsNothing);
    await tester.tap(find.text('Movies'));
    await tester.pump();
    pending.last.complete(options);
    await tester.pumpAndSettle();
    // The earlier read finishing later must not install another library's policy.
    pending.first.complete(const RequestOptions(
        canChooseSeason: true,
        canChooseQuality: false,
        defaultSeasonScope: SeasonScope.all,
        qualityProfiles: []));
    await tester.pumpAndSettle();
    expect(find.text('Seasons'), findsNothing);
    expect(find.byType(DropdownButtonFormField<int?>), findsOneWidget);
    await tester.tap(find.text('Request'));
    await tester.pumpAndSettle();
    expect(result()?.instanceId, 'radarr-main');
    expect(result()?.qualityProfileId, isNull);
  });
}
