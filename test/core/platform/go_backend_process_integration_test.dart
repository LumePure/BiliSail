import 'dart:io';

import 'package:bilisail/core/platform/go_backend_process.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final executablePath = Platform.environment['BILISAIL_BACKEND_EXECUTABLE'];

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
