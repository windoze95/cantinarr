import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/settings/ui/user_request_settings_screen.dart';
import 'package:cantinarr/features/settings/ui/request_settings_screen.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

import '../support/destination_evidence.dart';

/// The per-user admin screen: the default-instance dropdowns keep their pin
/// semantics, and the new grants checkboxes (shown only where siblings exist)
/// save additive library access without touching the default.
void main() {
  late _FakeAdapter adapter;

  Future<void> pumpScreen(WidgetTester tester,
      {bool targetIsAdmin = false, bool assignments = false, bool destinations = false}) async {
    tester.view.physicalSize = destinationEvidenceEnabled
        ? const Size(440, 980)
        : const Size(390, 1600);
    tester.view.devicePixelRatio = 1;
    await loadDestinationEvidenceFont(tester);
    addTearDown(() {
      tester.view.resetPhysicalSize();
      tester.view.resetDevicePixelRatio();
    });
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'));
    dio.httpClientAdapter = adapter;
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          authProvider.overrideWith(() => _FakeAuthNotifier(_adminState(assignments: assignments, destinations: destinations))),
          backendClientProvider.overrideWithValue(dio),
        ],
        child: destinationEvidenceFrame(MaterialApp(
          theme: destinationEvidenceTheme(),
          debugShowCheckedModeBanner: false,
          home: UserRequestSettingsScreen(
              userId: 7, username: 'alice', targetIsAdmin: targetIsAdmin),
        )),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('destination settings only show for saved assignments', (tester) async {
    adapter = _FakeAdapter(grants: {'radarr': ['radarr-main']});
    await pumpScreen(tester, assignments: true, destinations: true);
    final editor = find.widgetWithText(ListTile, 'Destinations');
    await tester.scrollUntilVisible(editor, 200,
        scrollable: find.byType(Scrollable).first,
        maxScrolls: 8);
    expect(editor, findsOneWidget);
    expect(find.descendant(of: editor, matching: find.text('Movies')), findsOneWidget);
    expect(adapter.requests.where((r) => r.path.endsWith('/destinations')), isEmpty);
  });

  Future<void> scrollTo(WidgetTester tester, Finder finder) async {
    await tester.scrollUntilVisible(finder, 200,
        scrollable: find.byType(Scrollable).first);
    await tester.pumpAndSettle();
  }

  testWidgets('destination modes and picker permission save independently',
      (tester) async {
    adapter = _FakeAdapter(grants: {'radarr': ['radarr-main']});
    await pumpScreen(tester, assignments: true, destinations: true);
    final tile = find.widgetWithText(ListTile, 'Destinations');
    await scrollTo(tester, tile);
    Future<void> openEditor() async {
      await tester.tap(tile);
      await tester.pumpAndSettle();
    }
    Future<void> choose(String label) async {
      await tester.tap(find.text(label));
      await tester.pumpAndSettle();
    }
    final save = find.descendant(
      of: find.byType(AlertDialog),
      matching: find.widgetWithText(ElevatedButton, 'Save'),
    );
    final picker = find.descendant(
      of: find.byType(AlertDialog), matching: find.byType(SwitchListTile));
    final folders = find.descendant(
      of: find.byType(AlertDialog), matching: find.byType(CheckboxListTile));
    List<Map> writes() => adapter.requests
        .where((r) => r.path.endsWith('/destinations') && r.method == 'PUT')
        .map((r) => r.body as Map)
        .toList();

    await openEditor();
    expect(tester.widget<ChoiceChip>(find.widgetWithText(ChoiceChip, 'Default only')).selected, isTrue);
    expect(picker, findsNothing);
    await captureDestinationEvidence(tester, '01-default-only');
    await choose('All folders');
    expect(folders, findsNothing);
    expect(tester.widget<SwitchListTile>(picker).value, isTrue);
    await captureDestinationEvidence(tester, '02-all-folders');
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(writes().single, {
      'policy_revision': 'editor-1',
      'destination_scope': 'all',
      'allow_choice': true,
    });
    await openEditor();
    await choose('Selected folders');
    expect(tester.widget<ElevatedButton>(save).onPressed, isNull);
    await choose('/fixture/family');
    await captureDestinationEvidence(tester, '03-selected-folders');
    await choose('/fixture/family');
    expect(tester.widget<ElevatedButton>(save).onPressed, isNull);
    expect(writes(), hasLength(1));
    await choose('/fixture/family');
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(writes().last['allowed_destination_keys'], ['a']);
    await openEditor();
    expect(tester.widget<CheckboxListTile>(
      find.widgetWithText(CheckboxListTile, '/fixture/family')).value, isTrue);
    await tester.tap(picker);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(writes().last, {
      'policy_revision': 'editor-3',
      'destination_scope': 'restricted',
      'allow_choice': false,
    });
    await openEditor();
    expect(tester.widget<CheckboxListTile>(
      find.widgetWithText(CheckboxListTile, '/fixture/family')).value, isTrue);
    expect(tester.widget<SwitchListTile>(picker).value, isFalse);
    expect(find.text('Default for new requests: /fixture/family'), findsOneWidget);
  });

  testWidgets('instance defaults send a folder key or explicit Automatic',
      (tester) async {
    adapter = _FakeAdapter();
    tester.view.physicalSize = const Size(430, 1100);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(overrides: [
      authProvider.overrideWith(() => _FakeAuthNotifier(_adminState(destinations: true))),
      backendClientProvider.overrideWithValue(dio),
    ], child: const MaterialApp(home: RequestSettingsScreen())));
    await tester.pumpAndSettle();
    final tile = find.widgetWithText(ListTile, 'Destinations').first;
    await scrollTo(tester, tile);
    final picker = find.descendant(
      of: find.byType(AlertDialog),
      matching: find.byType(DropdownButtonFormField<String>),
    );
    for (final choice in ['/fixture/archive', 'Automatic']) {
      await tester.tap(tile);
      await tester.pumpAndSettle();
      await tester.tap(picker);
      await tester.pumpAndSettle();
      await tester.tap(find.text(choice).last);
      await tester.pumpAndSettle();
      await tester.tap(find.descendant(
        of: find.byType(AlertDialog),
        matching: find.widgetWithText(ElevatedButton, 'Save'),
      ));
      await tester.pumpAndSettle();
    }
    final writes = adapter.requests
        .where((r) => r.path.endsWith('/destinations') && r.method == 'PUT')
        .toList();
    expect(writes.map((request) => request.body), [
      {'policy_revision': 'editor-1', 'default_destination_key': 'b'},
      {'policy_revision': 'editor-2', 'default_destination_key': null},
    ]);
  });

  Future<void> save(WidgetTester tester) async {
    await scrollTo(tester, find.widgetWithText(ElevatedButton, 'Save'));
    await tester.tap(find.widgetWithText(ElevatedButton, 'Save'));
    await tester.pumpAndSettle();
  }

  bool requireApprovalIsOn(WidgetTester tester) {
    final chip = tester.widget<ChoiceChip>(find.descendant(
      of: find.ancestor(
          of: find.text('Require approval'), matching: find.byType(Column)),
      matching: find.widgetWithText(ChoiceChip, 'On'),
    ).first);
    return chip.selected;
  }

  for (final (service, media, library) in [
    ('radarr', 'movie', 'Movies'),
    ('sonarr', 'TV', 'TV'),
  ]) {
    testWidgets('allowed profiles are edited for an assigned $service library',
        (tester) async {
      adapter = _FakeAdapter(
        grants: {service: ['$service-main']},
        profileRestrictionService: service,
      );
      await pumpScreen(tester, assignments: true);
      final tile =
          find.widgetWithText(ListTile, 'Allowed $media quality profiles');
      await scrollTo(tester, tile);
      expect(tile, findsOneWidget);
      expect(find.descendant(of: tile, matching: find.text(library)),
          findsOneWidget);

      await tester.tap(tile);
      await tester.pumpAndSettle();
      expect(find.text('Profiles are temporarily unavailable'), findsOneWidget);
      await tester.tap(find.widgetWithText(TextButton, 'Retry'));
      await tester.pumpAndSettle();
      final limit =
          find.widgetWithText(SwitchListTile, 'Limit $media quality profiles');
      await tester.tap(limit);
      await tester.pumpAndSettle();
      final saveProfile = find.widgetWithText(FilledButton, 'Save');
      expect(tester.widget<FilledButton>(saveProfile).onPressed, isNull);
      await tester.tap(find.widgetWithText(CheckboxListTile, '720p'));
      await tester.tap(find.widgetWithText(CheckboxListTile, '1080p'));
      await tester.pumpAndSettle();
      final ultraHd = find.widgetWithText(CheckboxListTile, '4K');
      expect(tester.widget<CheckboxListTile>(ultraHd).value, isFalse);
      await tester.tap(saveProfile);
      await tester.pumpAndSettle();

      final path =
          '/api/admin/users/7/request-settings/$service/$service-main/profiles';
      final writes = adapter.requests.where((r) => r.method == 'PUT');
      expect(writes.single.path, path);
      expect(writes.single.body, {'allowed_profile_ids': [7, 8]});
      await tester.tap(tile);
      await tester.pumpAndSettle();
      expect(tester.widget<CheckboxListTile>(
          find.widgetWithText(CheckboxListTile, '720p')).value, isTrue);
      await tester.tap(limit);
      await tester.pumpAndSettle();
      await tester.tap(saveProfile);
      await tester.pumpAndSettle();
      expect(writes.last.body, {'allowed_profile_ids': []});
    });
  }

  testWidgets('single library assignments and preference revocation save grants first', (tester) async {
    adapter = _FakeAdapter(grants: {'sonarr': ['sonarr-main']}, preferences: {'sonarr': 'sonarr-main'});
    await pumpScreen(tester, assignments: true);
    await scrollTo(tester, find.text('Assigned Sonarr libraries'));
    final tv = find.widgetWithText(CheckboxListTile, 'TV');
    expect(tester.widget<CheckboxListTile>(tv).value, isTrue);
    await tester.tap(tv); await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
    await save(tester);
    final grantsIndex = adapter.requests.indexWhere((r) => r.method == 'PUT' && r.path.endsWith('/instance-grants'));
    final defaultsIndex = adapter.requests.indexWhere((r) => r.method == 'PUT' && r.path.endsWith('/default-instances'));
    expect(grantsIndex, greaterThanOrEqualTo(0));
    expect(defaultsIndex, greaterThan(grantsIndex));
    expect((adapter.requests[grantsIndex].body as Map)['sonarr'], isEmpty);
    expect((adapter.requests[defaultsIndex].body as Map)['sonarr'], isNull);
  });

  testWidgets(
      'grants checkboxes appear beside the default and save additively',
      (tester) async {
    adapter = _FakeAdapter(grants: {
      'radarr': ['radarr-4k'],
    });
    await pumpScreen(tester);

    // The screen loaded past its error state and lists the instance section.
    expect(find.text('Retry'), findsNothing);
    expect(find.text('Allowed movie quality profiles'), findsNothing);
    expect(find.text('Require approval'), findsOneWidget);

    // The section sits below the fold of the settings ListView.
    await tester.scrollUntilVisible(
      find.text('Also grant Radarr libraries'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.pumpAndSettle();

    // Radarr has a sibling, so its grants section renders (checked from the
    // stored grant); single-instance Sonarr gets no grants section.
    expect(find.text('Also grant Radarr libraries'), findsOneWidget);
    expect(find.text('Also grant Sonarr libraries'), findsNothing);
    final fourK = tester.widget<CheckboxListTile>(
        find.widgetWithText(CheckboxListTile, '4K Movies'));
    expect(fourK.value, isTrue);

    // Grant the main library too, then save.
    await tester.tap(find.widgetWithText(CheckboxListTile, 'Movies'));
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(
      find.widgetWithText(ElevatedButton, 'Save'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(ElevatedButton, 'Save'));
    await tester.pumpAndSettle();

    final putGrants = adapter.requests.singleWhere((r) =>
        r.method == 'PUT' && r.path == '/api/admin/users/7/instance-grants');
    final body = putGrants.body as Map<String, dynamic>;
    expect(List.of(body['radarr'] as List)..sort(),
        ['radarr-4k', 'radarr-main']);
    // Every visible type is named so an emptied set clears server-side.
    expect(body.containsKey('sonarr'), isTrue);
    // The default pin was not touched by granting.
    final putDefaults = adapter.requests.singleWhere((r) =>
        r.method == 'PUT' && r.path == '/api/admin/users/7/default-instances');
    expect((putDefaults.body as Map<String, dynamic>)['radarr'], isNull);
  });

  testWidgets(
      'turning the kids account on pre-sets approval and saves the policy first',
      (tester) async {
    adapter = _FakeAdapter();
    await pumpScreen(tester);

    expect(find.text('Kids account'), findsWidgets);
    expect(requireApprovalIsOn(tester), isFalse);
    expect(find.text('Movies up to'), findsNothing);

    await tester.tap(find.byType(SwitchListTile).first);
    await tester.pumpAndSettle();

    // The limits appear on the region's suggested defaults, and approval
    // flipped to On where the admin can still change it.
    expect(find.text('Movies up to'), findsOneWidget);
    expect(find.text('Shows up to'), findsOneWidget);
    expect(find.text('PG'), findsWidgets);
    expect(find.text('TV-PG'), findsWidgets);
    expect(find.text('Hide unrated titles'), findsOneWidget);
    expect(find.text('Hidden genres'), findsOneWidget);
    expect(requireApprovalIsOn(tester), isTrue);

    // Hide Horror for movies.
    await tester.tap(find.widgetWithText(FilterChip, 'Horror'));
    await tester.pumpAndSettle();

    await save(tester);

    final policyPut = adapter.requests.singleWhere((r) =>
        r.method == 'PUT' && r.path == '/api/admin/users/7/content-policy');
    final body = policyPut.body as Map<String, dynamic>;
    expect(body['max_movie_rating'], 'PG');
    expect(body['max_tv_rating'], 'TV-PG');
    expect(body['rating_region'], 'US');
    expect(body['block_unrated'], isTrue);
    expect(body['blocked_movie_genres'], [27]);
    expect(body['blocked_tv_genres'], isEmpty);

    final settingsPut = adapter.requests.singleWhere((r) =>
        r.method == 'PUT' && r.path == '/api/admin/users/7/request-settings');
    expect((settingsPut.body as Map<String, dynamic>)['require_approval'],
        isTrue);
    expect(adapter.requests.indexOf(policyPut),
        lessThan(adapter.requests.indexOf(settingsPut)),
        reason: 'the policy write carries the refusals, so it goes first');
  });

  testWidgets('turning a stored kids account off sends one DELETE and no PUT',
      (tester) async {
    adapter = _FakeAdapter(policy: {
      'max_movie_rating': 'G',
      'max_tv_rating': 'TV-Y',
      'rating_region': 'US',
      'block_unrated': false,
      'blocked_movie_genres': [27],
      'blocked_tv_genres': [],
    });
    await pumpScreen(tester);

    // Loaded on: the limits render from the stored policy.
    expect(find.text('Movies up to'), findsOneWidget);
    expect(find.text('G'), findsWidgets);
    expect(requireApprovalIsOn(tester), isFalse);

    await tester.tap(find.byType(SwitchListTile).first);
    await tester.pumpAndSettle();
    expect(find.text('Movies up to'), findsNothing);
    // Flipping off leaves the approval choice alone.
    expect(requireApprovalIsOn(tester), isFalse);

    await save(tester);

    expect(
        adapter.requests.where((r) => r.path.endsWith('/content-policy') &&
            r.method == 'DELETE'),
        hasLength(1));
    expect(
        adapter.requests.where(
            (r) => r.path.endsWith('/content-policy') && r.method == 'PUT'),
        isEmpty);
  });

  testWidgets('an untouched kids section makes no policy request on save',
      (tester) async {
    adapter = _FakeAdapter();
    await pumpScreen(tester);
    await save(tester);
    expect(
        adapter.requests.where((r) =>
            r.path.endsWith('/content-policy') && r.method != 'GET'),
        isEmpty);
  });

  testWidgets(
      'a policy-only edit can retry a later failure without writing the policy twice',
      (tester) async {
    adapter = _FakeAdapter(policy: {
      'max_movie_rating': 'G',
      'max_tv_rating': 'TV-G',
      'rating_region': 'US',
      'block_unrated': true,
      'blocked_movie_genres': [],
      'blocked_tv_genres': [],
    })
      ..failSettings = true;
    await pumpScreen(tester);
    tester.view.physicalSize = const Size(390, 700);
    await tester.pumpAndSettle();
    await tester.tap(find.byType(SwitchListTile).first);
    await tester.pumpAndSettle();
    final submit = find.widgetWithText(ElevatedButton, 'Save').hitTestable();
    await tester.tap(submit);
    await tester.pumpAndSettle();
    expect(find.widgetWithText(ElevatedButton, 'Save'), findsOneWidget);
    adapter.failSettings = false;
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
    await tester.tap(submit);
    await tester.pumpAndSettle();
    expect(adapter.requests.where((r) => r.method == 'DELETE'), hasLength(1));
    expect(
        adapter.requests.where(
            (r) => r.method == 'PUT' && r.path.endsWith('/request-settings')),
        hasLength(2));
    expect(submit, findsNothing);
  });

  testWidgets('a server without kids accounts hides the section',
      (tester) async {
    adapter = _FakeAdapter(certifications: null);
    await pumpScreen(tester);
    expect(find.text('Kids account'), findsNothing);
    expect(find.text('Require approval'), findsOneWidget);
  });

  testWidgets(
      'an incomplete kids rating scheme keeps the reachable Save disabled',
      (tester) async {
    adapter = _FakeAdapter(certifications: {
      ..._usCatalog,
      'tv': {'US': []}
    });
    await pumpScreen(tester);
    tester.view.physicalSize = const Size(390, 700);
    await tester.pumpAndSettle();
    await tester.tap(find.byType(SwitchListTile).first);
    await tester.pumpAndSettle();
    final save = find.widgetWithText(ElevatedButton, 'Save');
    expect(save, findsOneWidget);
    expect(tester.getRect(save).bottom, inInclusiveRange(640, 700));
    expect(tester.widget<ElevatedButton>(save).onPressed, isNull);
    expect(adapter.requests.where((r) => r.method != 'GET'), isEmpty);
  });

  testWidgets('an admin target never shows the section', (tester) async {
    adapter = _FakeAdapter();
    await pumpScreen(tester, targetIsAdmin: true);
    expect(find.text('Kids account'), findsNothing);
    expect(
        adapter.requests.where((r) => r.path.endsWith('/content-policy')),
        isEmpty);
  });

  testWidgets(
      'a ratings list that cannot be read keeps the screen and disables the switch',
      (tester) async {
    adapter = _FakeAdapter(certificationsStatus: 503);
    await pumpScreen(tester);
    expect(find.text('Kids account'), findsWidgets);
    expect(find.text('Require approval'), findsOneWidget);
    expect(find.textContaining("Couldn't load the ratings list"), findsNothing);
    final tile = tester.widget<SwitchListTile>(find.byType(SwitchListTile).first);
    expect(tile.onChanged, isNull,
        reason: 'turning on needs a scheme to pick a cap from');
  });

  testWidgets('changing the region re-defaults both caps', (tester) async {
    adapter = _FakeAdapter(policy: {
      'max_movie_rating': 'PG-13',
      'max_tv_rating': 'TV-14',
      'rating_region': 'US',
      'block_unrated': true,
      'blocked_movie_genres': [],
      'blocked_tv_genres': [],
    });
    await pumpScreen(tester);
    expect(find.text('PG-13'), findsWidgets);

    await tester.tap(find.text('United States'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('United Kingdom').last);
    await tester.pumpAndSettle();

    // GB has no marked default: the second-lowest entry of each scheme.
    expect(find.text('PG-13'), findsNothing);
    expect(find.text('PG'), findsWidgets);
    await save(tester);
    final policyPut = adapter.requests.singleWhere((r) =>
        r.method == 'PUT' && r.path == '/api/admin/users/7/content-policy');
    final body = policyPut.body as Map<String, dynamic>;
    expect(body['rating_region'], 'GB');
    expect(body['max_movie_rating'], 'PG');
    expect(body['max_tv_rating'], 'PG');
  });
}

AuthState _adminState({bool assignments = false, bool destinations = false}) => AuthState(
      connection: BackendConnection(
        serverUrl: 'http://localhost',
        instanceAssignments: assignments,
        radarrRequestDestinations: destinations,
        sonarrRequestDestinations: destinations,
        accessToken: 'access',
        refreshToken: 'refresh',
        services: const AvailableServices(),
        instances: const [
          ServiceInstance(
            id: 'radarr-main',
            serviceType: 'radarr',
            name: 'Movies',
            isDefault: true,
          ),
          ServiceInstance(
            id: 'radarr-4k',
            serviceType: 'radarr',
            name: '4K Movies',
          ),
          ServiceInstance(
            id: 'sonarr-main',
            serviceType: 'sonarr',
            name: 'TV',
            isDefault: true,
          ),
        ],
      ),
      user: const UserProfile(id: 1, username: 'admin', role: 'admin'),
    );

class _FakeAuthNotifier extends AuthNotifier {
  final AuthState authState;
  _FakeAuthNotifier(this.authState);

  @override
  Future<AuthState> build() async => authState;
  @override
  Future<void> refreshConfig() async {}
}

class _FakeAdapter implements HttpClientAdapter {
  bool failSettings = false;
  final Map<String, List<String>> grants;
  final Map<String, String> preferences;
  final List<({String method, String path, dynamic body})> requests = [];

  /// The user's stored kids-account policy; null answers 404 (not a kids
  /// account), which is what the screen must read as "switch off".
  final Map<String, dynamic>? policy;

  /// The certification schemes; null answers 404 (an older server without
  /// kids accounts), which hides the section. [certificationsStatus]
  /// overrides the status for a failure that is not absence.
  final Map<String, dynamic>? certifications;
  final int? certificationsStatus;
  final String? profileRestrictionService;
  bool _profilesOffline = true;
  List<int> _allowedProfiles = [];
  String _scope = 'default_only';
  bool _allowDestinationChoice = false;
  List<String> _destinationKeys = [];
  String? _defaultDestinationKey;
  int _destinationRevision = 1;

  _FakeAdapter({
    this.grants = const {},
    this.preferences = const {},
    this.policy,
    this.certifications = _usCatalog,
    this.certificationsStatus,
    this.profileRestrictionService,
  });

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    dynamic body;
    if (requestStream != null) {
      final bytes = await requestStream.expand((c) => c).toList();
      if (bytes.isNotEmpty) body = jsonDecode(utf8.decode(bytes));
    }
    final path = options.uri.path;
    requests.add((method: options.method, path: path, body: body));

    Object response = <String, dynamic>{};
    var status = 200;
    if (path == '/api/admin/certifications') {
      if (certificationsStatus != null) {
        status = certificationsStatus!;
        response = {'error': 'ratings lists are temporarily unavailable'};
      } else if (certifications == null) {
        status = 404;
        response = {'error': 'not found'};
      } else {
        response = certifications!;
      }
    } else if (path.endsWith('/content-policy')) {
      if (options.method == 'GET') {
        if (policy == null) {
          status = 404;
          response = {'error': 'not a kids account'};
        } else {
          response = policy!;
        }
      } else if (options.method == 'PUT') {
        response = body as Map<String, dynamic>;
      } else {
        response = {'status': 'cleared'};
      }
    } else if (path == '/api/genres/movie') {
      response = {
        'genres': [
          {'id': 18, 'name': 'Drama'},
          {'id': 27, 'name': 'Horror'},
        ],
      };
    } else if (path == '/api/genres/tv') {
      response = {
        'genres': [
          {'id': 18, 'name': 'Drama'},
          {'id': 10768, 'name': 'War & Politics'},
        ],
      };
    } else if (path == '/api/providers/regions') {
      response = {
        'results': [
          {'iso_3166_1': 'US', 'english_name': 'United States'},
          {'iso_3166_1': 'GB', 'english_name': 'United Kingdom'},
        ],
      };
    } else if (failSettings &&
        path.endsWith('/request-settings') &&
        options.method == 'PUT') {
      status = 503;
    } else if (path ==
        '/api/admin/users/7/request-settings/$profileRestrictionService/$profileRestrictionService-main/profiles') {
      if (options.method == 'PUT') {
        _allowedProfiles = (body['allowed_profile_ids'] as List).cast<int>();
        status = 204;
      } else if (_profilesOffline) {
        _profilesOffline = false;
        status = 503;
        response = {'error': 'Profiles are temporarily unavailable'};
      } else {
        response = {
          'allowed_profile_ids': _allowedProfiles,
          'profiles': [
            {'id': 1, 'name': '4K'},
            {'id': 7, 'name': '720p'},
            {'id': 8, 'name': '1080p'},
          ],
        };
      }
    } else if (path.endsWith('/destinations')) {
      const roots = [
        {'key': 'a', 'label': 'Family', 'path': '/fixture/family'},
        {'key': 'b', 'label': 'Archive', 'path': '/fixture/archive'},
      ];
      final policy = path.contains('/users/');
      if (options.method == 'PUT') {
        _destinationRevision++;
        if (policy) {
          _scope = body['destination_scope'] as String;
          _allowDestinationChoice = body['allow_choice'] as bool;
          if (body['allowed_destination_keys'] case final List keys) {
            _destinationKeys = keys.cast<String>();
          }
        } else {
          _defaultDestinationKey = body['default_destination_key'] as String?;
        }
        status = 204;
      } else {
        response = {
          'request_destinations': true,
          'destination_applicable': true,
          'destination_instance_id': options.uri.pathSegments.reversed.skip(1).first,
          'destination_revision': 'editor-$_destinationRevision',
          'can_choose_destination': _allowDestinationChoice,
          'destinations': roots,
          'default_destination_key': _defaultDestinationKey ?? 'a',
          if (_defaultDestinationKey != null)
            'configured_default': {
              ...roots.firstWhere((root) => root['key'] == _defaultDestinationKey),
              'available': true,
            },
          if (policy) 'destination_scope': _scope,
          if (policy)
            'saved_destinations': [
              for (final root in roots)
                if (_destinationKeys.contains(root['key'])) {...root, 'available': true},
            ],
        };
      }
    } else if (path.endsWith('/request-settings') && options.method == 'GET') {
      response = path.contains('/users/')
          ? {
              if (profileRestrictionService != null)
                '${profileRestrictionService}_profile_restrictions': true,
            }
          : {
              'settings': {
                'require_approval': false,
                'allow_season_choice': true,
                'default_season_scope': 'all',
                'allow_quality_choice': false,
              },
              'radarr_profiles': <dynamic>[],
              'sonarr_profiles': <dynamic>[],
            };
    } else if (path.endsWith('/default-instances')) {
      response = preferences;
    } else if (path.endsWith('/instance-grants')) {
      response = grants;
    }
    return ResponseBody.fromString(
      jsonEncode(response),
      status,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}

const _usCatalog = <String, dynamic>{
  'movie': {
    'US': [
      {'certification': 'NR', 'order': 0},
      {'certification': 'G', 'order': 1, 'meaning': 'All ages admitted.'},
      {'certification': 'PG', 'order': 2, 'default': true},
      {'certification': 'PG-13', 'order': 3},
      {'certification': 'R', 'order': 4},
    ],
    'GB': [
      {'certification': 'U', 'order': 1},
      {'certification': 'PG', 'order': 2},
      {'certification': '12A', 'order': 3},
      {'certification': '15', 'order': 4},
    ],
  },
  'tv': {
    'US': [
      {'certification': 'NR', 'order': 0},
      {'certification': 'TV-Y', 'order': 1},
      {'certification': 'TV-Y7', 'order': 2},
      {'certification': 'TV-G', 'order': 3},
      {'certification': 'TV-PG', 'order': 4, 'default': true},
      {'certification': 'TV-14', 'order': 5},
      {'certification': 'TV-MA', 'order': 6},
    ],
    'GB': [
      {'certification': 'U', 'order': 1},
      {'certification': 'PG', 'order': 2},
      {'certification': '12', 'order': 3},
    ],
  },
  'source': 'tmdb',
};
