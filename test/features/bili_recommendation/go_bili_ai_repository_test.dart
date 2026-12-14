import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:bilisail/core/network/go_backend_api_client.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:bilisail/domain/bili_ai_settings.dart';
import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/features/bili_recommendation/data/go_bili_ai_repository.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_ai.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('startup restores both provider keys from secure storage before reading status', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    final credentials = _MemoryCredentials(_storedConfig());
    final observed = <String>[];
    Object? director;
    server.listen((request) async {
      final body = await _requestBody(request);
      observed.add('${request.method} ${request.uri.path}');
      if (request.uri.path == '/api/v1/ai/config' && request.method == 'PUT') {
        director = body['director'];
        expect(body['chat'], containsPair('apiKey', 'chat-secret-for-test'));
        expect(
          body['embedding'],
          containsPair('apiKey', 'embedding-secret-for-test'),
        );
      }
      final data = switch ('${request.method} ${request.uri.path}') {
        'PUT /api/v1/ai/config' => _configData(),
        'GET /api/v1/ai/config' => _configData(),
        'GET /api/v1/ai/status' => _statusData(),
        _ => <String, Object?>{},
      };
      await _respond(request, data);
    });
    final repository = GoBiliAiRepository(
      _client(server),
      credentials: credentials,
    );

    final snapshot = await repository.initialize();

    expect(observed, [
      'PUT /api/v1/ai/config',
      'GET /api/v1/ai/config',
      'GET /api/v1/ai/status',
    ]);
    expect(director, {'mode': 'off', 'strategy': 'agent_jev'});
    expect(snapshot.configuration.chat.keyConfigured, isTrue);
    expect(snapshot.configuration.embedding.keyConfigured, isTrue);
    expect(snapshot.status.chat.configured, isTrue);
    expect(snapshot.status.embedding.configured, isTrue);
    expect(snapshot.toString(), isNot(contains('chat-secret-for-test')));
    expect(snapshot.toString(), isNot(contains('embedding-secret-for-test')));
  });

  test(
    'saves model keys and the explicit director mode for the next startup',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      final credentials = _MemoryCredentials();
      String? secureValueAtPut;
      final sentDirector = <Object?>[];
      server.listen((request) async {
        final body = await _requestBody(request);
        if (request.method == 'PUT' &&
            request.uri.path == '/api/v1/ai/config') {
          secureValueAtPut = await credentials.read();
          sentDirector.add(body['director']);
          expect(body['chat'], containsPair('apiKey', 'new-chat-key'));
          expect(
            body['embedding'],
            containsPair('apiKey', 'new-embedding-key'),
          );
          await _respond(request, {
            ..._configData(),
            'director': body['director'],
          });
          return;
        }
        if (request.method == 'GET' &&
            request.uri.path == '/api/v1/ai/config') {
          await _respond(request, {
            ..._configData(),
            'director': sentDirector.last,
          });
          return;
        }
        if (request.method == 'GET' &&
            request.uri.path == '/api/v1/ai/status') {
          await _respond(request, _statusData());
          return;
        }
        await _respond(request, const {});
      });
      final repository = GoBiliAiRepository(
        _client(server),
        credentials: credentials,
      );

      final snapshot = await repository.saveConfiguration(
        BiliAiConfigurationDraft(
          chat: const BiliAiRoleDraft(
            baseUrl: 'https://chat.example/v1',
            model: 'chat-model',
          ),
          embedding: const BiliAiRoleDraft(
            baseUrl: 'http://127.0.0.1:11434/v1',
            model: 'bge-m3',
            dimensions: 1024,
          ),
          director: const BiliAiDirectorConfiguration(
            mode: BiliAiDirectorMode.shadow,
            strategy: 'agent_only',
          ),
          chatApiKey: 'new-chat-key',
          embeddingApiKey: 'new-embedding-key',
        ),
      );

      expect(secureValueAtPut, isNotNull);
      expect(secureValueAtPut, contains('new-chat-key'));
      expect(secureValueAtPut, contains('new-embedding-key'));
      expect(credentials.value, secureValueAtPut);
      expect(snapshot.configuration.director.mode, BiliAiDirectorMode.shadow);
      expect(snapshot.toString(), isNot(contains('new-chat-key')));
      expect(snapshot.toString(), isNot(contains('new-embedding-key')));

      final restart = GoBiliAiRepository(
        _client(server),
        credentials: credentials,
      );
      final restored = await restart.initialize();
      const director = {'mode': 'shadow', 'strategy': 'agent_only'};
      expect(sentDirector, [director, director]);
      expect(restored.configuration.director.mode, BiliAiDirectorMode.shadow);
      expect(restored.configuration.director.strategy, 'agent_only');
    },
  );

  test('another endpoint never inherits the saved API key', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    final credentials = _MemoryCredentials(_storedConfig());
    final observed = Completer<String>();
    server.listen((request) async {
      final body = await _requestBody(request);
      observed.complete(body['apiKey'] as String);
      await _respond(request, const {
        'ok': true,
        'model': 'next-model',
        'latencyMs': 1,
      });
    });
    final repository = GoBiliAiRepository(
      _client(server),
      credentials: credentials,
    );
    await repository.testRole(
      BiliAiRole.chat,
      const BiliAiRoleDraft(
        baseUrl: 'https://other.example/v1',
        model: 'next-model',
      ),
    );
    expect(await observed.future, isEmpty);
    expect(await credentials.read(), _storedConfig());
  });

  test('connection test uses a draft key without persisting it', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    final credentials = _MemoryCredentials(_storedConfig());
    server.listen((request) async {
      final body = await _requestBody(request);
      expect(request.method, 'POST');
      expect(request.uri.path, '/api/v1/ai/config/test');
      expect(body, {
        'role': 'chat',
        'baseUrl': 'https://next.example/v1',
        'model': 'next-model',
        'apiKey': 'one-shot-key',
      });
      await _respond(request, const {
        'ok': true,
        'model': 'next-model',
        'latencyMs': 24,
      });
    });
    final repository = GoBiliAiRepository(
      _client(server),
      credentials: credentials,
    );

    final result = await repository.testRole(
      BiliAiRole.chat,
      const BiliAiRoleDraft(
        baseUrl: 'https://next.example/v1',
        model: 'next-model',
      ),
      apiKey: 'one-shot-key',
    );

    expect(result.model, 'next-model');
    expect(result.latencyMs, 24);
    expect(await credentials.read(), _storedConfig());
    expect(result.toString(), isNot(contains('one-shot-key')));
  });

  test(
    'semantic search returns only backend-registered candidate identity',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      server.listen((request) async {
        if (await _serveAiSetup(request)) return;
        expect(request.method, 'POST');
        expect(
          request.uri.path,
          '/api/v1/sources/bilibili/accounts/bilibili-42/semantic-search',
        );
        final body = await _requestBody(request);
        expect(body, {'query': '做模型向量搜索', 'limit': 10});
        await _respond(request, {
          'items': [
            {
              'rank': 1,
              'similarity': 0.91,
              'candidate': {
                'candidateId': 'bilibili:BV1AbCdEfGhJ',
                'platformItemId': 'BV1AbCdEfGhJ',
                'kind': 'video',
                'title': '可解释的向量召回',
                'url': 'https://www.bilibili.com/video/BV1AbCdEfGhJ',
                'description': '本地语义候选',
                'metadata': {'authorName': 'UP 主'},
              },
            },
          ],
          'nextCursor': null,
        });
      });
      final repository = GoBiliAiRepository(
        _client(server),
        credentials: _MemoryCredentials(),
      );

      final result = await repository.semanticSearch(
        account: _account(),
        query: '做模型向量搜索',
        limit: 10,
      );

      expect(result.items, hasLength(1));
      expect(result.items.single.candidateId, 'bilibili:BV1AbCdEfGhJ');
      expect(result.items.single.title, '可解释的向量召回');
      expect(
        result.items.single.url,
        'https://www.bilibili.com/video/BV1AbCdEfGhJ',
      );
      expect(result.items.single.similarity, 0.91);
      expect(result.items.single.rank, 1);
      expect(result.indexing, isNull);
    },
  );

  test(
    'semantic search reports indexing instead of returning partial results',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      server.listen((request) async {
        if (await _serveAiSetup(request)) return;
        expect(request.uri.path, endsWith('/semantic-search'));
        await _respond(request, const {
          'state': 'indexing',
          'jobId': 'index-42',
          'indexed': 7,
          'total': 10,
          'pending': 3,
        }, status: HttpStatus.accepted);
      });
      final repository = GoBiliAiRepository(
        _client(server),
        credentials: _MemoryCredentials(),
      );

      final result = await repository.semanticSearch(
        account: _account(),
        query: '向量',
      );

      expect(result.items, isEmpty);
      expect(result.indexing?.jobId, 'index-42');
      expect(result.indexing?.indexed, 7);
      expect(result.indexing?.pending, 3);
    },
  );

  test('chat stream decodes related cards and resumable text deltas', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    final observed = <String, Object?>{};
    server.listen((request) async {
      if (await _serveAiSetup(request)) return;
      expect(
        request.uri.path,
        '/api/v1/sources/bilibili/accounts/bilibili-42/chat/stream',
      );
      observed['lastEventId'] = request.headers.value('last-event-id');
      observed['request'] = await _requestBody(request);
      request.response.headers
        ..set('Cache-Control', 'no-store')
        ..set(
          HttpHeaders.contentTypeHeader,
          'text/event-stream; charset=utf-8',
        );
      request.response.write(
        'id: 1\nevent: start\ndata: {"conversationId":"conversation-1","requestId":"request-1"}\n\n',
      );
      request.response.write(
        'id: 2\nevent: related\ndata: {"items":[{"candidateId":"bilibili:BV1AbCdEfGhJ","title":"语义索引","url":"https://www.bilibili.com/video/BV1AbCdEfGhJ","similarity":0.92}]}\n\n',
      );
      request.response.write(
        'id: 3\nevent: delta\ndata: {"text":"可以先从标题与标签"}\n\n',
      );
      request.response.write(
        'id: 4\nevent: done\ndata: {"conversationId":"conversation-1","messageId":"assistant-1","requestId":"request-1","status":"complete"}\n\n',
      );
      await request.response.close();
    });
    final repository = GoBiliAiRepository(
      _client(server),
      credentials: _MemoryCredentials(),
    );

    final events = await repository
        .streamTurn(
          account: _account(),
          requestId: 'request-1',
          message: '用什么向量化？',
          conversationId: 'conversation-1',
          lastEventId: '0',
        )
        .toList();

    expect(observed['lastEventId'], '0');
    expect(observed['request'], {
      'requestId': 'request-1',
      'conversationId': 'conversation-1',
      'message': '用什么向量化？',
    });
    expect(events.map((event) => event.kind), [
      BiliAiChatStreamKind.start,
      BiliAiChatStreamKind.related,
      BiliAiChatStreamKind.delta,
      BiliAiChatStreamKind.done,
    ]);
    expect(events[1].relatedItems.single.candidateId, 'bilibili:BV1AbCdEfGhJ');
    expect(events[2].text, '可以先从标题与标签');
    expect(events.last.messageId, 'assistant-1');
  });

  test(
    'chat replay replaces an interrupted draft with the saved message',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      server.listen((request) async {
        if (await _serveAiSetup(request)) return;
        request.response.headers
          ..set('Cache-Control', 'no-store')
          ..set(HttpHeaders.contentTypeHeader, 'text/event-stream');
        request.response.add(
          utf8.encode(
            [
              'id: 8',
              'event: replay',
              'data: {"conversationId":"conversation-1","message":{"id":"assistant-1","role":"assistant","content":"完整答案","createdAtMs":123},"relatedItems":[]}',
              '',
              'id: 9',
              'event: done',
              'data: {"conversationId":"conversation-1","messageId":"assistant-1","requestId":"request-1","status":"complete"}',
              '',
            ].join('\n'),
          ),
        );
        await request.response.close();
      });
      final repository = GoBiliAiRepository(
        _client(server),
        credentials: _MemoryCredentials(),
      );

      final events = await repository
          .streamTurn(
            account: _account(),
            requestId: 'request-1',
            message: '继续',
            conversationId: 'conversation-1',
            lastEventId: '7',
          )
          .toList();

      final replay = events.first;
      expect(replay.kind, BiliAiChatStreamKind.replay);
      expect(replay.message?.content, '完整答案');
      expect(replay.message?.createdAtMs, 123);
      expect(events.last.kind, BiliAiChatStreamKind.done);
    },
  );

  test('chat history is scoped to the verified Bilibili account', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    final requests = <String>[];
    server.listen((request) async {
      if (await _serveAiSetup(request)) return;
      requests.add(
        '${request.method} ${request.uri.path}?${request.uri.query}',
      );
      if (request.uri.path.endsWith('/chat/conversations')) {
        await _respond(request, {
          'items': [
            {
              'conversationId': 'conversation-1',
              'createdAtMs': 1,
              'updatedAtMs': 2,
              'lastMessage': '回答',
            },
          ],
          'nextCursor': 'older',
        });
        return;
      }
      if (request.method == 'DELETE') {
        await _respond(request, const {'ok': true});
        return;
      }
      await _respond(request, {
        'items': [
          {
            'id': 'assistant-1',
            'role': 'assistant',
            'content': '建议看这条',
            'createdAtMs': 3,
            'relatedItems': [
              {
                'candidateId': 'bilibili:BV1AbCdEfGhJ',
                'title': '语义索引',
                'url': 'https://www.bilibili.com/video/BV1AbCdEfGhJ',
                'similarity': 0.9,
              },
            ],
          },
        ],
        'nextCursor': null,
      });
    });
    final repository = GoBiliAiRepository(
      _client(server),
      credentials: _MemoryCredentials(),
    );

    final conversations = await repository.conversations(account: _account());
    final messages = await repository.messages(
      account: _account(),
      conversationId: conversations.items.single.id,
    );
    await repository.deleteConversation(
      account: _account(),
      conversationId: conversations.items.single.id,
    );

    expect(conversations.items.single.lastMessage, '回答');
    expect(conversations.nextCursor, 'older');
    expect(messages.items.single.relatedItems.single.title, '语义索引');
    expect(requests, [
      'GET /api/v1/sources/bilibili/accounts/bilibili-42/chat/conversations?limit=20',
      'GET /api/v1/sources/bilibili/accounts/bilibili-42/chat/conversations/conversation-1?limit=40',
      'DELETE /api/v1/sources/bilibili/accounts/bilibili-42/chat/conversations/conversation-1?',
    ]);
  });

  test('cancel only uses the scoped per-request route', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    server.listen((request) async {
      if (await _serveAiSetup(request)) return;
      expect(request.method, 'POST');
      expect(
        request.uri.path,
        '/api/v1/sources/bilibili/accounts/bilibili-42/chat/cancel/request-1',
      );
      expect(await _requestBody(request), isEmpty);
      await _respond(request, const {'ok': true});
    });
    final repository = GoBiliAiRepository(
      _client(server),
      credentials: _MemoryCredentials(),
    );

    await repository.cancelTurn(account: _account(), requestId: 'request-1');
  });
}

GoBackendApiClient _client(HttpServer server) => GoBackendApiClient(
  baseUri: Uri.parse('http://127.0.0.1:${server.port}'),
  bearerToken: 'local-client-token',
);

BiliSailAccount _account() => BiliSailAccount.fromVerifiedMid('42');

String _storedConfig() => jsonEncode({
  'version': 1,
  'chat': {
    'baseUrl': 'https://chat.example/v1',
    'model': 'chat-model',
    'apiKey': 'chat-secret-for-test',
  },
  'embedding': {
    'baseUrl': 'http://127.0.0.1:11434/v1',
    'model': 'bge-m3',
    'apiKey': 'embedding-secret-for-test',
    'dimensions': 1024,
  },
});

Map<String, Object?> _configData() => const {
  'chat': {
    'configured': true,
    'baseUrl': 'https://chat.example/v1',
    'model': 'chat-model',
    'keyConfigured': true,
  },
  'embedding': {
    'configured': true,
    'baseUrl': 'http://127.0.0.1:11434/v1',
    'model': 'bge-m3',
    'keyConfigured': true,
    'dimensions': 1024,
  },
};

Map<String, Object?> _statusData() => const {
  'chat': {'configured': true, 'model': 'chat-model'},
  'embedding': {'configured': true, 'model': 'bge-m3'},
};

Future<void> _respond(
  HttpRequest request,
  Map<String, Object?> data, {
  int status = HttpStatus.ok,
}) async {
  request.response.statusCode = status;
  request.response.headers.set('Cache-Control', 'no-store');
  request.response.headers.contentType = ContentType.json;
  request.response.write(jsonEncode({'apiVersion': 'v1', 'data': data}));
  await request.response.close();
}

Future<Map> _requestBody(HttpRequest request) async {
  final raw = await utf8.decoder.bind(request).join();
  if (raw.isEmpty) return const <Object?, Object?>{};
  return jsonDecode(raw) as Map;
}

Future<bool> _serveAiSetup(HttpRequest request) async {
  if (request.uri.path == '/api/v1/ai/config' && request.method == 'PUT') {
    await _requestBody(request);
    await _respond(request, _configData());
    return true;
  }
  if (request.uri.path == '/api/v1/ai/config' && request.method == 'GET') {
    await _respond(request, _configData());
    return true;
  }
  if (request.uri.path == '/api/v1/ai/status' && request.method == 'GET') {
    await _respond(request, _statusData());
    return true;
  }
  return false;
}

final class _MemoryCredentials implements CredentialStore {
  _MemoryCredentials([this.value]);

  String? value;

  @override
  Future<String?> read() async => value;

  @override
  Future<void> write(String value) async => this.value = value;

  @override
  Future<void> delete() async => value = null;
}
