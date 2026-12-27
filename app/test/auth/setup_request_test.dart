import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'package:cantinarr/features/auth/data/auth_service.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('setup sends proof only in JSON when required; login omits it', () async {
    final random = Random.secure();
    String fixture(int length) =>
        List.generate(length, (_) => random.nextInt(16).toRadixString(16))
            .join();
    final token = fixture(64);
    final password = fixture(24);
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    final requests =
        <({String path, bool hasQuery, bool hasProof, bool matches})>[];
    var proofRequired = true;
    server.listen((request) async {
      request.response.headers.contentType = ContentType.json;
      if (request.uri.path == '/api/auth/status') {
        request.response.write(jsonEncode({
          'needs_setup': true,
          if (proofRequired) 'setup_token_required': true,
        }));
      } else {
        final data = jsonDecode(await utf8.decoder.bind(request).join())
            as Map<String, dynamic>;
        requests.add((
          path: request.uri.path,
          hasQuery: request.uri.hasQuery,
          hasProof: data.containsKey('setup_token'),
          matches: data['setup_token'] == token,
        ));
        request.response.statusCode =
            request.uri.path == '/api/auth/setup' ? 201 : 200;
        request.response.write(jsonEncode({
          'access_token': fixture(64),
          'refresh_token': fixture(64),
          'device_id': 'synthetic-device',
          'user': {'id': 1, 'username': 'operator', 'role': 'admin'},
        }));
      }
      await request.response.close();
    });

    final origin = 'http://127.0.0.1:${server.port}';
    final auth = AuthService();
    final status = await auth.getServerStatus(origin);
    expect(status.setupTokenRequired, isTrue);
    await auth.setup(origin, 'operator', password, 'test device', '',
        setupToken: token);
    proofRequired = false;
    final oldStatus = await auth.getServerStatus(origin);
    expect(oldStatus.needsSetup, isTrue);
    expect(oldStatus.setupTokenRequired, isFalse);
    await auth.setup(origin, 'operator', password, 'test device', '');
    await auth.login(origin, 'operator', password, 'test device', '');

    expect(requests, [
      (path: '/api/auth/setup', hasQuery: false, hasProof: true, matches: true),
      (path: '/api/auth/setup', hasQuery: false, hasProof: false, matches: false),
      (path: '/api/auth/login', hasQuery: false, hasProof: false, matches: false),
    ]);
  });
}
