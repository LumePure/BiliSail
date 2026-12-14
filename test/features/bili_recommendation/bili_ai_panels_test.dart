import 'dart:async';

import 'package:bilisail/app/theme.dart';
import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/domain/bili_ai_settings.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/features/bili_recommendation/domain/bili_ai.dart';
import 'package:bilisail/features/bili_recommendation/presentation/bili_ai_chat_panel.dart';
import 'package:bilisail/features/bili_recommendation/presentation/bili_semantic_search_panel.dart';
import 'package:bilisail/features/settings/application/bili_ai_settings_controller.dart';
import 'package:bilisail/features/settings/presentation/bili_ai_settings_section.dart';
import 'package:bilisail/shared/ui/app_notice.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

void main() {
  final account = BiliSailAccount.fromVerifiedMid('42');

  testWidgets('model settings opt into director reranking and save it', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(440, 760));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final settings = _AiSettings();
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          biliAiConfigurationRepositoryProvider.overrideWithValue(settings),
        ],
        child: MaterialApp(
          theme: BiliTheme.light(),
          builder: AppNoticeHost.builder,
          home: const Scaffold(
            body: SingleChildScrollView(
              padding: EdgeInsets.all(16),
              child: BiliAiSettingsSection(),
            ),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    final mode = find.byType(DropdownButtonFormField<BiliAiDirectorMode>);
    await tester.ensureVisible(mode);
    await tester.pumpAndSettle();
    expect(find.text('关闭').hitTestable(), findsOneWidget);
    await tester.tap(mode);
    await tester.pumpAndSettle();
    await tester.tap(find.text('应用重排').hitTestable());
    await tester.pumpAndSettle();
    final save = find.text('保存 AI 设置');
    await tester.ensureVisible(save);
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(settings.saved?.mode, BiliAiDirectorMode.enforce);
    expect(settings.saved?.strategy, 'agent_only');
    expect(find.text('已保存 AI 模型设置'), findsOneWidget);
    await tester.pump(const Duration(seconds: 2));
  });

  testWidgets('search waits for the index and repeats the original query', (
    tester,
  ) async {
    final repo = _Search();
    await tester.pumpWidget(
      ProviderScope(
        child: MaterialApp(
          home: Scaffold(
            body: BiliSemanticSearchPanel(
              account: account,
              prepare: (_) async {},
              repository: repo,
            ),
          ),
        ),
      ),
    );
    await tester.enterText(find.byType(TextField), '桌面剪辑入门');
    await tester.tap(find.text('按语义查找'));
    await tester.pump();
    expect(find.text('内容向量 1 / 2'), findsOneWidget);
    expect(find.text('剪辑工作流'), findsNothing);
    await tester.pump(const Duration(seconds: 2));
    await tester.pumpAndSettle();
    expect(repo.queries, ['桌面剪辑入门', '桌面剪辑入门']);
    expect(find.text('剪辑工作流'), findsOneWidget);
  });

  testWidgets('native chat displays streamed text and completes the turn', (
    tester,
  ) async {
    final repo = _Chat();
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: BiliAiChatPanel(
            account: account,
            prepare: (_) async {},
            repository: repo,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField), '想看桌面剪辑');
    await tester.tap(find.text('发送'));
    await tester.pump();
    repo.events.add(
      BiliAiChatStreamUpdate(
        kind: BiliAiChatStreamKind.start,
        eventId: '1',
        conversationId: 'one',
      ),
    );
    repo.events.add(
      BiliAiChatStreamUpdate(
        kind: BiliAiChatStreamKind.delta,
        eventId: '2',
        text: '先试试看这条。',
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('先试试看这条。'), findsOneWidget);
    expect(find.text('停止生成'), findsOneWidget);
    repo.events.add(
      BiliAiChatStreamUpdate(
        kind: BiliAiChatStreamKind.done,
        eventId: '3',
        conversationId: 'one',
        messageId: 'msg',
      ),
    );
    unawaited(repo.events.close());
    await tester.pumpAndSettle();
    expect(find.text('先试试看这条。'), findsOneWidget);
    expect(find.text('想看桌面剪辑'), findsOneWidget);
    expect(find.text('停止生成'), findsNothing);
  });
}

class _AiSettings implements BiliAiConfigurationRepository {
  BiliAiDirectorConfiguration? saved;

  @override
  Future<BiliAiSettingsSnapshot> initialize() => refresh();

  @override
  Future<BiliAiSettingsSnapshot> refresh() async => BiliAiSettingsSnapshot(
    configuration: BiliAiConfiguration(
      chat: const BiliAiRoleConfiguration(
        configured: true,
        baseUrl: 'http://localhost:11434/v1',
        model: 'qwen2.5:7b',
        keyConfigured: false,
      ),
      embedding: const BiliAiRoleConfiguration(
        configured: false,
        baseUrl: '',
        model: '',
        keyConfigured: false,
      ),
      director: saved ?? const BiliAiDirectorConfiguration(),
    ),
    status: const BiliAiStatus(
      chat: BiliAiRoleStatus(configured: true, model: 'qwen2.5:7b'),
      embedding: BiliAiRoleStatus(configured: false, model: ''),
    ),
  );

  @override
  Future<BiliAiSettingsSnapshot> saveConfiguration(
    BiliAiConfigurationDraft draft,
  ) {
    saved = draft.director;
    return refresh();
  }

  @override
  Future<BiliAiConnectionTestResult> testRole(
    BiliAiRole role,
    BiliAiRoleDraft draft, {
    String? apiKey,
  }) => throw UnimplementedError();
}

class _Search implements BiliSemanticSearchRepository {
  final List<String> queries = [];

  BiliAiEmbeddingIndexStatus _status(bool ready) => BiliAiEmbeddingIndexStatus(
    jobId: 'job',
    state: ready ? 'completed' : 'running',
    indexed: ready ? 2 : 1,
    total: 2,
    pending: ready ? 0 : 1,
    processed: ready ? 2 : 1,
    failed: 0,
    startedAtMs: 1,
    updatedAtMs: 2,
    model: 'local-embed',
  );

  @override
  Future<BiliSemanticSearchResponse> semanticSearch({
    required BiliSailAccount account,
    required String query,
    int limit = 20,
    RequestCancellation? cancellation,
  }) async {
    queries.add(query);
    return queries.length == 1
        ? BiliSemanticSearchResponse(indexing: _status(false))
        : BiliSemanticSearchResponse(
            items: [
              BiliSemanticCandidate(
                candidateId: 'bilibili:BV1xx411c7mD',
                platformItemId: 'BV1xx411c7mD',
                kind: 'video',
                title: '剪辑工作流',
                url: 'https://www.bilibili.com/video/BV1xx411c7mD',
                rank: 1,
                similarity: 0.85,
                metadata: const {},
              ),
            ],
          );
  }

  @override
  Future<BiliAiEmbeddingIndexStatus> startReindex({
    required BiliSailAccount account,
    RequestCancellation? cancellation,
  }) async => _status(false);

  @override
  Future<BiliAiEmbeddingIndexStatus> readReindexStatus({
    required BiliSailAccount account,
    RequestCancellation? cancellation,
  }) async => _status(true);
}

class _Chat implements BiliAiChatRepository {
  final events = StreamController<BiliAiChatStreamUpdate>();

  @override
  Future<BiliAiChatHistoryPage<BiliAiChatConversation>> conversations({
    required BiliSailAccount account,
    String? before,
    int limit = 20,
    RequestCancellation? cancellation,
  }) async => BiliAiChatHistoryPage([], null);

  @override
  Stream<BiliAiChatStreamUpdate> streamTurn({
    required BiliSailAccount account,
    required String requestId,
    required String message,
    String? conversationId,
    String? lastEventId,
    RequestCancellation? cancellation,
  }) => events.stream;

  @override
  Future<BiliAiChatHistoryPage<BiliAiChatMessage>> messages({
    required BiliSailAccount account,
    required String conversationId,
    String? before,
    int limit = 40,
    RequestCancellation? cancellation,
  }) async => BiliAiChatHistoryPage([], null);

  @override
  Future<void> cancelTurn({
    required BiliSailAccount account,
    required String requestId,
    RequestCancellation? cancellation,
  }) async {}

  @override
  Future<void> deleteConversation({
    required BiliSailAccount account,
    required String conversationId,
    RequestCancellation? cancellation,
  }) async {}
}
