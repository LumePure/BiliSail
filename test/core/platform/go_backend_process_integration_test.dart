import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:bilisail/core/platform/extension_pairing_config.dart';
import 'package:bilisail/core/platform/go_backend_process.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:crypto/crypto.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final executablePath = Platform.environment['BILISAIL_BACKEND_EXECUTABLE'];

  test(
    'bundled extension connects at the same port after desktop restart',
    () async {
      final root = await Directory.systemTemp.createTemp(
        'bilisail-managed-pair-',
      );
      addTearDown(() => root.delete(recursive: true));
      final store = _MemoryCredentials();
      final browser = HttpClient();
      addTearDown(() => browser.close(force: true));
      const keyId = '0123456789ab';
      const secret = 'managed-device-fixture';
      final record = '$keyId:${sha256.convert(utf8.encode(secret))}';
      Future<GoBackendProcess> start() => GoBackendProcess.start(
        executablePath: executablePath,
        credentials: store,
        databaseDirectory: root,
        manageBundledExtension: true,
      );
      Future<(int, Map<String, Object?>)> post(
        Uri address,
        String path,
        Map<String, Object?> data, {
        String origin = ExtensionPairingConfig.bundledOrigin,
      }) async {
        final request = await browser.postUrl(address.replace(path: path));
        request.headers.set('Origin', origin);
        request.headers.contentType = ContentType.json;
        request.write(jsonEncode(data));
        final response = await request.close();
        final body = await utf8.decoder.bind(response).join();
        return (
          response.statusCode,
          (jsonDecode(body) as Map).cast<String, Object?>(),
        );
      }

      const proposalPath = '/api/local-extension/pairing';
      const tokenPath = '/api/auth/extension-token';
      final proposalData = {'mid': '42', 'deviceRecord': record};
      final key = {'key': 'obc_ext_$keyId.$secret'};
      final desktop = await start();
      addTearDown(desktop.close);
      expect(desktop.status.isReady, isTrue, reason: desktop.status.diagnostic);
      final address = desktop.address!;
      expect(address.port, GoBackendProcess.localExtensionPort);
      expect(await desktop.readExtensionProposal(), isNull);
      expect(
        (await post(
          address,
          proposalPath,
          proposalData,
          origin: 'https://example.com',
        )).$1,
        HttpStatus.forbidden,
      );
      expect(
        (await post(address, proposalPath, proposalData)).$1,
        HttpStatus.accepted,
      );
      expect((await post(address, tokenPath, key)).$1, HttpStatus.forbidden);
      final pairing = (await desktop.readExtensionProposal())!;
      expect(pairing.platformAccountId, '42');
      expect(pairing.deviceRecord, record);

      Future<String> activate(GoBackendProcess process) async {
        await process.configureBundledExtension(
          pairing,
          cancellation: RequestCancellation(),
        );
        await process.activateExtension(
          pairing,
          managed: true,
          isCurrent: () => true,
        );
        for (var attempts = 0; attempts < 20; attempts++) {
          final (status, body) = await post(
            address,
            proposalPath,
            proposalData,
          );
          if (status == HttpStatus.ok &&
              (body['data'] as Map)['approved'] == true) {
            final (exchangeStatus, payload) = await post(
              address,
              tokenPath,
              key,
            );
            expect(exchangeStatus, HttpStatus.ok);
            return payload['token']! as String;
          }
          await Future<void>.delayed(const Duration(milliseconds: 20));
        }
        fail('The extension did not become active after desktop approval');
      }

      final token = await activate(desktop);
      await desktop.close();
      final restarted = await start();
      addTearDown(restarted.close);
      expect(restarted.address, address);
      expect(await activate(restarted), isNot(token));
    },
    skip: executablePath == null
        ? 'set BILISAIL_BACKEND_EXECUTABLE to the built Go service'
        : false,
  );

  test(
    'managed Go service proves its authenticated loopback routes and shuts down',
    () async {
      final root = await Directory.systemTemp.createTemp(
        'bilisail-backend-live-',
      );
      addTearDown(() => root.delete(recursive: true));
      final credentials = _MemoryCredentials();
      final backend = await GoBackendProcess.start(
        executablePath: executablePath,
        credentials: credentials,
        databaseDirectory: Directory(
          '${root.path}${Platform.pathSeparator}runtime',
        ),
      );
      addTearDown(backend.close);

      expect(
        backend.status.isReady,
        isTrue,
        reason:
            '${backend.status.reason}: ${backend.status.message} (${backend.status.diagnostic})',
      );
      expect(credentials.value, isNotNull);
      final client = backend.apiClient;
      expect(client, isNotNull);
      final features = await client!.request(
        'GET',
        '/api/v1/recommendation-features',
      );
      expect(features, isNotEmpty);
      final sources = await client.request('GET', '/api/v1/sources');
      final sourceItems = sources['sources'] as List<Object?>;
      expect(
        sourceItems.any(
          (item) =>
              item is Map<String, Object?> && item['sourceId'] == 'bilibili',
        ),
        isTrue,
      );

      await backend.close();
      expect(backend.status.state, GoBackendProcessState.stopped);
    },
    skip: executablePath == null
        ? 'set BILISAIL_BACKEND_EXECUTABLE to the built Go service'
        : false,
  );

  test(
    'paired browser login uses an explicit one-shot process window',
    () async {
      const origin = 'chrome-extension://abcdefghijklmnopabcdefghijklmnop';
      const keyID = '0123456789ab';
      const secret = 'browser-import-test-fixture';
      final digest = sha256.convert(utf8.encode(secret));
      final root = await Directory.systemTemp.createTemp(
        'bilisail-cookie-import-',
      );
      addTearDown(() => root.delete(recursive: true));
      final backend = await GoBackendProcess.start(
        executablePath: executablePath,
        credentials: _MemoryCredentials(),
        databaseDirectory: root,
        extensionPairing: ExtensionPairingConfig(
          deviceRecord: '$keyID:$digest',
          origin: origin,
          sourceId: 'bilibili',
          accountId: 'bilibili-42',
          platformAccountId: '42',
        ),
      );
      addTearDown(backend.close);
      expect(backend.status.isReady, isTrue, reason: backend.status.diagnostic);
      final address = backend.address!;
      final http = HttpClient();
      addTearDown(() => http.close(force: true));

      Future<(int, String)> request(
        String method,
        String route, {
        String? token,
        String? approval,
        Map<String, Object?>? body,
      }) async {
        final req = await http.openUrl(method, address.replace(path: route));
        req.headers.set('Origin', origin);
        req.headers.set('X-Bili-Account-MID', '42');
        req.headers.set('X-Bili-Session-Epoch', '1');
        if (token != null) req.headers.set('Authorization', 'Bearer $token');
        if (approval != null) {
          req.headers.set('X-Bili-Cookie-Request-ID', approval);
        }
        if (body != null) {
          req.headers.contentType = ContentType.json;
          req.write(jsonEncode(body));
        }
        final response = await req.close();
        return (response.statusCode, await utf8.decodeStream(response));
      }

      Future<(int, String)> exchange() => request(
        'POST',
        '/api/auth/extension-token',
        body: {'key': 'obc_ext_$keyID.$secret'},
      );
      expect((await exchange()).$1, HttpStatus.forbidden);
      List<int>? handedOff;
      const fixtureCookie = 'SESSDATA=fixture-value; DedeUserID=42';
      final pending = backend.importBrowserCookie(
        cancellation: RequestCancellation(),
        accept: (bytes) async {
          expect(utf8.decode(bytes), fixtureCookie);
          handedOff = bytes;
        },
      );
      var exchangeResult = await exchange();
      for (
        var i = 0;
        i < 20 && exchangeResult.$1 == HttpStatus.forbidden;
        i++
      ) {
        await Future<void>.delayed(const Duration(milliseconds: 20));
        exchangeResult = await exchange();
      }
      expect(exchangeResult.$1, HttpStatus.ok);
      final token = (jsonDecode(exchangeResult.$2) as Map)['token'] as String;
      expect(
        (await request('GET', '/api/sources/bili/next-task', token: token)).$1,
        HttpStatus.forbidden,
      );
      expect(
        (await request('POST', '/api/bilibili/session', token: token)).$1,
        HttpStatus.noContent,
      );
      final stream = await WebSocket.connect(
        address
            .replace(
              scheme: 'ws',
              path: '/api/runtime-stream',
              queryParameters: {
                'client': 'background',
                'mid': '42',
                'epoch': '1',
                'token': token,
              },
            )
            .toString(),
        headers: {'Origin': origin},
      );
      addTearDown(stream.close);
      final messages = StreamIterator<Object?>(stream);
      addTearDown(messages.cancel);
      expect(
        await messages.moveNext().timeout(const Duration(seconds: 5)),
        isTrue,
      );
      final event = jsonDecode(messages.current as String) as Map;
      expect(event['type'], 'bilibili_cookie_sync_requested');
      final approval = event['request_id'] as String;
      expect(
        (await request(
          'GET',
          '/api/bilibili/cookie',
          token: token,
          approval: approval,
        )).$1,
        HttpStatus.noContent,
      );
      final result = await request(
        'POST',
        '/api/bilibili/cookie',
        token: token,
        approval: approval,
        body: {'cookie': fixtureCookie},
      );
      expect(result.$1, HttpStatus.ok);
      expect((jsonDecode(result.$2) as Map)['authenticated'], isTrue);
      await pending;
      expect(handedOff, everyElement(0));
      expect((await exchange()).$1, HttpStatus.forbidden);
    },
    skip: executablePath == null
        ? 'set BILISAIL_BACKEND_EXECUTABLE to the built Go service'
        : false,
  );
}

final class _MemoryCredentials implements CredentialStore {
  String? value;

  @override
  Future<String?> read() async => value;

  @override
  Future<void> write(String value) async => this.value = value;

  @override
  Future<void> delete() async => value = null;
}
