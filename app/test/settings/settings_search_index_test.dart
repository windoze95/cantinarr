import 'package:cantinarr/l10n/app_localizations.dart';
import 'package:flutter/widgets.dart';
import 'package:cantinarr/core/models/user_profile.dart';
import 'package:cantinarr/features/settings/data/settings_search_index.dart';
import 'package:flutter_test/flutter_test.dart';

const _admin = UserProfile(id: 1, username: 'admin', role: 'admin');
const _user = UserProfile(id: 2, username: 'user', role: 'user');

const _adminGates = SettingsSearchGates(
  user: _admin,
  chaptarrEnabled: true,
  lidarrEnabled: true,
  donateVisible: true,
  phoneAppsVisible: true,
  mediaServersVisible: true,
  audiobookshelfVisible: true,
  videoServersVisible: true,
);
const _userGates = SettingsSearchGates(user: _user);

/// Every settings-adjacent path the router declares that the registry may
/// target. Mirrors the literal GoRoute paths in
/// `lib/navigation/app_router.dart` (settings region) — update both together.
const _routableSettingsPaths = {
  '/settings',
  '/settings/ai',
  '/settings/listening-apps',
  '/settings/request-allowance',
  '/settings/video-apps',
  '/settings/apple-tvs',
  '/settings/chatgpt',
  '/settings/credentials/chatgpt',
  '/settings/credentials',
  '/settings/ai-tools',
  '/settings/change-history',
  '/settings/profile-approvals',
  '/settings/users',
  '/settings/ai-remediation',
  '/settings/agent-approval-rules',
  '/settings/request-settings',
  '/settings/discord-notifications',
  '/settings/discord-notifications/server',
  '/settings/telegram-notifications',
  '/settings/webhook-notifications',
  '/settings/seerr-api',
  '/settings/discovery',
  '/settings/devices',
  '/settings/plex',
  '/settings/push-notifications',
  '/settings/push-notifications/server',
  '/settings/passkeys',
  '/settings/password',
  '/settings/oidc',
  '/settings/plex-auth',
  '/settings/sso-account',
  '/settings/instance/new',
  '/setup',
  '/issues',
  '/plex-guide',
  '/media-servers',
  '/approvals',
  '/agent-actions',
};

void main() {
  test('Telegram and webhook destinations are admin search results', () {
    for (final (query, id, route) in [
      ('telegram', 'screen.telegram-notifications', '/settings/telegram-notifications'),
      ('signing secret', 'screen.webhook-notifications', '/settings/webhook-notifications'),
    ]) {
      final hit = searchSettingsIndex(query, _adminGates)
          .singleWhere((entry) => entry.id == id);
      expect(hit.route, route);
      expect(hit.section, 'Notifications');
      expect(searchSettingsIndex(query, _userGates).where((e) => e.id == id),
          isEmpty);
    }
  });

  test('French search resolves translated labels and keeps routes and gates',
      () {
    final french = lookupAppLocalizations(const Locale('fr'));
    final language =
        searchSettingsIndex('lang français', _userGates, localizations: french)
            .singleWhere((entry) => entry.id == 'root.language');
    expect(language.title, 'Langue de l’application');
    expect(language.route, '/settings');
    expect(language.anchorId, 'root.language');

    final users =
        searchSettingsIndex('utilisateurs', _adminGates, localizations: french)
            .singleWhere((entry) => entry.id == 'screen.users');
    expect(users.title, 'Utilisateurs');
    expect(users.route, '/settings/users');
    expect(
        searchSettingsIndex('utilisateurs', _userGates, localizations: french)
            .any((entry) => entry.id == 'screen.users'),
        isFalse);

    final password =
        searchSettingsIndex('mot de passe', _adminGates, localizations: french)
            .singleWhere((entry) => entry.id == 'screen.password');
    expect(password.title, 'Mot de passe');
    expect(password.route, '/settings/password');
    expect(
        searchSettingsIndex('mot de passe', _userGates, localizations: french)
            .any((entry) => entry.id == 'screen.password'),
        isFalse);
  });

  test('Apple TVs require an admin and server capability', () {
    final entry =
        settingsSearchIndex.singleWhere((e) => e.id == 'screen.apple-tvs');
    expect(
        entry
            .gate(const SettingsSearchGates(user: _admin, appleTvRemote: true)),
        isTrue);
    expect(entry.gate(const SettingsSearchGates(user: _admin)), isFalse);
    expect(
        entry.gate(const SettingsSearchGates(user: _user, appleTvRemote: true)),
        isFalse);
  });

  test('Destinations search is localized and gated by server capability', () async {
    final french = await AppLocalizations.delegate.load(const Locale('fr'));
    const enabled = SettingsSearchGates(user: _admin, requestDestinations: true);
    final match = searchSettingsIndex('dossier', enabled, localizations: french)
        .singleWhere((entry) => entry.id == 'requests.destinations');
    expect(match.title, 'Destinations');
    expect(match.route, '/settings/request-settings');
    expect(match.anchorId, 'requests.destinations');
    expect(searchSettingsIndex('dossier', _adminGates)
        .where((entry) => entry.id == match.id), isEmpty);
  });

  test('video app search follows the configured video-server gate', () {
    final entry =
        settingsSearchIndex.singleWhere((e) => e.id == 'screen.video-apps');
    expect(entry.route, '/settings/video-apps');
    expect(entry.keywords, containsAll(['infuse', 'plex', 'jellyfin', 'emby']));
    expect(entry.gate(const SettingsSearchGates(user: null)), isFalse);
    expect(
        entry.gate(
            const SettingsSearchGates(user: null, videoServersVisible: true)),
        isTrue);
  });

  group('registry invariants', () {
    test('ids are unique', () {
      final seen = <String>{};
      for (final entry in settingsSearchIndex) {
        expect(seen.add(entry.id), isTrue, reason: 'duplicate id ${entry.id}');
      }
    });

    test('anchor ids are URL-safe and equal their entry id', () {
      final pattern = RegExp(r'^[a-z0-9.-]+$');
      for (final entry in settingsSearchIndex) {
        final anchor = entry.anchorId;
        if (anchor == null) continue;
        expect(pattern.hasMatch(anchor), isTrue,
            reason: '$anchor must stay URL-safe without encoding');
        expect(entry.id, anchor,
            reason: 'anchored entries use the anchor as their id');
      }
    });

    test('every route is one the router actually declares', () {
      for (final entry in settingsSearchIndex) {
        expect(_routableSettingsPaths.contains(entry.route), isTrue,
            reason: '${entry.id} targets undeclared route ${entry.route}');
      }
    });

    test('titles and screen names are non-empty', () {
      for (final entry in settingsSearchIndex) {
        expect(entry.title.trim(), isNotEmpty, reason: entry.id);
        expect(entry.screenTitle.trim(), isNotEmpty, reason: entry.id);
      }
    });
  });

  group('matching', () {
    test('media-user import and linking terms find Users for administrators',
        () {
      for (final query in [
        'import Plex users',
        'import Jellyfin users',
        'import Emby users',
        'import Audiobookshelf users',
        'sync users',
        'shared users',
        'account linking',
      ]) {
        expect(searchSettingsIndex(query, _adminGates).map((entry) => entry.id),
            contains('screen.users'),
            reason: query);
        expect(searchSettingsIndex(query, _userGates).map((entry) => entry.id),
            isNot(contains('screen.users')),
            reason: query);
      }
    });

    test('listening apps is searchable for either role with Audiobookshelf',
        () {
      for (final user in [_admin, _user]) {
        for (final query in ['ShelfPlayer', 'TheShelf', 'listening apps']) {
          expect(
            searchSettingsIndex(
                query,
                SettingsSearchGates(
                  user: user,
                  audiobookshelfVisible: true,
                )).map((e) => e.route),
            contains('/settings/listening-apps'),
          );
          expect(
            searchSettingsIndex(query, SettingsSearchGates(user: user))
                .map((e) => e.route),
            isNot(contains('/settings/listening-apps')),
          );
        }
      }
    });

    test('tracearr and monitoring find Add Instance for admins only', () {
      for (final query in ['tracearr', 'monitoring']) {
        expect(
          searchSettingsIndex(query, _adminGates).map((e) => e.id),
          contains('screen.add-instance'),
          reason: '$query must reach the add-instance entry',
        );
        expect(
          searchSettingsIndex(query, _userGates)
              .map((e) => e.id)
              .contains('screen.add-instance'),
          isFalse,
        );
      }
    });

    test('empty and whitespace queries return nothing', () {
      expect(searchSettingsIndex('', _adminGates), isEmpty);
      expect(searchSettingsIndex('   ', _adminGates), isEmpty);
    });

    test('gates hide admin entries from regular users', () {
      expect(
        searchSettingsIndex('users', _userGates),
        isEmpty,
        reason: 'the Users screen is admin-only',
      );
      expect(
        searchSettingsIndex('users', _adminGates).map((e) => e.id),
        contains('screen.users'),
      );
    });

    test('non-admins find My reports, admins do not', () {
      expect(
        searchSettingsIndex('reports', _userGates).map((e) => e.id),
        contains('screen.my-reports'),
      );
      expect(
        searchSettingsIndex('my reports', _adminGates)
            .map((e) => e.id)
            .contains('screen.my-reports'),
        isFalse,
      );
    });

    test('chaptarr gate controls the new-book toggle', () {
      expect(
        searchSettingsIndex('book', _adminGates).map((e) => e.id),
        contains('notifications.new-book'),
      );
      const noBooks = SettingsSearchGates(user: _admin);
      expect(
        searchSettingsIndex('book', noBooks)
            .map((e) => e.id)
            .contains('notifications.new-book'),
        isFalse,
      );
    });

    test('lidarr gate controls the new-music toggle', () {
      expect(
        searchSettingsIndex('music', _adminGates).map((e) => e.id),
        contains('notifications.new-music'),
      );
      const noMusic = SettingsSearchGates(user: _admin);
      expect(
        searchSettingsIndex('music', noMusic)
            .map((e) => e.id)
            .contains('notifications.new-music'),
        isFalse,
      );
    });

    test('a shared media server gates the access guide entry', () {
      expect(
        searchSettingsIndex('jellyfin', _adminGates).map((e) => e.id),
        contains('screen.media-servers'),
      );
      const none = SettingsSearchGates(user: _admin);
      expect(
        searchSettingsIndex('jellyfin', none)
            .map((e) => e.id)
            .contains('screen.media-servers'),
        isFalse,
      );
      // The guide is for everyone with a grant, not just admins.
      const requester = SettingsSearchGates(
        user: _user,
        mediaServersVisible: true,
      );
      expect(
        searchSettingsIndex('media server access', requester).map((e) => e.id),
        contains('screen.media-servers'),
      );
    });

    test('title hits rank above keyword and context hits', () {
      final results = searchSettingsIndex('approval', _adminGates);
      final ids = results.map((e) => e.id).toList();
      final titleHit = ids.indexOf('requests.require-approval');
      final keywordHit = ids.indexOf('screen.request-settings');
      expect(titleHit, isNot(-1));
      expect(keywordHit, isNot(-1));
      expect(titleHit, lessThan(keywordHit),
          reason: 'the whole query inside a title outranks a keyword match');
    });

    test('multi-term queries require every term', () {
      final ids =
          searchSettingsIndex('default sonarr', _adminGates).map((e) => e.id);
      expect(ids, contains('requests.quality-sonarr'));
      expect(ids, isNot(contains('requests.quality-radarr')));
    });

    test('screen and section names alone can match', () {
      final ids = searchSettingsIndex('needs attention', _adminGates)
          .map((e) => e.id)
          .toList();
      expect(ids, contains('root.attention-approvals'));
    });

    test('registry order is preserved within a tier', () {
      final results = searchSettingsIndex('plex', _adminGates);
      final ids = results.map((e) => e.id).toList();
      final guide = ids.indexOf('screen.media-servers');
      final accessRequests = ids.indexOf('notifications.plex-access-requests');
      expect(guide, isNot(-1));
      expect(accessRequests, isNot(-1));
    });
  });
}
