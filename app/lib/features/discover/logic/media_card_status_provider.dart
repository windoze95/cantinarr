import 'dart:async';
import 'dart:convert';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import '../../../core/network/backend_client.dart';
import '../../../core/providers/library_refresh_provider.dart';
import '../../../core/providers/realtime_provider.dart';
import '../../auth/logic/auth_provider.dart';
import '../../request/data/request_service.dart';
import '../data/tmdb_models.dart';
import 'cover_4k_badges_provider.dart';
import 'search_library_status.dart';
import 'tv_card_status_provider.dart';

/// Who is asking, and which library answers. Only a change here makes the last
/// known badges somebody else's; tokens are deliberately left out.
final _mediaCardScopeProvider =
    Provider.family<({String? instanceId, String identity}), MediaType>(
        (ref, type) => ref.watch(authProvider.select((value) {
              final connection = value.valueOrNull?.connection;
              final user = value.valueOrNull?.user;
              final instanceId = type == MediaType.movie
                  ? connection?.defaultRadarrInstance?.id
                  : connection?.defaultSonarrInstance?.id;
              return (
                instanceId: instanceId,
                identity: jsonEncode([
                  connection?.serverUrl,
                  user?.id,
                  user?.role,
                  user?.permissions,
                  user?.child,
                  user?.contentLimits?.toJson(),
                ]),
              );
            })));

/// Both media types use the server projection on scan-capable servers.
/// Reuses the bounded visible-card cache without copying its scheduling logic.
/// It outlives its cards: opening a title covers every card, and going back
/// must not read the whole page again.
final mediaCardStatusCacheProvider =
    ChangeNotifierProvider.family<TVCardStatusCache, MediaType>((ref, type) {
  final id = ref.watch(_mediaCardScopeProvider(type)).instanceId;
  final show4K = ref.watch(cover4KBadgesProvider);
  final service = RequestService(backendDio: ref.watch(backendClientProvider));
  final cache = TVCardStatusCache(
      availableFor: const Duration(minutes: 10),
      now: ref.watch(tvCardStatusClockProvider),
      load: (tmdbId, token) => service.checkStatusDetail(tmdbId, type,
          instanceId: id,
          includeInstanceStatuses: false,
          include4K: show4K,
          cancelToken: token));
  cache.foreground = WidgetsBinding.instance.lifecycleState == null ||
      WidgetsBinding.instance.lifecycleState == AppLifecycleState.resumed;
  // Every return to the app refreshes the session, which says nothing about
  // the library. Changed access arrives as media_availability_changed.
  ref.listen(authProvider, (_, __) => cache.refresh());
  ref.listen(libraryRefreshTickProvider, (_, __) => cache.invalidate());
  ref.listen(libraryChangedEventsProvider, (_, next) {
    switch (next.valueOrNull?.type) {
      case null:
        return;
      case 'media_availability_changed' || 'request_status_changed':
        cache.invalidate();
      default:
        cache.refresh();
    }
  });
  WidgetsBinding.instance.addObserver(cache);
  ref.onDispose(() => WidgetsBinding.instance.removeObserver(cache));
  return cache;
});

final mediaCardStatusProvider = FutureProvider.autoDispose
    .family<LibraryStatus?, (MediaType, int)>((ref, key) async {
  final cache = ref.watch(mediaCardStatusCacheProvider(key.$1));
  if (!cache.foreground) return cache.peek(key.$2);
  Timer? timer;
  var disposed = false;
  ref.onDispose(() {
    disposed = true;
    timer?.cancel();
  });
  ref.onCancel(() => timer?.cancel());
  ref.onResume(() =>
      timer = Timer(cache.remainingFreshness(key.$2), ref.invalidateSelf));
  final result = await cache.read(key.$2);
  // Replacing the authorization scope cancels its pending cache reads. Their
  // completion is not a backend verdict for the replacement scope.
  if (disposed ||
      !identical(cache, ref.read(mediaCardStatusCacheProvider(key.$1)))) {
    return null;
  }
  timer = Timer(cache.remainingFreshness(key.$2), ref.invalidateSelf);
  return result;
});
