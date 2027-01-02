import 'dart:convert';
import 'dart:io';

import 'package:cantinarr/core/network/book_artwork.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final cases = jsonDecode(
    File('../testdata/book_artwork_url_cases.json').readAsStringSync(),
  ) as List<dynamic>;
  for (final c in cases) {
    final row = c as Map<String, dynamic>;
    final raw = row['input'] as String;
    test(row['name'] as String, () {
      expect(safeBookLocalCover(raw) ?? '', row['local']);
      expect(safeBookProviderCover(raw) ?? '', row['provider_syntax']);
      // Legacy absolute URLs fail closed independently of their syntax.
      expect(verifiedBookProviderCover(raw, verified: false), isNull);
      // The first-party backend carries the origin check; a same-origin
      // candidate is never marked verified by that backend.
      final verified = (row['provider'] as String).isNotEmpty;
      expect(verifiedBookProviderCover(raw, verified: verified) ?? '',
          row['provider']);
    });
  }
}
