import 'package:cantinarr/core/storage/locale_preferences.dart';
import 'package:cantinarr/core/storage/metadata_preferences.dart';
import 'package:cantinarr/l10n/app_localizations.dart';
import 'package:cantinarr/l10n/app_languages.dart';
import 'dart:async';
import 'dart:convert';

import 'package:cantinarr/core/models/backend_connection.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/core/network/backend_client.dart';
import 'package:cantinarr/core/storage/preferences.dart';
import 'package:cantinarr/core/theme/app_theme.dart';
import 'package:cantinarr/core/widgets/attention_menu_visibility_switch.dart';
import 'package:cantinarr/features/ai_assistant/data/ai_settings_service.dart';
import 'package:cantinarr/features/auth/logic/auth_provider.dart';
import 'package:cantinarr/features/media_access/logic/media_access_guide_provider.dart';
import 'package:cantinarr/features/media_access/ui/media_access_guide.dart';
import 'package:cantinarr/features/settings/ui/settings_screen.dart';
import 'package:cantinarr/features/settings/data/settings_search_index.dart';
import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:package_info_plus/package_info_plus.dart';
import 'package:shared_preferences/shared_preferences.dart';

const _homeJellyfin = ServiceInstance(
  id: 'jf-a',
  serviceType: 'jellyfin',
  name: 'Home Jellyfin',
);

void main() {
  setUp(() {
    SharedPreferences.setMockInitialValues({});
    PackageInfo.setMockInitialValues(
      appName: 'Cantinarr',
      packageName: 'com.example.cantinarr',
      version: '1.0.0',
      buildNumber: '1',
      buildSignature: '',
    );
  });

  const addedLocale = String.fromEnvironment('CANTINARR_TEST_ADDED_LOCALE');
  const addedName =
      String.fromEnvironment('CANTINARR_TEST_ADDED_LANGUAGE_NAME');
  const addedMetadata = String.fromEnvironment('CANTINARR_TEST_METADATA_TAG');
  if (addedLocale.isNotEmpty) {
    testWidgets(
        'one added ARB supplies UI and metadata choices with full locale persistence',
        (tester) async {
      final tag = addedLocale.replaceAll('_', '-');
      final entry = appLanguages.firstWhere((entry) => entry.tag == tag);
      expect(entry.nativeName, addedName);
      expect(entry.metadataTag, addedMetadata);
      expect(
          searchSettingsIndex(addedName, const SettingsSearchGates(user: null))
              .map((entry) => entry.id),
          containsAll(['root.language', 'root.metadata-language']));
      tester.platformDispatcher.localesTestValue = const [Locale('zz', 'ZZ')];
      addTearDown(tester.platformDispatcher.clearLocalesTestValue);
      final container = await _pumpSettings(
          tester, _settings(source: AiAccessSource.none),
          localized: true, metadataLanguageTags: true);
      expect(container.read(effectiveAppLocaleProvider), const Locale('en'));
      await _dragSettingsUntilFound(tester, find.text('App language'));
      await tester.tap(find.text('App language'));
      await tester.pumpAndSettle();
      expect(
          find.widgetWithText(SimpleDialogOption, addedName), findsOneWidget);
      await tester.tap(find.widgetWithText(SimpleDialogOption, addedName));
      await tester.pumpAndSettle();
      expect(container.read(appLocaleProvider), entry.locale);
      expect((await SharedPreferences.getInstance()).getString('app_language'),
          tag);
      final restored = AppLocaleNotifier();
      final loaded = Completer<void>();
      final stop = restored.addListener((value) {
        if (value != null && !loaded.isCompleted) loaded.complete();
      });
      await loaded.future;
      expect(restored.state, entry.locale);
      stop();
      restored.dispose();

      await container
          .read(appLocaleProvider.notifier)
          .setLocale(const Locale('en'));
      await tester.pumpAndSettle();
      await _dragSettingsUntilFound(tester, find.text('Metadata language'));
      await tester.tap(find.text('Metadata language'));
      await tester.pumpAndSettle();
      expect(
          find.widgetWithText(SimpleDialogOption, addedName), findsOneWidget);
      await tester.tap(find.widgetWithText(SimpleDialogOption, addedName));
      await tester.pumpAndSettle();
      expect(container.read(effectiveMetadataLanguageProvider), addedMetadata);
      expect(
          (await SharedPreferences.getInstance())
              .getString('metadata_language'),
          addedMetadata);
      expect(container.read(appLocaleProvider), const Locale('en'));
      await tester.tap(find.text('Metadata language'));
      await tester.pumpAndSettle();
      await tester
          .tap(find.widgetWithText(SimpleDialogOption, 'Follow app language'));
      await tester.pumpAndSettle();
      expect(container.read(effectiveMetadataLanguageProvider), 'en-US');
      tester.platformDispatcher.localesTestValue = [entry.locale];
      await container.read(appLocaleProvider.notifier).setLocale(null);
      await tester.pumpAndSettle();
      expect(container.read(effectiveAppLocaleProvider), entry.locale);
      expect(container.read(effectiveMetadataLanguageProvider), addedMetadata);
      expect(tester.takeException(), isNull);
    });
  }

  testWidgets(
      'language choice persists and returns to system on a narrow screen',
      (tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final container = await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.none),
      localized: true,
    );
    await _dragSettingsUntilFound(tester, find.text('App language'));
    await tester.tap(find.text('App language'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Français'));
    await tester.pumpAndSettle();
    expect(container.read(appLocaleProvider), const Locale('fr'));
    expect((await SharedPreferences.getInstance()).getString('app_language'),
        'fr');
    expect(find.text('Paramètres'), findsOneWidget);
    expect(find.text('Langue de l’application'), findsOneWidget);
    expect(tester.takeException(), isNull);

    await tester.tap(find.text('Langue de l’application'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Langue du système').last);
    await tester.pumpAndSettle();
    expect(container.read(appLocaleProvider), isNull);
    expect((await SharedPreferences.getInstance()).containsKey('app_language'),
        isFalse);
    expect(find.text('Settings'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('metadata language overrides app language and follows it again',
      (tester) async {
    final container = await _pumpSettings(
        tester, _settings(source: AiAccessSource.none),
        localized: true, metadataLanguages: const ['en-US', 'fr-FR']);
    await _dragSettingsUntilFound(tester, find.text('Metadata language'));
    await tester.tap(find.text('Metadata language'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Français'));
    await tester.pumpAndSettle();
    expect(container.read(appLocaleProvider), isNull);
    expect(container.read(effectiveMetadataLanguageProvider), 'fr-FR');
    expect(find.text('Settings'), findsOneWidget);
    await tester.tap(find.text('Metadata language'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Follow app language').last);
    await tester.pumpAndSettle();
    expect(container.read(metadataLanguageProvider), isNull);
    expect(container.read(effectiveMetadataLanguageProvider), 'en-US');
  });

  testWidgets('old servers explain metadata support and preserve saved choice',
      (tester) async {
    SharedPreferences.setMockInitialValues({'metadata_language': 'fr-FR'});
    final container =
        await _pumpSettings(tester, _settings(source: AiAccessSource.none));
    await _dragSettingsUntilFound(tester, find.text('Metadata language'));
    await tester.tap(find.text('Metadata language'));
    await tester.pumpAndSettle();
    expect(find.textContaining('Update your Cantinarr server'), findsWidgets);
    final french = find.widgetWithText(SimpleDialogOption, 'Français');
    expect(tester.widget<SimpleDialogOption>(french).onPressed, isNull);
    expect(container.read(metadataLanguageProvider), 'fr-FR');
    expect(container.read(effectiveMetadataLanguageProvider), isNull);
  });

  testWidgets('the Account tile names a kids account and its limits',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.none),
      user: const UserProfile(
        id: 7,
        username: 'kid',
        role: 'user',
        child: true,
        contentLimits: ContentLimits(
            maxMovieRating: 'PG', maxTvRating: 'TV-PG', ratingRegion: 'US'),
      ),
    );
    expect(find.text('Kids account · movies up to PG · shows up to TV-PG'),
        findsOneWidget);
    expect(find.text('User'), findsNothing);
  });

  testWidgets('the Account tile says Kids account without limits',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.none),
      user:
          const UserProfile(id: 7, username: 'kid', role: 'user', child: true),
    );
    expect(find.text('Kids account'), findsOneWidget);
  });

  testWidgets('shows the effective included provider', (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    await _dragSettingsUntilFound(tester, find.text('AI Access'));
    expect(find.text('AI Access'), findsOneWidget);
    expect(find.text('Included · OpenAI'), findsOneWidget);
    expect(find.byType(AttentionMenuVisibilitySwitch), findsNothing);
    expect(find.text('NEEDS ATTENTION MENU'), findsNothing);
    expect(find.text('Configuration History'), findsNothing);
  });

  testWidgets('marks a broken personal override instead of showing included',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.personal, available: false),
    );

    await _dragSettingsUntilFound(
        tester, find.text('Personal AI needs attention'));
    expect(find.text('Personal AI needs attention'), findsOneWidget);
    expect(find.text('Included · OpenAI'), findsNothing);
  });

  testWidgets('AI Access remains visible when no source is configured',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.none));

    await _dragSettingsUntilFound(tester, find.text('AI Access'));
    expect(find.text('AI Access'), findsOneWidget);
    expect(find.text('Add a personal provider'), findsOneWidget);
  });

  testWidgets('Configuration History is available from admin settings',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
    );
    await _dragSettingsUntilFound(tester, find.text('Configuration History'));
    expect(find.text('Configuration History'), findsOneWidget);
    expect(
      find.text('Review AI/MCP profile and custom-format changes'),
      findsOneWidget,
    );
  });

  testWidgets('Telegram Notifications and Webhooks follow Discord for admins',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
    );
    await _dragSettingsUntilFound(tester, find.text('Webhooks'));
    final discord = tester.getTopLeft(find.text('Discord Notifications')).dy;
    final telegram = tester.getTopLeft(find.text('Telegram Notifications')).dy;
    final webhooks = tester.getTopLeft(find.text('Webhooks')).dy;
    expect(discord < telegram && telegram < webhooks, isTrue);
    expect(find.text('Post request and report updates to a Telegram chat'),
        findsOneWidget);
    expect(find.text('Send request and report updates as JSON to a URL'),
        findsOneWidget);
  });

  testWidgets('Telegram Notifications and Webhooks are hidden from non-admins',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));
    await _dragSettingsUntilFound(tester, find.text('Discord Notifications'));
    expect(find.text('Discord Notifications'), findsOneWidget);
    expect(find.text('Telegram Notifications'), findsNothing);
    expect(find.text('Webhooks'), findsNothing);
  });

  testWidgets('Profile approvals row is hidden from non-admins',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));
    expect(find.text('Profile approvals'), findsNothing);
  });

  testWidgets('Profile approvals is reachable from the attention rows',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
    );
    await _dragSettingsUntilFound(tester, find.text('Profile approvals'));
    expect(find.text('Profile approvals'), findsOneWidget);
    expect(
      find.text('Only show in the menu when changes await a decision'),
      findsOneWidget,
    );
  });

  testWidgets('admin settings can restore every conditionally hidden menu item',
      (tester) async {
    SharedPreferences.setMockInitialValues({
      'approvals_menu_only_when_pending': true,
      'issues_menu_only_when_active': true,
      'agent_fixes_menu_only_when_awaiting_review': true,
      'profile_approvals_menu_only_when_pending': true,
    });
    final container = await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
    );

    await _dragSettingsUntilFound(
      tester,
      find.text('NEEDS ATTENTION MENU'),
    );
    expect(find.text('NEEDS ATTENTION MENU'), findsOneWidget);
    // The ListView builds lazily: reach the last switch so all four exist.
    await _dragSettingsUntilFound(
      tester,
      find.byKey(
        const ValueKey('profileApprovals-conditional-menu-visibility'),
      ),
    );

    final controls = find.byType(
      AttentionMenuVisibilitySwitch,
      skipOffstage: false,
    );
    expect(controls, findsNWidgets(4));
    expect(
      tester
          .widgetList<AttentionMenuVisibilitySwitch>(controls)
          .map((control) => control.item),
      unorderedEquals(AttentionMenuItem.values),
    );

    final approvalsToggle = find.byKey(
      const ValueKey('approvals-conditional-menu-visibility'),
      skipOffstage: false,
    );
    final issuesToggle = find.byKey(
      const ValueKey('issues-conditional-menu-visibility'),
      skipOffstage: false,
    );
    final agentFixesToggle = find.byKey(
      const ValueKey('agentFixes-conditional-menu-visibility'),
      skipOffstage: false,
    );
    final profileApprovalsToggle = find.byKey(
      const ValueKey('profileApprovals-conditional-menu-visibility'),
      skipOffstage: false,
    );

    for (final toggle in [
      approvalsToggle,
      issuesToggle,
      agentFixesToggle,
      profileApprovalsToggle,
    ]) {
      await tester.ensureVisible(toggle);
      await tester.pumpAndSettle();
      expect(tester.widget<Switch>(toggle).value, isTrue);
      await tester.tap(toggle);
      await tester.pumpAndSettle();
      expect(tester.widget<Switch>(toggle).value, isFalse);
    }

    expect(container.read(approvalsMenuOnlyWhenPendingProvider), isFalse);
    expect(container.read(issuesMenuOnlyWhenActiveProvider), isFalse);
    expect(
      container.read(agentFixesMenuOnlyWhenAwaitingReviewProvider),
      isFalse,
    );
    expect(
      container.read(profileApprovalsMenuOnlyWhenPendingProvider),
      isFalse,
    );
  });

  testWidgets('About section links to GitHub but hides Donate in store builds',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    await _dragSettingsUntilFound(tester, find.text('GitHub'));
    expect(find.text('GitHub'), findsOneWidget);

    // The About section is the end of the list; scroll out the remainder so
    // a Donate tile below the fold could not hide from the finder.
    for (var i = 0; i < 3; i++) {
      await tester.drag(find.byType(ListView).first, const Offset(0, -200));
      await tester.pumpAndSettle();
    }
    expect(find.text('Donate'), findsNothing);
  }, variant: TargetPlatformVariant.only(TargetPlatform.iOS));

  // A community link is not an external-payment link, so unlike Donate the
  // Discord tile is deliberately ungated and ships into store review.
  testWidgets('the Discord tile ships in the store binaries', (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    await _dragSettingsUntilFound(tester, find.text('Discord'));
    expect(find.text('Discord'), findsOneWidget);
    expect(
      find.text('Questions, help, and news from other users'),
      findsOneWidget,
    );
  }, variant: TargetPlatformVariant.only(TargetPlatform.iOS));

  testWidgets('Donate appears outside the iOS/Android store binaries',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    await _dragSettingsUntilFound(tester, find.text('Donate'));
    expect(find.text('Donate'), findsOneWidget);
    expect(find.text('Support Cantinarr on GitHub Sponsors'), findsOneWidget);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('the phone-app tile never shows inside the phone apps',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    await _dragSettingsUntilFound(tester, find.text('GitHub'));
    for (var i = 0; i < 3; i++) {
      await tester.drag(find.byType(ListView).first, const Offset(0, -200));
      await tester.pumpAndSettle();
    }
    expect(find.text('Get the phone app'), findsNothing);
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('the phone-app tile appears outside the store binaries',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    await _dragSettingsUntilFound(tester, find.text('Get the phone app'));
    expect(find.text('Get the phone app'), findsOneWidget);
    expect(
      find.text('iPhone and Android, with push notifications'),
      findsOneWidget,
    );
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('Sign out is offered to non-admins and asks before acting',
      (tester) async {
    final container =
        await _pumpSettings(tester, _settings(source: AiAccessSource.shared));
    final notifier = container.read(authProvider.notifier) as _FakeAuthNotifier;

    // The tile sits in the Server section, above the fold for every role —
    // this is the only way off a server, so it must not hide behind a gate.
    expect(find.text('Sign out'), findsOneWidget);
    expect(
      find.text('Disconnect this device from the server'),
      findsOneWidget,
    );

    // Cancelling the dialog must leave the session untouched.
    await tester.tap(find.text('Sign out'));
    await tester.pumpAndSettle();
    expect(find.text('Sign Out'), findsOneWidget);
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(notifier.logoutCalls, 0);

    // Confirming signs out.
    await tester.tap(find.text('Sign out'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(ElevatedButton, 'Sign out'));
    await tester.pumpAndSettle();
    expect(notifier.logoutCalls, 1);
  });

  testWidgets('the media server guide row appears with a shared server',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      instances: const [_homeJellyfin],
    );
    await _dragSettingsUntilFound(tester, find.text('Media server access'));
    expect(find.text('Media server access'), findsOneWidget);
    expect(
      find.text('Get your access and see where to sign in'),
      findsOneWidget,
    );
  });

  testWidgets(
      'a hidden guide opens from Settings and search, and can be restored',
      (tester) async {
    final router = GoRouter(initialLocation: '/settings', routes: [
      GoRoute(path: '/settings', builder: (_, __) => const SettingsScreen()),
      GoRoute(
          path: '/media-servers', builder: (_, __) => const MediaAccessGuide()),
    ]);
    addTearDown(router.dispose);
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'))
      ..httpClientAdapter = _SettingsAdapter();
    await tester.pumpWidget(ProviderScope(overrides: [
      authProvider.overrideWith(() =>
          _FakeAuthNotifier(isAdmin: false, instances: const [_homeJellyfin])),
      aiSettingsProvider
          .overrideWith((_) async => _settings(source: AiAccessSource.shared)),
      backendClientProvider.overrideWithValue(dio),
    ], child: MaterialApp.router(routerConfig: router)));
    await tester.pumpAndSettle();
    final container =
        ProviderScope.containerOf(tester.element(find.byType(SettingsScreen)));
    await container
        .read(mediaAccessGuideHiddenProvider.notifier)
        .setHidden(true);
    await _dragSettingsUntilFound(tester, find.text('Media server access'));
    await tester.ensureVisible(find.text('Media server access'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Media server access'));
    await tester.pumpAndSettle();
    expect(router.state.uri.path, '/media-servers');
    expect(tester.widget<SwitchListTile>(find.byType(SwitchListTile)).value,
        isTrue);
    router.pop();
    await tester.pumpAndSettle();
    tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position
        .jumpTo(0);
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField).first, 'media server access');
    await tester.pumpAndSettle();
    final guideResult = find.text('Settings › Guides');
    expect(guideResult, findsOneWidget);
    await tester.tap(guideResult);
    await tester.pumpAndSettle();
    expect(router.state.uri.path, '/media-servers');
    await tester.tap(find.byType(SwitchListTile));
    await tester.pumpAndSettle();
    expect(container.read(mediaAccessGuideNavigationVisibleProvider), isTrue);
    expect(find.byType(MediaAccessGuide), findsOneWidget);
  });

  testWidgets('the media server guide row is absent without a shared server',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared));

    // Guides sits right above About; reaching GitHub means it was built.
    await _dragSettingsUntilFound(tester, find.text('GitHub'));
    expect(find.text('Watch on Plex'), findsNothing);
    expect(find.text('Guides'), findsNothing);
    expect(find.text('Media server access'), findsNothing);
  });

  testWidgets("a requester's media server tile opens the guide",
      (tester) async {
    final router = GoRouter(
      initialLocation: '/',
      routes: [
        GoRoute(path: '/', builder: (_, __) => const SettingsScreen()),
        GoRoute(
          path: '/media-servers',
          builder: (_, __) => const Scaffold(body: Text('Guide body')),
        ),
      ],
    );
    final dio = Dio(BaseOptions(baseUrl: 'http://localhost'));
    dio.httpClientAdapter = _SettingsAdapter();
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          authProvider.overrideWith(() => _FakeAuthNotifier(
                isAdmin: false,
                instances: const [_homeJellyfin],
              )),
          aiSettingsProvider.overrideWith(
              (_) async => _settings(source: AiAccessSource.shared)),
          backendClientProvider.overrideWithValue(dio),
        ],
        child: MaterialApp.router(routerConfig: router),
      ),
    );
    await tester.pumpAndSettle();

    await _dragSettingsUntilFound(tester, find.text('Home Jellyfin'));
    expect(find.text('Jellyfin'), findsOneWidget);
    await tester.ensureVisible(find.text('Home Jellyfin'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Home Jellyfin'));
    await tester.pumpAndSettle();

    // An imperative push lands on the recorder route (the route information
    // provider only reflects declarative navigation, so the page is the
    // proof).
    expect(find.text('Guide body'), findsOneWidget);
  });

  group('Setup Checklist tile', _setupChecklistTileTests);
}

/// The colour of the count in "X of Y features configured". That digit is the
/// only state the Setup Checklist tile carries, so its colour is the contract.
Color? _setupCountColor(WidgetTester tester) {
  final text = tester.widget<Text>(find
      .textContaining(RegExp('features configured|Nothing left to set up')));
  final span = text.textSpan! as TextSpan;
  return (span.children!.first as TextSpan).style?.color;
}

Map<String, dynamic> _setupPayload(List<(String, bool)> items,
        {Set<String> skipped = const {}}) =>
    {
      'items': [
        for (final (key, configured) in items)
          {
            'key': key,
            'title': key,
            'description': 'about $key',
            'configured': configured,
            'optional': true,
            if (skipped.contains(key)) 'skipped': true,
          },
      ],
      'configured': items.where((i) => i.$2).length,
      'total': items.length,
    };

void _setupChecklistTileTests() {
  testWidgets('uses the accent when the server has no library at all',
      (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
      setupStatus: _setupPayload([
        ('radarr', false),
        ('sonarr', false),
        ('tmdb', true),
      ]),
    );
    await _dragSettingsUntilFound(
        tester,
        find.textContaining(
            RegExp('features configured|Nothing left to set up')));

    expect(find.textContaining('1 of 3 features configured'), findsOneWidget);
    expect(_setupCountColor(tester), AppTheme.accent);
  });

  testWidgets('uses the accent while features remain to set up',
      (tester) async {
    // A movies-only server: Sonarr is unconfigured and that is a
    // legitimate deployment, so this must not read as broken.
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
      setupStatus: _setupPayload([
        ('radarr', true),
        ('sonarr', false),
        ('tmdb', true),
      ]),
    );
    await _dragSettingsUntilFound(
        tester,
        find.textContaining(
            RegExp('features configured|Nothing left to set up')));

    expect(_setupCountColor(tester), AppTheme.accent);
  });

  testWidgets('greens the count once everything left is skipped',
      (tester) async {
    // The admin skipped the rows this deployment doesn't want;
    // the tile must read finished — no permanent amber nag — and its
    // denominator must shed the skips rather than counting them configured.
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
      setupStatus: _setupPayload([
        ('radarr', true),
        ('sonarr', true),
        ('tmdb', true),
        ('music', false),
      ], skipped: {
        'music'
      }),
    );
    await _dragSettingsUntilFound(
        tester,
        find.textContaining(
            RegExp('features configured|Nothing left to set up')));

    expect(_setupCountColor(tester), AppTheme.available);
    expect(find.text('Nothing left to set up'), findsOneWidget);
  });

  testWidgets('all skipped is complete without a zero denominator',
      (tester) async {
    await _pumpSettings(tester, _settings(source: AiAccessSource.shared),
        isAdmin: true,
        setupStatus: _setupPayload([('radarr', false), ('push', false)],
            skipped: {'radarr', 'push'}));
    await _dragSettingsUntilFound(tester, find.text('Nothing left to set up'));
    expect(find.text('Nothing left to set up'), findsOneWidget);
    expect(_setupCountColor(tester), AppTheme.available);
    expect(find.textContaining('0 of 0'), findsNothing);
  });

  testWidgets('greens the count once nothing is left', (tester) async {
    await _pumpSettings(
      tester,
      _settings(source: AiAccessSource.shared),
      isAdmin: true,
      setupStatus: _setupPayload([
        ('radarr', true),
        ('sonarr', true),
        ('tmdb', true),
      ]),
    );
    await _dragSettingsUntilFound(
        tester,
        find.textContaining(
            RegExp('features configured|Nothing left to set up')));

    expect(_setupCountColor(tester), AppTheme.available);
  });
}

Future<ProviderContainer> _pumpSettings(
  WidgetTester tester,
  AiSettings settings, {
  bool isAdmin = false,
  Map<String, dynamic>? setupStatus,
  List<ServiceInstance> instances = const [],
  UserProfile? user,
  bool localized = false,
  List<String> metadataLanguages = const [],
  bool metadataLanguageTags = false,
}) async {
  final dio = Dio(BaseOptions(baseUrl: 'http://localhost'));
  dio.httpClientAdapter = _SettingsAdapter(setupStatus: setupStatus);
  final container = ProviderContainer(
    overrides: [
      authProvider.overrideWith(() => _FakeAuthNotifier(
          isAdmin: isAdmin,
          instances: instances,
          user: user,
          metadataLanguages: metadataLanguages,
          metadataLanguageTags: metadataLanguageTags)),
      aiSettingsProvider.overrideWith((_) async => settings),
      backendClientProvider.overrideWithValue(dio),
    ],
  );
  addTearDown(container.dispose);
  await tester.pumpWidget(
    UncontrolledProviderScope(
      container: container,
      child: localized
          ? Consumer(
              builder: (context, ref, _) => MaterialApp(
                    locale: ref.watch(appLocaleProvider),
                    localizationsDelegates:
                        AppLocalizations.localizationsDelegates,
                    supportedLocales: AppLocalizations.supportedLocales,
                    home: const SettingsScreen(),
                  ))
          : const MaterialApp(home: SettingsScreen()),
    ),
  );
  await tester.pumpAndSettle();
  return container;
}

Future<void> _dragSettingsUntilFound(
  WidgetTester tester,
  Finder finder,
) async {
  final scrollable = find.byType(ListView).first;
  for (var i = 0; i < 80 && finder.evaluate().isEmpty; i++) {
    await tester.drag(scrollable, const Offset(0, -50));
    await tester.pumpAndSettle();
  }
}

class _FakeAuthNotifier extends AuthNotifier {
  _FakeAuthNotifier(
      {required this.isAdmin,
      this.instances = const [],
      this.user,
      this.metadataLanguages = const [],
      this.metadataLanguageTags = false});

  final bool isAdmin;
  final List<ServiceInstance> instances;
  final List<String> metadataLanguages;
  final bool metadataLanguageTags;

  /// A profile to seed instead of the role-derived one; refreshUser is a
  /// no-op here, so this is the only way a kids account reaches the tile.
  final UserProfile? user;

  @override
  Future<AuthState> build() async => AuthState(
        connection: BackendConnection(
          serverUrl: 'http://localhost',
          accessToken: 'access',
          refreshToken: 'refresh',
          instances: instances,
          metadataLanguages: metadataLanguages,
          metadataLanguageTags: metadataLanguageTags,
        ),
        user: user ??
            UserProfile(
              id: 1,
              username: isAdmin ? 'admin' : 'viewer',
              role: isAdmin ? 'admin' : 'user',
              permissions: const ['ai:chat'],
            ),
      );

  @override
  Future<void> refreshUser() async {}

  int logoutCalls = 0;

  @override
  Future<void> logout() async {
    logoutCalls++;
  }
}

class _SettingsAdapter implements HttpClientAdapter {
  _SettingsAdapter({Map<String, dynamic>? setupStatus})
      : setupStatus = setupStatus ??
            const {'items': <dynamic>[], 'configured': 0, 'total': 0};

  final Map<String, dynamic> setupStatus;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    final body = switch (options.uri.path) {
      '/api/admin/setup-status' => setupStatus,
      '/api/admin/update-status' => {
          'update': const <String, dynamic>{},
          'management_url': '',
        },
      _ => const <String, dynamic>{},
    };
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

AiSettings _settings({
  required AiAccessSource source,
  bool available = true,
}) =>
    AiSettings(
      providers: const [],
      personal: PersonalAiSettings(
        selected: source == AiAccessSource.personal,
        config: source == AiAccessSource.personal
            ? const AiProviderConfig(provider: 'openai', model: 'gpt-5.4-mini')
            : null,
        credentials: const {},
      ),
      shared: SharedAiSettings(
        granted: source == AiAccessSource.shared,
        configured: source == AiAccessSource.shared,
        config: const AiProviderConfig(
          provider: 'openai',
          model: 'gpt-5.4-mini',
        ),
      ),
      effective: EffectiveAiSettings(
        available: source == AiAccessSource.none ? false : available,
        source: source,
        provider: source == AiAccessSource.none ? '' : 'openai',
        model: source == AiAccessSource.none ? '' : 'gpt-5.4-mini',
        reason: available ? '' : 'personal_credential_missing',
      ),
    );
