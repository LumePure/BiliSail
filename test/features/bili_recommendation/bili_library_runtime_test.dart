import 'dart:io';

import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/core/platform/go_backend_process.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/features/bili_recommendation/data/go_bili_recommendation_repository.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_recommendation.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final executable = Platform.environment['BILISAIL_BACKEND_EXECUTABLE'];
  test(
    'Dart content library saves, removes and restores through a real Go process',
    () async {
      final directory = await Directory.systemTemp.createTemp(
        'bilisail-library-',
      );
      addTearDown(() => directory.delete(recursive: true));
      final credentials = _MemoryCredentials();
      Future<GoBackendProcess> start() async {
        final process = await GoBackendProcess.start(
          executablePath: executable,
          credentials: credentials,
          databaseDirectory: directory,
        );
        addTearDown(process.close);
        expect(process.status.isReady, isTrue, reason: process.status.message);
        return process;
      }

      final account = BiliSailAccount.fromVerifiedMid('42');
      final cancellation = RequestCancellation();
      final process = await start();
      final client = process.apiClient!;
      final library = GoBiliRecommendationRepository(client);
      await library.ensureAccount(account: account, cancellation: cancellation);
      const bvid = 'BV1xx411c7mD';
      const candidate = 'bilibili:$bvid';
      await client.request(
        'POST',
        '/api/v1/sources/bilibili/accounts/bilibili-42/candidates:batch',
        body: {
          'idempotencyKey': 'dart-library-sample',
          'items': [
            {
              'platformItemId': bvid,
              'kind': 'video',
              'title': 'Saved video',
              'url': 'https://www.bilibili.com/video/$bvid',
            },
          ],
        },
      );
      Future<BiliLibraryPage> change(
        GoBiliRecommendationRepository repo, {
        required bool remove,
        required BiliLibrarySection list,
      }) async {
        await repo.changeSaved(
          account: account,
          collection: BiliLibrarySection.watchLater,
          candidateId: candidate,
          remove: remove,
          cancellation: cancellation,
        );
        return repo.loadLibrary(
          account: account,
          section: list,
          cancellation: cancellation,
        );
      }

      await change(library, remove: false, list: BiliLibrarySection.watchLater);
      final removed = await change(
        library,
        remove: true,
        list: BiliLibrarySection.removed,
      );
      expect(removed.items.single.content.video?.id.value, bvid);
      await process.close();

      final restarted = await start();
      final restored = await change(
        GoBiliRecommendationRepository(restarted.apiClient!),
        remove: false,
        list: BiliLibrarySection.watchLater,
      );
      expect(restored.items.single.content.title, 'Saved video');
    },
    skip: executable == null
        ? 'set BILISAIL_BACKEND_EXECUTABLE to the built Go service'
        : false,
  );
}

final class _MemoryCredentials implements CredentialStore {
  String? _value;

  @override
  Future<String?> read() async => _value;

  @override
  Future<void> write(String value) async => _value = value;

  @override
  Future<void> delete() async => _value = null;
}
