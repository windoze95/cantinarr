import 'dart:convert';
import 'dart:io';

import 'package:cantinarr/core/network/backend_auth_interceptor.dart';
import 'package:cantinarr/features/chaptarr/data/chaptarr_api_service.dart';
import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';

// A legacy instance can supply arbitrary JSON markers. Only a current
// first-party proxy can produce a proof bound to this particular request.
const proofHeader = 'x-cantinarr-book-artwork-token';
const legacyCapability = 'cantinarr.bookArtworkVerification';
const providerArt = 'https://images.example/cover.jpg';
const localArt = '/MediaCover/Books/7/cover.jpg';

void main() {
  late HttpServer server;
  late Dio dio;
  late ChaptarrApiService api;
  late bool modern;
  late bool force401;
  late bool proofMismatch;
  late bool local;
  late bool marked;
  late bool duplicate;
  late String? redirectTo;
  late List<String?> challenges;
  late int refreshes;
  late String access;
  setUp(() async {
    modern = true;
    force401 = false;
    proofMismatch = false;
    local = false;
    marked = true;
    duplicate = false;
    redirectTo = null;
    challenges = [];
    refreshes = 0;
    access = 'fixture-access';
    server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((r) async {
      r.response.headers.contentType = ContentType.json;
      if (r.uri.path == '/api/auth/refresh') {
        refreshes++;
        await r.drain<void>();
        r.response.write(jsonEncode({
          'access_token': 'fixture-refreshed',
          'refresh_token': 'fixture-refresh',
        }));
      } else {
        final challenge = r.headers.value(proofHeader);
        challenges.add(challenge);
        if (redirectTo != null) {
          r.response.statusCode = 302;
          r.response.headers.set('location', redirectTo!);
        } else if (force401 &&
            r.headers.value('authorization') == 'Bearer fixture-access') {
          r.response.statusCode = 401;
          r.response.write('{}');
        } else {
          if (modern && challenge != null) {
            final returnedProof = proofMismatch
                ? (challenges.length > 1
                    ? challenges[challenges.length - 2]
                    : null)
                : challenge;
            if (returnedProof != null) {
              r.response.headers.set(proofHeader, returnedProof);
              if (duplicate) r.response.headers.add(proofHeader, returnedProof);
            }
          }
          r.response.write(jsonEncode([
            {
              'id': 7,
              'title': 'Fixture',
              'images': [
                {
                  'coverType': 'cover',
                  if (local) 'url': localArt,
                  'remoteUrl': providerArt,
                  'artworkVerified': marked,
                },
              ],
            },
          ]));
        }
      }
      await r.response.close();
    });
    final base = 'http://127.0.0.1:${server.port}';
    dio = Dio(BaseOptions(baseUrl: base, extra: {legacyCapability: true}));
    dio.interceptors.add(BackendAuthInterceptor(
      getAccessToken: () => access,
      getRefreshToken: () => 'fixture-refresh',
      getServerUrl: () => base,
      onTokenRefreshed: (a, r) async {
        access = a;
      },
      onAuthExpired: () {},
    ));
    api = ChaptarrApiService(backendDio: dio, instanceId: 'books');
  });
  tearDown(() async {
    dio.close(force: true);
    await server.close(force: true);
  });

  test(
      'downgrade at same URL cannot trust a forged marker after a valid response',
      () async {
    expect((await api.lookupBook('test')).single.remoteCoverUrl, providerArt);
    modern = false;
    final book = (await api.lookupBook('test')).single;
    expect(book.remoteCoverUrl, isNull);
    expect(challenges.first, isNotNull);
    expect(challenges.last, isNot(challenges.first));
  });

  test('reconnect with stale capability cannot trust previous response proof',
      () async {
    expect((await api.lookupBook('test')).single.remoteCoverUrl, providerArt);
    proofMismatch = true;
    final reconnect = Dio(BaseOptions(
        baseUrl: dio.options.baseUrl, extra: {legacyCapability: true}));
    addTearDown(() => reconnect.close(force: true));
    final book =
        (await ChaptarrApiService(backendDio: reconnect, instanceId: 'books')
                .lookupBook('test'))
            .single;
    expect(book.remoteCoverUrl, isNull);
    expect(challenges.first, isNot(challenges.last));
  });

  test(
      '401 refresh and retry to downgraded server cannot trust stale capability',
      () async {
    modern = false;
    force401 = true;
    final book = (await api.lookupBook('test')).single;
    expect(refreshes, 1);
    expect(book.remoteCoverUrl, isNull);
    expect(challenges.length, 2);
  });

  test(
      '401 refresh and retry to current server retains verified provider artwork',
      () async {
    force401 = true;
    final book = (await api.lookupBook('test')).single;
    expect(refreshes, 1);
    expect(book.remoteCoverUrl, providerArt);
    expect(challenges.length, 2);
  });

  test(
      'older server keeps local authenticated artwork but drops unverified provider fallback',
      () async {
    modern = false;
    local = true;
    final book = (await api.lookupBook('test')).single;
    expect(book.coverUrl, localArt);
    expect(book.remoteCoverUrl, isNull);
  });

  test('current response works without cached capability, even after reconnect',
      () async {
    dio.options.extra.remove(legacyCapability);
    expect((await api.lookupBook('test')).single.remoteCoverUrl, providerArt);
  });
  test('matching response proof cannot authorize an unmarked image', () async {
    marked = false;
    expect((await api.lookupBook('test')).single.remoteCoverUrl, isNull);
  });

  test('duplicate response proof fails closed', () async {
    duplicate = true;
    expect((await api.lookupBook('test')).single.remoteCoverUrl, isNull);
  });
  test('cross-origin redirected response cannot establish provenance',
      () async {
    final other = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => other.close(force: true));
    other.listen((r) async {
      final challenge = r.headers.value(proofHeader);
      if (challenge != null) r.response.headers.set(proofHeader, challenge);
      r.response.headers.contentType = ContentType.json;
      r.response.write(jsonEncode([
        {
          'id': 7,
          'title': 'Fixture',
          'images': [
            {
              'coverType': 'cover',
              'remoteUrl': providerArt,
              'artworkVerified': true
            }
          ]
        }
      ]));
      await r.response.close();
    });
    redirectTo = 'http://127.0.0.1:${other.port}/redirected';
    final book = (await api.lookupBook('test')).single;
    expect(book.remoteCoverUrl, isNull);
  });
}
