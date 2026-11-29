import 'dart:async';

import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/network/backend_client.dart';
import '../../../core/providers/realtime_provider.dart';
import '../../auth/logic/auth_provider.dart';
import 'chaptarr_models.dart';

typedef LinkScope = ({
  String instance,
  int? author,
  String? foreign,
  bool admin
});

String authorLinksPath(LinkScope scope) =>
    '/api/admin/instances/${Uri.encodeComponent(scope.instance)}/authors/${scope.author}/book-links';

extension ReviewedBook on ChaptarrBook {
  Map<String, dynamic> get linkIdentity => {
        'id': id,
        'authorId': authorId,
        'foreignBookId': foreignBookId,
        'foreignEditionId': foreignEditionId,
        'mediaType': mediaType,
        'added': added,
      };

  bool get reviewable =>
      linkStateKnown &&
      id > 0 &&
      authorId > 0 &&
      (foreignBookId?.trim().isNotEmpty ?? false) &&
      (foreignEditionId?.trim().isNotEmpty ?? false) &&
      DateTime.tryParse(added ?? '') != null &&
      (mediaType == 'ebook' || mediaType == 'audiobook');

  bool sameCopy(ChaptarrBook other) =>
      id == other.id &&
      authorId == other.authorId &&
      foreignBookId == other.foreignBookId &&
      foreignEditionId == other.foreignEditionId &&
      mediaType == other.mediaType &&
      added == other.added;
}

class BookFormatLink {
  final int id;
  final String ebook, audio;
  final List<ChaptarrBook> copies;
  BookFormatLink.fromJson(Map<String, dynamic> json)
      : id = json['id'] as int,
        ebook = json['ebook'] as String,
        audio = json['audiobook'] as String,
        copies = [
          for (final b in json['copies'] as List? ?? const [])
            ChaptarrBook.fromJson(b)
        ];

  bool includes(String? key) => key == ebook || key == audio;

  bool matches(List<ChaptarrBook> books) {
    final members = books.where((b) => includes(b.foreignBookId)).toList();
    return copies.isNotEmpty &&
        members.length == copies.length &&
        copies.every((copy) => members.where(copy.sameCopy).length == 1);
  }
}

class BookLinkView {
  final int? revision;
  final List<BookFormatLink> links;
  const BookLinkView([this.revision, this.links = const []]);
}

final bookLinksChanged =
    StateProvider.autoDispose.family<int, String>((ref, id) => 0);
final bookLinksProvider = FutureProvider.autoDispose
    .family<BookLinkView, LinkScope>((ref, scope) async {
  final session = ref.watch(authProvider).asData?.value;
  if (session?.user == null || (scope.admin && !session!.user!.isAdmin)) {
    return const BookLinkView();
  }
  ref.watch(bookLinksChanged(scope.instance));
  final cancel = CancelToken();
  ref.onDispose(cancel.cancel);
  ref.listen(
      arrQueueChangedProvider(
          (instanceId: scope.instance, serviceType: 'chaptarr')), (_, next) {
    if (next.hasValue) ref.invalidateSelf();
  });
  // Also observe an edit from another client, and recover if a webhook was
  // missed. Start the timer after the response so a slow read can finish.
  Timer? expiry;
  bool listening = true;
  void schedule() {
    expiry?.cancel();
    if (listening && !cancel.isCancelled) {
      expiry = Timer(const Duration(minutes: 1), ref.invalidateSelf);
    }
  }
  ref.onCancel(() {
    listening = false;
    expiry?.cancel();
  });
  ref.onResume(() {
    listening = true;
    schedule();
  });
  ref.onDispose(() => expiry?.cancel());
  try {
    return await loadBookLinks(ref.watch(backendClientProvider), scope,
        cancel: cancel);
  } finally {
    schedule();
  }
});

Future<BookLinkView> loadBookLinks(Dio dio, LinkScope scope,
    {CancelToken? cancel}) async {
  try {
    final response = await dio.get(
        scope.admin ? authorLinksPath(scope) : '/api/requests/book-links',
        queryParameters: scope.admin
            ? null
            : {
                'instance_id': scope.instance,
                if (scope.author != null) 'author_id': scope.author,
                if (scope.foreign != null) 'foreign_id': scope.foreign,
              },
        cancelToken: cancel);
    final json = response.data as Map;
    return BookLinkView(json['revision'] as int?, [
      for (final link in json['links'] as List? ?? const [])
        BookFormatLink.fromJson(link)
    ]);
  } on DioException catch (e) {
    if (e.response?.statusCode == 404 || e.response?.statusCode == 403) {
      return const BookLinkView();
    }
    rethrow;
  }
}
