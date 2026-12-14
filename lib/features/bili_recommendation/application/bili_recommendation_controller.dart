import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/ai_api_errors.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../core/platform/go_backend_process.dart';
import '../../../domain/app_failure.dart';
import '../../../domain/request_cancellation.dart';
import '../../../domain/video.dart';
import '../domain/bili_recommendation.dart';

abstract interface class BiliRecommendationSessionPort {
  String get accountScope;
  int get sessionEpoch;
  Stream<void> get changes;
}

typedef BiliSailDataAdapterFactory = BiliSailDataAdapter Function(
  BiliSailAccount account,
);

final goBackendProcessProvider = Provider<GoBackendProcess>(
  (ref) =>
      throw StateError('GoBackendProcess was not installed at the app root.'),
);

final goBackendProcessStatusProvider = StreamProvider<GoBackendProcessStatus>((
  ref,
) async* {
  final process = ref.watch(goBackendProcessProvider);
  yield process.status;
  yield* process.changes;
});

final verifiedBiliMidProvider = Provider<String?>((ref) => null);

final biliRecommendationRepositoryProvider =
    Provider<BiliRecommendationRepository>(
      (ref) => throw StateError(
        'BiliRecommendationRepository was not installed at the app root.',
      ),
    );

final biliRecommendationSessionProvider =
    Provider<BiliRecommendationSessionPort>(
      (ref) => throw StateError(
        'BiliRecommendationSessionPort was not installed at the app root.',
      ),
    );

final biliSailDataAdapterFactoryProvider = Provider<BiliSailDataAdapterFactory>(
  (ref) => throw StateError(
    'BiliSailDataAdapterFactory was not installed at the app root.',
  ),
);

final class BiliRecommendationState {
  const BiliRecommendationState({
    this.accountId,
    this.page,
    this.profile,
    this.loadingRun = false,
    this.loadingMore = false,
    this.loadingProfile = false,
    this.syncingSources = false,
    this.sourceSyncProgress,
    this.submittingRanks = const {},
    this.reportedRanks = const {},
    this.errorMessage,
    this.discoveryMessage,
    this.profileErrorMessage,
    this.emptyMessage,
  });

  final String? accountId;
  final BiliRecommendationPage? page;
  final BiliRecommendationProfile? profile;
  final bool loadingRun;
  final bool loadingMore;
  final bool loadingProfile;
  final bool syncingSources;
  final String? sourceSyncProgress;
  final Set<int> submittingRanks;
  final Set<int> reportedRanks;
  final String? errorMessage;
  final String? discoveryMessage;
  final String? profileErrorMessage;
  final String? emptyMessage;

  BiliRecommendationState copyWith({
    String? accountId,
    bool clearAccount = false,
    BiliRecommendationPage? page,
    bool clearPage = false,
    BiliRecommendationProfile? profile,
    bool clearProfile = false,
    bool? loadingRun,
    bool? loadingMore,
    bool? loadingProfile,
    bool? syncingSources,
    String? sourceSyncProgress,
    bool clearSourceSyncProgress = false,
    Set<int>? submittingRanks,
    Set<int>? reportedRanks,
    String? errorMessage,
    bool clearError = false,
    String? discoveryMessage,
    bool clearDiscoveryMessage = false,
    String? profileErrorMessage,
    bool clearProfileError = false,
    String? emptyMessage,
    bool clearEmptyMessage = false,
  }) => BiliRecommendationState(
    accountId: clearAccount ? null : accountId ?? this.accountId,
    page: clearPage ? null : page ?? this.page,
    profile: clearProfile ? null : profile ?? this.profile,
    loadingRun: loadingRun ?? this.loadingRun,
    loadingMore: loadingMore ?? this.loadingMore,
    loadingProfile: loadingProfile ?? this.loadingProfile,
    syncingSources: syncingSources ?? this.syncingSources,
    sourceSyncProgress: clearSourceSyncProgress
        ? null
        : sourceSyncProgress ?? this.sourceSyncProgress,
    submittingRanks: submittingRanks ?? this.submittingRanks,
    reportedRanks: reportedRanks ?? this.reportedRanks,
    errorMessage: clearError ? null : errorMessage ?? this.errorMessage,
    discoveryMessage: clearDiscoveryMessage
        ? null
        : discoveryMessage ?? this.discoveryMessage,
    profileErrorMessage: clearProfileError
        ? null
        : profileErrorMessage ?? this.profileErrorMessage,
    emptyMessage: clearEmptyMessage ? null : emptyMessage ?? this.emptyMessage,
  );
}

final biliRecommendationControllerProvider =
    NotifierProvider<BiliRecommendationController, BiliRecommendationState>(
      BiliRecommendationController.new,
    );

final class BiliRecommendationController
    extends Notifier<BiliRecommendationState> {
  final Set<RequestCancellation> _activeRequests = {};
  final Set<String> _impressionsInFlight = {};
  RequestCancellation? _sourceSyncCancellation;
  int _sourceEventSequence = 0;

  @override
  BiliRecommendationState build() {
    ref.onDispose(() {
      for (final cancellation in _activeRequests) {
        cancellation.cancel();
      }
      _activeRequests.clear();
    });
    return const BiliRecommendationState();
  }

  Future<void> createRun({bool surprise = false}) async {
    if (state.loadingRun) return;
    final account = _currentAccount();
    if (account == null) {
      state = state.copyWith(errorMessage: '请先登录 BiliSail');
      return;
    }
    state = _accountState(account).copyWith(
      loadingRun: true,
      clearError: true,
      clearEmptyMessage: true,
      clearDiscoveryMessage: true,
    );
    try {
      final (page, unavailable) = await _withCurrentAccount(account, (
        cancellation,
      ) async {
        final repository = ref.read(biliRecommendationRepositoryProvider);
        final hints = await repository.loadDiscoveryHints(
          account: account,
          cancellation: cancellation,
        );
        if (hints.poolAvailable > 0) {
          final ready = await repository.createRun(
            account: account,
            candidates: const [],
            cancellation: cancellation,
            surprise: surprise,
          );
          if (ready.items.isNotEmpty) return (ready, <String>[]);
        }
        final adapter = ref.read(biliSailDataAdapterFactoryProvider)(account);
        final (candidates, unavailable) = await _discover(
          adapter,
          hints,
          cancellation,
        );
        if (candidates.isEmpty) {
          if (unavailable.isNotEmpty) {
            throw AppFailure(
              AppFailureKind.network,
              '未取得候选：${unavailable.join('、')}暂不可用',
            );
          }
          return (null, unavailable);
        }
        final page = await repository.createRun(
          account: account,
          candidates: candidates,
          cancellation: cancellation,
          surprise: surprise,
        );
        return (page, unavailable);
      });
      state = _accountState(account).copyWith(
        page: page,
        clearPage: page == null,
        loadingRun: false,
        loadingMore: false,
        submittingRanks: const {},
        reportedRanks: const {},
        clearError: true,
        discoveryMessage: unavailable.isEmpty
            ? null
            : '${unavailable.join('、')}暂不可用，已使用其余来源生成推荐。',
        emptyMessage: page == null ? '当前账号没有可用于本机排序的视频候选。' : null,
        clearEmptyMessage: page != null,
      );
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account)) {
        state = _accountState(account)
            .copyWith(loadingRun: false, errorMessage: _message(error));
      }
    }
  }

  Future<(List<BiliSailSourceCandidate>, List<String>)> _discover(
    BiliSailDataAdapter adapter,
    BiliDiscoveryHints hints,
    RequestCancellation cancellation,
  ) async {
    final keyword = hints.keywords.firstOrNull;
    final exploration = hints.explore.firstOrNull;
    final related = hints.relatedCandidateIds
        .where((id) => id.startsWith('bilibili:'))
        .map((id) => VideoId(id.substring('bilibili:'.length)))
        .where((id) => id.isValid)
        .firstOrNull;
    final reads = <(String, String, Future<BiliSailSourcePage> Function())>[
      ('B 站推荐', 'feed', () => adapter.home(cancellation: cancellation)),
      ('热门', 'trending', () => adapter.popular(cancellation: cancellation)),
      if (hints.useRanking)
        ('榜单', 'trending', () => adapter.ranking(cancellation: cancellation)),
      if (keyword != null)
        (
          '「$keyword」搜索',
          'search',
          () => adapter.search(query: keyword, cancellation: cancellation),
        ),
      if (related != null)
        (
          '相关视频',
          'related_chain',
          () => adapter.related(video: related, cancellation: cancellation),
        ),
      // Ordinary discovery takes priority when the same video is also found
      // through exploration.
      if (exploration != null &&
          exploration.trim().toLowerCase() != keyword?.trim().toLowerCase())
        (
          '「$exploration」搜索',
          'explore',
          () => adapter.search(query: exploration, cancellation: cancellation),
        ),
    ];
    final results = await Future.wait(
      reads.map((read) async {
        final (label, strategy, load) = read;
        try {
          return (label, strategy, await load());
        } on AppFailure catch (error) {
          if (error.kind == AppFailureKind.cancelled ||
              error.kind == AppFailureKind.authentication ||
              cancellation.isCancelled) {
            rethrow;
          }
          return (label, strategy, null);
        }
      }),
    );
    final items = <String, BiliSailSourceCandidate>{};
    final unavailable = <String>[];
    for (final (label, strategy, page) in results) {
      if (page == null) {
        unavailable.add(label);
      } else {
        for (final item in page.items.take(20)) {
          items.putIfAbsent(
            item.platformItemId,
            () => item.withDiscoveryStrategy(strategy),
          );
        }
      }
    }
    return (items.values.toList(growable: false), unavailable);
  }

  void cancelSourceSync() => _sourceSyncCancellation?.cancel();

  Future<void> syncSourceInputs() async {
    final account = _currentAccount();
    if (account == null) {
      state = state.copyWith(errorMessage: '请先登录 BiliSail');
      return;
    }
    if (state.syncingSources && state.accountId == account.accountId) return;
    final session = ref.read(biliRecommendationSessionProvider);
    final epoch = session.sessionEpoch;
    RequestCancellation? sourceCancellation;
    final history = <String>{};
    final favorites = <String>{};
    final following = <String>{};
    String totals() =>
        '历史 ${history.length} 条、收藏 ${favorites.length} 条、关注 ${following.length} 人';
    bool current() =>
        ref.mounted &&
        session.sessionEpoch == epoch &&
        state.accountId == account.accountId &&
        _isCurrent(account);
    state = _accountState(account).copyWith(
      syncingSources: true,
      sourceSyncProgress: '准备读取历史、收藏和关注',
      clearError: true,
    );
    try {
      final profile = await _withCurrentAccount(account, (cancellation) async {
        sourceCancellation = _sourceSyncCancellation = cancellation;
        final adapter = ref.read(biliSailDataAdapterFactoryProvider)(account);
        final repository = ref.read(biliRecommendationRepositoryProvider);
        await repository.ensureAccount(
          account: account,
          cancellation: cancellation,
        );

        void checkActive() {
          if (!current() || cancellation.isCancelled) {
            throw const _AccountOperationCancelled();
          }
        }

        final seenEvents = <String>{};
        final sources = [
          (
            '历史',
            adapter.historyPages(cancellation: cancellation),
            history,
            _historyWatchEvent,
          ),
          (
            '收藏',
            adapter.favoritePages(cancellation: cancellation),
            favorites,
            _favoriteSnapshotEvent,
          ),
          (
            '关注',
            adapter.followingPages(cancellation: cancellation),
            following,
            null,
          ),
        ];
        for (final (label, pages, synced, eventForCandidate) in sources) {
          checkActive();
          state = state.copyWith(
            sourceSyncProgress: '正在同步$label，已保存 ${totals()}',
          );
          await for (final page in pages) {
            checkActive();
            final pending = <String, BiliSailSourceCandidate>{};
            for (final candidate in page.items) {
              if (!synced.contains(candidate.platformItemId)) {
                pending.putIfAbsent(candidate.platformItemId, () => candidate);
              }
            }
            if (pending.isNotEmpty) {
              await repository.ingestCandidates(
                account: account,
                candidates: pending.values.toList(growable: false),
                cancellation: cancellation,
              );
              synced.addAll(pending.keys);
            }
            checkActive();
            final events = <BiliSailBehaviorEvent>[];
            if (eventForCandidate != null) {
              for (final candidate in page.items) {
                final event = eventForCandidate(candidate);
                if (event != null && seenEvents.add(event.platformEventId)) {
                  events.add(event);
                }
              }
            }
            if (events.isNotEmpty) {
              await repository.recordSourceEvents(
                account: account,
                events: events,
                cancellation: cancellation,
              );
            }
            checkActive();
            state = state.copyWith(
              sourceSyncProgress: '正在同步$label，已保存 ${totals()}',
            );
          }
        }
        checkActive();
        state = state.copyWith(sourceSyncProgress: '正在更新画像，已保存 ${totals()}');
        return repository.loadProfile(
          account: account,
          cancellation: cancellation,
        );
      });
      if (current()) {
        state = state.copyWith(
          profile: profile,
          syncingSources: false,
          sourceSyncProgress: '同步完成：${totals()}',
          clearError: true,
        );
      }
    } on _AccountOperationCancelled {
      if (current()) {
        state = state.copyWith(
          syncingSources: false,
          sourceSyncProgress: '已取消同步，已保存 ${totals()}',
        );
      } else if (ref.mounted &&
          identical(_sourceSyncCancellation, sourceCancellation)) {
        _clearCancelledAccount(account);
      }
    } on Object catch (error) {
      if (current()) {
        state = state.copyWith(
          syncingSources: false,
          sourceSyncProgress: '同步中断，已保存 ${totals()}',
          errorMessage: _message(error),
        );
      }
    } finally {
      if (identical(_sourceSyncCancellation, sourceCancellation)) {
        _sourceSyncCancellation = null;
      }
    }
  }

  BiliSailBehaviorEvent? _historyWatchEvent(BiliSailSourceCandidate candidate) {
    final metadata = candidate.metadata;
    final watchedAtMs = metadata['watchedAtMs'];
    final positionMs = metadata['positionMs'];
    final durationMs = metadata['durationMs'];
    if (watchedAtMs is! int ||
        watchedAtMs <= 0 ||
        positionMs is! int ||
        positionMs < 0 ||
        durationMs is! int ||
        durationMs <= 0) {
      return null;
    }
    return BiliSailBehaviorEvent(
      platformEventId: 'history-${candidate.platformItemId}-$watchedAtMs',
      platformItemId: candidate.platformItemId,
      occurredAtMs: watchedAtMs,
      metadata: {
        'action': 'watch',
        'platformItemId': candidate.platformItemId,
        'watchSeconds': positionMs / 1000,
        'videoDurationSeconds': durationMs / 1000,
        // Short imported watches can inform the profile. Preserve the
        // payload of observations already recorded by earlier versions.
        if (positionMs < 30000) 'sourceHistory': true,
      },
    );
  }

  BiliSailBehaviorEvent? _favoriteSnapshotEvent(
    BiliSailSourceCandidate candidate,
  ) {
    final favoritedAtMs = candidate.favoritedAtMs;
    if (favoritedAtMs == null || favoritedAtMs <= 0) return null;
    return BiliSailBehaviorEvent(
      platformEventId: 'favorite-${candidate.platformItemId}-$favoritedAtMs',
      platformItemId: candidate.platformItemId,
      occurredAtMs: favoritedAtMs,
      metadata: {
        'action': 'favorite',
        'platformItemId': candidate.platformItemId,
        'snapshot': true,
      },
    );
  }

  Future<bool> recordUserInteractions({
    required VideoId videoId,
    required List<({String action, String? retractedAction})> actions,
  }) async {
    if (!videoId.isValid || actions.isEmpty) return false;
    final now = DateTime.now().millisecondsSinceEpoch;
    final events = [
      for (final item in actions)
        BiliSailBehaviorEvent(
          platformEventId: _nextSourceEventId(now),
          platformItemId: videoId.value,
          occurredAtMs: now,
          candidateRegistered: false,
          metadata: {
            'action': item.action,
            'platformItemId': videoId.value,
            if (item.action == 'feedback') 'feedbackType': 'retraction',
            if (item.retractedAction != null)
              'retractedAction': item.retractedAction,
          },
        ),
    ];
    return _recordSourceEvents(events);
  }

  Future<bool> recordSearchQuery(String query) async {
    final normalized = query.trim();
    if (normalized.isEmpty || normalized.length > 512) return false;
    final now = DateTime.now().millisecondsSinceEpoch;
    return _recordSourceEvents([
      BiliSailBehaviorEvent(
        platformEventId: _nextSourceEventId(now),
        platformItemId: '',
        occurredAtMs: now,
        candidateRegistered: false,
        metadata: {
          'action': 'search',
          'query': normalized,
          'topics': [normalized],
        },
      ),
    ]);
  }

  String _nextSourceEventId(int timestamp) =>
      'app-${ref.read(biliRecommendationSessionProvider).sessionEpoch}-$timestamp-${++_sourceEventSequence}';

  Future<bool> _recordSourceEvents(List<BiliSailBehaviorEvent> events) async {
    final account = _currentAccount();
    if (account == null) return false;
    try {
      await _withCurrentAccount(account, (cancellation) async {
        final repository = ref.read(biliRecommendationRepositoryProvider);
        await repository.ensureAccount(
          account: account,
          cancellation: cancellation,
        );
        await repository.recordSourceEvents(
          account: account,
          events: events,
          cancellation: cancellation,
        );
      });
      return true;
    } on _AccountOperationCancelled {
      return false;
    } on Object {
      return false;
    }
  }

  Future<void> recordImpression(String runId, int rank) async {
    final account = _currentAccount();
    final page = state.page;
    if (rank < 1 ||
        account == null ||
        page == null ||
        page.runId != runId ||
        state.accountId != account.accountId ||
        state.reportedRanks.contains(rank)) {
      return;
    }
    final key = '${account.accountId}:${page.runId}:$rank';
    if (!_impressionsInFlight.add(key)) return;
    try {
      await _withCurrentAccount(
        account,
        (cancellation) => ref
            .read(biliRecommendationRepositoryProvider)
            .recordImpressions(
              account: account,
              runId: page.runId,
              ranks: [rank],
              cancellation: cancellation,
            ),
      );
      if (_isCurrent(account) && state.page?.runId == page.runId) {
        state = state.copyWith(reportedRanks: {...state.reportedRanks, rank});
      }
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account) && state.page?.runId == page.runId) {
        state = state.copyWith(errorMessage: _message(error));
      }
    } finally {
      _impressionsInFlight.remove(key);
    }
  }

  Future<void> loadProfile({bool refresh = false}) async {
    if (state.loadingProfile) return;
    final account = _currentAccount();
    if (account == null) {
      state = state.copyWith(profileErrorMessage: '请先登录 BiliSail');
      return;
    }
    if (!refresh &&
        state.accountId == account.accountId &&
        state.profile != null) {
      return;
    }
    state = _accountState(account)
        .copyWith(loadingProfile: true, clearProfileError: true);
    try {
      final profile = await _withCurrentAccount(account, (cancellation) async {
        final repository = ref.read(biliRecommendationRepositoryProvider);
        await repository.ensureAccount(
          account: account,
          cancellation: cancellation,
        );
        return repository.loadProfile(
          account: account,
          cancellation: cancellation,
        );
      });
      state = _accountState(account).copyWith(
        profile: profile,
        loadingProfile: false,
        clearProfileError: true,
      );
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account)) {
        state = _accountState(
          account,
        ).copyWith(loadingProfile: false, profileErrorMessage: _message(error));
      }
    }
  }

  Future<void> loadMore() async {
    if (state.loadingMore) return;
    final account = _currentAccount();
    final currentPage = state.page;
    final cursor = currentPage?.nextCursor;
    if (account == null ||
        currentPage == null ||
        cursor == null ||
        state.accountId != account.accountId) {
      return;
    }
    state = state.copyWith(loadingMore: true, clearError: true);
    try {
      final nextPage = await _withCurrentAccount(
        account,
        (cancellation) => ref
            .read(biliRecommendationRepositoryProvider)
            .loadMore(
              account: account,
              runId: currentPage.runId,
              cursor: cursor,
              cancellation: cancellation,
            ),
      );
      final latest = state.page;
      if (_isCurrent(account) &&
          latest != null &&
          latest.runId == currentPage.runId) {
        state = state.copyWith(
          page: BiliRecommendationPage(
            runId: currentPage.runId,
            items: [...latest.items, ...nextPage.items],
            nextCursor: nextPage.nextCursor,
            semanticStatus: latest.semanticStatus,
            embeddingIndexed: latest.embeddingIndexed,
            embeddingTotal: latest.embeddingTotal,
            modelRanked: latest.modelRanked || nextPage.modelRanked,
          ),
          loadingMore: false,
          clearError: true,
        );
      }
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account) && state.page?.runId == currentPage.runId) {
        state = state.copyWith(
          loadingMore: false,
          errorMessage: _message(error),
        );
      }
    }
  }

  Future<void> submitFeedback(int rank, String kind) async {
    if (rank < 1 || !const {'like', 'dislike', 'click'}.contains(kind)) {
      return;
    }
    if (kind != 'click' && state.submittingRanks.contains(rank)) return;
    final account = _currentAccount();
    final page = state.page;
    if (account == null ||
        page == null ||
        state.accountId != account.accountId) {
      return;
    }
    final item = page.items.where((item) => item.rank == rank).firstOrNull;
    if (item == null) return;
    if (kind == 'click') {
      try {
        await _withCurrentAccount(
          account,
          (cancellation) => ref
              .read(biliRecommendationRepositoryProvider)
              .recordOpen(
                account: account,
                runId: page.runId,
                rank: rank,
                cancellation: cancellation,
              ),
        );
      } on _AccountOperationCancelled {
        return;
      } on Exception catch (error) {
        if (ref.mounted &&
            _isCurrent(account) &&
            state.page?.runId == page.runId) {
          state = state.copyWith(errorMessage: _message(error));
        }
      }
      return;
    }
    final feedback = item.feedback == kind ? '' : kind;
    state = state.copyWith(
      submittingRanks: {...state.submittingRanks, rank},
      clearError: true,
    );
    try {
      await _withCurrentAccount(
        account,
        (cancellation) => ref
            .read(biliRecommendationRepositoryProvider)
            .submitFeedback(
              account: account,
              runId: page.runId,
              rank: rank,
              kind: feedback,
              cancellation: cancellation,
            ),
      );
      final latest = state.page;
      if (_isCurrent(account) && latest != null && latest.runId == page.runId) {
        state = state.copyWith(
          page: BiliRecommendationPage(
            runId: page.runId,
            items: [
              for (final item in latest.items)
                if (item.rank == rank) item.withFeedback(feedback) else item,
            ],
            nextCursor: latest.nextCursor,
            semanticStatus: latest.semanticStatus,
            embeddingIndexed: latest.embeddingIndexed,
            embeddingTotal: latest.embeddingTotal,
            modelRanked: latest.modelRanked,
          ),
          clearError: true,
        );
        await loadProfile(refresh: true);
      }
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account) && state.page?.runId == page.runId) {
        state = state.copyWith(errorMessage: _message(error));
      }
    } finally {
      if (_isCurrent(account) && state.page?.runId == page.runId) {
        state = state.copyWith(
          submittingRanks: {...state.submittingRanks}..remove(rank),
        );
      }
    }
  }

  Future<void> correctTopic(String topic, String polarity) async {
    final normalizedTopic = topic.trim();
    if (normalizedTopic.isEmpty || normalizedTopic.length > 160) {
      state = state.copyWith(profileErrorMessage: '请输入不超过 160 个字符的主题');
      return;
    }
    if (!const {'prefer', 'avoid', 'neutral', ''}.contains(polarity)) return;
    final account = _currentAccount();
    if (account == null) {
      state = state.copyWith(profileErrorMessage: '请先登录 BiliSail');
      return;
    }
    state = _accountState(account)
        .copyWith(loadingProfile: true, clearProfileError: true);
    try {
      final profile = await _withCurrentAccount(account, (cancellation) async {
        final repository = ref.read(biliRecommendationRepositoryProvider);
        await repository.ensureAccount(
          account: account,
          cancellation: cancellation,
        );
        return repository.correctTopic(
          account: account,
          topic: normalizedTopic,
          polarity: polarity,
          cancellation: cancellation,
        );
      });
      state = _accountState(account).copyWith(
        profile: profile,
        loadingProfile: false,
        clearProfileError: true,
      );
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account)) {
        state = _accountState(
          account,
        ).copyWith(loadingProfile: false, profileErrorMessage: _message(error));
      }
    }
  }

  Future<void> rebuildProfile({bool model = false}) => _updateProfile(
    (repository, account, cancellation) => repository.rebuildProfile(
      account: account,
      cancellation: cancellation,
      model: model,
    ),
  );

  Future<void> generateProbes({bool model = false}) => _updateProfile(
    (repository, account, cancellation) => repository.generateProbes(
      account: account,
      cancellation: cancellation,
      model: model,
    ),
  );

  Future<void> actOnProbe(String probeId, String action) => _updateProfile(
    (repository, account, cancellation) => repository.actOnProbe(
      account: account,
      probeId: probeId,
      action: action,
      cancellation: cancellation,
    ),
  );

  Future<void> _updateProfile(
    Future<BiliRecommendationProfile> Function(
      BiliRecommendationRepository repository,
      BiliSailAccount account,
      RequestCancellation cancellation,
    )
    action,
  ) async {
    if (state.loadingProfile) return;
    final account = _currentAccount();
    if (account == null) {
      state = state.copyWith(profileErrorMessage: '请先登录 BiliSail');
      return;
    }
    state = _accountState(account)
        .copyWith(loadingProfile: true, clearProfileError: true);
    try {
      final profile = await _withCurrentAccount(account, (cancellation) {
        final repository = ref.read(biliRecommendationRepositoryProvider);
        return repository
            .ensureAccount(account: account, cancellation: cancellation)
            .then((_) => action(repository, account, cancellation));
      });
      state = _accountState(account).copyWith(
        profile: profile,
        loadingProfile: false,
        clearProfileError: true,
      );
    } on _AccountOperationCancelled {
      _clearCancelledAccount(account);
    } on Object catch (error) {
      if (_isCurrent(account)) {
        state = _accountState(
          account,
        ).copyWith(loadingProfile: false, profileErrorMessage: _message(error));
      }
    }
  }

  BiliSailAccount? _currentAccount() {
    final mid = ref.read(verifiedBiliMidProvider);
    if (mid == null) return null;
    return BiliSailAccount.fromVerifiedMid(mid);
  }

  BiliRecommendationState _accountState(BiliSailAccount account) {
    if (state.accountId == account.accountId) return state;
    for (final cancellation in _activeRequests.toList()) {
      cancellation.cancel();
    }
    return BiliRecommendationState(accountId: account.accountId);
  }

  bool _isCurrent(BiliSailAccount account) {
    final session = ref.read(biliRecommendationSessionProvider);
    return ref.read(verifiedBiliMidProvider) == account.platformAccountId &&
        session.accountScope == account.scope;
  }

  void _clearCancelledAccount(BiliSailAccount account) {
    if (state.accountId == account.accountId) {
      state = const BiliRecommendationState();
    }
  }

  Future<T> _withCurrentAccount<T>(
    BiliSailAccount account,
    Future<T> Function(RequestCancellation cancellation) action,
  ) async {
    final session = ref.read(biliRecommendationSessionProvider);
    if (session.accountScope != account.scope) {
      throw const _AccountOperationCancelled();
    }
    final epoch = session.sessionEpoch;
    final cancellation = RequestCancellation();
    bool superseded() =>
        session.accountScope != account.scope || session.sessionEpoch != epoch;
    _activeRequests.add(cancellation);
    final subscription = session.changes.listen((_) {
      if (superseded()) cancellation.cancel();
    });
    try {
      final result = await action(cancellation);
      if (cancellation.isCancelled || superseded()) {
        throw const _AccountOperationCancelled();
      }
      return result;
    } on Exception catch (error) {
      if (error is GoBackendCancelled ||
          cancellation.isCancelled ||
          superseded()) {
        throw const _AccountOperationCancelled();
      }
      rethrow;
    } finally {
      _activeRequests.remove(cancellation);
      await subscription.cancel();
      cancellation.cancel();
    }
  }

  static String _message(Object error) {
    if (error is GoBackendApiException) return aiActionError(error);
    if (error is BiliSailSourceFailure) return error.message;
    if (error is AppFailure) return error.message;
    return '本机推荐暂时不可用，请稍后重试';
  }
}

final class _AccountOperationCancelled implements Exception {
  const _AccountOperationCancelled();
}
