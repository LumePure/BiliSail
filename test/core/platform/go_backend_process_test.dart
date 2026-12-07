import 'dart:io';

import 'package:bilisail/core/platform/go_backend_process.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test(
    'an unconfigured Go executable stays blocked without creating a credential',
    () async {
      final credentials = _MemoryCredentials();
      final root = await Directory.systemTemp.createTemp('bilisail-backend-');
      final databaseDirectory = Directory(
        '${root.path}${Platform.pathSeparator}runtime',
      );
      addTearDown(() => root.delete(recursive: true));

      final backend = await GoBackendProcess.start(
        executablePath: '',
        credentials: credentials,
        databaseDirectory: databaseDirectory,
      );
      addTearDown(backend.close);

      expect(
        backend.status.reason,
        GoBackendBlockReason.executableNotConfigured,
      );
      expect(backend.status.isReady, isFalse);
      expect(credentials.value, isNull);
      expect(await databaseDirectory.exists(), isFalse);
    },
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
