import 'dart:convert';

import 'package:bilisail/domain/page_result.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/domain/user.dart';
import 'package:bilisail/domain/video.dart';
import 'package:bilisail/features/feed/domain/feed_repository.dart';
import 'package:bilisail/features/feed/domain/home_channel.dart';
import 'package:bilisail/features/feed/domain/home_repository.dart';
import 'package:bilisail/features/library/domain/library_repository.dart';
import 'package:bilisail/features/profile/domain/profile_repository.dart';
import 'package:bilisail/features/search/domain/search_repository.dart';
import 'package:bilisail/features/search/domain/search_result.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:bilisail/bilisail_source/data_adapter.dart';

void main() {
  final account = BiliSailAccount.fromVerifiedMid('12345678');
  final cancellation = RequestCancellation();

  test('epid-only playback history emits a PGC candidate', () async {
    final entry = WatchHistoryEntry(
      video: const VideoSummary(
        id: VideoId(''),
        title: 'Episode without BV',
        coverUrl: '',
        author: 'Creator',
        categoryName: '番剧',
        duration: Duration(minutes: 24),
      ),
      part: const VideoPart(
        cid: 'cid-9',
        page: 1,
        title: 'Episode 9',
        duration: Duration(minutes: 24),
      ),
      episodeId: '9009',
      position: const Duration(minutes: 2),
      watchedAt: DateTime.fromMillisecondsSinceEpoch(1730000000123),
    );
    final repository = _HistoryRepository(
      WatchHistoryPage([entry], hasMore: false),
    );
    final adapter = BiliSailDataAdapter(
      account: account,
      library: repository,
      currentSessionScope: () => account.scope,
    );

    final page = await adapter.history(cancellation: cancellation);

    final candidate = page.items.single.toCandidateInput();
    expect(candidate['platformItemId'], 'ep9009');
    expect(candidate['kind'], 'bangumi');
    expect(candidate['url'], 'https://www.bilibili.com/bangumi/play/ep9009');
    expect(candidate['title'], 'Episode without BV');
    expect(candidate['metadata'], containsPair('categoryName', '番剧'));
  });

  test('history publishes canonical links without treating watch time as publication', () async {
    final watchedAt = DateTime.fromMillisecondsSinceEpoch(1730000000123);
    final history = _HistoryRepository(
      WatchHistoryPage(
        [
          WatchHistoryEntry.content(
            type: HistoryContentType.course,
            id: '800',
            title: 'Course',
            coverUrl: '',
            author: '',
            watchedAt: watchedAt,
            courseSeason: true,
            deletionKey: 'pugv_private_key',
          ),
        ],
        hasMore: true,
        nextCursor: '800:1730000000:pugv',
      ),
    );
    final adapter = BiliSailDataAdapter(
      account: account,
      library: history,
      currentSessionScope: () => account.scope,
    );
    final result = await adapter.history(
      cursor: '801:1730000001:pugv',
      cancellation: cancellation,
    );
    expect(history.cursor, '801:1730000001:pugv');
    expect(result.nextCursor, '800:1730000000:pugv');
    final item = result.items.single.toCandidateInput();
    expect(item['platformItemId'], 'course:ss800');
    expect(item['url'], 'https://www.bilibili.com/cheese/play/ss800');
    expect(item['visibility'], 'private');
    expect(item.containsKey('publishedAtMs'), isFalse);
    expect(item['metadata'], containsPair('watchedAtMs', 1730000000123));
    expect(jsonEncode(item), isNot(contains('pugv_private_key')));
  });

  test(
    'home candidate preserves Bili identity and public fields only',
    () async {
      final feed = _FeedRepository(
        PageResult(
          items: [
            VideoSummary(
              id: VideoId('BV1AbCdEfGhJ'),
              title: 'Public title',
              coverUrl:
                  'https://i0.hdslb.com/bfs/archive/cover.jpg?token=secret',
              author: 'Creator',
              duration: Duration(seconds: 84),
              playCount: 321,
              danmakuCount: 9,
              publishedAt: DateTime.fromMillisecondsSinceEpoch(1700000000000),
              authorId: UserId('7788'),
            ),
          ],
          hasMore: true,
          nextCursor: 'cursor-2',
        ),
      );
      final adapter = BiliSailDataAdapter(
        account: account,
        feed: feed,
        currentSessionScope: () => account.scope,
      );

      final page = await adapter.home(page: 1, cancellation: cancellation);

      expect(account.accountId, 'bilibili-12345678');
      expect(page.accountId, account.accountId);
      expect(page.hasMore, isTrue);
      expect(page.nextCursor, 'cursor-2');
      final candidate = page.items.single.toCandidateInput();
      expect(candidate['platformItemId'], 'BV1AbCdEfGhJ');
      expect(candidate['kind'], 'video');
      expect(candidate['visibility'], 'public');
      expect(candidate['url'], 'https://www.bilibili.com/video/BV1AbCdEfGhJ');
      expect(candidate['title'], 'Public title');
      expect(candidate['publishedAtMs'], 1700000000000);
      final metadata = candidate['metadata']! as Map<String, Object?>;
      expect(metadata['authorName'], 'Creator');
      expect(metadata['authorMid'], '7788');
      expect(metadata['durationMs'], 84000);
      expect(metadata['playCount'], 321);
      expect(metadata['danmakuCount'], 9);
      expect(
        metadata['coverUrl'],
        'https://i0.hdslb.com/bfs/archive/cover.jpg',
      );
      expect(jsonEncode(metadata), isNot(contains('secret')));
      expect(jsonEncode(metadata), isNot(contains('token')));
    },
  );

  test(
    'search and ranking delegate unchanged parameters to existing repositories',
    () async {
      final video = const VideoSummary(
        id: VideoId('BV1AbCdEfGhJ'),
        title: 'Search result',
        coverUrl: '',
        author: 'Creator',
        duration: Duration.zero,
      );
      final search = _SearchRepository(
        SearchPage(items: [SearchVideoEntry(video)], hasMore: true),
      );
      final ranking = _RankingRepository(
        PageResult(items: [video], hasMore: false),
      );
      final adapter = BiliSailDataAdapter(
        account: account,
        searchRepository: search,
        rankingRepository: ranking,
        currentSessionScope: () => account.scope,
      );

      final searchPage = await adapter.search(
        query: '  cats  ',
        page: 3,
        cancellation: cancellation,
      );
      final rankingPage = await adapter.ranking(
        categoryId: '188',
        cancellation: cancellation,
      );

      expect(search.query, 'cats');
      expect(search.page, 3);
      expect(search.category, SearchCategory.video);
      expect(search.cancellation, same(cancellation));
      expect(searchPage.items.single.platformItemId, 'BV1AbCdEfGhJ');
      expect(searchPage.nextCursor, '4');
      expect(ranking.categoryId, '188');
      expect(ranking.cancellation, same(cancellation));
      expect(rankingPage.items.single.title, 'Search result');
    },
  );

  test(
    'favorites and following use the current verified account scope',
    () async {
      final home = _HomeRepository(
        const HomePage([
          HomeEntry(
            id: 'BV1AbCdEfGhJ',
            title: 'Saved video',
            kind: HomeEntryKind.video,
            bvid: 'BV1AbCdEfGhJ',
            url: null,
          ),
        ], hasMore: false),
      );
      final following = _FollowingRepository(
        ProfilePage(
          items: [
            ProfileEntry(
              id: '7788',
              title: 'Followed creator',
              subtitle: 'Creator signature',
              kind: ProfileEntryKind.user,
              followedAt: DateTime.fromMillisecondsSinceEpoch(
                1710000000000,
                isUtc: true,
              ),
            ),
          ],
          hasMore: false,
        ),
      );
      final adapter = BiliSailDataAdapter(
        account: account,
        favoritesRepository: home,
        followingRepository: following,
        currentSessionScope: () => 'user:12345678',
      );

      final favorites = await adapter.favorites(
        folderId: '456',
        cancellation: cancellation,
      );
      final followed = await adapter.following(cancellation: cancellation);

      expect(home.query?.channel, HomeChannel.favorites);
      expect(home.query?.scope, 'user:12345678');
      expect(home.query?.folderId, '456');
      expect(favorites.items.single.platformItemId, 'BV1AbCdEfGhJ');
      expect(following.owner?.value, '12345678');
      expect(followed.items.single.kind, 'creator');
      expect(followed.items.single.platformItemId, 'mid7788');
      expect(followed.items.single.description, 'Creator signature');
      expect(followed.items.single.metadata['followedAtMs'], 1710000000000);
    },
  );

  test(
    'account mismatch blocks a read before it reaches the repository',
    () async {
      final adapter = BiliSailDataAdapter(
        account: account,
        feed: _FeedRepository.error(StateError('offline')),
        currentSessionScope: () => 'user:999',
      );

      await expectLater(
        adapter.home(page: 1, cancellation: cancellation),
        throwsA(isA<BiliSailSourceFailure>()),
      );
      expect(adapter.account.accountId, 'bilibili-12345678');
    },
  );

  test('repository failures propagate instead of becoming an empty successful page', () async {
    final adapter = BiliSailDataAdapter(
      account: account,
      feed: _FeedRepository.error(StateError('offline')),
      currentSessionScope: () => 'user:12345678',
    );

    await expectLater(
      adapter.home(page: 1, cancellation: cancellation),
      throwsA(isA<StateError>()),
    );
  });
}

final class _HistoryRepository implements LibraryRepository {
  _HistoryRepository(this.result);
  final WatchHistoryPage result;
  String? cursor;
  @override
  String get accountScope => 'user:12345678';
  @override
  Future<WatchHistoryPage> loadHistory({
    HistoryCategory category = HistoryCategory.all,
    String keyword = '',
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    this.cursor = cursor;
    return result;
  }
}

final class _FeedRepository implements FeedRepository {
  _FeedRepository(this.result) : error = null;
  _FeedRepository.error(this.error) : result = null;
  final PageResult<VideoSummary>? result;
  final Object? error;
  @override
  Future<List<VideoCategory>> loadCategories({
    required RequestCancellation cancellation,
  }) async => const [];
  @override
  Future<PageResult<VideoSummary>> loadFeed({
    required int page,
    required String? categoryId,
    required RequestCancellation cancellation,
  }) async {
    if (error case final value?) throw value;
    return result!;
  }

  @override
  Future<PageResult<VideoSummary>> loadPopular({
    required int page,
    required RequestCancellation cancellation,
  }) async => result!;
}

final class _SearchRepository implements SearchRepository {
  _SearchRepository(this.result);
  final SearchPage result;
  String? query;
  int? page;
  SearchCategory? category;
  RequestCancellation? cancellation;
  @override
  Future<SearchPage> search({
    required String query,
    required int page,
    required SearchCategory category,
    required SearchOrder order,
    required SearchDuration duration,
    required SearchUserType userType,
    SearchVideoZone videoZone = SearchVideoZone.any,
    SearchArticleZone articleZone = SearchArticleZone.any,
    SearchPublicationRange? publicationRange,
    required RequestCancellation cancellation,
  }) async {
    this.query = query;
    this.page = page;
    this.category = category;
    this.cancellation = cancellation;
    return result;
  }
}

final class _RankingRepository implements RankingFeedRepository {
  _RankingRepository(this.result);
  final PageResult<VideoSummary> result;
  String? categoryId;
  RequestCancellation? cancellation;
  @override
  Future<List<VideoCategory>> loadRankingCategories({
    required RequestCancellation cancellation,
  }) async => const [];
  @override
  Future<PageResult<VideoSummary>> loadRanking({
    required String categoryId,
    required RequestCancellation cancellation,
  }) async {
    this.categoryId = categoryId;
    this.cancellation = cancellation;
    return result;
  }
}

final class _HomeRepository implements HomeRepository {
  _HomeRepository(this.result);
  final HomePage result;
  HomeQuery? query;
  @override
  String get accountScope => 'user:12345678';
  @override
  Future<HomePage> load(
    HomeQuery query, {
    required int page,
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    this.query = query;
    return result;
  }
}

final class _FollowingRepository
    implements ProfileFollowingManagementRepository {
  _FollowingRepository(this.result);
  final ProfilePage result;
  UserId? owner;
  @override
  Future<ProfilePage> loadManagedFollowing(
    UserId owner, {
    required int page,
    String keyword = '',
    String order = '',
    bool blacklist = false,
    required RequestCancellation cancellation,
  }) async {
    this.owner = owner;
    return result;
  }

  @override
  Never noSuchMethod(Invocation invocation) =>
      throw UnsupportedError(invocation.memberName.toString());
}
