import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/core/network/go_backend_api_client.dart';
import 'package:bilisail/domain/app_failure.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/domain/video.dart';
import 'package:bilisail/features/bili_recommendation/application/bili_discovery_worker.dart';
import 'package:bilisail/features/bili_recommendation/application/bili_recommendation_controller.dart';
import 'package:bilisail/features/search/domain/search_repository.dart';
import 'package:bilisail/features/search/domain/search_result.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  late HttpServer server;
  late GoBackendApiClient client;
  late ProviderContainer container;
  late _Session session;
  late _Search search;
  late Map<String, Object?>? claim;
  var failResult = false;
  final calls = <(String, String, Map<String, Object?>?)>[];

  setUp(() async {
    calls.clear();
    failResult = false;
    session = _Session();
    search = _Search();
    claim = _lease();
    server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((request) async {
      final text = await utf8.decoder.bind(request).join();
      final body = text.isEmpty
          ? null
          : (jsonDecode(text) as Map).cast<String, Object?>();
      calls.add((request.method, request.uri.path, body));
      final response = request.response;
      response.headers.contentType = ContentType.json;
      if (request.uri.path.endsWith('tasks:claim')) {
        response.write(
          jsonEncode({
            'apiVersion': 'v1',
            'data': claim ?? {'task': null},
          }),
        );
      } else if (request.uri.path.endsWith('/result') && failResult) {
        response.statusCode = 503;
        response.write(
          jsonEncode({
            'apiVersion': 'v1',
            'error': {'code': 'unavailable', 'message': 'offline'},
          }),
        );
      } else {
        response.write(
          jsonEncode({
            'apiVersion': 'v1',
            'data': {'ok': true},
          }),
        );
      }
      await response.close();
    });
    client = GoBackendApiClient(
      baseUri: Uri.parse('http://${server.address.address}:${server.port}'),
      bearerToken: 'worker-test',
    );
    container = ProviderContainer(
      overrides: [
        biliDiscoveryWorkerClientProvider.overrideWithValue(client),
        verifiedBiliMidProvider.overrideWith((ref) => session.mid),
        biliRecommendationSessionProvider.overrideWithValue(session),
        biliSailDataAdapterFactoryProvider.overrideWithValue(
          (account) => BiliSailDataAdapter(
            account: account,
            searchRepository: search,
            currentSessionScope: () => session.accountScope,
          ),
        ),
      ],
    );
  });

  tearDown(() async {
    container.dispose();
    client.close();
    await session.controller.close();
    await server.close(force: true);
  });

  test('claims, searches natively, ingests tagged candidates, and reports the lease', () async {
    await container.read(biliDiscoveryWorkerProvider.notifier).poll();
    expect(search.queries, ['本地模型部署']);
    expect(calls.map((call) => call.$2), [
      '/api/v1/sources/bilibili/accounts/bilibili-42',
      '/api/v1/sources/bilibili/accounts/bilibili-42/profile/discovery',
      '/api/v1/sources/bilibili/accounts/bilibili-42/tasks:claim',
      '/api/v1/sources/bilibili/accounts/bilibili-42/candidates:batch',
      '/api/v1/sources/bilibili/accounts/bilibili-42/tasks/task-1/result',
    ]);
    expect(calls[2].$3, {'leaseDurationMs': 120000, 'discoveryOnly': true});
    final batch = calls[3].$3!;
    expect(batch['idempotencyKey'], 'bilisail-task-task-1-1');
    final item = (batch['items'] as List).single as Map;
    expect((item['metadata'] as Map)['discoveryStrategy'], 'explore');
    expect(calls[4].$3, {
      'leaseToken': 'a' * 64,
      'resultId': 'bilisail-task-result-task-1-1',
      'status': 'succeeded',
      'payload': {'candidateCount': 1},
    });
    expect(container.read(biliDiscoveryWorkerProvider).completedTasks, 1);
    claim = null;
    await container.read(biliDiscoveryWorkerProvider.notifier).poll();
    expect(
      calls.where((call) => call.$2.endsWith('/profile/discovery')),
      hasLength(1),
    );
    expect(calls.where((call) => call.$1 == 'PUT'), hasLength(1));
  });

  test('an empty task envelope is idle without a search or result', () async {
    claim = null;
    await container.read(biliDiscoveryWorkerProvider.notifier).poll();
    expect(search.queries, isEmpty);
    expect(calls.where((call) => call.$2.endsWith('/result')), isEmpty);
    final state = container.read(biliDiscoveryWorkerProvider);
    expect(state.busy, false);
    expect(state.lastErrorCode, isNull);
  });

  test(
    'a result failure retries the same receipt and keeps the uploaded batch',
    () async {
      failResult = true;
      final worker = container.read(biliDiscoveryWorkerProvider.notifier);
      await worker.poll();
      expect(container.read(biliDiscoveryWorkerProvider).completedTasks, 0);
      expect(
        container.read(biliDiscoveryWorkerProvider).lastErrorCode,
        'unavailable',
      );
      failResult = false;
      await worker.poll();
      expect(search.queries, hasLength(1));
      expect(
        calls.where((call) => call.$2.endsWith('tasks:claim')),
        hasLength(1),
      );
      expect(
        calls.where((call) => call.$2.endsWith('candidates:batch')),
        hasLength(1),
      );
      final receipts = calls
          .where((call) => call.$2.endsWith('/result'))
          .toList();
      expect(receipts, hasLength(2));
      expect(receipts[0].$3, receipts[1].$3);
      expect(container.read(biliDiscoveryWorkerProvider).completedTasks, 1);
    },
  );

  test(
    'native search failure reports retryable failure without success',
    () async {
      search.failure = const AppFailure(
        AppFailureKind.network,
        'private network detail',
      );
      await container.read(biliDiscoveryWorkerProvider.notifier).poll();
      expect(
        calls.where((call) => call.$2.endsWith('candidates:batch')),
        isEmpty,
      );
      final receipt = calls.last.$3!;
      expect(receipt['status'], 'failed');
      expect(receipt['error'], {
        'code': 'search_network',
        'message': 'Discovery search could not complete.',
        'retryable': true,
      });
      expect(jsonEncode(receipt), isNot(contains('private network detail')));
      expect(container.read(biliDiscoveryWorkerProvider).completedTasks, 0);
    },
  );

  test('a logged-out session does not claim work', () async {
    session.mid = null;
    await container.read(biliDiscoveryWorkerProvider.notifier).poll();
    expect(calls, isEmpty);
  });

  test('an unavailable Go service does not claim work', () async {
    container.updateOverrides([
      biliDiscoveryWorkerClientProvider.overrideWithValue(null),
      verifiedBiliMidProvider.overrideWith((ref) => session.mid),
      biliRecommendationSessionProvider.overrideWithValue(session),
      biliSailDataAdapterFactoryProvider.overrideWithValue(
        (account) => BiliSailDataAdapter(
          account: account,
          searchRepository: search,
          currentSessionScope: () => session.accountScope,
        ),
      ),
    ]);
    await container.read(biliDiscoveryWorkerProvider.notifier).poll();
    expect(calls, isEmpty);
  });

  test('disposal cancels active search and prevents late writes', () async {
    final result = Completer<SearchPage>();
    search.pending = result;
    final running = container.read(biliDiscoveryWorkerProvider.notifier).poll();
    await search.started.future;
    container.dispose();
    expect(search.cancellation?.isCancelled, true);
    result.complete(_Search.page);
    await running;
    expect(
      calls.where(
        (call) =>
            call.$2.endsWith('candidates:batch') || call.$2.endsWith('/result'),
      ),
      isEmpty,
    );
  });

  test('unowned tasks get a valid terminal failure receipt', () async {
    claim = _lease(pipeline: false);
    await container.read(biliDiscoveryWorkerProvider.notifier).poll();
    expect(search.queries, isEmpty);
    final receipt = calls.last.$3!;
    expect(receipt['status'], 'failed');
    expect((receipt['error'] as Map)['code'], 'unsupported_task');
    expect((receipt['error'] as Map)['retryable'], false);
  });

  test(
    'switching account cancels native search and prevents late writes',
    () async {
      final result = Completer<SearchPage>();
      search.pending = result;
      final running = container
          .read(biliDiscoveryWorkerProvider.notifier)
          .poll();
      await search.started.future;
      session.mid = '99';
      session.sessionEpoch++;
      session.controller.add(null);
      container.invalidate(verifiedBiliMidProvider);
      await container.pump();
      expect(search.cancellation?.isCancelled, true);
      result.complete(_Search.page);
      await running;
      expect(
        calls.where(
          (call) =>
              call.$2.endsWith('candidates:batch') ||
              call.$2.endsWith('/result'),
        ),
        isEmpty,
      );
      search.pending = null;
      claim = null;
      await container.read(biliDiscoveryWorkerProvider.notifier).poll();
      expect(
        calls.last.$2,
        '/api/v1/sources/bilibili/accounts/bilibili-99/tasks:claim',
      );
      expect(
        container.read(biliDiscoveryWorkerProvider).accountId,
        'bilibili-99',
      );
    },
  );
}

Map<String, Object?> _lease({bool pipeline = true}) => {
  'task': {
    'taskId': 'task-1',
    'taskType': 'search',
    'payload': {
      'query': '本地模型部署',
      'limit': 20,
      'page': 1,
      'page_size': 20,
      'discoveryStrategy': 'explore',
      'pipeline': pipeline,
      'profileKey': 'profile-1',
    },
  },
  'attempt': 1,
  'leaseToken': 'a' * 64,
  'leaseExpiresAtMs': DateTime.now()
      .add(const Duration(minutes: 2))
      .millisecondsSinceEpoch,
};

final class _Session implements BiliRecommendationSessionPort {
  String? mid = '42';
  @override
  int sessionEpoch = 1;
  final controller = StreamController<void>.broadcast(sync: true);
  @override
  String get accountScope => mid == null ? 'guest' : 'user:$mid';
  @override
  Stream<void> get changes => controller.stream;
}

final class _Search implements SearchRepository {
  final queries = <String>[];
  final started = Completer<void>();
  RequestCancellation? cancellation;
  AppFailure? failure;
  Completer<SearchPage>? pending;
  static SearchPage get page => SearchPage(
    items: const [
      SearchVideoEntry(
        VideoSummary(
          id: VideoId('BV1xx411c7mD'),
          title: '部署模型',
          coverUrl: '',
          author: 'UP',
          duration: Duration(minutes: 3),
        ),
      ),
    ],
    hasMore: false,
  );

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
    this.cancellation = cancellation;
    if (!started.isCompleted) started.complete();
    if (failure != null) throw failure!;
    return pending == null ? _Search.page : pending!.future;
  }
}
