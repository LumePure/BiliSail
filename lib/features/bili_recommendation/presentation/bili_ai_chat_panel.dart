import 'dart:async';
import 'dart:math';

import 'package:material_ui/material_ui.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/network/ai_api_errors.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../domain/request_cancellation.dart';
import '../domain/bili_ai.dart';
import 'bili_semantic_search_panel.dart';

class BiliAiChatPanel extends StatefulWidget {
  const BiliAiChatPanel({
    super.key,
    required this.account,
    required this.prepare,
    required this.repository,
  });

  final BiliSailAccount account;
  final PrepareAiAccount prepare;
  final BiliAiChatRepository repository;

  @override
  State<BiliAiChatPanel> createState() => _BiliAiChatPanelState();
}

class _ChatTurn {
  _ChatTurn(this.id, this.prompt, this.previousConversation);

  final String id;
  final String prompt;
  final String? previousConversation;
  String? conversation;
  String? lastEvent;
  String text = '';
  List<BiliAiChatRelatedItem> items = [];
}

class _BiliAiChatPanelState extends State<BiliAiChatPanel> {
  final _input = TextEditingController();
  final _scroll = ScrollController();
  List<BiliAiChatConversation> _conversations = [];
  List<BiliAiChatMessage> _messages = [];
  String? _conversation;
  String? _historyCursor;
  _ChatTurn? _turn;
  RequestCancellation? _work;
  bool _loadingHistory = false;
  bool _stopping = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_loadHistory());
  }

  @override
  void dispose() {
    _work?.cancel();
    if (_turn case final turn?) {
      unawaited(
        widget.repository
            .cancelTurn(account: widget.account, requestId: turn.id)
            .onError<Exception>((_, _) {}),
      );
    }
    _input.dispose();
    _scroll.dispose();
    super.dispose();
  }

  Future<void> _loadHistory({String? conversation, bool older = false}) async {
    if (_work != null || _stopping) return;
    final work = RequestCancellation();
    setState(() {
      _work = work;
      _loadingHistory = true;
      _error = null;
    });
    try {
      await widget.prepare(work);
      final repo = widget.repository;
      final account = widget.account;
      final saved = await repo.conversations(
        account: account,
        cancellation: work,
      );
      final messages = conversation == null
          ? null
          : await repo.messages(
              account: account,
              conversationId: conversation,
              before: older ? _historyCursor : null,
              cancellation: work,
            );
      if (!mounted || work.isCancelled) return;
      setState(() {
        _conversations = saved.items;
        if (conversation != null) {
          _conversation = conversation;
          _historyCursor = messages?.nextCursor;
          _messages = [...?messages?.items.reversed, if (older) ..._messages];
        }
      });
    } on Exception catch (error) {
      if (mounted && !work.isCancelled) {
        setState(() => _error = aiActionError(error));
      }
    } finally {
      if (mounted && identical(_work, work)) {
        setState(() {
          _work = null;
          _loadingHistory = false;
        });
      }
    }
  }

  void _start() {
    final prompt = _input.text.trim();
    if (prompt.isEmpty || _turn != null || _work != null || _stopping) return;
    final random = Random.secure();
    final id = List.generate(
      16,
      (_) => random.nextInt(256).toRadixString(16).padLeft(2, '0'),
    ).join();
    _input.clear();
    unawaited(_stream(_ChatTurn(id, prompt, _conversation)));
  }

  Future<void> _stream(_ChatTurn turn) async {
    final work = RequestCancellation();
    bool current() => mounted && identical(_work, work) && !work.isCancelled;
    setState(() {
      _turn = turn;
      _work = work;
      _error = null;
    });
    _jumpToEnd();
    var completed = false;
    try {
      await widget.prepare(work);
      if (!current()) return;
      await for (final event in widget.repository.streamTurn(
        account: widget.account,
        requestId: turn.id,
        message: turn.prompt,
        conversationId: turn.previousConversation,
        lastEventId: turn.lastEvent,
        cancellation: work,
      )) {
        if (!current()) return;
        setState(() {
          switch (event.kind) {
            case BiliAiChatStreamKind.start:
              turn.conversation = event.conversationId;
            case BiliAiChatStreamKind.related:
              turn.items = event.relatedItems;
            case BiliAiChatStreamKind.delta:
              turn.text += event.text ?? '';
            case BiliAiChatStreamKind.replay:
              turn.conversation = event.conversationId;
              turn.text = event.message?.content ?? '';
              turn.items = event.relatedItems;
            case BiliAiChatStreamKind.done:
              final created = DateTime.now().millisecondsSinceEpoch;
              _conversation = event.conversationId ?? turn.conversation;
              _messages = [
                ..._messages,
                BiliAiChatMessage(
                  id: turn.id,
                  role: 'user',
                  content: turn.prompt,
                  createdAtMs: created,
                ),
                BiliAiChatMessage(
                  id: event.messageId ?? turn.id,
                  role: 'assistant',
                  content: turn.text,
                  createdAtMs: created,
                  relatedItems: turn.items,
                ),
              ];
              _turn = null;
              completed = true;
            case BiliAiChatStreamKind.cancelled:
              _turn = null;
              _input.text = turn.prompt;
              _error = '已停止生成';
            case BiliAiChatStreamKind.error:
              // The repository normally converts this event to a typed exception.
              _turn = null;
              _input.text = turn.prompt;
              _error = event.errorMessage ?? '模型未完成回复';
          }
          if (event.eventId.isNotEmpty) turn.lastEvent = event.eventId;
        });
        _jumpToEnd();
      }
      if (current() && identical(_turn, turn)) {
        setState(() => _error = '连接中断，可继续接收刚才的回复。');
      }
    } on Exception catch (error) {
      if (!current()) return;
      setState(() {
        _error = aiActionError(error);
        if (error is GoBackendApiException &&
            error.code != 'timeout' &&
            error.code != 'unreachable' &&
            error.code != 'stream_disconnected' &&
            error.code != 'incomplete_stream') {
          _turn = null;
          _input.text = turn.prompt;
        }
      });
    } finally {
      if (mounted && identical(_work, work)) {
        setState(() => _work = null);
        if (completed) unawaited(_loadHistory());
      }
    }
  }

  Future<void> _stop() async {
    final turn = _turn;
    if (turn == null || _stopping) return;
    setState(() => _stopping = true);
    try {
      await widget.repository.cancelTurn(
        account: widget.account,
        requestId: turn.id,
      );
      if (!mounted || !identical(_turn, turn)) return;
      _work?.cancel();
      _input.text = turn.prompt;
      setState(() {
        _work = null;
        _turn = null;
        _error = '已停止生成';
      });
    } on GoBackendApiException catch (error) {
      if (!mounted || !identical(_turn, turn)) return;
      if (error.code == 'chat_request_completed') {
        if (_work == null) unawaited(_stream(turn));
      } else {
        setState(() => _error = aiActionError(error));
      }
    } on Exception catch (error) {
      if (mounted && identical(_turn, turn)) {
        setState(() => _error = aiActionError(error));
      }
    } finally {
      if (mounted) setState(() => _stopping = false);
    }
  }

  Future<void> _delete() async {
    final id = _conversation;
    if (id == null) return;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('删除当前对话？'),
        content: const Text('此操作会移除这段对话的消息，不会修改兴趣画像。'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: const Text('删除'),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted || _work != null || _turn != null) return;
    final work = RequestCancellation();
    setState(() => _work = work);
    try {
      await widget.repository.deleteConversation(
        account: widget.account,
        conversationId: id,
        cancellation: work,
      );
      if (!mounted || work.isCancelled) return;
      setState(() {
        _conversation = null;
        _historyCursor = null;
        _messages = [];
        _conversations = _conversations.where((item) => item.id != id).toList();
      });
    } on Exception catch (error) {
      if (mounted && !work.isCancelled) {
        setState(() => _error = aiActionError(error));
      }
    } finally {
      if (mounted && identical(_work, work)) setState(() => _work = null);
    }
  }

  void _jumpToEnd() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _scroll.hasClients) {
        _scroll.jumpTo(_scroll.position.maxScrollExtent);
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final turn = _turn;
    final active = _work != null;
    final busy = active || turn != null || _stopping;
    final color = Theme.of(context).colorScheme;
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(14, 8, 14, 6),
          child: Row(
            children: [
              OutlinedButton.icon(
                icon: const Icon(Icons.add),
                onPressed: busy
                    ? null
                    : () => setState(() {
                        _conversation = null;
                        _messages = [];
                        _historyCursor = null;
                        _error = null;
                      }),
                label: const Text('新对话'),
              ),
              const SizedBox(width: 8),
              PopupMenuButton<String>(
                enabled: !busy && _conversations.isNotEmpty,
                icon: const Icon(Icons.history),
                tooltip: '最近对话',
                onSelected: (id) => unawaited(_loadHistory(conversation: id)),
                itemBuilder: (context) => [
                  for (final item in _conversations)
                    PopupMenuItem(
                      value: item.id,
                      child: Text(
                        item.lastMessage,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                      ),
                    ),
                ],
              ),
              if (_conversation != null)
                IconButton(
                  onPressed: busy ? null : _delete,
                  tooltip: '删除当前对话',
                  icon: const Icon(Icons.delete_outline),
                ),
            ],
          ),
        ),
        if (_loadingHistory) const LinearProgressIndicator(),
        Expanded(
          child: _messages.isEmpty && turn == null
              ? const Center(child: Text('问问哔帆你可能喜欢的 B 站内容，或说说口味。'))
              : ListView(
                  controller: _scroll,
                  padding: const EdgeInsets.fromLTRB(20, 8, 20, 8),
                  children: [
                    if (_historyCursor != null)
                      TextButton(
                        onPressed: busy
                            ? null
                            : () => _loadHistory(
                                conversation: _conversation,
                                older: true,
                              ),
                        child: const Text('载入更早消息'),
                      ),
                    for (final item in _messages)
                      _message(
                        context,
                        item.role,
                        item.content,
                        item.relatedItems,
                      ),
                    if (turn != null) ...[
                      _message(context, 'user', turn.prompt, const []),
                      _message(
                        context,
                        'assistant',
                        turn.text.isEmpty && active ? '正在查找相关内容…' : turn.text,
                        turn.items,
                      ),
                    ],
                  ],
                ),
        ),
        if (_error case final error?)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 18, vertical: 6),
            child: Row(
              children: [
                Expanded(
                  child: Text(error, style: TextStyle(color: color.error)),
                ),
                if (turn != null && !active)
                  TextButton(
                    onPressed: _stopping ? null : () => _stream(turn),
                    child: const Text('继续接收'),
                  ),
              ],
            ),
          ),
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 6, 16, 14),
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.end,
            children: [
              Expanded(
                child: TextField(
                  controller: _input,
                  enabled: !busy,
                  minLines: 1,
                  maxLines: 4,
                  maxLength: 1800,
                  decoration: const InputDecoration(
                    labelText: '问问哔帆',
                    border: OutlineInputBorder(),
                    counterText: '',
                  ),
                ),
              ),
              const SizedBox(width: 10),
              if (turn != null)
                OutlinedButton(
                  onPressed: _stopping ? null : _stop,
                  child: const Text('停止生成'),
                )
              else
                FilledButton(
                  onPressed: busy ? null : _start,
                  child: const Text('发送'),
                ),
            ],
          ),
        ),
      ],
    );
  }

  Widget _message(
    BuildContext context,
    String role,
    String text,
    List<BiliAiChatRelatedItem> items,
  ) {
    final color = Theme.of(context).colorScheme;
    final user = role == 'user';
    return Align(
      alignment: user ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        constraints: const BoxConstraints(maxWidth: 700),
        margin: const EdgeInsets.only(bottom: 12),
        padding: const EdgeInsets.all(14),
        decoration: BoxDecoration(
          color: user ? color.primaryContainer : color.surfaceContainerLow,
          borderRadius: BorderRadius.circular(12),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SelectableText(text),
            if (items.isNotEmpty) ...[
              const SizedBox(height: 8),
              for (final item in items)
                TextButton.icon(
                  onPressed: () => openAiResult(context, item.url),
                  icon: const Icon(Icons.play_circle_outline, size: 18),
                  label: Text(
                    item.title,
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
            ],
          ],
        ),
      ),
    );
  }
}
