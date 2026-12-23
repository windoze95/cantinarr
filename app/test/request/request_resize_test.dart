import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:cantinarr/app.dart';
import 'package:cantinarr/core/device/device_identity.dart';
import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/network/websocket_client.dart';
import 'package:cantinarr/core/providers/realtime_provider.dart';
import 'package:cantinarr/core/storage/secure_storage.dart';
import 'package:cantinarr/features/auth/data/auth_service.dart';
import 'package:cantinarr/features/auth/data/server_status.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/media_detail/ui/media_detail_screen.dart';
import 'package:cantinarr/features/request/ui/request_button.dart';
import 'package:cantinarr/features/request/ui/request_options_sheet.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../../tool/duo_fixture.dart';
import '../auth/oidc_service_test.dart' show MemoryStorage;

const _phone = Size(390, 700);
const _server = 'http://127.0.0.1:8701';
final _detail = find.byType(MediaDetailScreen);
final _sheet = find.byType(RequestOptionsSheet);
final _request = find.byType(RequestButton);

void main() {
  for (final tv in [false, true]) {
    testWidgets(
        'open ${tv ? 'TV' : 'movie'} request survives adaptive resize and submits once',
        (tester) async {
      final fixture = DuoFixture();
      await _launch(tester, fixture);
      final dashboardOffset = await _openTitle(tester, tv: tv);
      final detailScroll =
          _scrollOf(find.byType(CustomScrollView).hitTestable());
      final detailElement = tester.element(_detail);
      final route = GoRouterState.of(detailElement);
      final branch = _branch(tester);
      await _openRequest(tester);
      await _chooseOptions(tester, tv: tv);
      final detailOffset = detailScroll.pixels;
      expect(detailOffset, greaterThan(0));
      final draft = tester.state(_sheet);
      final modal = ModalRoute.of(tester.element(_sheet));

      for (final size in [
        const Size(899, 800),
        const Size(900, 800),
        const Size(1120, 540),
        const Size(620, 440),
        const Size(899, 800),
        _phone,
      ]) {
        await _resize(tester, size);
        expect(_sheet, findsOneWidget, reason: 'open sheet at $size');
        expect(tester.state(_sheet), same(draft));
        expect(ModalRoute.of(tester.element(_sheet)), same(modal));
        expect(MediaQuery.sizeOf(tester.element(_sheet)), size);
        expect(tester.element(_detail), same(detailElement));
        expect(GoRouterState.of(detailElement).uri, route.uri);
        expect(_branch(tester), branch);
        // A larger viewport can show the full detail at once. It must recover
        // the reading position when the content becomes scrollable again.
        expect(detailScroll.pixels,
            closeTo(detailOffset.clamp(0.0, detailScroll.maxScrollExtent), 1),
            reason: 'detail scroll at $size');
        expect(_dashboardScroll(tv).pixels, closeTo(dashboardOffset, 1));
        expect(tester.getRect(_request).overlaps(Offset.zero & size), isTrue);
        expect(find.byTooltip('Open navigation', skipOffstage: false),
            size.width < 900 ? findsOneWidget : findsNothing);
        _expectChoices(tester, tv: tv);
        expect(fixture.posts, isEmpty);
        expect(fixture.creations, isEmpty);
        expect(tester.takeException(), isNull);
      }

      final response = Completer<void>();
      fixture.holdCreation = response.future;
      await _tap(
          tester, _inSheet(find.widgetWithText(ElevatedButton, 'Request')),
          settle: false);
      await tester.pump(const Duration(milliseconds: 350));
      expect(fixture.posts, [
        {
          'tmdb_id': tv ? DuoFixture.tvId : DuoFixture.movieId,
          'media_type': tv ? 'tv' : 'movie',
          'title': tv ? DuoFixture.show : DuoFixture.movie,
          'instance_id': tv ? 'tv-alternate' : 'movie-alternate',
          'destination_key': 'archive-folder',
          'destination_revision': '${tv ? 'tv' : 'movie'}-alternate-r1',
          'quality_profile_id': 72,
          if (tv) 'tvdb_id': DuoFixture.tvdbId,
          if (tv) 'season_scope': 'latest',
        },
      ]);
      expect(fixture.creations, isEmpty);
      expect(tester.widget<RequestButton>(_request).isRequesting, isTrue);
      final readsBeforeCreation = fixture.statusReads.length;
      await tester.pump(const Duration(seconds: 1));
      expect(fixture.posts, hasLength(1));
      response.complete();
      await tester.pumpAndSettle();
      expect(fixture.creations.single, fixture.posts.single);
      expect(fixture.statusReads.length, greaterThan(readsBeforeCreation));
      expect(fixture.statusReads.last.queryParameters['instance_id'],
          tv ? 'tv-alternate' : 'movie-alternate');
      expect(find.text('Pending Approval'), findsWidgets);
      await _tap(tester, find.byTooltip('Back'));
      expect(_detail, findsNothing);
      expect(_branch(tester), tv ? 1 : 0);
      expect(_dashboardScroll(tv).pixels, closeTo(dashboardOffset, 1));
      final title = find.text(tv ? DuoFixture.show : DuoFixture.movie);
      expect(title.hitTestable(), findsOneWidget);
      await _tap(tester, title.hitTestable());
      expect(find.text('Pending Approval'), findsWidgets);
      expect(fixture.posts, hasLength(1));
      expect(fixture.creations, hasLength(1));
      expect(tester.takeException(), isNull);
    });
  }

  testWidgets('explicit TV seasons survive cancel and an options read failure',
      (tester) async {
    final fixture = DuoFixture();
    await _launch(tester, fixture);
    await _openTitle(tester, tv: true);
    await _tap(tester, find.text('Season 3'));
    await _tap(tester, find.text('Season 1'));
    final review = find.text('Request 2 seasons');
    await _tap(tester, review);
    expect(_sheet, findsOneWidget);
    expect(_inSheet(find.text('Most recent season')), findsNothing);
    await _tap(tester, _inSheet(find.text('Cancel')));
    expect(_sheet, findsNothing);
    expect(fixture.posts, isEmpty);

    fixture.unavailableOptionsFor = 'tv-default';
    await _tap(tester, review);
    expect(
        tester
            .widget<ElevatedButton>(
                _inSheet(find.widgetWithText(ElevatedButton, 'Request')))
            .onPressed,
        isNull);
    expect(fixture.posts, isEmpty);
    fixture.unavailableOptionsFor = null;
    await _tap(
        tester, _inSheet(find.widgetWithText(TextButton, 'Reload options')));
    await _pick<String>(tester, 'Archive folder');
    expect(fixture.creations, isEmpty);
    await _tap(
        tester, _inSheet(find.widgetWithText(ElevatedButton, 'Request')));
    expect(fixture.posts.single, {
      'tmdb_id': DuoFixture.tvId,
      'tvdb_id': DuoFixture.tvdbId,
      'media_type': 'tv',
      'title': DuoFixture.show,
      'instance_id': 'tv-default',
      'destination_key': 'archive-folder',
      'destination_revision': 'tv-default-r1',
      'seasons': [1, 3],
    });
    expect(fixture.creations.single, fixture.posts.single);
    expect(tester.takeException(), isNull);
  });

  testWidgets('normal connection and sign-in can navigate after keyboard input',
      (tester) async {
    final fixture = DuoFixture();
    final auth = _FixtureAuth(fixture);
    await _launch(tester, fixture, auth: auth);
    final address = find.widgetWithText(TextField, 'Link or Cantinarr address');
    await tester.enterText(address, _server);
    tester.view.viewInsets = const FakeViewPadding(bottom: 290);
    await tester.pumpAndSettle();
    expect(tester.testTextInput.isVisible, isTrue);
    final connect = find.widgetWithText(ElevatedButton, 'Connect');
    await _tap(tester, connect, beforeTap: () {
      expect(tester.getRect(connect).bottom,
          lessThanOrEqualTo(_phone.height - 145));
    });
    expect(auth.calls, ['status']);
    await tester.enterText(
        find.widgetWithText(TextField, 'Username'), DuoFixture.username);
    await tester.enterText(
        find.widgetWithText(TextField, 'Password'), DuoFixture.password);
    final signIn = find.widgetWithText(ElevatedButton, 'Sign In');
    await _tap(tester, signIn, beforeTap: () {
      expect(tester.getRect(signIn).bottom,
          lessThanOrEqualTo(_phone.height - 145));
    });
    tester.view.resetViewInsets();
    await tester.pumpAndSettle();
    expect(auth.calls, ['status', 'login', 'config']);
    expect(_branch(tester), 0);
    await _openTitle(tester, tv: true);
    expect(GoRouterState.of(tester.element(_detail)).uri.path,
        '/detail/tv/${DuoFixture.tvId}');
    expect(fixture.posts, isEmpty);
    expect(tester.takeException(), isNull);
  });
}

Future<void> _launch(WidgetTester tester, DuoFixture fixture,
    {_FixtureAuth? auth}) async {
  SharedPreferences.setMockInitialValues({});
  addTearDown(() {
    tester.view.resetPhysicalSize();
    tester.view.resetDevicePixelRatio();
    tester.view.resetViewPadding();
    tester.view.resetPadding();
    tester.view.resetViewInsets();
  });
  final dio = Dio(BaseOptions(baseUrl: _server))
    ..httpClientAdapter = _FixtureAdapter(fixture);
  final storage = MemoryStorage();
  await _resize(tester, _phone);
  await tester.pumpWidget(ProviderScope(
    overrides: [
      if (auth == null)
        authProvider.overrideWith(_SignedIn.new)
      else
        authServiceProvider.overrideWithValue(auth),
      storageServiceProvider.overrideWithValue(storage),
      deviceIdentityProvider.overrideWithValue(_FixtureDevice(storage)),
      deepLinkSourceProvider.overrideWithValue(_NoLinks()),
      backendClientProvider.overrideWithValue(dio),
      realtimeEventsProvider.overrideWithValue(const Stream<WsEvent>.empty()),
    ],
    child: const CantinarrApp(),
  ));
  await tester.pumpAndSettle();
}

Future<void> _resize(WidgetTester tester, Size size) async {
  tester.view.devicePixelRatio = 2;
  tester.view.physicalSize = size * 2;
  tester.view.viewPadding = tester.view.padding = size.width > size.height
      ? const FakeViewPadding(left: 56, right: 56, bottom: 20)
      : const FakeViewPadding(top: 48, bottom: 32);
  await tester.pumpAndSettle();
}

Finder _dashboard(bool tv) => find.byWidgetPredicate((widget) {
      final key = widget.key;
      return widget is ListView &&
          key is PageStorageKey &&
          key.value
              .toString()
              .startsWith(tv ? '(discover-tv,' : '(discover-movie,');
    }, skipOffstage: false);

ScrollPosition _scrollOf(Finder view) {
  final scroll = find
      .descendant(
        of: view,
        matching: find.byType(Scrollable, skipOffstage: false),
        skipOffstage: false,
      )
      .evaluate()
      .first;
  return ((scroll as StatefulElement).state as ScrollableState).position;
}

ScrollPosition _dashboardScroll(bool tv) => _scrollOf(_dashboard(tv));

int _branch(WidgetTester tester) => tester
    .widget<StatefulNavigationShell>(
        find.byType(StatefulNavigationShell, skipOffstage: false))
    .currentIndex;

Future<double> _openTitle(WidgetTester tester, {required bool tv}) async {
  if (tv) await _tap(tester, find.text('TV Shows'));
  await tester.drag(_dashboard(tv), const Offset(0, -240));
  await tester.pumpAndSettle();
  final dashboardOffset = _dashboardScroll(tv).pixels;
  expect(dashboardOffset, greaterThan(0));
  await _tap(tester, find.text(tv ? DuoFixture.show : DuoFixture.movie));
  expect(_detail, findsOneWidget);
  await tester.drag(
      find.byType(CustomScrollView).hitTestable(), const Offset(0, -110));
  await tester.pumpAndSettle();
  return dashboardOffset;
}

Finder _inSheet(Finder child) => find.descendant(of: _sheet, matching: child);

Future<void> _tap(WidgetTester tester, Finder finder,
    {bool settle = true, VoidCallback? beforeTap}) async {
  if (finder.hitTestable().evaluate().isEmpty) {
    await tester.ensureVisible(finder);
    await tester.pumpAndSettle();
  }
  expect(finder.hitTestable(), findsOneWidget);
  beforeTap?.call();
  await tester.tap(finder.hitTestable());
  if (settle) await tester.pumpAndSettle();
}

Future<void> _openRequest(WidgetTester tester) async {
  await _tap(
      tester, find.descendant(of: _request, matching: find.text('Request')));
  expect(_sheet, findsOneWidget);
}

Future<void> _pick<T>(WidgetTester tester, String selection) async {
  await _tap(tester, _inSheet(find.byType(DropdownButtonFormField<T>)));
  await _tap(tester, find.text(selection).hitTestable().last);
}

Future<void> _chooseOptions(WidgetTester tester, {required bool tv}) async {
  await _tap(
      tester, _inSheet(find.widgetWithText(ChoiceChip, 'Alternate library')));
  await _pick<String>(tester, 'Archive folder');
  await _pick<int?>(tester, 'Archive quality');
  if (tv) {
    await _tap(tester,
        _inSheet(find.widgetWithText(ChoiceChip, 'Most recent season')));
  }
  _expectChoices(tester, tv: tv);
}

void _expectChoices(WidgetTester tester, {required bool tv}) {
  expect(
      tester
          .widget<ChoiceChip>(
              _inSheet(find.widgetWithText(ChoiceChip, 'Alternate library')))
          .selected,
      isTrue);
  expect(
      tester
          .state<FormFieldState<String>>(
              _inSheet(find.byType(DropdownButtonFormField<String>)))
          .value,
      'archive-folder');
  expect(
      tester
          .state<FormFieldState<int?>>(
              _inSheet(find.byType(DropdownButtonFormField<int?>)))
          .value,
      72);
  if (tv) {
    expect(
        tester
            .widget<ChoiceChip>(
                _inSheet(find.widgetWithText(ChoiceChip, 'Most recent season')))
            .selected,
        isTrue);
  }
}

class _FixtureAdapter implements HttpClientAdapter {
  _FixtureAdapter(this.fixture);
  final DuoFixture fixture;

  @override
  Future<ResponseBody> fetch(RequestOptions options, Stream<Uint8List>? body,
      Future<void>? cancelFuture) async {
    final wire = body == null ? '' : await utf8.decoder.bind(body).join();
    final reply = await fixture.handle(options.method, options.uri, wire);
    return ResponseBody.fromString(jsonEncode(reply.data), reply.status,
        headers: {
          Headers.contentTypeHeader: [Headers.jsonContentType]
        });
  }

  @override
  void close({bool force = false}) {}
}

class _FixtureAuth extends AuthService {
  _FixtureAuth(this.fixture);
  final DuoFixture fixture;
  final calls = <String>[];

  @override
  Future<ServerStatus> getServerStatus(String serverUrl) async {
    expect(serverUrl, _server);
    calls.add('status');
    return const ServerStatus(needsSetup: false);
  }

  @override
  Future<AuthResponse> login(String serverUrl, String username, String password,
      String deviceName, String hardwareId) async {
    expect(serverUrl, _server);
    calls.add('login');
    final reply = await fixture.handle('POST', Uri.parse('/api/auth/login'),
        jsonEncode({'username': username, 'password': password}));
    expect(reply.status, 200);
    return AuthResponse.fromJson(reply.data as Map<String, dynamic>);
  }

  @override
  Future<ServerConfig> fetchConfig(String serverUrl, String accessToken) async {
    expect(serverUrl, _server);
    expect(accessToken, DuoFixture.session['access_token']);
    calls.add('config');
    return ServerConfig.fromJson(DuoFixture.config);
  }
}

class _SignedIn extends AuthNotifier {
  @override
  Future<AuthState> build() async {
    final config = ServerConfig.fromJson(DuoFixture.config);
    final account = AuthResponse.fromJson(DuoFixture.session);
    return AuthState(
      user: account.user,
      connection: BackendConnection(
        serverUrl: _server,
        accessToken: account.accessToken,
        refreshToken: account.refreshToken,
        services: config.services,
        instances: config.instances,
        radarrRequestDestinations: true,
        sonarrRequestDestinations: true,
      ),
    );
  }
}

class _NoLinks implements DeepLinkSource {
  @override
  Future<Uri?> getInitialLink() async => null;

  @override
  Stream<Uri> get uriLinkStream => const Stream.empty();
}

class _FixtureDevice extends DeviceIdentityService {
  _FixtureDevice(super.storage);

  @override
  Future<DeviceIdentity> readDeviceInfo() async => const DeviceIdentity(
      displayName: 'Fixture', hardwareId: 'fixture-device');
}
