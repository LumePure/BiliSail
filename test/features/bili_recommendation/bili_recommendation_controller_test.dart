import 'dart:async';

import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/domain/app_failure.dart';
import 'package:bilisail/domain/page_result.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/domain/video.dart';
import 'package:bilisail/features/bili_recommendation/application/bili_recommendation_controller.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_recommendation.dart';
import 'package:bilisail/features/feed/domain/feed_repository.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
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
      final state = container.read(biliRecommendationControllerProvider);
      expect(state.page?.runId, 'run');
      expect(state.discoveryMessage, contains('热门暂不可用'));
    },
  );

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
    return const PageResult(items: [], hasMore: false);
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
  }) async {}

  @override
  Future<void> recordSourceEvents({
    required BiliSailAccount account,
    required List<BiliSailBehaviorEvent> events,
    required RequestCancellation cancellation,
  }) async {}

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
  }) => throw UnimplementedError();

  @override
  Future<BiliRecommendationProfile> generateProbes({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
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
