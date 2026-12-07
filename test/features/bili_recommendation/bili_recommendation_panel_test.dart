import 'dart:io';

import 'package:bilisail/core/platform/go_backend_process.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:bilisail/features/bili_recommendation/application/bili_recommendation_controller.dart';
import 'package:bilisail/features/bili_recommendation/data/bili_extension_pairing_store.dart';
import 'package:bilisail/features/bili_recommendation/presentation/bili_recommendation_panel.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets(
    'a signed-in view explains the missing local service instead of showing empty recommendations',
    (tester) async {
      final backend = await GoBackendProcess.start(
        executablePath: '',
        credentials: _MemoryCredentials(),
        databaseDirectory: Directory('unused'),
      );
      expect(backend.status.message, contains('BILISAIL_BACKEND_EXECUTABLE'));
      addTearDown(backend.close);

      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            goBackendProcessProvider.overrideWithValue(backend),
            verifiedBiliMidProvider.overrideWithValue('42'),
            biliExtensionPairingStoreProvider.overrideWithValue(
              BiliExtensionPairingStore(_MemoryCredentials()),
            ),
          ],
          child: const MaterialApp(
            home: Scaffold(body: BiliRecommendationPanel(isSignedIn: true)),
          ),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 250));

      expect(find.text('本机推荐服务尚未启动'), findsOneWidget);
      expect(
        find.textContaining('BILISAIL_BACKEND_EXECUTABLE'),
        findsOneWidget,
      );
      expect(find.text('这里暂时没有视频'), findsNothing);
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
