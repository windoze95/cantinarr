/// A request-specific artwork proof, stripped in both directions by existing
/// Cantinarr instance-proxy credential-header rules. Only the current server
/// may add it back after it has verified and sanitized the response.
const bookArtworkProofHeader = 'x-cantinarr-book-artwork-token';

/// Lexical client-side half of the server's Chaptarr artwork policy.
///
/// The app does not know the configured Chaptarr origin. Absolute artwork
/// must have server-owned provenance as well as pass these lexical checks.
/// Keep the credential names in sync with server/internal/urlguard and the
/// shared synthetic test corpus, not with a separate substring heuristic.
final _credentialCharacters = RegExp(r'[\p{L}\p{Nd}]', unicode: true);
final _invalidPercent = RegExp(r'%(?![0-9a-fA-F]{2})');
final _hostLabel = RegExp(r'^[a-z0-9-]+$');
final _controls = RegExp(r'[\x00-\x1f\x7f-\x9f]');
final _rawAuthority = RegExp(r'^[a-zA-Z][a-zA-Z0-9+.-]*://[^/]*');
final _encodedPathSeparator = RegExp(r'%25|%2f|%5c', caseSensitive: false);
final _rawUserInfo = RegExp(r'^[A-Za-z][A-Za-z0-9+.-]*://[^/?#]*@');

bool _sensitiveQueryName(String key) {
  // Preserve the existing stricter artwork-specific rule, in addition to
  // the shared generic proxy credential classifier.
  final raw = key.toLowerCase();
  if (raw.contains('%') ||
      const [
        'key',
        'token',
        'secret',
        'password',
        'auth',
        'credential',
        'signature'
      ].any(raw.contains)) {
    return true;
  }
  final n = _credentialCharacters
      .allMatches(key.toLowerCase())
      .map((m) => m.group(0)!)
      .join();
  if (const {'auth', 'cookie', 'setcookie'}.contains(n)) return true;
  if (const [
    'apikey',
    'password',
    'passwd',
    'passphrase',
    'privatekey',
    'secretaccesskey',
    'secretkey',
    'secret',
    'token',
    'authorization',
    'credential',
    'credentials',
  ].any(n.endsWith)) {
    return true;
  }
  if (const {
    'key',
    'sig',
    'signature',
    'authkey',
    'accesskey',
    'awsaccesskeyid'
  }.contains(n)) {
    return true;
  }
  return const [
    'signature',
    'credential',
    'credentials',
    'authkey',
    'accesskey',
    'signingkey',
  ].any(n.endsWith);
}

bool _unsafeQueryValue(String value) {
  final lower = value.toLowerCase();
  return lower.contains('[redacted]') ||
      lower.contains('://') ||
      lower.contains('%') ||
      lower.startsWith('//');
}

Uri? _artworkUri(String value) {
  try {
    if (value.isEmpty ||
        value.contains(r'\') ||
        value.contains('#') ||
        RegExp(r'\s', unicode: true).hasMatch(value) ||
        _controls.hasMatch(value) ||
        _invalidPercent.hasMatch(value) ||
        _rawUserInfo.hasMatch(value)) {
      return null;
    }
    final uri = Uri.tryParse(value);
    if (uri == null || uri.authority.contains('@')) return null;
    // Uri can normalize dot segments. Inspect the raw path before that happens.
    final rawPath = value.split('?').first.replaceFirst(_rawAuthority, '');
    if (_encodedPathSeparator.hasMatch(rawPath)) return null;
    final path = Uri.decodeComponent(rawPath);
    if (path.contains(r'\') ||
        path.contains('//') ||
        _controls.hasMatch(path) ||
        path.split('/').any((s) => s == '.' || s == '..')) {
      return null;
    }
    // Go's url.ParseQuery rejects unescaped semicolon separators as malformed.
    if (uri.query.contains(';')) return null;
    for (final entry in uri.queryParametersAll.entries) {
      if (_sensitiveQueryName(entry.key) ||
          _controls.hasMatch(entry.key) ||
          entry.value
              .any((v) => _controls.hasMatch(v) || _unsafeQueryValue(v))) {
        return null;
      }
    }
    return uri;
  } on FormatException {
    return null;
  } on ArgumentError {
    return null;
  }
}

/// Only a rooted, safe MediaCover path may carry instance-proxy headers.
String? safeBookLocalCover(String? candidate) {
  final value = candidate?.trim() ?? '';
  final uri = _artworkUri(value);
  if (uri == null ||
      uri.hasAuthority ||
      uri.hasScheme ||
      !value.startsWith('/MediaCover/') ||
      uri.path == '/MediaCover/') {
    return null;
  }
  return value;
}

/// Lexical validation of an already-proven public provider URL. This alone
/// cannot establish independence from a publicly named Chaptarr host; callers
/// reading backend JSON must require provenance with verifiedBookProviderCover.
String? safeBookProviderCover(String? candidate) {
  final value = candidate?.trim() ?? '';
  final uri = _artworkUri(value);
  if (uri == null ||
      !const {'http', 'https'}.contains(uri.scheme) ||
      uri.path.isEmpty ||
      uri.path == '/') {
    return null;
  }
  try {
    final port = uri.scheme == 'https' ? 443 : 80;
    if (uri.port != port) return null;
    final segments = uri.pathSegments.expand((s) => s.split('/'));
    if (segments.any((s) =>
        const {'mediacover', 'mediacoverproxy'}.contains(s.toLowerCase()))) {
      return null;
    }
    final host = uri.host.toLowerCase().replaceFirst(RegExp(r'\.$'), '');
    if (!host.contains('.') ||
        host.length > 253 ||
        host.contains(':') ||
        const [
          '.local',
          '.localhost',
          '.internal',
          '.lan',
          '.home',
          '.home.arpa',
          '.onion'
        ].any(host.endsWith)) {
      return null;
    }
    final labels = host.split('.');
    if (RegExp(r'^\d+$').hasMatch(labels.last) ||
        labels.last.startsWith('0x') ||
        labels.any((label) =>
            label.isEmpty ||
            label.length > 63 ||
            label.startsWith('-') ||
            label.endsWith('-') ||
            !_hostLabel.hasMatch(label))) {
      return null;
    }
    // Canonicalize the scheme/hostname; uppercase HTTPS must never become an
    // authenticated local path. Preserve the query and normal URL encoding.
    return uri
        .replace(scheme: uri.scheme.toLowerCase(), host: host, port: port)
        .toString();
  } on FormatException {
    return null;
  } on ArgumentError {
    return null;
  }
}

/// An absolute URL from an older digest/lookup has no trustworthy origin
/// provenance. Fail closed for external art, preserving local proxy art.
String? verifiedBookProviderCover(String? candidate,
        {required bool verified}) =>
    verified ? safeBookProviderCover(candidate) : null;

String? verifiedBookArtwork(String? candidate, {required bool verified}) =>
    safeBookLocalCover(candidate) ??
    verifiedBookProviderCover(candidate, verified: verified);
