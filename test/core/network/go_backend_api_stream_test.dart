import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:bilisail/core/network/go_backend_api_client.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test(
    'SSE requests stay on loopback and preserve event IDs across chunking',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      const bearer = 'local-backend-token-not-for-events';
      final requestSeen =
          Completer<
            ({
              String method,
              String path,
              String? authorization,
              String? accept,
              String? lastEventId,
              String body,
            })
          >();
      final releaseNextEvent = Completer<void>();
      server.listen((request) async {
        final requestBody = await utf8.decoder.bind(request).join();
        requestSeen.complete((
          method: request.method,
          path: request.uri.path,
          authorization: request.headers.value(HttpHeaders.authorizationHeader),
          accept: request.headers.value(HttpHeaders.acceptHeader),
          lastEventId: request.headers.value('Last-Event-ID'),
          body: requestBody,
        ));
        request.response.headers.contentType = ContentType(
          'text',
          'event-stream',
        );
        request.response.bufferOutput = false;
        request.response.write(
          'id: 17\nevent: start\ndata: {"conversationId":"local-chat"}\n\n',
        );
        await request.response.flush();
        await releaseNextEvent.future;
        final bytes = utf8.encode(
          'id: 18\nevent: delta\ndata: {"text":"hello"}\n\n',
        );
        for (final byte in bytes) {
          request.response.add([byte]);
        }
        await request.response.close();
      });

      final client = GoBackendApiClient(
        baseUri: Uri.parse('http://127.0.0.1:${server.port}'),
        bearerToken: bearer,
      );
      addTearDown(client.close);
      addTearDown(() {
        if (!releaseNextEvent.isCompleted) releaseNextEvent.complete();
      });

      final stream = StreamIterator(
        client.openEventStream(
          'POST',
          '/api/v1/sources/bilibili/accounts/42/chat/stream',
          body: const {'requestId': 'request-1', 'message': 'hello'},
          lastEventId: '16',
        ),
      );
      addTearDown(stream.cancel);
      expect(
        await stream.moveNext().timeout(const Duration(seconds: 3)),
        isTrue,
      );
      final start = stream.current;
      expect((start.id, start.event), ('17', 'start'));
      expect(start.data['conversationId'], 'local-chat');
      releaseNextEvent.complete();
      expect(
        await stream.moveNext().timeout(const Duration(seconds: 3)),
        isTrue,
      );
      final delta = stream.current;
      expect((delta.id, delta.event), ('18', 'delta'));
      expect(delta.data['text'], 'hello');
      expect(
        await stream.moveNext().timeout(const Duration(seconds: 3)),
        isFalse,
      );

      final request = await requestSeen.future;
      expect(request.method, 'POST');
      expect(request.path, '/api/v1/sources/bilibili/accounts/42/chat/stream');
      expect(request.authorization, 'Bearer $bearer');
      expect(request.accept, 'text/event-stream');
      expect(request.lastEventId, '16');
      expect(jsonDecode(request.body), {
        'requestId': 'request-1',
        'message': 'hello',
      });
    },
  );

  test(
    'stream cancellation aborts the local request with a safe error',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      final started = Completer<void>();
      final hold = Completer<void>();
      addTearDown(() {
        if (!hold.isCompleted) hold.complete();
      });
      server.listen((request) async {
        await utf8.decoder.bind(request).join();
        request.response.headers.contentType = ContentType(
          'text',
          'event-stream',
        );
        request.response.bufferOutput = false;
        request.response.write(
          'id: 1\nevent: start\ndata: {"requestId":"r1"}\n\n',
        );
        await request.response.flush();
        started.complete();
        await hold.future;
      });
      final client = GoBackendApiClient(
        baseUri: Uri.parse('http://127.0.0.1:${server.port}'),
        bearerToken: 'private-backend-token',
      );
      addTearDown(client.close);
      final cancellation = RequestCancellation();
      final failure = Completer<Object>();
      final done = Completer<void>();
      final subscription = client
          .openEventStream(
            'POST',
            '/api/v1/sources/bilibili/accounts/42/chat/stream',
            body: const {'requestId': 'r1', 'message': 'question'},
            cancellation: cancellation,
          )
          .listen((_) {}, onError: failure.complete, onDone: done.complete);

      await started.future.timeout(const Duration(seconds: 3));
      cancellation.cancel();
      await expectLater(
        failure.future.timeout(const Duration(seconds: 3)),
        completion(isA<GoBackendCancelled>()),
      );
      await done.future.timeout(const Duration(seconds: 3));
      hold.complete();
      await subscription.cancel();

      expect(failure.isCompleted, isTrue);
    },
  );

  test('an interrupted stream keeps the last usable event and reports a retryable error', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    const event = 'id: 2\nevent: delta\ndata: {"text":"first part"}\n\n';
    final sent = Completer<void>();
    server.listen((request) async {
      final socket = await request.response.detachSocket(writeHeaders: false);
      socket.write(
        'HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n'
        'Content-Length: ${event.length + 500}\r\nConnection: close\r\n\r\n$event',
      );
      await socket.flush();
      await sent.future;
      await socket.close();
    });
    final client = GoBackendApiClient(
      baseUri: Uri.parse('http://127.0.0.1:${server.port}'),
      bearerToken: 'private-backend-token',
    );
    addTearDown(client.close);
    addTearDown(() {
      if (!sent.isCompleted) sent.complete();
    });
    final stream = StreamIterator(
      client.openEventStream(
        'POST',
        '/api/v1/sources/bilibili/accounts/42/chat/stream',
      ),
    );
    addTearDown(stream.cancel);
    expect(await stream.moveNext(), isTrue);
    expect(stream.current.id, '2');
    sent.complete();
    await expectLater(
      stream.moveNext(),
      throwsA(
        isA<GoBackendApiException>().having(
          (error) => error.code,
          'code',
          'stream_disconnected',
        ),
      ),
    );
  });

  test(
    'malformed SSE data is delivered to the subscriber as a typed error',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => server.close(force: true));
      server.listen((request) async {
        final response = request.response;
        response.headers.contentType = ContentType('text', 'event-stream');
        response.write('id: 1\nevent: delta\ndata: {malformed}\n\n');
        await response.close();
      });
      final client = GoBackendApiClient(
        baseUri: Uri.parse('http://127.0.0.1:${server.port}'),
        bearerToken: 'private-backend-token',
      );
      addTearDown(client.close);
      await expectLater(
        client
            .openEventStream(
              'POST',
              '/api/v1/sources/bilibili/accounts/42/chat/stream',
            )
            .toList(),
        throwsA(
          isA<GoBackendApiException>().having(
            (error) => error.code,
            'code',
            'invalid_response',
          ),
        ),
      );
    },
  );

  test('stream error envelopes do not expose response details', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    server.listen((request) async {
      request.response.statusCode = HttpStatus.badGateway;
      request.response.headers.contentType = ContentType.json;
      request.response.write(
        jsonEncode({
          'apiVersion': 'v1',
          'error': {
            'code': 'ai_provider_failed',
            'message': '模型服务暂时不可用',
            'details': 'must-not-be-rendered',
          },
        }),
      );
      await request.response.close();
    });
    final client = GoBackendApiClient(
      baseUri: Uri.parse('http://127.0.0.1:${server.port}'),
      bearerToken: 'private-backend-token',
    );
    addTearDown(client.close);

    await expectLater(
      client
          .openEventStream(
            'POST',
            '/api/v1/sources/bilibili/accounts/42/chat/stream',
          )
          .toList(),
      throwsA(
        isA<GoBackendApiException>()
            .having((error) => error.statusCode, 'status', 502)
            .having((error) => error.code, 'code', 'ai_provider_failed')
            .having((error) => error.message, 'message', '模型服务暂时不可用')
            .having(
              (error) => error.toString(),
              'redacted error',
              isNot(contains('must-not-be-rendered')),
            ),
      ),
    );
  });
}
