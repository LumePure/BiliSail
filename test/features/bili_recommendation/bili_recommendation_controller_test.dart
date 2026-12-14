import 'dart:async';

import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/domain/app_failure.dart';
import 'package:bilisail/domain/page_result.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/domain/user.dart';
import 'package:bilisail/domain/video.dart';
import 'package:bilisail/features/bili_recommendation/application/bili_recommendation_controller.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_recommendation.dart';
import 'package:bilisail/features/feed/domain/feed_repository.dart';
import 'package:bilisail/features/feed/domain/home_repository.dart';
import 'package:bilisail/features/library/domain/library_repository.dart';
import 'package:bilisail/features/profile/domain/profile_repository.dart';
import 'package:bilisail/features/search/domain/search_repository.dart';
import 'package:bilisail/features/search/domain/search_result.dart';
import 'package:bilisail/features/video/domain/video_extras_repository.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('ready backend pool opens without repeating native discovery', () async {
    final session = _SessionPort();
    final repository = _RecommendationRepository(
      Completer<BiliRecommendationPage>()..complete(
        BiliRecommendationPage(
          runId: 'prepared',
          items: [
            BiliRecommendationItem(
              rank: 1,
              candidateId: 'bilibili:BV1xx411c7mD',
              platformItemId: 'BV1xx411c7mD',
              kind: 'video',
              title: 'prepared content',
              url: 'https://www.bilibili.com/video/BV1xx411c7mD',
              metadata: const {},
              reasonCodes: const [],
              feedback: '',
              expression: '结合具体步骤学习。',
            ),
          ],
        ),
      ),
      hints: const BiliDiscoveryHints(poolAvailable: 1),
    );
    final container = ProviderContainer(
      overrides: [
        verifiedBiliMidProvider.overrideWithValue('42'),
        biliRecommendationRepositoryProvider.overrideWithValue(repository),
        biliRecommendationSessionProvider.overrideWithValue(session),
        biliSailDataAdapterFactoryProvider.overrideWithValue(
          (_) => throw StateError('Ready content should use the Go pool.'),
        ),
      ],
    );
    addTearDown(container.dispose);
    addTearDown(session.close);
    await container
        .read(biliRecommendationControllerProvider.notifier)
        .createRun();
    expect(
      container.read(biliRecommendationControllerProvider).page?.runId,
      'prepared',
    );
    expect(repository.submitted, isEmpty);
  });

  test(
    'sync walks all source pages and saves a video in two folders only once',
    () async {
      final history = _PagedHistory();
      final favorites = _PagedFavorites();
      final following = _PagedFollowing();
      final (container, repository) = _sourceSyncFixture(
        history,
        favorites,
        following,
      );
      final controller = container.read(
        biliRecommendationControllerProvider.notifier,
      );

      await controller.syncSourceInputs();

      expect(history.cursors, [null, 'next']);
      expect(favorites.pages, [
        ('默认收藏夹', null, 1, null),
        ('默认收藏夹', null, 2, '42'),
        ('我创建的收藏夹', null, 1, null),
        ('我创建的收藏夹', '43', 1, null),
        ('我创建的收藏夹', '43', 2, null),
      ]);
      expect(following.pages, [1, 2]);
      expect(repository.historyEvents, [
        'history-BV1xx411c7mD-1730000000123',
        'history-BV1qq411c7mD-1730000000123',
        'favorite-BV1aa411c7mD-1710000000000',
        'favorite-BV1cc411c7mD-1720000000000',
        'favorite-BV1aa411c7mD-1720000000000',
      ]);
      expect(repository.sourceEvents[1].metadata, {
        'action': 'watch',
        'platformItemId': 'BV1qq411c7mD',
        'watchSeconds': 5,
        'videoDurationSeconds': 60,
        'sourceHistory': true,
      });
      final favorite = repository.sourceEvents[2];
      expect(favorite.occurredAtMs, 1710000000000);
      expect(favorite.toEventInput(), containsPair('eventType', 'interaction'));
      expect(favorite.metadata, {
        'action': 'favorite',
        'platformItemId': 'BV1aa411c7mD',
        'snapshot': true,
      });
      expect(
        repository.ingested.where((id) => id == 'BV1aa411c7mD'),
        hasLength(1),
      );
      final state = container.read(biliRecommendationControllerProvider);
      expect(state.sourceSyncProgress, contains('历史 2 条、收藏 3 条、关注 2 人'));
      expect(state.errorMessage, isNull);
      expect(state.syncingSources, isFalse);
    },
  );

  test('a repeating history cursor reports an incomplete sync', () async {
    final history = _PagedHistory(repeat: true);
    final favorites = _PagedFavorites();
    final (container, repository) = _sourceSyncFixture(
      history,
      favorites,
      _PagedFollowing(),
    );

    await container
        .read(biliRecommendationControllerProvider.notifier)
        .syncSourceInputs();

    expect(history.cursors, [null, 'next']);
    expect(favorites.pages, isEmpty);
    expect(
      repository.historyEvents.first,
      'history-BV1xx411c7mD-1730000000123',
    );
    final state = container.read(biliRecommendationControllerProvider);
    expect(state.sourceSyncProgress, contains('同步中断'));
    expect(state.errorMessage, contains('历史分页'));
    expect(state.syncingSources, isFalse);
  });

  test(
    'cancel keeps the completed page and ignores a late next page',
    () async {
      final next = Completer<WatchHistoryPage>();
      final history = _PagedHistory(pending: next);
      final favorites = _PagedFavorites();
      final (container, repository) = _sourceSyncFixture(
        history,
        favorites,
        _PagedFollowing(),
      );
      final controller = container.read(
        biliRecommendationControllerProvider.notifier,
      );

      final sync = controller.syncSourceInputs();
      await Future<void>.delayed(Duration.zero);
      expect(history.cursors, [null, 'next']);
      controller.cancelSourceSync();
      next.complete(WatchHistoryPage([_watch('BV1qq411c7mD')], hasMore: false));
      await sync;

      expect(repository.ingested, ['BV1xx411c7mD']);
      expect(favorites.pages, isEmpty);
      final state = container.read(biliRecommendationControllerProvider);
      expect(state.sourceSyncProgress, contains('已取消'));
      expect(state.sourceSyncProgress, contains('历史 1 条'));
      expect(state.syncingSources, isFalse);
    },
  );

  test(
    'a failed popular feed still lets profile-driven ranking seed the next run',
    () async {
      final session = _SessionPort();
      final feed = _FeedRepository(popularFails: true);
      final repository = _RecommendationRepository(
        Completer<BiliRecommendationPage>()
          ..complete(BiliRecommendationPage(runId: 'run', items: const [])),
        hints: const BiliDiscoveryHints(useRanking: true),
      );
      final container = ProviderContainer(
        overrides: [
          verifiedBiliMidProvider.overrideWithValue('42'),
          biliRecommendationRepositoryProvider.overrideWithValue(repository),
          biliRecommendationSessionProvider.overrideWithValue(session),
          biliSailDataAdapterFactoryProvider.overrideWithValue(
            (account) => BiliSailDataAdapter(
              account: account,
              feed: feed,
              rankingRepository: feed,
              currentSessionScope: () => session.accountScope,
            ),
          ),
        ],
      );
      addTearDown(container.dispose);
      addTearDown(session.close);

      await container
          .read(biliRecommendationControllerProvider.notifier)
          .createRun();
      expect(repository.submitted.map((item) => item.platformItemId), [
        'BV1xx411c7mD',
        'BV1qq411c7mD',
      ]);
      expect(
        repository.submitted.map((item) => item.metadata['discoveryStrategy']),
        ['feed', 'trending'],
      );
      final state = container.read(biliRecommendationControllerProvider);
      expect(state.page?.runId, 'run');
      expect(state.discoveryMessage, contains('热门暂不可用'));
    },
  );

  for (final exploration in ['woodwork', 'origami']) {
    test(
      'discovery attributes candidates and deduplicates $exploration',
      () async {
        final session = _SessionPort();
        final feed = _FeedRepository();
        final search = _DiscoverySearch();
        final repository = _RecommendationRepository(
          Completer<BiliRecommendationPage>()
            ..complete(BiliRecommendationPage(runId: 'run', items: const [])),
          hints: BiliDiscoveryHints(
            keywords: const ['woodwork'],
            explore: [exploration],
            relatedCandidateIds: const ['bilibili:BV1xx411c7mD'],
            useRanking: true,
          ),
        );
        final container = ProviderContainer(
          overrides: [
            verifiedBiliMidProvider.overrideWithValue('42'),
            biliRecommendationRepositoryProvider.overrideWithValue(repository),
            biliRecommendationSessionProvider.overrideWithValue(session),
            biliSailDataAdapterFactoryProvider.overrideWithValue(
              (account) => BiliSailDataAdapter(
                account: account,
                feed: feed,
                rankingRepository: feed,
                searchRepository: search,
                videoExtras: _DiscoveryRelatedVideos(),
                currentSessionScope: () => session.accountScope,
              ),
            ),
          ],
        );
        addTearDown(container.dispose);
        addTearDown(session.close);

        await container
            .read(biliRecommendationControllerProvider.notifier)
            .createRun();

        expect(search.queries, [
          'woodwork',
          if (exploration == 'origami') 'origami',
        ]);
        expect(
          {
            for (final item in repository.submitted)
              item.platformItemId: item.metadata['discoveryStrategy'],
          },
          {
            'BV1xx411c7mD': 'feed',
            'BV1qq411c7mD': 'trending',
            'BV1pp411c7mD': 'trending',
            'BV1ww411c7mD': 'search',
            'BV1rr411c7mD': 'related_chain',
            if (exploration == 'origami') 'BV1ee411c7mD': 'explore',
          },
        );
      },
    );
  }

  test('opening a liked video preserves its feedback and a second like withdraws it', () async {
    final session = _SessionPort();
    final repository = _RecommendationRepository(
      Completer<BiliRecommendationPage>()..complete(
        BiliRecommendationPage(
          runId: 'run',
          items: [
            BiliRecommendationItem(
              rank: 1,
              candidateId: 'bilibili:BV1xx411c7mD',
              platformItemId: 'BV1xx411c7mD',
              kind: 'video',
              title: 'candidate',
              url: 'https://www.bilibili.com/video/BV1xx411c7mD',
              metadata: const {},
              reasonCodes: const [],
              feedback: 'like',
            ),
          ],
        ),
      ),
    );
    final container = ProviderContainer(
      overrides: [
        verifiedBiliMidProvider.overrideWithValue('42'),
        biliRecommendationRepositoryProvider.overrideWithValue(repository),
        biliRecommendationSessionProvider.overrideWithValue(session),
        biliSailDataAdapterFactoryProvider.overrideWithValue(
          (account) => BiliSailDataAdapter(
            account: account,
            feed: _FeedRepository(),
            currentSessionScope: () => session.accountScope,
          ),
        ),
      ],
    );
    addTearDown(container.dispose);
    addTearDown(session.close);
    final controller = container.read(
      biliRecommendationControllerProvider.notifier,
    );
    await controller.createRun();

    await controller.submitFeedback(1, 'click');
    expect(repository.opens, [1]);
    expect(repository.feedback, isEmpty);
    await controller.submitFeedback(1, 'like');
    expect(repository.feedback, ['']);
    expect(
      container
          .read(biliRecommendationControllerProvider)
          .page!
          .items
          .single
          .feedback,
      isEmpty,
    );
  });

  test('a session epoch change cancels source sync and clears the stale busy state', () async {
    final session = _SessionPort();
    final completion = Completer<BiliRecommendationPage>();
    final repository = _RecommendationRepository(completion);
    final feed = _FeedRepository();
    final container = ProviderContainer(
      overrides: [
        verifiedBiliMidProvider.overrideWithValue('42'),
        biliRecommendationRepositoryProvider.overrideWithValue(repository),
        biliRecommendationSessionProvider.overrideWithValue(session),
        biliSailDataAdapterFactoryProvider.overrideWithValue(
          (account) => BiliSailDataAdapter(
            account: account,
            feed: feed,
            currentSessionScope: () => session.accountScope,
          ),
        ),
      ],
    );
    addTearDown(() {
      container.dispose();
      session.close();
    });

    final operation = container
        .read(biliRecommendationControllerProvider.notifier)
        .createRun();
    await Future<void>.delayed(Duration.zero);
    expect(repository.cancellation, isNotNull);
    expect(
      container.read(biliRecommendationControllerProvider).loadingRun,
      isTrue,
    );

    session.accountScope = 'guest';
    session.sessionEpoch = 2;
    session.emit();
    await Future<void>.delayed(Duration.zero);
    expect(repository.cancellation!.isCancelled, isTrue);

    completion.complete(
      BiliRecommendationPage(runId: 'stale-run', items: const []),
    );
    await operation;
    expect(
      container.read(biliRecommendationControllerProvider).loadingRun,
      isFalse,
    );
    expect(
      container.read(biliRecommendationControllerProvider).accountId,
      isNull,
    );
  });
}

(ProviderContainer, _RecommendationRepository) _sourceSyncFixture(
  _PagedHistory history,
  _PagedFavorites favorites,
  _PagedFollowing following,
) {
  final session = _SessionPort();
  final repository = _RecommendationRepository(
    Completer<BiliRecommendationPage>(),
  );
  final container = ProviderContainer(
    overrides: [
      verifiedBiliMidProvider.overrideWithValue('42'),
      biliRecommendationRepositoryProvider.overrideWithValue(repository),
      biliRecommendationSessionProvider.overrideWithValue(session),
      biliSailDataAdapterFactoryProvider.overrideWithValue(
        (account) => BiliSailDataAdapter(
          account: account,
          library: history,
          favoritesRepository: favorites,
          followingRepository: following,
          currentSessionScope: () => session.accountScope,
        ),
      ),
    ],
  );
  addTearDown(container.dispose);
  addTearDown(session.close);
  return (container, repository);
}

WatchHistoryEntry _watch(
  String bvid, {
  Duration position = const Duration(seconds: 50),
}) => WatchHistoryEntry(
  video: VideoSummary(
    id: VideoId(bvid),
    title: bvid,
    coverUrl: '',
    author: 'UP',
    duration: const Duration(minutes: 1),
  ),
  part: const VideoPart(
    cid: '1',
    page: 1,
    title: '',
    duration: Duration(minutes: 1),
  ),
  position: position,
  watchedAt: DateTime.fromMillisecondsSinceEpoch(1730000000123),
);

final class _PagedHistory implements LibraryRepository {
  _PagedHistory({this.repeat = false, this.pending});

  final bool repeat;
  final Completer<WatchHistoryPage>? pending;
  final cursors = <String?>[];
  @override
  String get accountScope => 'user:42';

  @override
  Future<WatchHistoryPage> loadHistory({
    HistoryCategory category = HistoryCategory.all,
    String keyword = '',
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    cursors.add(cursor);
    if (cursor == null) {
      return WatchHistoryPage(
        [_watch('BV1xx411c7mD')],
        hasMore: true,
        nextCursor: 'next',
      );
    }
    if (pending != null) return pending!.future;
    return WatchHistoryPage(
      [_watch('BV1qq411c7mD', position: const Duration(seconds: 5))],
      hasMore: repeat,
      nextCursor: repeat ? 'next' : null,
    );
  }
}

HomeEntry _favorite(String bvid, {int? savedAtMs}) => HomeEntry(
  id: bvid,
  title: bvid,
  kind: HomeEntryKind.video,
  bvid: bvid,
  favoritedAt: savedAtMs == null
      ? null
      : DateTime.fromMillisecondsSinceEpoch(savedAtMs, isUtc: true),
);

final class _PagedFavorites implements HomeRepository {
  final pages = <(String, String?, int, String?)>[];

  @override
  String get accountScope => 'user:42';

  @override
  Future<HomePage> load(
    HomeQuery query, {
    required int page,
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    pages.add((query.section, query.folderId, page, cursor));
    if (query.section == '默认收藏夹') {
      return HomePage(
        [
          if (page == 1)
            _favorite('BV1aa411c7mD', savedAtMs: 1710000000000)
          else
            _favorite('BV1bb411c7mD'),
        ],
        hasMore: page == 1,
        nextCursor: '42',
      );
    }
    if (query.folderId == null) {
      return const HomePage(
        [HomeEntry(id: '43', title: '其他收藏夹', kind: HomeEntryKind.folder)],
        hasMore: false,
        nextCursor: '42',
      );
    }
    return HomePage([
      if (page == 1)
        _favorite('BV1aa411c7mD', savedAtMs: 1710000000000)
      else ...[
        _favorite('BV1cc411c7mD', savedAtMs: 1720000000000),
        _favorite('BV1aa411c7mD', savedAtMs: 1720000000000),
      ],
    ], hasMore: page == 1);
  }
}

final class _PagedFollowing implements ProfileFollowingManagementRepository {
  final pages = <int>[];

  @override
  Future<ProfilePage> loadManagedFollowing(
    UserId owner, {
    required int page,
    String keyword = '',
    String order = '',
    bool blacklist = false,
    required RequestCancellation cancellation,
  }) async {
    pages.add(page);
    return ProfilePage(
      items: [
        ProfileEntry(
          id: '${100 + page}',
          kind: ProfileEntryKind.user,
          title: 'UP $page',
        ),
      ],
      hasMore: page == 1,
    );
  }

  @override
  Future<ProfileFollowGroup?> editFollowGroup(
    UserId owner,
    FollowGroupEdit edit, {
    String? groupId,
    String name = '',
    required RequestCancellation cancellation,
  }) => throw UnsupportedError('test fixture is read-only');

  @override
  Future<void> sortFollowGroups(
    UserId owner,
    List<String> ids, {
    required RequestCancellation cancellation,
  }) => throw UnsupportedError('test fixture is read-only');

  @override
  Future<void> setFollowingBlocked(
    UserId owner,
    UserId target,
    bool blocked, {
    required RequestCancellation cancellation,
  }) => throw UnsupportedError('test fixture is read-only');
}

final class _SessionPort implements BiliRecommendationSessionPort {
  final StreamController<void> _changes = StreamController<void>.broadcast();

  @override
  String accountScope = 'user:42';

  @override
  int sessionEpoch = 1;

  @override
  Stream<void> get changes => _changes.stream;

  Future<void> close() => _changes.close();

  void emit() => _changes.add(null);
}

final class _FeedRepository implements FeedRepository, RankingFeedRepository {
  _FeedRepository({this.popularFails = false});

  final bool popularFails;
  @override
  Future<List<VideoCategory>> loadCategories({
    required RequestCancellation cancellation,
  }) async => const [];

  @override
  Future<PageResult<VideoSummary>> loadFeed({
    required int page,
    required String? categoryId,
    required RequestCancellation cancellation,
  }) async => const PageResult(
    items: [
      VideoSummary(
        id: VideoId('BV1xx411c7mD'),
        title: 'candidate',
        coverUrl: 'https://i0.hdslb.com/bfs/archive/cover.jpg',
        author: 'UP',
        duration: Duration(minutes: 1),
      ),
    ],
    hasMore: false,
  );

  @override
  Future<PageResult<VideoSummary>> loadPopular({
    required int page,
    required RequestCancellation cancellation,
  }) async {
    if (popularFails) {
      throw const AppFailure(AppFailureKind.network, 'popular unavailable');
    }
    return PageResult(items: [_discoveryVideo('BV1pp411c7mD')], hasMore: false);
  }

  @override
  Future<List<VideoCategory>> loadRankingCategories({
    required RequestCancellation cancellation,
  }) async => const [];

  @override
  Future<PageResult<VideoSummary>> loadRanking({
    required String categoryId,
    required RequestCancellation cancellation,
  }) async => const PageResult(
    items: [
      VideoSummary(
        id: VideoId('BV1qq411c7mD'),
        title: 'ranking candidate',
        coverUrl: '',
        author: 'UP',
        duration: Duration(minutes: 1),
      ),
    ],
    hasMore: false,
  );
}

VideoSummary _discoveryVideo(String id) => VideoSummary(
  id: VideoId(id),
  title: id,
  coverUrl: '',
  author: 'UP',
  duration: Duration.zero,
);

final class _DiscoverySearch implements SearchRepository {
  final queries = <String>[];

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
    queries.add(query);
    return SearchPage(
      items: [
        SearchVideoEntry(_discoveryVideo('BV1ww411c7mD')),
        if (query == 'origami') ...[
          SearchVideoEntry(_discoveryVideo('BV1rr411c7mD')),
          SearchVideoEntry(_discoveryVideo('BV1ee411c7mD')),
        ],
      ],
      hasMore: false,
    );
  }
}

final class _DiscoveryRelatedVideos implements VideoExtrasRepository {
  @override
  Future<List<VideoSummary>> loadRelated(
    VideoId id, {
    required RequestCancellation cancellation,
  }) async => [_discoveryVideo('BV1rr411c7mD')];

  @override
  Future<List<String>> loadTags(
    VideoId id, {
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<VideoCommentsPage> loadComments(
    VideoId id, {
    required int page,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();
}

final class _RecommendationRepository implements BiliRecommendationRepository {
  _RecommendationRepository(
    this.completion, {
    this.hints = const BiliDiscoveryHints(),
  });

  final Completer<BiliRecommendationPage> completion;
  final BiliDiscoveryHints hints;
  RequestCancellation? cancellation;
  List<BiliSailSourceCandidate> submitted = const [];
  final feedback = <String>[];
  final opens = <int>[];
  final ingested = <String>[];
  final sourceEvents = <BiliSailBehaviorEvent>[];
  List<String> get historyEvents =>
      sourceEvents.map((item) => item.platformEventId).toList();

  @override
  Future<BiliRecommendationPage> createRun({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
    bool surprise = false,
  }) {
    expect(account.platformAccountId, '42');
    submitted = candidates;
    this.cancellation = cancellation;
    return completion.future;
  }

  @override
  Future<void> ensureAccount({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  }) async {}

  @override
  Future<void> ingestCandidates({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
  }) async {
    expect(
      candidates,
      everyElement(
        predicate<BiliSailSourceCandidate>(
          (candidate) => !candidate.metadata.containsKey('discoveryStrategy'),
        ),
      ),
    );
    ingested.addAll(candidates.map((item) => item.platformItemId));
  }

  @override
  Future<void> recordSourceEvents({
    required BiliSailAccount account,
    required List<BiliSailBehaviorEvent> events,
    required RequestCancellation cancellation,
  }) async => sourceEvents.addAll(events);

  @override
  Future<BiliDiscoveryHints> loadDiscoveryHints({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  }) async => hints;

  @override
  Future<BiliRecommendationPage> loadMore({
    required BiliSailAccount account,
    required String runId,
    required String cursor,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<BiliRecommendationProfile> loadProfile({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  }) async => BiliRecommendationProfile();

  @override
  Future<BiliRecommendationProfile> correctTopic({
    required BiliSailAccount account,
    required String topic,
    required String polarity,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<void> recordImpressions({
    required BiliSailAccount account,
    required String runId,
    required List<int> ranks,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<void> recordOpen({
    required BiliSailAccount account,
    required String runId,
    required int rank,
    required RequestCancellation cancellation,
  }) async => opens.add(rank);

  @override
  Future<BiliLibraryPage> loadLibrary({
    required BiliSailAccount account,
    required BiliLibrarySection section,
    required RequestCancellation cancellation,
    String? before,
  }) => throw UnimplementedError();

  @override
  Future<BiliLibraryItem> changeSaved({
    required BiliSailAccount account,
    required BiliLibrarySection collection,
    required String candidateId,
    required bool remove,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<BiliLibraryItem> recordNativeSave({
    required BiliSailAccount account,
    required BiliLibrarySection collection,
    required String candidateId,
    required bool remove,
    required String status,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<BiliRecommendationProfile> rebuildProfile({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
    bool model = false,
  }) => throw UnimplementedError();

  @override
  Future<BiliRecommendationProfile> generateProbes({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
    bool model = false,
  }) => throw UnimplementedError();

  @override
  Future<BiliRecommendationProfile> actOnProbe({
    required BiliSailAccount account,
    required String probeId,
    required String action,
    required RequestCancellation cancellation,
  }) => throw UnimplementedError();

  @override
  Future<void> submitFeedback({
    required BiliSailAccount account,
    required String runId,
    required int rank,
    required String kind,
    required RequestCancellation cancellation,
  }) async => feedback.add(kind);
}
