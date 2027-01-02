import 'dart:convert';
import 'dart:ui' show PointerDeviceKind;

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/network/websocket_client.dart';
import 'package:cantinarr/core/providers/realtime_provider.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/dashboard/ui/dashboard_shell.dart';
import 'package:cantinarr/features/shell/ui/app_shell.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// The desktop layout flips at 900px: persistent sidebar with the active
/// module's pages instead of a hamburger drawer, and no module bottom nav.
/// Narrower layouts must keep the mobile chrome untouched.
void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));

  const tvPage = ValueKey('tv-page-scroll');

  GoRouter buildRouter() {
    return GoRouter(
      initialLocation: '/dashboard/movies',
      routes: [
        ShellRoute(
          builder: (context, state, child) =>
              AppShell(currentPath: state.uri.path, child: child),
          routes: [
            StatefulShellRoute.indexedStack(
              builder: (context, state, navigationShell) => DashboardShell(
                currentIndex: navigationShell.currentIndex,
                onTabChanged: navigationShell.goBranch,
                child: navigationShell,
              ),
              branches: [
                StatefulShellBranch(routes: [
                  GoRoute(
                    path: '/dashboard/movies',
                    builder: (_, __) =>
                        const Scaffold(body: Text('Movies tab')),
                  ),
                ]),
                StatefulShellBranch(routes: [
                  GoRoute(
                    path: '/dashboard/tv',
                    builder: (_, __) => Scaffold(
                      body: ListView(
                        key: tvPage,
                        children: const [
                          Text('TV tab'),
                          SizedBox(height: 1600),
                        ],
                      ),
                    ),
                  ),
                ]),
                StatefulShellBranch(routes: [
                  GoRoute(
                    path: '/dashboard/releases',
                    builder: (_, __) =>
                        const Scaffold(body: Text('Releases tab')),
                  ),
                ]),
              ],
            ),
          ],
        ),
      ],
    );
  }

  Future<GoRouter> pumpShell(
    WidgetTester tester, {
    required Size size,
    AuthState auth = _userState,
  }) async {
    tester.view.physicalSize = size;
    tester.view.devicePixelRatio = 1;
    addTearDown(() {
      tester.view.resetPhysicalSize();
      tester.view.resetDevicePixelRatio();
    });

    final router = buildRouter();
    addTearDown(router.dispose);
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          authProvider.overrideWith(() => _FakeAuthNotifier(auth)),
          backendClientProvider.overrideWithValue(_fakeDio()),
          realtimeEventsProvider
              .overrideWithValue(const Stream<WsEvent>.empty()),
        ],
        child: MaterialApp.router(routerConfig: router),
      ),
    );
    await tester.pumpAndSettle();
    return router;
  }

  testWidgets('desktop shows sidebar with module pages and no bottom nav',
      (tester) async {
    await pumpShell(tester, size: const Size(1400, 900));

    // Persistent sidebar: module list visible without opening any drawer.
    expect(find.text('Discover'), findsOneWidget);
    expect(find.byIcon(Icons.menu), findsNothing);

    // Active module expands into its pages.
    expect(find.text('Movies'), findsOneWidget);
    expect(find.text('TV Shows'), findsOneWidget);
    expect(find.text('Releases'), findsOneWidget);
    // No Chaptarr grant -> no Books page.
    expect(find.text('Books'), findsNothing);

    // The mobile bottom nav is gone on desktop.
    expect(find.byType(BottomNavigationBar), findsNothing);

    // Sidebar page items navigate between branches.
    await tester.tap(find.text('TV Shows'));
    await tester.pumpAndSettle();
    expect(find.text('TV tab'), findsOneWidget);
  });

  testWidgets('phone keeps hamburger drawer and bottom nav', (tester) async {
    await pumpShell(tester, size: const Size(390, 844));

    expect(find.byIcon(Icons.menu), findsOneWidget);
    expect(find.byType(BottomNavigationBar), findsOneWidget);

    // Bottom nav still switches tabs.
    await tester.tap(find.text('Releases'));
    await tester.pumpAndSettle();
    expect(find.text('Releases tab'), findsOneWidget);

    // Drawer lists modules but not per-module pages (bottom nav covers them):
    // 'Movies' exists only as a bottom-nav label, not a drawer entry.
    await tester.tap(find.byIcon(Icons.menu));
    await tester.pumpAndSettle();
    expect(find.text('Discover'), findsOneWidget);
  });

  testWidgets('desktop chrome switches exactly between 899 and 900 pixels',
      (tester) async {
    await pumpShell(tester, size: const Size(899, 800));

    expect(find.byTooltip('Open navigation'), findsOneWidget);
    expect(find.byType(BottomNavigationBar), findsOneWidget);
    expect(find.image(const AssetImage('assets/wordmark.png')), findsNothing);

    tester.view.physicalSize = const Size(900, 800);
    await tester.pumpAndSettle();

    expect(find.byTooltip('Open navigation'), findsNothing);
    expect(find.byType(BottomNavigationBar), findsNothing);
    expect(find.image(const AssetImage('assets/wordmark.png')), findsOneWidget);

    final page = find.text('Movies tab');
    final x = tester.getTopLeft(page).dx;
    await tester.tapAt(
        tester.getCenter(find.image(const AssetImage('assets/wordmark.png'))));
    await tester.pumpAndSettle();
    expect(tester.getTopLeft(page).dx, x - 208,
        reason: 'The brand header collapses the sidebar from 280 to 72 px.');
    expect(tester.takeException(), isNull);

    for (final width in [1440.0, 899.0, 900.0]) {
      tester.view.physicalSize = Size(width, 800);
      await tester.pumpAndSettle();
      expect(tester.getTopLeft(page).dx, width < 900 ? 0 : 72);
      expect(find.byType(BottomNavigationBar),
          width < 900 ? findsOneWidget : findsNothing);
      expect(tester.takeException(), isNull);
    }
  });

  for (final right in [0.0, 24.0]) {
    testWidgets('desktop rail stays usable with 24 left and $right right inset',
        (tester) async {
      addTearDown(tester.view.resetPadding);
      addTearDown(tester.view.resetViewPadding);
      void setInsets(double left, double right) {
        tester.view.padding =
            tester.view.viewPadding = FakeViewPadding(left: left, right: right);
      }

      setInsets(24, right);
      await pumpShell(
        tester,
        size: const Size(900, 800),
        auth: _userState.copyWith(
          user: const UserProfile(id: 1, username: 'admin', role: 'admin'),
          connection: _userState.connection!.copyWith(
            downloadsActivity: true,
            instances: const [
              ServiceInstance(id: 'a', serviceType: 'sabnzbd', name: 'First'),
              ServiceInstance(id: 'b', serviceType: 'nzbget', name: 'Second'),
            ],
          ),
        ),
      );
      final collapse = find.byTooltip('Collapse sidebar');
      final expand = find.byTooltip('Expand sidebar');
      final selector = find.byTooltip('Choose Downloads instance: All');
      final badge = find.byKey(const Key('downloads-menu-count'));
      final page = find.text('Movies tab');

      void checkRail(Finder toggle, double left, {bool settled = false}) {
        expect(tester.takeException(), isNull);
        final header = tester.getRect(toggle);
        expect(header.left, left);
        if (settled) expect(header.width, 71); // 72 including the divider.
        expect(tester.getSize(selector).width, 26);
        for (final control in [
          find.image(const AssetImage('assets/logo.png')),
          find.byTooltip('Downloads'),
          selector,
          badge,
          find.byTooltip('Settings'),
        ]) {
          final rect = tester.getRect(control);
          expect(rect.left, greaterThanOrEqualTo(left));
          expect(rect.right, lessThanOrEqualTo(header.right));
          expect(rect.width, greaterThan(0));
        }
      }

      final expandedX = tester.getTopLeft(page).dx;
      await tester.tap(collapse);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 100));
      expect(tester.getTopLeft(page).dx, inExclusiveRange(96, expandedX));
      await tester.pumpAndSettle();
      checkRail(expand, 24, settled: true);

      // A new safe area must be applied in the same frame, even at rest.
      setInsets(40, 24);
      await tester.pump();
      checkRail(expand, 40, settled: true);
      await tester.tap(selector);
      await tester.pumpAndSettle();
      expect(find.text('Second'), findsOneWidget);
      await tester.tapAt(const Offset(750, 500));
      await tester.pumpAndSettle();

      await tester.tap(expand);
      await tester.pump();
      setInsets(24, right);
      await tester.pump(const Duration(milliseconds: 40));
      expect(tester.getTopLeft(page).dx, inExclusiveRange(96, expandedX));
      checkRail(collapse, 24);
      await tester.pumpAndSettle();
      expect(tester.getTopLeft(page).dx, expandedX);
      expect(find.byTooltip('Choose Downloads instance'), findsOneWidget);
      expect(tester.takeException(), isNull);
    });
  }

  for (final role in ['admin', 'user']) {
    testWidgets('$role toggles both ways without replacing the current branch',
        (tester) async {
      final auth = _userState.copyWith(
        connection: _userState.connection!.copyWith(
          instanceAssignments: true,
          instances: const [
            ServiceInstance(
                id: 'series',
                serviceType: 'sonarr',
                name: 'Series',
                assigned: true),
          ],
        ),
        user: UserProfile(id: 1, username: 'viewer', role: role),
      );
      final router =
          await pumpShell(tester, size: const Size(900, 800), auth: auth);
      final collapse = find.byTooltip('Collapse sidebar');
      final expand = find.byTooltip('Expand sidebar');
      Finder nested(String label) => find.ancestor(
            of: find.byTooltip(label),
            matching: find.byType(ListTile),
          );

      final mouse = await tester.createGesture(kind: PointerDeviceKind.mouse);
      await mouse.addPointer(location: tester.getCenter(collapse));
      await tester.pumpAndSettle();
      expect(find.text('Collapse sidebar'), findsOneWidget);
      await mouse.removePointer();
      await tester.pumpAndSettle();

      final headerFocus = Focus.of(tester.element(
        find.image(const AssetImage('assets/wordmark.png')),
      ));
      final field = find.byType(TextField).first;
      await tester.tap(field);
      await tester.pumpAndSettle();
      for (var i = 0; i < 20 && !headerFocus.hasPrimaryFocus; i++) {
        await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
        await tester.sendKeyEvent(LogicalKeyboardKey.tab);
        await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
        await tester.pumpAndSettle();
      }
      expect(headerFocus.hasPrimaryFocus, isTrue);
      expect(find.text('Collapse sidebar'), findsOneWidget,
          reason: 'Keyboard focus also shows the action tooltip.');
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await tester.pumpAndSettle();
      expect(expand, findsOneWidget);
      await tester.sendKeyEvent(LogicalKeyboardKey.space);
      await tester.pumpAndSettle();
      expect(collapse, findsOneWidget);

      await tester.tap(collapse);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 80));
      final x = tester.getTopLeft(find.text('Movies tab')).dx;
      expect(x, inExclusiveRange(72, 280));
      expect(tester.takeException(), isNull);
      await tester.pumpAndSettle();
      expect(find.byTooltip('Books'), findsNothing);
      expect(find.byTooltip('Sonarr'),
          role == 'admin' ? findsOneWidget : findsNothing);
      if (role == 'user') {
        expect(find.byTooltip('Needs attention'), findsNothing);
        expect(find.byType(PopupMenuButton<String>), findsNothing);
      }
      expect(find.byTooltip('Settings'), findsOneWidget);
      await tester.tap(nested('TV Shows'));
      await tester.pumpAndSettle();
      expect(tester.widget<ListTile>(nested('TV Shows')).selected, isTrue);

      final scrollable = find.descendant(
          of: find.byKey(tvPage), matching: find.byType(Scrollable));
      final position = tester.state<ScrollableState>(scrollable).position;
      position.jumpTo(100);
      await tester.enterText(field, 'ocean');
      await tester.pumpAndSettle();
      final focus = tester.widget<TextField>(field).focusNode;
      expect(focus?.hasFocus, isTrue);
      final location = router.routeInformationProvider.value.uri;
      await tester.tap(expand);
      await tester.pumpAndSettle();
      expect(router.routeInformationProvider.value.uri, location);
      expect(
          tester.state<ScrollableState>(scrollable).position, same(position));
      expect(position.pixels, 100);
      expect(tester.widget<TextField>(field).controller?.text, 'ocean');
      expect(focus?.hasFocus, isTrue);
      expect(
          tester
              .widget<ListTile>(find.widgetWithText(ListTile, 'TV Shows'))
              .selected,
          isTrue);
      expect(tester.takeException(), isNull);

      await tester.tap(collapse);
      await tester.pumpAndSettle();
      await tester.pumpWidget(const SizedBox.shrink());
      await pumpShell(tester, size: const Size(900, 800), auth: auth);
      expect(expand, findsOneWidget);
      expect(tester.getTopLeft(find.text('Movies tab')).dx, 72);
    });
  }
}

const _userState = AuthState(
  connection: BackendConnection(
    serverUrl: 'http://localhost',
    accessToken: 'access',
    refreshToken: 'refresh',
  ),
  user: UserProfile(id: 1, username: 'viewer', role: 'user'),
);

class _FakeAuthNotifier extends AuthNotifier {
  final AuthState authState;

  _FakeAuthNotifier(this.authState);

  @override
  Future<AuthState> build() async => authState;
}

Dio _fakeDio() {
  final dio = Dio(BaseOptions(baseUrl: 'http://localhost'));
  dio.httpClientAdapter = _JsonAdapter();
  return dio;
}

class _JsonAdapter implements HttpClientAdapter {
  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    return ResponseBody.fromString(
      jsonEncode(options.path == '/api/downloads/summary'
          ? {'complete': true, 'count': 7}
          : []),
      200,
      headers: {
        'content-type': ['application/json'],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}
