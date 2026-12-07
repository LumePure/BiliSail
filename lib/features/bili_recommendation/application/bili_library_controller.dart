import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../domain/app_failure.dart';
import '../../../domain/request_cancellation.dart';
import '../../feed/application/home_repository_provider.dart';
import '../../feed/domain/home_repository.dart';
import '../../video/application/video_actions_controller.dart';
import '../../video/application/video_controller.dart';
import '../../video/domain/video_actions_repository.dart';
import '../domain/bili_recommendation.dart';
import 'bili_recommendation_controller.dart';

final biliLibraryControllerProvider = NotifierProvider.autoDispose
    .family<BiliLibraryController, BiliLibraryState, BiliLibrarySection>(
      BiliLibraryController.new,
    );

final class BiliLibraryState {
  const BiliLibraryState({this.page, this.busy = false, this.error});

  final BiliLibraryPage? page;
  final bool busy;
  final String? error;
}

final class BiliLibraryController extends Notifier<BiliLibraryState> {
  BiliLibraryController(this.section);

  final BiliLibrarySection section;
  RequestCancellation? _operation;

  @override
  BiliLibraryState build() {
    ref.watch(verifiedBiliMidProvider);
    ref.onDispose(() => _operation?.cancel());
    return const BiliLibraryState();
  }

  Future<void> load({bool more = false}) async {
    final previous = state.page;
    final cursor = more ? previous?.nextCursor : null;
    if (more && cursor == null) return;
    await _perform((account, cancellation) async {
      final result = await ref
          .read(biliRecommendationRepositoryProvider)
          .loadLibrary(
            account: account,
            section: section,
            before: cursor,
            cancellation: cancellation,
          );
      return more && previous != null
          ? BiliLibraryPage([
              ...previous.items,
              ...result.items,
            ], result.nextCursor)
          : result;
    });
  }

  Future<bool> save(
    BiliRecommendationItem item,
    BiliLibrarySection collection,
  ) => _changeSaved(item, collection, remove: false, reload: false);

  Future<bool> changeLocal(BiliLibraryItem item, {required bool remove}) async {
    final collection = item.collection;
    return collection != null &&
        await _changeSaved(
          item.content,
          collection,
          remove: remove,
          reload: true,
        );
  }

  Future<bool> _changeSaved(
    BiliRecommendationItem item,
    BiliLibrarySection collection, {
    required bool remove,
    required bool reload,
  }) => _perform((account, cancellation) async {
    final repository = ref.read(biliRecommendationRepositoryProvider);
    await repository.changeSaved(
      account: account,
      collection: collection,
      candidateId: item.candidateId,
      remove: remove,
      cancellation: cancellation,
    );
    return reload
        ? repository.loadLibrary(
            account: account,
            section: section,
            cancellation: cancellation,
          )
        : state.page;
  });

  Future<bool> restoreFeedback(BiliLibraryItem item) =>
      _perform((account, cancellation) async {
        final run = item.runId;
        if (run == null) return state.page;
        final repository = ref.read(biliRecommendationRepositoryProvider);
        await repository.submitFeedback(
          account: account,
          runId: run,
          rank: item.content.rank,
          kind: '',
          cancellation: cancellation,
        );
        return repository.loadLibrary(
          account: account,
          section: section,
          cancellation: cancellation,
        );
      });

  Future<bool> recordOpen(BiliLibraryItem item) =>
      _perform((account, cancellation) async {
        final run = item.runId;
        if (run == null) return state.page;
        final repository = ref.read(biliRecommendationRepositoryProvider);
        await repository.recordOpen(
          account: account,
          runId: run,
          rank: item.content.rank,
          cancellation: cancellation,
        );
        return repository.loadLibrary(
          account: account,
          section: section,
          cancellation: cancellation,
        );
      });

  Future<bool> syncNative(
    BiliLibraryItem item, {
    required bool remove,
    required Future<String?> Function(List<FavoriteFolder>) selectFolder,
    required Future<bool> Function() confirmWatchLater,
  }) => _perform((account, cancellation) async {
    final video = item.content.video;
    final collection = item.collection;
    if (video == null || collection == null) {
      throw const AppFailure(AppFailureKind.protocol, '该内容无法同步到 B 站');
    }
    final actions = ref.read(videoActionsRepositoryProvider);
    void checkScope() {
      if (cancellation.isCancelled || actions.accountScope != account.scope) {
        throw const AppFailure(AppFailureKind.cancelled, '请求已取消');
      }
    }

    checkScope();
    if (collection == BiliLibrarySection.watchLater) {
      final approved = await confirmWatchLater();
      checkScope();
      if (!approved) return state.page;
    }
    String status;
    if (collection == BiliLibrarySection.watchLater && !remove) {
      status = await _writeNative(
        () => actions.watchLater((id: video.id, aid: ''), cancellation),
      );
    } else {
      final detail = await ref
          .read(videoRepositoryProvider)
          .loadDetail(video.id, cancellation: cancellation);
      final aid = detail.aid;
      checkScope();
      if (aid == null || !RegExp(r'^[1-9][0-9]*$').hasMatch(aid)) {
        throw const AppFailure(AppFailureKind.protocol, '视频缺少站内标识');
      }
      final target = (id: video.id, aid: aid);
      if (collection == BiliLibrarySection.favorite) {
        final folders = await actions.folders(target, cancellation);
        checkScope();
        final matching = folders
            .where((folder) => folder.containsVideo == remove)
            .toList();
        if (matching.isEmpty) {
          throw AppFailure(
            AppFailureKind.protocol,
            remove ? '该视频不在已读取的 B 站收藏夹中' : '没有可添加的 B 站收藏夹',
          );
        }
        final folder = await selectFolder(matching);
        checkScope();
        if (folder == null) return state.page;
        if (!matching.any((entry) => entry.id == folder)) {
          throw const AppFailure(AppFailureKind.protocol, '选中的收藏夹已失效');
        }
        status = await _writeNative(
          () => actions.favorite(
            target,
            remove ? const [] : [folder],
            remove ? [folder] : const [],
            cancellation,
          ),
        );
      } else {
        final home = ref.read(homeRepositoryProvider);
        if (home is! HomeWatchLaterRepository) {
          throw const AppFailure(AppFailureKind.protocol, '当前无法移除 B 站稍后再看');
        }
        status = await _writeNative(
          () => (home as HomeWatchLaterRepository).removeWatchLater(
            HomeEntry(
              id: video.id.value,
              bvid: video.id.value,
              aid: aid,
              title: video.title,
              kind: HomeEntryKind.video,
            ),
            scope: account.scope,
            cancellation: cancellation,
          ),
        );
      }
    }
    checkScope();
    final repository = ref.read(biliRecommendationRepositoryProvider);
    try {
      await repository.recordNativeSave(
        account: account,
        collection: collection,
        candidateId: item.content.candidateId,
        remove: remove,
        status: status,
        cancellation: cancellation,
      );
    } on GoBackendApiException {
      throw AppFailure(
        AppFailureKind.storage,
        'B 站操作${_statusLabel(status)}，本机回执未保存。请先核对 B 站。',
      );
    }
    return repository.loadLibrary(
      account: account,
      section: section,
      cancellation: cancellation,
    );
  });

  static Future<String> _writeNative(Future<void> Function() action) async {
    try {
      await action();
      return 'succeeded';
    } on UnknownWriteOutcome {
      return 'unknown';
    } on Exception {
      return 'failed';
    }
  }

  static String _statusLabel(String status) => switch (status) {
    'succeeded' => '成功',
    'unknown' => '结果未知',
    _ => '失败',
  };

  Future<bool> _perform(
    Future<BiliLibraryPage?> Function(BiliSailAccount, RequestCancellation)
    action,
  ) async {
    if (state.busy) return false;
    final mid = ref.read(verifiedBiliMidProvider);
    if (mid == null) return false;
    final account = BiliSailAccount.fromVerifiedMid(mid);
    final session = ref.read(biliRecommendationSessionProvider);
    final epoch = session.sessionEpoch;
    final cancellation = RequestCancellation();
    bool current() =>
        ref.mounted &&
        session.accountScope == account.scope &&
        session.sessionEpoch == epoch &&
        !cancellation.isCancelled &&
        ref.read(verifiedBiliMidProvider) == mid;
    if (!current()) return false;
    final previous = state.page;
    state = BiliLibraryState(page: previous, busy: true);
    _operation = cancellation;
    final subscription = session.changes.listen((_) {
      if (!current()) cancellation.cancel();
    });
    try {
      final next = await action(account, cancellation);
      if (!current()) return false;
      state = BiliLibraryState(page: next);
      return true;
    } on Exception catch (error) {
      if (!current()) return false;
      state = BiliLibraryState(
        page: previous,
        error: switch (error) {
          GoBackendApiException(:final message) => message,
          AppFailure(:final message) => message,
          _ => '操作未完成，请刷新后重试',
        },
      );
      return false;
    } finally {
      if (identical(_operation, cancellation)) {
        _operation = null;
        if (ref.mounted && state.busy) state = const BiliLibraryState();
      }
      await subscription.cancel();
      cancellation.cancel();
    }
  }
}
