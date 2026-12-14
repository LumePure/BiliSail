import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../domain/app_failure.dart';
import '../../../domain/request_cancellation.dart';
import 'bili_recommendation_controller.dart';

final biliDiscoveryWorkerClientProvider = Provider<GoBackendApiClient?>((ref) {
  final process = ref.watch(goBackendProcessProvider);
  ref.watch(goBackendProcessStatusProvider);
  return process.status.isReady ? process.apiClient : null;
});

final biliDiscoveryWorkerProvider =
    NotifierProvider<BiliDiscoveryWorker, BiliDiscoveryWorkerState>(
      BiliDiscoveryWorker.new,
    );

final class BiliDiscoveryWorkerState {
  const BiliDiscoveryWorkerState({
    this.accountId,
    this.taskId,
    this.busy = false,
    this.completedTasks = 0,
    this.lastErrorCode,
  });

  final String? accountId;
  final String? taskId;
  final bool busy;
  final int completedTasks;
  final String? lastErrorCode;
}

final class BiliDiscoveryWorker extends Notifier<BiliDiscoveryWorkerState> {
  GoBackendApiClient? _client;
  BiliSailAccount? _account;
  _DiscoveryLease? _lease;
  RequestCancellation? _cancellation;
  var _generation = 0;
  var _busy = false;
  var _initialized = false;

  @override
  BiliDiscoveryWorkerState build() {
    final generation = ++_generation;
    _client = ref.watch(biliDiscoveryWorkerClientProvider);
    final mid = ref.watch(verifiedBiliMidProvider);
    final session = ref.watch(biliRecommendationSessionProvider);
    ref.watch(biliSailDataAdapterFactoryProvider);
    _account = mid == null ? null : BiliSailAccount.fromVerifiedMid(mid);
    if (_account?.scope != session.accountScope) _account = null;
    _lease = null;
    _busy = false;
    _initialized = false;
    final subscription = session.changes.listen((_) {
      _cancellation?.cancel();
      ref.invalidateSelf();
    });
    final timer = _client == null || _account == null
        ? null
        : Timer.periodic(const Duration(seconds: 5), (_) {
            if (generation == _generation) unawaited(poll());
          });
    ref.onDispose(() {
      if (generation == _generation) {
        _generation++;
        _cancellation?.cancel();
      }
      timer?.cancel();
      unawaited(subscription.cancel());
    });
    return BiliDiscoveryWorkerState(accountId: _account?.accountId);
  }

  Future<void> poll() async {
    final client = _client;
    final account = _account;
    if (!ref.mounted || _busy || client == null || account == null) return;
    final session = ref.read(biliRecommendationSessionProvider);
    final epoch = session.sessionEpoch;
    final generation = _generation;
    final cancellation = RequestCancellation();
    _cancellation = cancellation;
    bool current() =>
        ref.mounted &&
        generation == _generation &&
        !cancellation.isCancelled &&
        session.sessionEpoch == epoch &&
        session.accountScope == account.scope;
    if (!current()) return;
    _busy = true;
    state = BiliDiscoveryWorkerState(
      accountId: account.accountId,
      taskId: _lease?.taskId,
      busy: true,
      completedTasks: state.completedTasks,
      lastErrorCode: state.lastErrorCode,
    );
    final base = '/api/v1/sources/bilibili/accounts/${account.accountId}';
    Timer? leaseDeadline;
    try {
      if (!_initialized) {
        await client.request(
          'PUT',
          base,
          body: {'platformAccountId': account.platformAccountId},
          cancellation: cancellation,
        );
        if (!current()) return;
        await client.request(
          'GET',
          '$base/profile/discovery',
          cancellation: cancellation,
          responseTimeout: const Duration(seconds: 45),
        );
        if (!current()) return;
        _initialized = true;
      }
      if (_lease != null &&
          _lease!.expiresAtMs <= DateTime.now().millisecondsSinceEpoch) {
        _lease = null;
      }
      if (_lease == null) {
        final data = await client.request(
          'POST',
          '$base/tasks:claim',
          body: {'leaseDurationMs': 120000, 'discoveryOnly': true},
          cancellation: cancellation,
        );
        if (!current()) return;
        if (!data.containsKey('task')) throw const FormatException();
        if (data['task'] == null) return;
        _lease = _DiscoveryLease.fromData(data);
      }
      final lease = _lease!;
      final remaining =
          lease.expiresAtMs - DateTime.now().millisecondsSinceEpoch;
      if (remaining <= 0) {
        _lease = null;
        throw const GoBackendApiException(
          statusCode: 409,
          code: 'lease_expired',
          message: 'Discovery task lease expired.',
        );
      }
      leaseDeadline = Timer(
        Duration(milliseconds: remaining),
        cancellation.cancel,
      );
      if (lease.errorCode == null && lease.candidates == null) {
        if (lease.taskType != 'search' || lease.payload['pipeline'] != true) {
          lease.errorCode = 'unsupported_task';
        } else if (lease.query.isEmpty ||
            lease.page < 1 ||
            lease.limit < 1 ||
            lease.limit > 20 ||
            !const ['search', 'explore'].contains(lease.strategy)) {
          lease.errorCode = 'invalid_task_payload';
        } else {
          try {
            final adapter = ref.read(biliSailDataAdapterFactoryProvider)(
              account,
            );
            final page = await adapter.search(
              query: lease.query,
              page: lease.page,
              cancellation: cancellation,
            );
            if (!current()) return;
            lease.candidates = [
              for (final item in page.items.take(lease.limit))
                item.withDiscoveryStrategy(lease.strategy).toCandidateInput(),
            ];
          } on Object catch (error) {
            if (!current()) return;
            lease.errorCode = switch (error) {
              AppFailure(kind: AppFailureKind.network) => 'search_network',
              AppFailure(kind: AppFailureKind.timeout) => 'search_timeout',
              AppFailure(kind: AppFailureKind.authentication) =>
                'search_authentication',
              _ => 'search_failed',
            };
            lease.retryable = lease.errorCode != 'search_authentication';
          }
        }
      }
      if (lease.errorCode == null && !lease.uploaded) {
        final items = lease.candidates!;
        if (items.isNotEmpty) {
          await client.request(
            'POST',
            '$base/candidates:batch',
            body: {
              'idempotencyKey':
                  'bilisail-task-${lease.taskId}-${lease.attempt}',
              'items': items,
            },
            cancellation: cancellation,
          );
          if (!current()) return;
        }
        lease.uploaded = true;
      }
      if (!current()) return;
      await client.request(
        'POST',
        '$base/tasks/${Uri.encodeComponent(lease.taskId)}/result',
        body: {
          'leaseToken': lease.token,
          'resultId': 'bilisail-task-result-${lease.taskId}-${lease.attempt}',
          'status': lease.errorCode == null ? 'succeeded' : 'failed',
          if (lease.errorCode == null)
            'payload': {'candidateCount': lease.candidates!.length},
          if (lease.errorCode != null)
            'error': {
              'code': lease.errorCode,
              'message': 'Discovery search could not complete.',
              'retryable': lease.retryable,
            },
        },
        cancellation: cancellation,
      );
      if (!current()) return;
      _lease = null;
      state = BiliDiscoveryWorkerState(
        accountId: account.accountId,
        completedTasks:
            state.completedTasks + (lease.errorCode == null ? 1 : 0),
        lastErrorCode: lease.errorCode,
      );
    } on Object catch (error) {
      if (!current()) return;
      final code = switch (error) {
        GoBackendApiException(:final code)
            when const {
              'unavailable',
              'timeout',
              'stale_lease',
              'lease_expired',
              'task_cancelled',
              'ai_provider_timeout',
              'provider_unavailable',
              'invalid_provider_result',
            }.contains(code) =>
          code,
        FormatException() => 'invalid_task_lease',
        _ => 'discovery_worker_failed',
      };
      if (const {
        'stale_lease',
        'lease_expired',
        'task_cancelled',
      }.contains(code)) {
        _lease = null;
      }
      state = BiliDiscoveryWorkerState(
        accountId: account.accountId,
        taskId: _lease?.taskId,
        completedTasks: state.completedTasks,
        lastErrorCode: code,
      );
    } finally {
      leaseDeadline?.cancel();
      if (ref.mounted && generation == _generation) {
        _busy = false;
        _cancellation = null;
        state = BiliDiscoveryWorkerState(
          accountId: account.accountId,
          taskId: _lease?.taskId,
          completedTasks: state.completedTasks,
          lastErrorCode: state.lastErrorCode,
        );
      }
    }
  }
}

final class _DiscoveryLease {
  _DiscoveryLease({
    required this.taskId,
    required this.taskType,
    required this.payload,
    required this.attempt,
    required this.token,
    required this.expiresAtMs,
  });

  factory _DiscoveryLease.fromData(Map<String, Object?> data) {
    final task = data['task'];
    final attempt = data['attempt'];
    final token = data['leaseToken'];
    final expiry = data['leaseExpiresAtMs'];
    if (task is! Map<String, Object?> ||
        task['taskId'] is! String ||
        (task['taskId'] as String).isEmpty ||
        attempt is! int ||
        attempt < 1 ||
        token is! String ||
        token.length != 64 ||
        expiry is! int) {
      throw const FormatException();
    }
    return _DiscoveryLease(
      taskId: task['taskId'] as String,
      taskType: task['taskType'] as String? ?? '',
      payload: task['payload'] is Map<String, Object?>
          ? task['payload'] as Map<String, Object?>
          : const {},
      attempt: attempt,
      token: token,
      expiresAtMs: expiry,
    );
  }

  final String taskId, taskType, token;
  final Map<String, Object?> payload;
  final int attempt, expiresAtMs;
  List<Map<String, Object?>>? candidates;
  String? errorCode;
  bool retryable = false;
  bool uploaded = false;

  String get query =>
      payload['query'] is String ? (payload['query'] as String).trim() : '';
  String get strategy => payload['discoveryStrategy'] is String
      ? payload['discoveryStrategy'] as String
      : '';
  int get page => payload['page'] is int ? payload['page'] as int : 1;
  int get limit => payload['limit'] is int ? payload['limit'] as int : 20;
}
