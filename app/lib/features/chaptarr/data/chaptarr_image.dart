import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../auth/logic/auth_provider.dart';
import '../../../core/network/book_artwork.dart';

/// A resolved image URL plus any headers needed to fetch it.
typedef ChaptarrImageSource = ({String url, Map<String, String>? headers});

/// Resolves a Chaptarr image `url` field into something loadable.
///
/// Author art comes back as an absolute metadata-provider URL (hardcover, etc.)
/// and loads directly. Owned-book covers come back relative (`/MediaCover/...`),
/// which the Chaptarr web layer also serves under the API-key-authed `/api/v1`
/// prefix — so we route them through the backend's instance proxy and attach the
/// user's bearer token. (Lookup `/MediaCoverProxy` covers aren't fetched; the
/// dashboard only uses the owned record's `/MediaCover` cover.)
///
/// Returns null when there's no usable url or the connection isn't ready.
ChaptarrImageSource? chaptarrImageSource(
  WidgetRef ref,
  String? rawUrl,
  String instanceId,
) {
  final provider = safeBookProviderCover(rawUrl);
  if (provider != null) return (url: provider, headers: null);
  final path = safeBookLocalCover(rawUrl);
  if (path == null) return null;

  final conn = ref.read(authProvider).valueOrNull?.connection;
  final serverUrl = conn?.serverUrl;
  if (serverUrl == null || serverUrl.isEmpty) return null;
  final token = conn?.accessToken ?? '';
  if (token.isEmpty) return null;

  final base = serverUrl.endsWith('/')
      ? serverUrl.substring(0, serverUrl.length - 1)
      : serverUrl;
  final url =
      '$base/api/instances/${Uri.encodeComponent(instanceId)}/api/v1$path';

  return (url: url, headers: {'Authorization': 'Bearer $token'});
}
