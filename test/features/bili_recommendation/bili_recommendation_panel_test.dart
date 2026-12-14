import 'dart:io';

import 'package:bilisail/core/platform/go_backend_process.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:bilisail/features/bili_recommendation/application/bili_recommendation_controller.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_recommendation.dart';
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

  testWidgets('recommendations display the complete user-facing expression', (
    tester,
  ) async {
    final backend = await GoBackendProcess.start(
      executablePath: '',
      credentials: _MemoryCredentials(),
      databaseDirectory: Directory('unused'),
    );
    addTearDown(backend.close);
    const expression = '标题把木工接头和受力放在一起。你关心结构怎么成立，可以从这个具体切口继续看，不需要先补完整的木工课程。';
    final page = BiliRecommendationPage(
      runId: 'ready-run',
      items: [
        BiliRecommendationItem(
          rank: 1,
          candidateId: 'bilibili:article-1',
          platformItemId: 'article-1',
          kind: 'article',
          title: '木工接头的受力',
          url: 'https://www.bilibili.com/read/cv1',
          metadata: const {},
          reasonCodes: const ['fresh'],
          feedback: '',
          expression: expression,
          topicLabel: '木工里的结构',
        ),
      ],
    );
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          goBackendProcessProvider.overrideWithValue(backend),
          goBackendProcessStatusProvider.overrideWith(
            (_) => Stream.value(const GoBackendProcessStatus.ready()),
          ),
          verifiedBiliMidProvider.overrideWithValue('42'),
          biliRecommendationControllerProvider.overrideWithBuild(
            (_, _) => BiliRecommendationState(
              accountId: 'bilibili-42',
              page: page,
              reportedRanks: const {1},
            ),
          ),
        ],
        child: const MaterialApp(
          home: Scaffold(body: BiliRecommendationPanel(isSignedIn: true)),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text(expression), findsOneWidget);
    expect(tester.widget<Text>(find.text(expression)).maxLines, isNull);
    expect(find.text('新内容'), findsNothing);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump(const Duration(seconds: 1));
  });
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
