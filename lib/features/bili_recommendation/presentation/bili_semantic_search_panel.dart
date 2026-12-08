import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../domain/request_cancellation.dart';
import '../../../shared/ui/workspace_link.dart';
import '../domain/bili_ai.dart';
import '../domain/bili_recommendation.dart';
import 'bili_recommendation_library.dart';

typedef PrepareAiAccount = Future<void> Function(
  RequestCancellation cancellation,
);

String aiActionError(Object error) => switch (error) {
  GoBackendApiException(code: 'embedding_index_not_ready') =>
    '内容向量还在生成。可以到「语义搜索」看进度，完成后再试。',
  GoBackendApiException(code: 'ai_provider_timeout' || 'timeout') =>
    '模型响应超时，请稍后重试。',
  GoBackendApiException(code: 'ai_provider_failed') => '模型服务未完成请求。请到设置页测试连接。',
  GoBackendApiException(
    code: 'ai_not_configured' || 'embedding_not_configured',
  ) =>
    '请先在设置中配置并测试所需模型。',
  GoBackendApiException(:final message) => message,
  _ => '本机 AI 服务暂时无法完成这个操作，请重试。',
};

void openAiResult(BuildContext context, String url) {
  final uri = Uri.tryParse(url);
  if (uri == null || uri.scheme != 'https' || uri.userInfo.isNotEmpty) return;
  final host = uri.host.toLowerCase();
  if (host != 'bilibili.com' && !host.endsWith('.bilibili.com')) return;
  unawaited(context.openBilibiliLink(uri));
}

class BiliSemanticSearchPanel extends StatefulWidget {
  const BiliSemanticSearchPanel({
    super.key,
    required this.account,
    required this.prepare,
    required this.repository,
  });

  final BiliSailAccount account;
  final PrepareAiAccount prepare;
  final BiliSemanticSearchRepository repository;

  @override
  State<BiliSemanticSearchPanel> createState() =>
      _BiliSemanticSearchPanelState();
}

class _BiliSemanticSearchPanelState extends State<BiliSemanticSearchPanel> {
  final _query = TextEditingController();
  List<BiliSemanticCandidate>? _items;
  BiliAiEmbeddingIndexStatus? _index;
  RequestCancellation? _work;
  String? _error;

  @override
  void dispose() {
    _work?.cancel();
    _query.dispose();
    super.dispose();
  }

  Future<void> _run({bool reindex = false}) async {
    final query = _query.text.trim();
    if (!reindex && query.isEmpty) return;
    _work?.cancel();
    final work = RequestCancellation();
    bool current() => mounted && identical(_work, work) && !work.isCancelled;
    setState(() {
      _work = work;
      _error = null;
      _index = null;
      if (!reindex) _items = null;
    });
    final repo = widget.repository;
    final account = widget.account;
    try {
      await widget.prepare(work);
      if (!current()) return;
      if (reindex) {
        final status = await repo.startReindex(
          account: account,
          cancellation: work,
        );
        if (!current()) return;
        setState(() => _index = status);
      } else {
        final result = await repo.semanticSearch(
          account: account,
          query: query,
          cancellation: work,
        );
        if (!current()) return;
        setState(() {
          _index = result.indexing;
          _items = result.indexing == null ? result.items : null;
        });
      }
      if (_index == null) return;
      while (current() && _index!.pending > 0 && _index!.state != 'failed') {
        await Future<void>.delayed(const Duration(seconds: 2));
        if (!current()) return;
        final status = await repo.readReindexStatus(
          account: account,
          cancellation: work,
        );
        if (!current()) return;
        setState(() => _index = status);
        if (status.state == 'idle') break;
      }
      if (current() && !reindex && _index!.isComplete) {
        final result = await repo.semanticSearch(
          account: account,
          query: query,
          cancellation: work,
        );
        if (!current()) return;
        setState(() {
          if (result.indexing != null) _index = result.indexing;
          _items = result.indexing == null ? result.items : null;
        });
      }
    } on Exception catch (error) {
      if (current()) setState(() => _error = aiActionError(error));
    } finally {
      if (current()) setState(() => _work = null);
    }
  }

  @override
  Widget build(BuildContext context) {
    final index = _index;
    final busy = _work != null;
    final color = Theme.of(context).colorScheme;
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 16, 20, 12),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              TextField(
                controller: _query,
                textInputAction: TextInputAction.search,
                maxLength: 500,
                decoration: const InputDecoration(
                  labelText: '描述你想找的 B 站内容',
                  hintText: '例如：适合初学者的桌面视频剪辑',
                  prefixIcon: Icon(Icons.search),
                  border: OutlineInputBorder(),
                  counterText: '',
                ),
                onSubmitted: (_) => unawaited(_run()),
              ),
              const SizedBox(height: 10),
              Wrap(
                spacing: 12,
                runSpacing: 8,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  FilledButton(
                    onPressed: busy ? null : _run,
                    child: const Text('按语义查找'),
                  ),
                  TextButton(
                    onPressed: busy ? null : () => _run(reindex: true),
                    child: const Text('补齐内容向量'),
                  ),
                  if (busy)
                    TextButton(
                      onPressed: () {
                        _work?.cancel();
                        setState(() => _work = null);
                      },
                      child: const Text('停止等待'),
                    ),
                ],
              ),
              if (busy) const LinearProgressIndicator(),
              if (index != null)
                Padding(
                  padding: const EdgeInsets.only(top: 10),
                  child: Text(
                    index.state == 'failed'
                        ? '向量生成中断（${index.indexed}/${index.total}）。测试向量模型连接后可继续补齐。'
                        : '内容向量 ${index.indexed} / ${index.total}',
                  ),
                ),
              if (_error case final error?)
                Padding(
                  padding: const EdgeInsets.only(top: 10),
                  child: Text(error, style: TextStyle(color: color.error)),
                ),
            ],
          ),
        ),
        Expanded(
          child: switch (_items) {
            final items? when items.isNotEmpty => ListView.separated(
              itemCount: items.length,
              padding: const EdgeInsets.fromLTRB(12, 0, 12, 16),
              separatorBuilder: (_, _) => const Divider(height: 1),
              itemBuilder: (context, i) {
                final item = items[i];
                return ListTile(
                  title: Text(item.title),
                  subtitle: Text(
                    item.description ??
                        '语义相似度 ${item.similarity.toStringAsFixed(2)}',
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                  ),
                  onTap: () => openAiResult(context, item.url),
                  trailing: BiliLocalSaveButton(
                    BiliRecommendationItem(
                      rank: item.rank,
                      candidateId: item.candidateId,
                      platformItemId: item.platformItemId,
                      kind: item.kind,
                      title: item.title,
                      url: item.url,
                      metadata: item.metadata,
                      description: item.description,
                      reasonCodes: const ['semantic_similarity'],
                      feedback: '',
                    ),
                  ),
                );
              },
            ),
            final items? when items.isEmpty => const Center(
              child: Text('本机候选库还没有内容。先在推荐或画像页同步 B 站内容。'),
            ),
            _ when !busy && _error == null && index == null => const Center(
              child: Text('搜索会比较本机内容库的向量，不要求标题里出现原词。'),
            ),
            _ => const SizedBox.shrink(),
          },
        ),
      ],
    );
  }
}
