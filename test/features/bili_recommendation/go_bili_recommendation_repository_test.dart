import 'dart:convert';
import 'dart:io';

import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/core/network/go_backend_api_client.dart';
import 'package:bilisail/domain/page_result.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/domain/video.dart';
import 'package:bilisail/features/bili_recommendation/data/go_bili_recommendation_repository.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_recommendation.dart';
import 'package:bilisail/features/feed/domain/feed_repository.dart';
import 'package:flutter_test/flutter_test.dart';

const _libraryPath =
    '/api/v1/sources/bilibili/accounts/bilibili-42/recommendation-library';
const _savedItem =
    '{"collection":"watch-later","candidate":{"candidateId":"bilibili:BV1xx411c7mD","platformItemId":"BV1xx411c7mD","kind":"video","url":"https://www.bilibili.com/video/BV1xx411c7mD","title":"See later"},"savedAtMs":1000,"nativeAction":"add","nativeStatus":"unknown"}';

void main() {
  late HttpServer server;
  late GoBackendApiClient client;
  late GoBiliRecommendationRepository repository;
  final calls = <(String, String, Map<String, Object?>?)>[];

  setUp(() async {
    calls.clear();
    server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((request) async {
      final body = request.method == 'GET' || request.method == 'DELETE'
          ? null
          : await utf8.decoder
                .bind(request)
                .join()
                .then(
                  (text) => text.isEmpty
                      ? null
                      : (jsonDecode(text) as Map).cast<String, Object?>(),
                );
      calls.add((request.method, request.uri.path, body));
      expect(
        request.headers.value(HttpHeaders.authorizationHeader),
        'Bearer local-test-token',
      );

      final response = request.response;
      response.headers.contentType = ContentType.json;
      switch ((request.method, request.uri.path)) {
        case ('GET', '$_libraryPath/watch-later'):
          expect(
            request.uri.queryParameters['before'],
            '1000/watch-later/bilibili:BV1xx411c7mD',
          );
          response.write('{"apiVersion":"v1","data":{"items":[$_savedItem]}}');
        case ('PATCH', '$_libraryPath/watch-later/bilibili:BV1xx411c7mD'):
          response.write('{"apiVersion":"v1","data":$_savedItem}');
        case ('PUT', '/api/v1/sources/bilibili/accounts/bilibili-42'):
          response.statusCode = HttpStatus.ok;
          response.write(
            '{"apiVersion":"v1","data":{"account":{"sourceId":"bilibili","accountId":"bilibili-42","platformAccountId":"42"}}}',
          );
        case (
          'POST',
          '/api/v1/sources/bilibili/accounts/bilibili-42/candidates:batch',
        ):
          response.statusCode = HttpStatus.ok;
          response.write(
            '{"apiVersion":"v1","data":{"acceptedCount":1,"duplicateCount":0}}',
          );
        case (
          'POST',
          '/api/v1/sources/bilibili/accounts/bilibili-42/events:batch',
        ):
          response.statusCode = HttpStatus.ok;
          response.write(
            '{"apiVersion":"v1","data":{"acceptedCount":1,"duplicateCount":0}}',
          );
        case (
          'POST',
          '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations',
        ):
          response.statusCode = HttpStatus.created;
          response.write(
            '{"apiVersion":"v1","data":{"id":"run-1","mode":"ranked","count":1}}',
          );
        case (
          'GET',
          '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations/run-1',
        ):
          response.statusCode = HttpStatus.ok;
          response.write(
            '{"apiVersion":"v1","data":{"items":[{"rank":1,"candidate":{"candidateId":"bilibili:BV1xx411c7mD","platformItemId":"BV1xx411c7mD","kind":"video","visibility":"public","url":"https://www.bilibili.com/video/BV1xx411c7mD","title":"A useful video","metadata":{"authorName":"UP","durationMs":60000,"coverUrl":"https://i0.hdslb.com/bfs/archive/cover.jpg"}},"score":0.5,"reasons":[{"code":"fresh"}],"expression":"标题把木工接头的受力讲清楚，可以沿着你关心的结构继续看。","topicLabel":"木工里的结构"}],"nextCursor":"1"}}',
          );
        case (
          'POST',
          '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations/run-1/impressions',
        ):
          response.statusCode = HttpStatus.ok;
          response.write('{"apiVersion":"v1","data":{"ok":true}}');
        case (
          'PUT' || 'DELETE',
          '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations/run-1/feedback/1',
        ):
          response.statusCode = HttpStatus.ok;
          response.write('{"apiVersion":"v1","data":{"ok":true}}');
        case (
          'GET',
          '/api/v1/sources/bilibili/accounts/bilibili-42/profile/discovery',
        ):
          response.statusCode = HttpStatus.ok;
          response.write(
            '{"apiVersion":"v1","data":{"keywords":["纪录片"],"explore":["自然"],"relatedCandidateIds":["bilibili:BV1xx411c7mD"],"useRanking":true,"poolAvailable":12}}',
          );
        case ('GET', '/api/v1/sources/bilibili/accounts/bilibili-42/profile'):
          response.statusCode = HttpStatus.ok;
          response.write(
            '''{"apiVersion":"v1","data":{"core":{"portrait":"curious","traits":["curious"]},"awareness":[{"topic":"science","state":"active","evidenceIds":["event-1"]}],"insights":[{"topic":"science","polarity":"prefer","confidence":0.8,"verdict":"pending","evidenceIds":["event-1"]}],"probes":[{"id":"probe-1","topic":"science","kind":"interest","status":"active","createdAtMs":1,"untilMs":2,"defers":1,"evidenceIds":["event-1"]}],"layerEvidence":{"core":["event-1"]}}}''',
          );
        case (
          'GET',
          '/api/v1/sources/bilibili/accounts/bilibili-42/profile/evidence',
        ):
          response.statusCode = HttpStatus.ok;
          response.write(
            '{"apiVersion":"v1","data":{"items":[{"ledgerId":1,"id":"event-1","sequence":1,"candidateId":"bilibili:BV1xx411c7mD","kind":"watch.completed","topics":["science"],"atMs":1}],"nextCursor":""}}',
          );
        default:
          response.statusCode = HttpStatus.notFound;
          response.write(
            '{"apiVersion":"v1","error":{"code":"not_found","message":"route not found"}}',
          );
      }
      await response.close();
    });
    client = GoBackendApiClient(
      baseUri: Uri.parse('http://${server.address.address}:${server.port}'),
      bearerToken: 'local-test-token',
    );
    repository = GoBiliRecommendationRepository(
      client,
      requestKey: () => 'fixed-request-key',
    );
  });

  tearDown(() async {
    client.close();
    await server.close(force: true);
  });

  test(
    'a verified MID scopes candidate sync and the resulting recommendation run',
    () async {
      final account = BiliSailAccount.fromVerifiedMid('42');
      final adapter = BiliSailDataAdapter(
        account: account,
        feed: _FeedRepository(
          const VideoSummary(
            id: VideoId('BV1xx411c7mD'),
            title: 'A useful video',
            coverUrl: 'https://i0.hdslb.com/bfs/archive/cover.jpg',
            author: 'UP',
            duration: Duration(minutes: 1),
          ),
        ),
        currentSessionScope: () => account.scope,
      );
      final sourcePage = await adapter.home(
        cancellation: RequestCancellation(),
      );
      final result = await repository.createRun(
        account: account,
        candidates: [sourcePage.items.single.withDiscoveryStrategy('feed')],
        cancellation: RequestCancellation(),
        surprise: true,
      );

      expect(result.items, hasLength(1));
      expect(result.items.single.video?.id.value, 'BV1xx411c7mD');
      expect(result.items.single.video?.author, 'UP');
      expect(result.items.single.expression, '标题把木工接头的受力讲清楚，可以沿着你关心的结构继续看。');
      expect(result.items.single.topicLabel, '木工里的结构');
      expect(result.items.single.video?.recommendationReason, '木工里的结构');
      expect(
        result.items.single.withFeedback('like').expression,
        result.items.single.expression,
      );
      expect(calls.map((call) => call.$2), [
        '/api/v1/sources/bilibili/accounts/bilibili-42',
        '/api/v1/sources/bilibili/accounts/bilibili-42/candidates:batch',
        '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations',
        '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations/run-1',
      ]);
      expect(calls[1].$3?['items'], hasLength(1));
      final candidate =
          (calls[1].$3?['items'] as List<Object?>).single
              as Map<String, Object?>;
      expect(candidate['metadata'], containsPair('discoveryStrategy', 'feed'));
      expect(calls[1].$3?['idempotencyKey'], isNotEmpty);
      expect(calls[2].$3?['idempotencyKey'], isNotEmpty);
      expect(calls[2].$3?['mode'], 'surprise');
      expect(calls[2].$3?['discovery'], isTrue);
    },
  );

  test('rediscovery starts fresh candidate batches for a new run', () async {
    final account = BiliSailAccount.fromVerifiedMid('42');
    final adapter = BiliSailDataAdapter(
      account: account,
      feed: _FeedRepository(
        const VideoSummary(
          id: VideoId('BV1xx411c7mD'),
          title: 'Shared candidate',
          coverUrl: '',
          author: 'UP',
          duration: Duration(minutes: 1),
        ),
      ),
      currentSessionScope: () => account.scope,
    );
    final page = await adapter.home(cancellation: RequestCancellation());
    final candidate = page.items.single.withDiscoveryStrategy('feed');
    final runKeys = ['first-run', 'first-run', 'second-run'].iterator;
    repository = GoBiliRecommendationRepository(
      client,
      requestKey: () {
        expect(runKeys.moveNext(), isTrue);
        return runKeys.current;
      },
    );

    for (var attempt = 0; attempt < 3; attempt++) {
      await repository.createRun(
        account: account,
        candidates: List.filled(101, candidate),
        cancellation: RequestCancellation(),
      );
    }

    final batchKeys = calls
        .where((call) => call.$2.endsWith('/candidates:batch'))
        .map((call) => call.$3?['idempotencyKey'])
        .toList();
    expect(batchKeys, hasLength(6));
    expect(batchKeys[0], isNot(batchKeys[1]));
    expect(batchKeys.sublist(0, 2), batchKeys.sublist(2, 4));
    expect(
      batchKeys
          .sublist(0, 2)
          .toSet()
          .intersection(batchKeys.sublist(4, 6).toSet()),
      isEmpty,
    );
    expect(
      calls
          .where(
            (call) => call.$1 == 'POST' && call.$2.endsWith('/recommendations'),
          )
          .map((call) => call.$3?['idempotencyKey']),
      ['first-run', 'first-run', 'second-run'],
    );
  });

  test('a prepared pool starts a run without uploading candidates', () async {
    final page = await repository.createRun(
      account: BiliSailAccount.fromVerifiedMid('42'),
      candidates: const [],
      cancellation: RequestCancellation(),
    );
    expect(page.items.single.expression, isNotEmpty);
    expect(calls.map((call) => call.$1), ['POST', 'GET']);
    expect(calls.first.$3?['discovery'], isTrue);
  });

  test('discovery hints come from the verified account profile', () async {
    final hints = await repository.loadDiscoveryHints(
      account: BiliSailAccount.fromVerifiedMid('42'),
      cancellation: RequestCancellation(),
    );
    expect(hints.keywords, ['纪录片']);
    expect(hints.explore, ['自然']);
    expect(hints.relatedCandidateIds, ['bilibili:BV1xx411c7mD']);
    expect(hints.useRanking, isTrue);
    expect(hints.poolAvailable, 12);
  });

  test('content library keeps its scoped cursor and displays an unknown native receipt', () async {
    final account = BiliSailAccount.fromVerifiedMid('42');
    final page = await repository.loadLibrary(
      account: account,
      section: BiliLibrarySection.watchLater,
      before: '1000/watch-later/bilibili:BV1xx411c7mD',
      cancellation: RequestCancellation(),
    );
    final item = page.items.single;
    expect(item.content.video?.id.value, 'BV1xx411c7mD');
    expect(item.nativeStatus, 'unknown');
    await repository.recordNativeSave(
      account: account,
      collection: BiliLibrarySection.watchLater,
      candidateId: item.content.candidateId,
      remove: false,
      status: 'unknown',
      cancellation: RequestCancellation(),
    );
    expect(calls.last.$3, {'nativeAction': 'add', 'nativeStatus': 'unknown'});
  });

  test('withdrawing feedback sends the existing DELETE request', () async {
    await repository.submitFeedback(
      account: BiliSailAccount.fromVerifiedMid('42'),
      runId: 'run-1',
      rank: 1,
      kind: '',
      cancellation: RequestCancellation(),
    );
    expect(calls.single, (
      'DELETE',
      '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations/run-1/feedback/1',
      null,
    ));
  });

  test(
    'an impression reports only the visible rank for its original run',
    () async {
      final account = BiliSailAccount.fromVerifiedMid('42');
      await repository.recordImpressions(
        account: account,
        runId: 'run-1',
        ranks: const [2],
        cancellation: RequestCancellation(),
      );

      expect(calls.last.$1, 'POST');
      expect(
        calls.last.$2,
        '/api/v1/sources/bilibili/accounts/bilibili-42/recommendations/run-1/impressions',
      );
      expect(calls.last.$3, {
        'ranks': [2],
      });
    },
  );

  test(
    'profile mapping keeps evidence, awareness, insight, and probe state',
    () async {
      final profile = await repository.loadProfile(
        account: BiliSailAccount.fromVerifiedMid('42'),
        cancellation: RequestCancellation(),
      );

      expect(profile.awareness.single.topic, 'science');
      expect(profile.insights.single.verdict, 'pending');
      expect(profile.probes.single.defers, 1);
      expect(profile.layerEvidence['core'], ['event-1']);
      expect(profile.evidence.single.id, 'event-1');
    },
  );

  test('history behavior uses a registered same-account candidate and stable batch key', () async {
    final account = BiliSailAccount.fromVerifiedMid('42');
    final adapter = BiliSailDataAdapter(
      account: account,
      feed: _FeedRepository(
        const VideoSummary(
          id: VideoId('BV1xx411c7mD'),
          title: 'A useful video',
          coverUrl: '',
          author: 'UP',
          duration: Duration(minutes: 1),
        ),
      ),
      currentSessionScope: () => account.scope,
    );
    final page = await adapter.home(cancellation: RequestCancellation());
    await repository.ingestCandidates(
      account: account,
      candidates: page.items,
      cancellation: RequestCancellation(),
    );
    final candidateBatchKey = calls.last.$3?['idempotencyKey'];
    await repository.ingestCandidates(
      account: account,
      candidates: page.items,
      cancellation: RequestCancellation(),
    );
    expect(candidateBatchKey, isNotNull);
    expect(calls.last.$3?['idempotencyKey'], candidateBatchKey);
    final event = BiliSailBehaviorEvent(
      platformEventId: 'history-BV1xx411c7mD-1800000000000',
      platformItemId: 'BV1xx411c7mD',
      occurredAtMs: 1800000000000,
      metadata: const {
        'action': 'watch',
        'platformItemId': 'BV1xx411c7mD',
        'watchSeconds': 45,
        'videoDurationSeconds': 60,
      },
    );
    await repository.recordSourceEvents(
      account: account,
      events: [event],
      cancellation: RequestCancellation(),
    );
    final firstKey = calls.last.$3?['idempotencyKey'];
    await repository.recordSourceEvents(
      account: account,
      events: [event],
      cancellation: RequestCancellation(),
    );

    expect(
      calls.last.$2,
      '/api/v1/sources/bilibili/accounts/bilibili-42/events:batch',
    );
    expect(calls.last.$3?['idempotencyKey'], firstKey);
    final sent =
        (calls.last.$3?['items'] as List<Object?>).single
            as Map<String, Object?>;
    expect(sent['candidateId'], 'bilibili:BV1xx411c7mD');
    expect(sent['eventType'], 'interaction');
    expect((sent['metadata'] as Map)['action'], 'watch');
  });

  test(
    'search behavior leaves candidate linkage empty and retains the query',
    () async {
      final account = BiliSailAccount.fromVerifiedMid('42');
      final event = BiliSailBehaviorEvent(
        platformEventId: 'app-4-1800000000000-1',
        platformItemId: '',
        occurredAtMs: 1800000000000,
        candidateRegistered: false,
        metadata: const {
          'action': 'search',
          'query': '古典音乐',
          'topics': ['古典音乐'],
        },
      );
      await repository.recordSourceEvents(
        account: account,
        events: [event],
        cancellation: RequestCancellation(),
      );

      final sent =
          (calls.last.$3?['items'] as List<Object?>).single
              as Map<String, Object?>;
      expect(sent['candidateId'], '');
      expect(sent['eventType'], 'interaction');
      expect((sent['metadata'] as Map)['query'], '古典音乐');
    },
  );
}

final class _FeedRepository implements FeedRepository {
  const _FeedRepository(this.video);

  final VideoSummary video;

  @override
  Future<List<VideoCategory>> loadCategories({
    required RequestCancellation cancellation,
  }) async => const [];

  @override
  Future<PageResult<VideoSummary>> loadFeed({
    required int page,
    required String? categoryId,
    required RequestCancellation cancellation,
  }) async => PageResult(items: [video], hasMore: false);

  @override
  Future<PageResult<VideoSummary>> loadPopular({
    required int page,
    required RequestCancellation cancellation,
  }) async => PageResult(items: [video], hasMore: false);
}
