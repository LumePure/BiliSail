import 'dart:convert';
import 'dart:math';

import 'package:crypto/crypto.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../domain/request_cancellation.dart';
import '../../../domain/video.dart';
import '../domain/bili_recommendation.dart';

final class GoBiliRecommendationRepository
    implements BiliRecommendationRepository {
  GoBiliRecommendationRepository(this._client, {String Function()? requestKey})
    : _requestKey = requestKey ?? _newRequestKey;

  final GoBackendApiClient _client;
  final String Function() _requestKey;

  @override
  Future<void> ensureAccount({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  }) async {
    await _client.request(
      'PUT',
      _accountPath(account),
      body: {'platformAccountId': account.platformAccountId},
      cancellation: cancellation,
    );
  }

  @override
  Future<void> ingestCandidates({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
  }) => _ingestCandidates(
    account: account,
    candidates: candidates,
    cancellation: cancellation,
  );

  Future<void> _ingestCandidates({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
    String? discoveryRunKey,
  }) async {
    if (candidates.isEmpty) return;
    await ensureAccount(account: account, cancellation: cancellation);
    final items = [
      for (final candidate in candidates) candidate.toCandidateInput(),
    ];
    for (var start = 0; start < items.length; start += 100) {
      final batch = items.skip(start).take(100).toList(growable: false);
      // A later discovery can restore public candidate data after an account
      // history sync updated that video.
      final batchKey = discoveryRunKey == null
          ? _stableBatchKey('bilisail-candidates', batch)
          : _stableBatchKey('bilisail-discovery', [discoveryRunKey, start]);
      await _client.request(
        'POST',
        '${_accountPath(account)}/candidates:batch',
        body: {'idempotencyKey': batchKey, 'items': batch},
        cancellation: cancellation,
      );
    }
  }

  @override
  Future<void> recordSourceEvents({
    required BiliSailAccount account,
    required List<BiliSailBehaviorEvent> events,
    required RequestCancellation cancellation,
  }) async {
    if (events.isEmpty) return;
    final items = [for (final event in events) event.toEventInput()];
    for (var start = 0; start < items.length; start += 100) {
      final batch = items.skip(start).take(100).toList(growable: false);
      await _client.request(
        'POST',
        '${_accountPath(account)}/events:batch',
        body: {
          'idempotencyKey': _stableBatchKey('bilisail-events', batch),
          'items': batch,
        },
        cancellation: cancellation,
      );
    }
  }

  @override
  Future<BiliDiscoveryHints> loadDiscoveryHints({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  }) async {
    await ensureAccount(account: account, cancellation: cancellation);
    final hints = await _client.request(
      'GET',
      '${_accountPath(account)}/profile/discovery',
      cancellation: cancellation,
      responseTimeout: const Duration(seconds: 45),
    );
    return BiliDiscoveryHints(
      keywords: _stringList(hints['keywords'], 'discovery.keywords'),
      explore: _stringList(hints['explore'], 'discovery.explore'),
      relatedCandidateIds: _stringList(
        hints['relatedCandidateIds'],
        'discovery.relatedCandidateIds',
      ),
      useRanking: hints['useRanking'] == true,
      poolAvailable: hints['poolAvailable'] == null
          ? 0
          : _integer(hints['poolAvailable'], 'discovery.poolAvailable'),
    );
  }

  @override
  Future<BiliRecommendationPage> createRun({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
    bool surprise = false,
  }) async {
    final accountPath = _accountPath(account);
    final runKey = _requestKey();
    await _ingestCandidates(
      account: account,
      candidates: candidates,
      cancellation: cancellation,
      discoveryRunKey: runKey,
    );
    final run = await _client.request(
      'POST',
      '$accountPath/recommendations',
      body: {
        'mode': surprise ? 'surprise' : 'ranked',
        'discovery': true,
        'idempotencyKey': runKey,
      },
      cancellation: cancellation,
      responseTimeout: const Duration(seconds: 105),
    );
    final runId = _requiredString(run['id'], 'run.id');
    final page = await _client.request(
      'GET',
      '$accountPath/recommendations/${Uri.encodeComponent(runId)}?limit=20',
      cancellation: cancellation,
    );
    return _readPage(runId, page, run: run);
  }

  @override
  Future<BiliRecommendationPage> loadMore({
    required BiliSailAccount account,
    required String runId,
    required String cursor,
    required RequestCancellation cancellation,
  }) async {
    final route = Uri(
      path:
          '${_accountPath(account)}/recommendations/${Uri.encodeComponent(runId)}',
      queryParameters: {'cursor': cursor, 'limit': '20'},
    ).toString();
    final page = await _client.request(
      'GET',
      route,
      cancellation: cancellation,
    );
    return _readPage(runId, page);
  }

  @override
  Future<void> recordImpressions({
    required BiliSailAccount account,
    required String runId,
    required List<int> ranks,
    required RequestCancellation cancellation,
  }) async {
    if (ranks.isEmpty) return;
    await _client.request(
      'POST',
      '${_accountPath(account)}/recommendations/${Uri.encodeComponent(runId)}/impressions',
      body: {'ranks': ranks},
      cancellation: cancellation,
    );
  }

  @override
  Future<void> recordOpen({
    required BiliSailAccount account,
    required String runId,
    required int rank,
    required RequestCancellation cancellation,
  }) async {
    await _client.request(
      'POST',
      '${_accountPath(account)}/recommendations/${Uri.encodeComponent(runId)}/opens/$rank',
      cancellation: cancellation,
    );
  }

  @override
  Future<BiliLibraryPage> loadLibrary({
    required BiliSailAccount account,
    required BiliLibrarySection section,
    required RequestCancellation cancellation,
    String? before,
  }) async {
    await ensureAccount(account: account, cancellation: cancellation);
    final result = await _client.request(
      'GET',
      Uri(
        path: '${_accountPath(account)}/recommendation-library/${section.path}',
        queryParameters: {'limit': '24', 'before': ?before},
      ).toString(),
      cancellation: cancellation,
    );
    final items = result['items'];
    if (items is! List<Object?>) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_library_page',
        message: '本机推荐服务返回了无效的内容库',
      );
    }
    return BiliLibraryPage([
      for (final raw in items)
        _readLibraryItem(_objectMap(raw, 'library item')),
    ], _string(result['nextCursor']));
  }

  @override
  Future<BiliLibraryItem> changeSaved({
    required BiliSailAccount account,
    required BiliLibrarySection collection,
    required String candidateId,
    required bool remove,
    required RequestCancellation cancellation,
  }) async => _readLibraryItem(
    await _client.request(
      remove ? 'DELETE' : 'PUT',
      _libraryItemPath(account, collection, candidateId),
      cancellation: cancellation,
    ),
  );

  @override
  Future<BiliLibraryItem> recordNativeSave({
    required BiliSailAccount account,
    required BiliLibrarySection collection,
    required String candidateId,
    required bool remove,
    required String status,
    required RequestCancellation cancellation,
  }) async => _readLibraryItem(
    await _client.request(
      'PATCH',
      _libraryItemPath(account, collection, candidateId),
      body: {'nativeAction': remove ? 'remove' : 'add', 'nativeStatus': status},
      cancellation: cancellation,
    ),
  );

  static String _libraryItemPath(
    BiliSailAccount account,
    BiliLibrarySection section,
    String id,
  ) =>
      '${_accountPath(account)}/recommendation-library/${section.path}/${Uri.encodeComponent(id)}';

  BiliLibraryItem _readLibraryItem(Map<String, Object?> raw) {
    final collection = switch (raw['collection']) {
      'favorite' => BiliLibrarySection.favorite,
      'watch-later' => BiliLibrarySection.watchLater,
      _ => null,
    };
    final content = _readItem(raw, saved: collection != null);
    final time = raw['removedAtMs'] ?? raw['savedAtMs'] ?? raw['atMs'];
    return BiliLibraryItem(
      content: content,
      occurredAt: DateTime.fromMillisecondsSinceEpoch(_integer(time, 'time')),
      collection: collection,
      runId: _string(raw['runId']),
      nativeAction: _string(raw['nativeAction']) ?? '',
      nativeStatus: _string(raw['nativeStatus']) ?? '',
    );
  }

  @override
  Future<void> submitFeedback({
    required BiliSailAccount account,
    required String runId,
    required int rank,
    required String kind,
    required RequestCancellation cancellation,
  }) async {
    await _client.request(
      kind.isEmpty ? 'DELETE' : 'PUT',
      '${_accountPath(account)}/recommendations/${Uri.encodeComponent(runId)}/feedback/$rank',
      body: kind.isEmpty ? null : {'kind': kind},
      cancellation: cancellation,
    );
  }

  @override
  Future<BiliRecommendationProfile> loadProfile({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  }) async {
    return _loadProfileWithEvidence(account, cancellation);
  }

  Future<BiliRecommendationProfile> _loadProfileWithEvidence(
    BiliSailAccount account,
    RequestCancellation cancellation,
  ) async {
    final data = await _client.request(
      'GET',
      '${_accountPath(account)}/profile',
      cancellation: cancellation,
    );
    final evidenceData = await _client.request(
      'GET',
      '${_accountPath(account)}/profile/evidence?limit=20',
      cancellation: cancellation,
    );
    final evidenceItems = evidenceData['items'];
    if (evidenceItems is! List<Object?>) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_profile_evidence',
        message: '本机推荐服务返回了无效的画像证据列表',
      );
    }
    return _readProfile(
      data,
      evidence: [
        for (final item in evidenceItems)
          _readEvidence(_objectMap(item, 'profile evidence')),
      ],
    );
  }

  @override
  Future<BiliRecommendationProfile> correctTopic({
    required BiliSailAccount account,
    required String topic,
    required String polarity,
    required RequestCancellation cancellation,
  }) async {
    await _client.request(
      'PUT',
      '${_accountPath(account)}/profile/corrections',
      body: {'topic': topic, 'polarity': polarity},
      cancellation: cancellation,
    );
    return _loadProfileWithEvidence(account, cancellation);
  }

  @override
  Future<BiliRecommendationProfile> rebuildProfile({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
    bool model = false,
  }) async {
    await _client.request(
      'POST',
      '${_accountPath(account)}/profile/rebuild',
      body: model ? const {'model': true} : const {},
      cancellation: cancellation,
      responseTimeout: Duration(seconds: model ? 70 : 10),
    );
    return _loadProfileWithEvidence(account, cancellation);
  }

  @override
  Future<BiliRecommendationProfile> generateProbes({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
    bool model = false,
  }) async {
    await _client.request(
      'POST',
      '${_accountPath(account)}/profile/probes:generate',
      body: model ? const {'mode': 'model'} : const {},
      cancellation: cancellation,
      responseTimeout: Duration(seconds: model ? 70 : 10),
    );
    return _loadProfileWithEvidence(account, cancellation);
  }

  @override
  Future<BiliRecommendationProfile> actOnProbe({
    required BiliSailAccount account,
    required String probeId,
    required String action,
    required RequestCancellation cancellation,
  }) async {
    await _client.request(
      'POST',
      '${_accountPath(account)}/profile/probes/${Uri.encodeComponent(probeId)}',
      body: {'action': action},
      cancellation: cancellation,
    );
    return _loadProfileWithEvidence(account, cancellation);
  }

  BiliRecommendationPage _readPage(
    String runId,
    Map<String, Object?> data, {
    Map<String, Object?>? run,
  }) {
    final rawItems = data['items'];
    if (rawItems is! List<Object?>) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_recommendation_page',
        message: '本机推荐服务返回了无效的列表',
      );
    }
    final items = [
      for (final item in rawItems)
        _readItem(_objectMap(item, 'recommendation item')),
    ];
    final nextCursor = data['nextCursor'];
    if (nextCursor != null && nextCursor is! String) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_recommendation_cursor',
        message: '本机推荐服务返回了无效的分页游标',
      );
    }
    final coverage = run?['embeddingCoverage'];
    return BiliRecommendationPage(
      runId: runId,
      items: items,
      nextCursor: nextCursor as String?,
      semanticStatus: run?['semanticStatus'] as String?,
      embeddingIndexed: coverage is Map ? coverage['indexed'] as int? : null,
      embeddingTotal: coverage is Map ? coverage['total'] as int? : null,
      modelRanked: items.any((item) => item.reasonCodes.contains('director')),
    );
  }

  BiliRecommendationItem _readItem(
    Map<String, Object?> raw, {
    bool saved = false,
  }) {
    final candidate = _objectMap(raw['candidate'], 'candidate');
    final metadata = _optionalObjectMap(candidate['metadata'], 'metadata');
    final kind = _requiredString(candidate['kind'], 'candidate.kind');
    final platformItemId = _requiredString(
      candidate['platformItemId'],
      'candidate.platformItemId',
    );
    final title = _requiredString(candidate['title'], 'candidate.title');
    final url = _requiredString(candidate['url'], 'candidate.url');
    final reasons = raw['reasons'];
    final reasonCodes = <String>[];
    if (reasons is List<Object?>) {
      for (final reason in reasons) {
        final reasonMap = _objectMap(reason, 'reason');
        final code = reasonMap['code'];
        if (code is String && code.isNotEmpty) reasonCodes.add(code);
      }
    } else if (reasons != null) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_recommendation_reasons',
        message: '本机推荐服务返回了无效的推荐理由',
      );
    }
    final expression = raw['expression'];
    final topicLabel = raw['topicLabel'];
    if ((expression != null && expression is! String) ||
        (topicLabel != null && topicLabel is! String)) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_recommendation_expression',
        message: '本机推荐服务返回了无效的推荐文案',
      );
    }
    final expressionText = expression is String ? expression.trim() : '';
    final topicText = topicLabel is String ? topicLabel.trim() : '';
    final video = kind == 'video'
        ? _readVideo(
            platformItemId,
            title,
            metadata,
            topicText.isNotEmpty
                ? topicText
                : reasonCodes.map(_reasonLabel).join(' · '),
          )
        : null;
    final description = candidate['description'];
    final feedback = raw['feedback'];
    return BiliRecommendationItem(
      rank: saved ? 0 : _integer(raw['rank'], 'rank'),
      candidateId: _requiredString(
        candidate['candidateId'],
        'candidate.candidateId',
      ),
      platformItemId: platformItemId,
      kind: kind,
      title: title,
      url: url,
      description: description is String ? description : null,
      expression: expressionText,
      topicLabel: topicText,
      metadata: metadata,
      reasonCodes: reasonCodes,
      feedback: feedback is String ? feedback : '',
      video: video,
    );
  }

  VideoSummary _readVideo(
    String platformItemId,
    String title,
    Map<String, Object?> metadata,
    String recommendationReason,
  ) {
    final id = VideoId(platformItemId);
    if (!id.isValid) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_bilibili_video_id',
        message: '本机推荐列表包含无效的 B 站视频 ID',
      );
    }
    final publishedAt = _positiveInteger(metadata['publishedAtMs']);
    final coverUrl = _safeHttpsUrl(metadata['coverUrl'])?.toString() ?? '';
    return VideoSummary(
      id: id,
      title: title,
      coverUrl: coverUrl,
      cover43Url: _safeHttpsUrl(metadata['cover43Url']),
      author: _string(metadata['authorName']) ?? '未知 UP 主',
      duration: Duration(
        milliseconds: _requiredNonNegativeInteger(
          metadata['durationMs'] ?? 0,
          'durationMs',
        ),
      ),
      playCount: _nonNegativeIntegerOrNull(metadata['playCount']),
      likeCount: _nonNegativeIntegerOrNull(metadata['likeCount']),
      danmakuCount: _nonNegativeIntegerOrNull(metadata['danmakuCount']),
      categoryName: _string(metadata['categoryName']),
      isFollowed: metadata['isFollowed'] is bool
          ? metadata['isFollowed'] as bool
          : null,
      publishedAt: publishedAt == null
          ? null
          : DateTime.fromMillisecondsSinceEpoch(publishedAt),
      previewCid: _identifier(metadata['cid']),
      recommendationReason: recommendationReason.isEmpty
          ? _string(metadata['recommendationReason'])
          : recommendationReason,
    );
  }

  BiliRecommendationProfile _readProfile(
    Map<String, Object?> data, {
    List<BiliRecommendationEvidence> evidence = const [],
  }) {
    final core = _optionalObjectMap(data['core'], 'core');
    final values = _optionalObjectMap(data['values'], 'values');
    final roles = _optionalObjectMap(data['roles'], 'roles');
    final surface = _optionalObjectMap(data['surface'], 'surface');
    final preferences = _optionalObjectMap(data['preferences'], 'preferences');
    final rawInterests = data['interests'];
    final interests = <BiliRecommendationTopic>[];
    if (rawInterests is List<Object?>) {
      for (final rawTopic in rawInterests) {
        final topic = _objectMap(rawTopic, 'interest');
        interests.add(
          BiliRecommendationTopic(
            name: _requiredString(topic['name'], 'interest.name'),
            polarity: _string(topic['polarity']) ?? '',
            state: _string(topic['state']) ?? '',
            evidenceCount: _nonNegativeInteger(topic['evidenceCount']),
            manual: topic['manual'] is bool ? topic['manual'] as bool : false,
          ),
        );
      }
    } else if (rawInterests != null) {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_profile_interests',
        message: '本机推荐服务返回了无效的兴趣列表',
      );
    }
    final awareness = _readArray(data['awareness'], 'awareness', (item) {
      final fields = _objectMap(item, 'awareness item');
      return BiliRecommendationAwareness(
        topic: _requiredString(fields['topic'], 'awareness.topic'),
        state: _string(fields['state']) ?? '',
        evidenceIds: _stringList(
          fields['evidenceIds'],
          'awareness.evidenceIds',
        ),
      );
    });
    final insights = _readArray(data['insights'], 'insights', (item) {
      final fields = _objectMap(item, 'insight');
      final confidence = fields['confidence'];
      return BiliRecommendationInsight(
        topic: _requiredString(fields['topic'], 'insight.topic'),
        polarity: _string(fields['polarity']) ?? '',
        confidence: confidence is num ? confidence.toDouble() : 0,
        verdict: _string(fields['verdict']) ?? '',
        evidenceIds: _stringList(fields['evidenceIds'], 'insight.evidenceIds'),
      );
    });
    final probes = _readArray(data['probes'], 'probes', (item) {
      final fields = _objectMap(item, 'probe');
      return BiliRecommendationProbe(
        id: _requiredString(fields['id'], 'probe.id'),
        topic: _requiredString(fields['topic'], 'probe.topic'),
        kind: _string(fields['kind']) ?? '',
        status: _string(fields['status']) ?? '',
        createdAtMs: _nonNegativeInteger(fields['createdAtMs']),
        untilMs: _nonNegativeInteger(fields['untilMs']),
        defers: _nonNegativeInteger(fields['defers']),
        evidenceIds: _stringList(fields['evidenceIds'], 'probe.evidenceIds'),
        basisIds: _stringList(fields['basisIds'], 'probe.basisIds'),
      );
    });
    final rawLayerEvidence = _optionalObjectMap(
      data['layerEvidence'],
      'layerEvidence',
    );
    final layerEvidence = <String, List<String>>{
      for (final entry in rawLayerEvidence.entries)
        entry.key: _stringList(entry.value, 'layerEvidence.${entry.key}'),
    };
    final exploration = preferences['exploration'];
    return BiliRecommendationProfile(
      portrait: _string(core['portrait']) ?? '',
      coreTraits: _stringList(core['traits'], 'core.traits'),
      deepNeeds: _stringList(core['deepNeeds'], 'core.deepNeeds'),
      principles: _stringList(values['principles'], 'values.principles'),
      drivers: _stringList(values['drivers'], 'values.drivers'),
      interests: interests,
      awareness: awareness,
      insights: insights,
      probes: probes,
      evidence: evidence,
      layerEvidence: layerEvidence,
      roles: _stringList(roles['roles'], 'roles.roles'),
      lifeStage: _string(roles['lifeStage']) ?? '',
      currentPhase: _string(roles['currentPhase']) ?? '',
      cognitiveStyle: _stringList(
        surface['cognitiveStyle'],
        'surface.cognitiveStyle',
      ),
      preferredPace: _string(surface['preferredPace']) ?? '',
      context: _string(surface['context']) ?? '',
      preferredDuration: _string(preferences['preferredDuration']) ?? '',
      exploration: exploration is num ? exploration.toDouble() : 0,
      favoriteCreators: _stringList(
        preferences['favoriteCreators'],
        'preferences.favoriteCreators',
      ),
    );
  }

  BiliRecommendationEvidence _readEvidence(Map<String, Object?> fields) =>
      BiliRecommendationEvidence(
        id: _requiredString(fields['id'], 'evidence.id'),
        sequence: _nonNegativeInteger(fields['sequence']),
        candidateId: _string(fields['candidateId']) ?? '',
        kind: _requiredString(fields['kind'], 'evidence.kind'),
        topics: _stringList(fields['topics'], 'evidence.topics'),
        atMs: _nonNegativeInteger(fields['atMs']),
        retractedAtMs: _nonNegativeInteger(fields['retractedAtMs']),
      );

  List<T> _readArray<T>(Object? value, String field, T Function(Object?) read) {
    if (value == null) return const [];
    if (value is! List<Object?>) {
      throw GoBackendApiException(
        statusCode: 502,
        code: 'invalid_response',
        message: '本机推荐服务返回了无效的$field列表',
      );
    }
    return [for (final item in value) read(item)];
  }

  static Map<String, Object?> _objectMap(Object? value, String field) {
    if (value is Map<String, Object?>) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的$field对象',
    );
  }

  static Map<String, Object?> _optionalObjectMap(Object? value, String field) {
    if (value == null) return const {};
    return _objectMap(value, field);
  }

  static String _requiredString(Object? value, String field) {
    if (value is String && value.isNotEmpty) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的$field',
    );
  }

  static String? _string(Object? value) => value is String ? value : null;

  static int _integer(Object? value, String field) {
    if (value is int) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的$field',
    );
  }

  static int _nonNegativeInteger(Object? value) {
    if (value is int && value >= 0) return value;
    return 0;
  }

  static int _requiredNonNegativeInteger(Object? value, String field) {
    if (value is int && value >= 0) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的 $field',
    );
  }

  static int? _nonNegativeIntegerOrNull(Object? value) =>
      value is int && value >= 0 ? value : null;

  static int? _positiveInteger(Object? value) =>
      value is int && value > 0 ? value : null;

  static String? _identifier(Object? value) {
    if (value is String && RegExp(r'^[1-9][0-9]*$').hasMatch(value)) {
      return value;
    }
    if (value is int && value > 0) return value.toString();
    return null;
  }

  static List<String> _stringList(Object? value, String field) {
    if (value == null) return const [];
    if (value is! List<Object?>) {
      throw GoBackendApiException(
        statusCode: 502,
        code: 'invalid_response',
        message: '本机推荐服务响应缺少有效的$field列表',
      );
    }
    return [
      for (final item in value)
        if (item is String && item.isNotEmpty) item,
    ];
  }

  static Uri? _safeHttpsUrl(Object? value) {
    if (value is! String) return null;
    final uri = Uri.tryParse(value);
    if (uri == null ||
        uri.scheme != 'https' ||
        uri.host.isEmpty ||
        uri.userInfo.isNotEmpty) {
      return null;
    }
    return uri;
  }

  static String _accountPath(BiliSailAccount account) =>
      '/api/v1/sources/bilibili/accounts/${account.accountId}';

  static String _reasonLabel(String code) => switch (code) {
    'fresh' => '新内容',
    'interest' => '兴趣相近',
    'diversity' => '拓展内容',
    'preferred_duration' => '符合时长偏好',
    'soft_avoidance' => '避开较少',
    'exploration' => '探索内容',
    'eligible' => '符合条件',
    'director' => 'AI 重排',
    'semantic_similarity' || 'embeddings_signal' => '语义匹配',
    _ => code,
  };

  static String _newRequestKey() {
    final bytes = List<int>.generate(24, (_) => Random.secure().nextInt(256));
    return base64Url.encode(bytes).replaceAll('=', '');
  }

  static String _stableBatchKey(String prefix, Object body) {
    final canonical = jsonEncode(body);
    final digest = sha256.convert(utf8.encode(canonical));
    return '$prefix-${digest.toString()}';
  }
}
