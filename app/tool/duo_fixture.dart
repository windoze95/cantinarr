// Development-only fixture shared by the request resize test and native
// simulator handoff. No upstream services, real titles, or persistent writes.
import 'dart:convert';
import 'dart:io';

typedef FixtureReply = ({int status, Object data});

class DuoFixture {
  static const username = 'duo-viewer';
  static const password = 'synthetic-only';
  static const user = {'id': 1, 'username': username, 'role': 'user'};
  static const session = {
    'access_token': 'fixture-access',
    'refresh_token': 'fixture-refresh',
    'user': user,
  };
  static const movie = 'The Paper Observatory';
  static const show = 'Lantern Station';
  static const overview = 'A fictional crew maps an imaginary coastline.';
  static const movieId = 70101;
  static const tvId = 70102;
  static const tvdbId = 71002;
  static const port = 8701;

  static final config = {
    'server_name': 'Duo Fixture',
    'services': {'tmdb': true, 'radarr': true, 'sonarr': true},
    'instance_assignments': true,
    'radarr_request_destinations': true,
    'sonarr_request_destinations': true,
    'instances': [
      for (final (media, service) in [('movie', 'radarr'), ('tv', 'sonarr')])
        for (final alternate in [false, true])
          {
            'id': '$media-${alternate ? 'alternate' : 'default'}',
            'service_type': service,
            'name': alternate ? 'Alternate library' : 'Default library',
            'assigned': true,
            'is_default': !alternate,
            'request_default': !alternate,
          },
    ],
  };

  final posts = <Map<String, dynamic>>[];
  final creations = <Map<String, dynamic>>[];
  final statusReads = <Uri>[];
  Future<void>? holdCreation;
  String? unavailableOptionsFor;

  static Map<String, Object> _title(bool tv, {bool spotlight = false}) => {
        'id': spotlight ? (tv ? 70104 : 70103) : (tv ? tvId : movieId),
        if (tv)
          'name': spotlight ? 'Signal at Noon' : show
        else
          'title': spotlight ? 'Ocean on Paper' : movie,
        if (!spotlight) (tv ? 'first_air_date' : 'release_date'): '2023-04-19',
        'overview': overview,
        if (tv) ...{
          'external_ids': {'tvdb_id': tvdbId},
          'seasons': [
            for (final number in [1, 2, 3])
              {
                'id': 800 + number,
                'season_number': number,
                'name': 'Season $number',
                'episode_count': 6,
              },
          ],
        },
      };

  Future<FixtureReply> handle(String method, Uri uri, String body) async {
    final path = uri.path;
    final query = uri.queryParameters;
    if (method == 'POST' && path == '/api/requests') {
      final request = jsonDecode(body) as Map<String, dynamic>;
      posts.add(request);
      await holdCreation;
      creations.add(request);
      return (status: 201, data: {'id': creations.length, 'status': 'pending'});
    }
    if (method == 'POST' && path == '/api/auth/login') {
      final login = jsonDecode(body) as Map<String, dynamic>;
      return login['username'] == username && login['password'] == password
          ? (status: 200, data: session)
          : (status: 401, data: {'error': 'Invalid credentials'});
    }
    if (method == 'POST' && path == '/api/auth/refresh') {
      return (status: 200, data: session);
    }
    if (method != 'GET') {
      return (status: 404, data: {'error': 'Unsupported fixture mutation'});
    }
    if (path == '/api/requests/options') {
      final instance = query['instance_id'];
      if (instance != null && instance == unavailableOptionsFor) {
        return (
          status: 503,
          data: {'error': 'Fixture options temporarily unavailable'}
        );
      }
      return (
        status: 200,
        data: {
          'can_choose_season': query['media_type'] == 'tv',
          'can_choose_quality': true,
          'default_season_scope': 'all',
          'quality_profiles': [
            {'id': 11, 'name': 'Standard quality'},
            {
              'id': instance?.endsWith('-alternate') == true ? 72 : 12,
              'name': 'Archive quality'
            },
          ],
          'request_destinations': true,
          'destination_instance_id': instance,
          'destination_applicable': true,
          'can_choose_destination': true,
          'destination_revision': '$instance-r1',
          'default_destination_key': 'default-folder',
          'destinations': [
            {'key': 'default-folder', 'label': 'Default folder'},
            {'key': 'archive-folder', 'label': 'Archive folder'},
          ],
        }
      );
    }
    final requestStatus =
        RegExp(r'^/api/requests/(\d+)/status$').firstMatch(path);
    if (requestStatus != null) {
      statusReads.add(uri);
      final accepted = creations.where((request) =>
          '${request['tmdb_id']}' == requestStatus[1] &&
          (query['instance_id'] == null ||
              request['instance_id'] == query['instance_id']));
      final seasons = accepted.lastOrNull?['seasons'] as List?;
      return (
        status: 200,
        data: {
          'status': accepted.isEmpty ? 'unavailable' : 'pending',
          'seasons': [
            if (seasons != null)
              for (final season in seasons)
                {'season_number': season, 'status': 'pending'},
          ],
        }
      );
    }
    return (
      status: 200,
      data: switch (path) {
        '/api/auth/status' => {'needs_setup': false},
        '/api/auth/me' => user,
        '/api/config' => config,
        '/api/media/movie/$movieId' => _title(false),
        '/api/media/tv/$tvId' => _title(true),
        '/api/discover/movies/featured' || '/api/discover/tv/featured' => {
            'page': 1,
            'total_pages': 1,
            'source': 'tmdb_trending',
            'results': [
              _title(path.contains('/tv/'), spotlight: true),
              _title(path.contains('/tv/'))
            ],
          },
        '/api/genres/movie' || '/api/genres/tv' => {'genres': []},
        '/api/requests' => {'requests': []},
        _
            when path.startsWith('/api/discover/movies/') ||
                path.startsWith('/api/discover/tv/') =>
          {
            'page': 1,
            'total_pages': 1,
            'results': [_title(path.contains('/tv/'), spotlight: true)],
          },
        _ when path.startsWith('/api/instances/') => [],
        _ => {'page': 1, 'total_pages': 1, 'results': []},
      }
    );
  }
}

Future<void> main() async {
  final fixture = DuoFixture();
  final server =
      await HttpServer.bind(InternetAddress.loopbackIPv4, DuoFixture.port);
  stdout.writeln(
      'Synthetic Duo server listening on http://127.0.0.1:${server.port}');
  await for (final request in server) {
    // Handle reads during the delayed write so the fixture does not serialize
    // unrelated status refreshes behind request creation.
    _serve(fixture, request);
  }
}

Future<void> _serve(DuoFixture fixture, HttpRequest request) async {
  final method = request.method;
  final uri = request.uri;
  final submitting = method == 'POST' && uri.path == '/api/requests';
  try {
    final body = await utf8.decoder.bind(request).join();
    if (submitting) {
      fixture.holdCreation = Future<void>.delayed(const Duration(seconds: 2));
      stdout.writeln('POST /api/requests $body');
    }
    final reply = await fixture.handle(method, uri, body);
    if (submitting) {
      stdout.writeln(
          'creation ${fixture.creations.length}: ${jsonEncode(reply.data)}');
    } else if (method == 'GET' &&
        uri.path.startsWith('/api/requests/') &&
        uri.path.endsWith('/status') &&
        (reply.data as Map)['status'] == 'pending') {
      stdout.writeln('GET $uri → pending');
    }
    request.response
      ..statusCode = reply.status
      ..headers.contentType = ContentType.json
      ..write(jsonEncode(reply.data));
  } finally {
    await request.response.close();
  }
}
