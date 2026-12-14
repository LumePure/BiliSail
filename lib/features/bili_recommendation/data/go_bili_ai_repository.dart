import 'dart:convert';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../core/storage/credential_store.dart';
import '../../../domain/request_cancellation.dart';
import '../../../domain/bili_ai_settings.dart';
import '../domain/bili_ai.dart';

/// Keeps model secrets outside settings and the public JSON response envelope.
final class GoBiliAiRepository
    implements
        BiliAiConfigurationRepository,
        BiliSemanticSearchRepository,
        BiliAiChatRepository {
  GoBiliAiRepository(
    this._client, {
    required this.credentials,
    BiliAiConfiguration? defaults,
  }) : _defaults = defaults ?? _emptyConfiguration;

  final GoBackendApiClient _client;
  final CredentialStore credentials;
  final BiliAiConfiguration _defaults;
  static const _configPath = '/api/v1/ai/config';
  static const _statusPath = '/api/v1/ai/status';
  static const _configVersion = 1;
  static const _emptyConfiguration = BiliAiConfiguration(
    chat: BiliAiRoleConfiguration(
      configured: false,
      baseUrl: '',
      model: '',
      keyConfigured: false,
    ),
    embedding: BiliAiRoleConfiguration(
      configured: false,
      baseUrl: '',
      model: '',
      keyConfigured: false,
    ),
  );
  Future<void>? _secureConfigRead;
  Future<BiliAiSettingsSnapshot>? _initialization;
  bool _runtimeConfigured = false;
  BiliAiConfigurationDraft? _secureConfig;

  Future<void> _loadSecureConfig() => _secureConfigRead ??= _readSecureConfig();

  Future<void> _readSecureConfig() async {
    final value = await credentials.read();
    if (value == null) {
      _secureConfig = _configurationAsDraft(_defaults);
      return;
    }
    try {
      final decoded = jsonDecode(value);
      if (decoded is! Map<String, Object?> ||
          decoded['version'] != _configVersion ||
          decoded['chat'] is! Map<String, Object?> ||
          decoded['embedding'] is! Map<String, Object?>) {
        throw const FormatException('invalid AI credential payload');
      }
      _secureConfig = _draftFromStored(decoded);
    } on FormatException {
      throw const GoBackendApiException(
        statusCode: 500,
        code: 'ai_credentials_invalid',
        message: '系统安全存储中的 AI 配置无法读取，请重新配置',
      );
    }
  }

  @override
  Future<BiliAiSettingsSnapshot> initialize() =>
      _initialization ??= _initialize().catchError((Object error) {
        _initialization = null;
        throw error;
      });

  Future<BiliAiSettingsSnapshot> _initialize() async {
    await _loadSecureConfig();
    final stored = _secureConfig!;
    await _client.request('PUT', _configPath, body: _configurationBody(stored));
    _runtimeConfigured = true;
    return _readSnapshot();
  }

  @override
  Future<BiliAiSettingsSnapshot> refresh() async {
    if (!_runtimeConfigured) await initialize();
    return _readSnapshot();
  }

  Future<BiliAiSettingsSnapshot> _readSnapshot() async {
    final configuration = await _client.request('GET', _configPath);
    final status = await _client.request('GET', _statusPath);
    return BiliAiSettingsSnapshot(
      configuration: _readConfiguration(configuration),
      status: _readStatus(status),
    );
  }

  @override
  Future<BiliAiSettingsSnapshot> saveConfiguration(
    BiliAiConfigurationDraft draft,
  ) async {
    await _loadSecureConfig();
    final previous = _secureConfig!;
    final next = _mergeCredentials(previous, draft);
    final raw = jsonEncode(_storedBody(next));
    // Commit the credential before the runtime call: after a restart, the same
    // configuration can be restored without ever exporting a secret.
    await credentials.write(raw);
    _secureConfig = next;
    final Map<String, Object?> data;
    try {
      data = await _client.request(
        'PUT',
        _configPath,
        body: _configurationBody(next),
      );
    } on GoBackendApiException catch (error) {
      if (error.statusCode == 400) {
        await credentials.write(jsonEncode(_storedBody(previous)));
        _secureConfig = previous;
      }
      rethrow;
    }
    _runtimeConfigured = true;
    final status = await _client.request('GET', _statusPath);
    return BiliAiSettingsSnapshot(
      configuration: _readConfiguration(data),
      status: _readStatus(status),
    );
  }

  @override
  Future<BiliAiConnectionTestResult> testRole(
    BiliAiRole role,
    BiliAiRoleDraft draft, {
    String? apiKey,
  }) async {
    await _loadSecureConfig();
    final stored = _secureConfig!;
    final savedKey = switch (role) {
      BiliAiRole.chat when _sameEndpoint(stored.chat, draft) =>
        stored.chatApiKey,
      BiliAiRole.embedding when _sameEndpoint(stored.embedding, draft) =>
        stored.embeddingApiKey,
      _ => null,
    };
    final data = await _client.request(
      'POST',
      '$_configPath/test',
      body: {
        'role': role.name,
        ..._roleDraftBody(draft),
        'apiKey': apiKey ?? savedKey ?? '',
      },
    );
    return BiliAiConnectionTestResult(
      model: _requiredString(data['model'], 'model'),
      latencyMs: _integer(data['latencyMs'], 'latencyMs'),
    );
  }

  @override
  Future<BiliSemanticSearchResponse> semanticSearch({
    required BiliSailAccount account,
    required String query,
    int limit = 20,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    final result = await _client.request(
      'POST',
      '${_accountPath(account)}/semantic-search',
      body: {'query': query, 'limit': limit},
      cancellation: cancellation,
      responseTimeout: const Duration(seconds: 25),
    );
    if (result['state'] == 'indexing') {
      return BiliSemanticSearchResponse(indexing: _readIndexStatus(result));
    }
    return BiliSemanticSearchResponse(
      items: _readList(result['items'], 'items', (value) {
        final raw = _objectMap(value, 'semantic item');
        final candidate = _objectMap(raw['candidate'], 'candidate');
        final metadata = _optionalObjectMap(candidate['metadata'], 'metadata');
        final similarity = raw['similarity'];
        return BiliSemanticCandidate(
          candidateId: _requiredString(candidate['candidateId'], 'candidateId'),
          platformItemId: _requiredString(
            candidate['platformItemId'],
            'platformItemId',
          ),
          kind: _requiredString(candidate['kind'], 'kind'),
          title: _requiredString(candidate['title'], 'title'),
          url: _safeCandidateUrl(candidate['url']),
          description: _string(candidate['description']),
          rank: _integer(raw['rank'], 'rank'),
          similarity: similarity is num ? similarity.toDouble() : 0,
          metadata: metadata,
        );
      }),
    );
  }

  @override
  Future<BiliAiEmbeddingIndexStatus> startReindex({
    required BiliSailAccount account,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    final data = await _client.request(
      'POST',
      '${_accountPath(account)}/embeddings:reindex',
      body: const {},
      cancellation: cancellation,
    );
    return _readIndexStatus(data);
  }

  @override
  Future<BiliAiEmbeddingIndexStatus> readReindexStatus({
    required BiliSailAccount account,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    final data = await _client.request(
      'GET',
      '${_accountPath(account)}/embeddings:reindex',
      cancellation: cancellation,
    );
    return _readIndexStatus(data);
  }

  @override
  Future<BiliAiChatHistoryPage<BiliAiChatConversation>> conversations({
    required BiliSailAccount account,
    String? before,
    int limit = 20,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    final query = <String, String>{'limit': '$limit'};
    if (before != null && before.isNotEmpty) query['before'] = before;
    final result = await _client.request(
      'GET',
      '${_accountPath(account)}/chat/conversations?${Uri(queryParameters: query).query}',
      cancellation: cancellation,
    );
    return BiliAiChatHistoryPage(
      _readList(result['items'], 'conversations', (value) {
        final item = _objectMap(value, 'conversation');
        return BiliAiChatConversation(
          id: _requiredString(item['conversationId'], 'conversationId'),
          createdAtMs: _integer(item['createdAtMs'], 'createdAtMs'),
          updatedAtMs: _integer(item['updatedAtMs'], 'updatedAtMs'),
          lastMessage: _string(item['lastMessage']) ?? '',
        );
      }),
      _string(result['nextCursor']),
    );
  }

  @override
  Future<BiliAiChatHistoryPage<BiliAiChatMessage>> messages({
    required BiliSailAccount account,
    required String conversationId,
    String? before,
    int limit = 40,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    final query = <String, String>{'limit': '$limit'};
    if (before != null && before.isNotEmpty) query['before'] = before;
    final result = await _client.request(
      'GET',
      '${_accountPath(account)}/chat/conversations/${Uri.encodeComponent(conversationId)}?${Uri(queryParameters: query).query}',
      cancellation: cancellation,
    );
    return BiliAiChatHistoryPage(
      _readList(result['items'], 'messages', _readChatMessage),
      _string(result['nextCursor']),
    );
  }

  @override
  Stream<BiliAiChatStreamUpdate> streamTurn({
    required BiliSailAccount account,
    required String requestId,
    required String message,
    String? conversationId,
    String? lastEventId,
    RequestCancellation? cancellation,
  }) async* {
    await _ensureRuntimeConfiguration();
    final body = <String, Object?>{
      'requestId': requestId,
      'conversationId': ?conversationId,
      'message': message,
    };
    await for (final event in _client.openEventStream(
      'POST',
      '${_accountPath(account)}/chat/stream',
      body: body,
      lastEventId: lastEventId,
      cancellation: cancellation,
      responseTimeout: const Duration(seconds: 35),
    )) {
      final update = _readChatStreamUpdate(event);
      if (update.kind == BiliAiChatStreamKind.error) {
        throw GoBackendApiException(
          statusCode: 502,
          code: update.errorCode ?? 'ai_chat_failed',
          message: update.errorMessage ?? '本机 AI 对话失败，请稍后重试',
        );
      }
      yield update;
      if (update.kind == BiliAiChatStreamKind.done ||
          update.kind == BiliAiChatStreamKind.cancelled) {
        return;
      }
    }
  }

  @override
  Future<void> cancelTurn({
    required BiliSailAccount account,
    required String requestId,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    await _client.request(
      'POST',
      '${_accountPath(account)}/chat/cancel/${Uri.encodeComponent(requestId)}',
      body: const {},
      cancellation: cancellation,
    );
  }

  @override
  Future<void> deleteConversation({
    required BiliSailAccount account,
    required String conversationId,
    RequestCancellation? cancellation,
  }) async {
    await _ensureRuntimeConfiguration();
    await _client.request(
      'DELETE',
      '${_accountPath(account)}/chat/conversations/${Uri.encodeComponent(conversationId)}',
      cancellation: cancellation,
    );
  }

  static BiliAiChatStreamUpdate _readChatStreamUpdate(GoBackendSseEvent event) {
    final data = event.data;
    final relatedItems = switch (event.event) {
      'related' => _readRelatedItems(data['items']),
      'replay' => _readRelatedItems(data['relatedItems']),
      _ => const <BiliAiChatRelatedItem>[],
    };
    final kind = switch (event.event) {
      'start' => BiliAiChatStreamKind.start,
      'related' => BiliAiChatStreamKind.related,
      'delta' => BiliAiChatStreamKind.delta,
      'done' => BiliAiChatStreamKind.done,
      'replay' => BiliAiChatStreamKind.replay,
      'error' => BiliAiChatStreamKind.error,
      'cancelled' => BiliAiChatStreamKind.cancelled,
      _ => throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_response',
        message: '本机推荐服务返回了未知的对话事件',
      ),
    };
    final replayMessage = kind == BiliAiChatStreamKind.replay
        ? _readChatMessage(data['message'])
        : null;
    return BiliAiChatStreamUpdate(
      kind: kind,
      eventId: event.id,
      conversationId: _string(data['conversationId']),
      messageId: _string(data['messageId']),
      requestId: _string(data['requestId']),
      text: _string(data['text']),
      message: replayMessage,
      relatedItems: relatedItems,
      errorCode: _string(data['code']),
      errorMessage: _string(data['message']),
    );
  }

  static BiliAiChatMessage _readChatMessage(Object? value) {
    final data = _objectMap(value, 'chat message');
    final related = data['relatedItems'];
    return BiliAiChatMessage(
      id: _requiredString(data['id'], 'message.id'),
      role: _requiredString(data['role'], 'message.role'),
      content: _string(data['content']) ?? '',
      createdAtMs: _integer(data['createdAtMs'], 'message.createdAtMs'),
      relatedItems: related == null ? const [] : _readRelatedItems(related),
    );
  }

  static List<BiliAiChatRelatedItem> _readRelatedItems(Object? value) =>
      _readList(value, 'related items', (raw) {
        final item = _objectMap(raw, 'related item');
        final similarity = item['similarity'];
        return BiliAiChatRelatedItem(
          candidateId: _requiredString(item['candidateId'], 'candidateId'),
          title: _requiredString(item['title'], 'title'),
          url: _safeCandidateUrl(item['url']),
          similarity: similarity is num ? similarity.toDouble() : 0,
        );
      });

  Future<void> _ensureRuntimeConfiguration() async {
    if (!_runtimeConfigured) await initialize();
  }

  BiliAiConfigurationDraft _configurationAsDraft(BiliAiConfiguration value) =>
      BiliAiConfigurationDraft(
        chat: BiliAiRoleDraft(
          baseUrl: value.chat.baseUrl,
          model: value.chat.model,
        ),
        embedding: BiliAiRoleDraft(
          baseUrl: value.embedding.baseUrl,
          model: value.embedding.model,
          dimensions: value.embedding.dimensions,
        ),
        director: value.director,
      );

  BiliAiConfigurationDraft _mergeCredentials(
    BiliAiConfigurationDraft previous,
    BiliAiConfigurationDraft update,
  ) => BiliAiConfigurationDraft(
    chat: update.chat,
    embedding: update.embedding,
    director: update.director ?? previous.director,
    chatApiKey: update.chat.baseUrl.trim().isEmpty
        ? null
        : update.chatApiKey ??
              (!update.clearChatApiKey &&
                      _sameEndpoint(previous.chat, update.chat)
                  ? previous.chatApiKey
                  : null),
    embeddingApiKey: update.embedding.baseUrl.trim().isEmpty
        ? null
        : update.embeddingApiKey ??
              (!update.clearEmbeddingApiKey &&
                      _sameEndpoint(previous.embedding, update.embedding)
                  ? previous.embeddingApiKey
                  : null),
  );

  bool _sameEndpoint(BiliAiRoleDraft previous, BiliAiRoleDraft next) {
    final trailingSlash = RegExp(r'/+$');
    return previous.baseUrl.trim().replaceFirst(trailingSlash, '') ==
        next.baseUrl.trim().replaceFirst(trailingSlash, '');
  }

  BiliAiConfigurationDraft _draftFromStored(Map<String, Object?> data) {
    final chat = _objectMap(data['chat'], 'stored chat credentials');
    final embedding = _objectMap(
      data['embedding'],
      'stored embedding credentials',
    );
    return BiliAiConfigurationDraft(
      chat: BiliAiRoleDraft(
        baseUrl: _string(chat['baseUrl']) ?? '',
        model: _string(chat['model']) ?? '',
      ),
      embedding: BiliAiRoleDraft(
        baseUrl: _string(embedding['baseUrl']) ?? '',
        model: _string(embedding['model']) ?? '',
        dimensions: _nullableInteger(embedding['dimensions']),
      ),
      director: _readDirectorConfiguration(data['director']),
      chatApiKey: _string(chat['apiKey']) ?? '',
      embeddingApiKey: _string(embedding['apiKey']) ?? '',
    );
  }

  Map<String, Object?> _storedBody(BiliAiConfigurationDraft draft) => {
    'version': _configVersion,
    ..._configurationBody(draft),
  };

  Map<String, Object?> _configurationBody(BiliAiConfigurationDraft draft) => {
    'chat': {..._roleDraftBody(draft.chat), 'apiKey': draft.chatApiKey ?? ''},
    'embedding': {
      ..._roleDraftBody(draft.embedding),
      'apiKey': draft.embeddingApiKey ?? '',
    },
    if (draft.director case final director?)
      'director': {'mode': director.mode.name, 'strategy': director.strategy},
  };

  Map<String, Object?> _roleDraftBody(BiliAiRoleDraft draft) => {
    'baseUrl': draft.baseUrl.trim(),
    'model': draft.model.trim(),
    if (draft.dimensions != null) 'dimensions': draft.dimensions,
  };

  BiliAiConfiguration _readConfiguration(Map<String, Object?> data) {
    final chat = _objectMap(data['chat'], 'chat');
    final embedding = _objectMap(data['embedding'], 'embedding');
    return BiliAiConfiguration(
      chat: BiliAiRoleConfiguration(
        configured: _boolean(chat['configured']),
        baseUrl: _string(chat['baseUrl']) ?? '',
        model: _string(chat['model']) ?? '',
        keyConfigured: _boolean(chat['keyConfigured']),
      ),
      embedding: BiliAiRoleConfiguration(
        configured: _boolean(embedding['configured']),
        baseUrl: _string(embedding['baseUrl']) ?? '',
        model: _string(embedding['model']) ?? '',
        keyConfigured: _boolean(embedding['keyConfigured']),
        dimensions: _nullableInteger(embedding['dimensions']),
      ),
      director: _readDirectorConfiguration(data['director']),
    );
  }

  BiliAiDirectorConfiguration _readDirectorConfiguration(Object? value) {
    if (value == null) return const BiliAiDirectorConfiguration();
    final data = _objectMap(value, '推荐导演配置');
    final mode = switch (data['mode']) {
      'off' => BiliAiDirectorMode.off,
      'shadow' => BiliAiDirectorMode.shadow,
      'enforce' => BiliAiDirectorMode.enforce,
      _ => throw const FormatException('invalid AI director mode'),
    };
    final strategy = _requiredString(data['strategy'], 'director.strategy');
    return BiliAiDirectorConfiguration(mode: mode, strategy: strategy);
  }

  BiliAiStatus _readStatus(Map<String, Object?> data) {
    final chat = _objectMap(data['chat'], 'chat status');
    final embedding = _objectMap(data['embedding'], 'embedding status');
    return BiliAiStatus(
      chat: BiliAiRoleStatus(
        configured: _boolean(chat['configured']),
        model: _string(chat['model']) ?? '',
        errorCode: _string(chat['errorCode']),
      ),
      embedding: BiliAiRoleStatus(
        configured: _boolean(embedding['configured']),
        model: _string(embedding['model']) ?? '',
        errorCode: _string(embedding['errorCode']),
      ),
    );
  }

  BiliAiEmbeddingIndexStatus _readIndexStatus(Map<String, Object?> data) =>
      BiliAiEmbeddingIndexStatus(
        jobId: _string(data['jobId']) ?? '',
        state: _requiredString(data['state'], 'state'),
        indexed: _nonNegativeInteger(data['indexed']),
        total: _nonNegativeInteger(data['total']),
        pending: _nonNegativeInteger(data['pending']),
        processed: _nonNegativeInteger(data['processed']),
        failed: _nonNegativeInteger(data['failed']),
        startedAtMs: _nonNegativeInteger(data['startedAtMs']),
        updatedAtMs: _nonNegativeInteger(data['updatedAtMs']),
        model: _string(data['model']) ?? '',
      );

  static List<T> _readList<T>(
    Object? value,
    String field,
    T Function(Object?) read,
  ) {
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

  static Map<String, Object?> _optionalObjectMap(Object? value, String field) =>
      value == null ? const {} : _objectMap(value, field);

  static String _requiredString(Object? value, String field) {
    if (value is String && value.isNotEmpty) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的$field',
    );
  }

  static String? _string(Object? value) => value is String ? value : null;
  static bool _boolean(Object? value) => value is bool && value;
  static int _integer(Object? value, String field) {
    if (value is int && value >= 0) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的$field',
    );
  }

  static int _nonNegativeInteger(Object? value) =>
      value is int && value >= 0 ? value : 0;

  static int? _nullableInteger(Object? value) =>
      value is int && value >= 0 ? value : null;

  static String _safeCandidateUrl(Object? value) {
    if (value is! String) return '';
    final uri = Uri.tryParse(value);
    if (uri == null ||
        uri.scheme != 'https' ||
        uri.host.isEmpty ||
        uri.userInfo.isNotEmpty) {
      return '';
    }
    return uri.toString();
  }

  static String _accountPath(BiliSailAccount account) =>
      '/api/v1/sources/bilibili/accounts/${Uri.encodeComponent(account.accountId)}';
}
