import 'package:cantinarr/features/chaptarr/data/chaptarr_models.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const unsafe = [
    ChaptarrImage(
      coverType: 'cover',
      url:
          'https://library.example/chaptarr/api/v1/MediaCover/Books/7/cover.jpg',
      remoteUrl: 'https://library.example/%4dediaCoverProxy/a.jpg',
    ),
    ChaptarrImage(
      coverType: 'cover',
      url: '/MediaCover/Books/7/cover.jpg?apiKey=synthetic',
      remoteUrl: 'https://images.example/a.jpg?access_token=synthetic',
    ),
    ChaptarrImage(
      coverType: 'poster',
      url: 'https://user:secret@images.example/a.jpg',
      remoteUrl: 'https://user:secret@images.example/a.jpg',
    ),
  ];
  test('book and author selectors skip unsafe candidates in order', () {
    const images = [
      ...unsafe,
      ChaptarrImage(
        coverType: 'cover',
        url: '/MediaCover/Books/7/cover.jpg?v=2',
        remoteUrl: 'https://images.example/safe.jpg',
      ),
      ChaptarrImage(
        coverType: 'fanart',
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
}
