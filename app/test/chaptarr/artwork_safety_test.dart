import 'package:cantinarr/features/chaptarr/data/chaptarr_models.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const unsafe = [
    ChaptarrImage(
      coverType: 'cover',
      artworkVerified: true,
      url:
          'https://library.example/chaptarr/api/v1/MediaCover/Books/7/cover.jpg',
      remoteUrl: 'https://library.example/%4dediaCoverProxy/a.jpg',
    ),
    ChaptarrImage(
      coverType: 'cover',
      artworkVerified: true,
      url: '/MediaCover/Books/7/cover.jpg?apiKey=synthetic',
      remoteUrl: 'https://images.example/a.jpg?access_token=synthetic',
    ),
    ChaptarrImage(
      coverType: 'poster',
      artworkVerified: true,
      url: 'https://user:secret@images.example/a.jpg',
      remoteUrl: 'https://user:secret@images.example/a.jpg',
    ),
  ];
  test('book and author selectors skip unsafe candidates in order', () {
    const images = [
      ...unsafe,
      ChaptarrImage(
        coverType: 'cover',
        artworkVerified: true,
        url: '/MediaCover/Books/7/cover.jpg?v=2',
        remoteUrl: 'https://images.example/safe.jpg',
      ),
      ChaptarrImage(
        coverType: 'fanart',
        artworkVerified: true,
        remoteUrl: 'https://images.example/fanart.jpg',
      ),
    ];
    const book = ChaptarrBook(id: 7, title: 'Test', images: images);
    expect(book.coverUrl, '/MediaCover/Books/7/cover.jpg?v=2');
    expect(book.remoteCoverUrl, 'https://images.example/safe.jpg');
    const author = ChaptarrAuthor(id: 7, authorName: 'Test', images: images);
    expect(author.coverUrl, '/MediaCover/Books/7/cover.jpg?v=2');
    expect(author.portraitUrl, 'https://images.example/safe.jpg');
  });
  test('all-invalid book and author candidates yield no artwork', () {
    const book = ChaptarrBook(id: 7, title: 'Test', images: unsafe);
    expect(book.coverUrl, isNull);
    expect(book.remoteCoverUrl, isNull);
    const author = ChaptarrAuthor(id: 7, authorName: 'Test', images: unsafe);
    expect(author.coverUrl, isNull);
    expect(author.portraitUrl, isNull);
  });

  test('configured library URL in legacy metadata is not verified provider art',
      () {
    const unsafe = {
      'coverType': 'cover',
      'remoteUrl': 'https://library.example/art/42.jpg',
    };
    const safe = {
      'coverType': 'cover',
      'remoteUrl': 'https://images.example/safe.jpg?size=large&v=4',
      'artworkVerified': true,
    };
    final book = ChaptarrBook.fromJson({
      'id': 1,
      'title': 'Fixture',
      'images': [unsafe, safe]
    }, serverVerifiedArtwork: true);
    expect(book.remoteCoverUrl, safe['remoteUrl']);
    final only = ChaptarrBook.fromJson({
      'id': 1,
      'title': 'Fixture',
      'images': [unsafe]
    }, serverVerifiedArtwork: true);
    expect(only.remoteCoverUrl, isNull);
  });
  test('short signed query field and redacted value rejected', () {
    expect(safeBookProviderCover('https://images.example/a.jpg?sig=fixture'),
        isNull);
    expect(
        safeBookProviderCover(
            'https://images.example/a.jpg?sig=%5BREDACTED%5D'),
        isNull);
    expect(safeBookProviderCover('https://images.example/a.jpg?size=large&v=4'),
        'https://images.example/a.jpg?size=large&v=4');
  });

  test('old proxy cannot confer provenance with a forged image flag', () {
    const images = [
      {
        'coverType': 'cover',
        'remoteUrl': 'https://library.example/art/42.jpg',
        'artworkVerified': true
      },
      {
        'coverType': 'cover',
        'url': '/MediaCover/Books/1/cover.jpg',
        'artworkVerified': true
      },
    ];
    final book =
        ChaptarrBook.fromJson({'id': 1, 'title': 'Fixture', 'images': images});
    expect(book.remoteCoverUrl, isNull);
    expect(book.coverUrl, '/MediaCover/Books/1/cover.jpg');
  });
  for (final query in ['sig=fixture', 'sig=%5BREDACTED%5D']) {
    for (final hasSafe in [true, false]) {
      test('signed image skipped: $query; safe=$hasSafe', () {
        const safe = 'https://images.example/safe.jpg?size=large&v=4';
        final book = ChaptarrBook.fromJson({
          'id': 1,
          'title': 'Fixture',
          'images': [
            {
              'coverType': 'cover',
              'remoteUrl': 'https://images.example/a.jpg?$query',
              'artworkVerified': true
            },
            if (hasSafe)
              {'coverType': 'cover', 'remoteUrl': safe, 'artworkVerified': true}
          ]
        }, serverVerifiedArtwork: true);
        expect(book.remoteCoverUrl, hasSafe ? safe : null);
      });
    }
  }
}
