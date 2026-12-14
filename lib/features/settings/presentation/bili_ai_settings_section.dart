import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:material_ui/material_ui.dart';

import '../../../core/network/ai_api_errors.dart';
import '../../../core/network/go_backend_api_client.dart';
import '../../../domain/bili_ai_settings.dart';
import '../../../shared/ui/app_notice.dart';
import '../application/bili_ai_settings_controller.dart';

final class BiliAiSettingsSection extends ConsumerStatefulWidget {
  const BiliAiSettingsSection({super.key});

  @override
  ConsumerState<BiliAiSettingsSection> createState() =>
      _BiliAiSettingsSectionState();
}

final class _BiliAiSettingsSectionState
    extends ConsumerState<BiliAiSettingsSection> {
  final _chatBaseUrl = TextEditingController();
  final _chatModel = TextEditingController();
  final _chatKey = TextEditingController();
  final _embeddingBaseUrl = TextEditingController();
  final _embeddingModel = TextEditingController();
  final _embeddingKey = TextEditingController();
  final _embeddingDimensions = TextEditingController();
  var _director = const BiliAiDirectorConfiguration();
  bool _clearChatKey = false;
  bool _clearEmbeddingKey = false;
  bool _initialized = false;
  bool _saving = false;
  bool _testingChat = false;
  bool _testingEmbedding = false;
  String? _chatTestResult;
  String? _embeddingTestResult;

  @override
  void dispose() {
    _chatBaseUrl.dispose();
    _chatModel.dispose();
    _chatKey.dispose();
    _embeddingBaseUrl.dispose();
    _embeddingModel.dispose();
    _embeddingKey.dispose();
    _embeddingDimensions.dispose();
    super.dispose();
  }

  void _load(BiliAiConfiguration configuration) {
    if (_initialized) return;
    _chatBaseUrl.text = configuration.chat.baseUrl;
    _chatModel.text = configuration.chat.model;
    _embeddingBaseUrl.text = configuration.embedding.baseUrl;
    _embeddingModel.text = configuration.embedding.model;
    _embeddingDimensions.text =
        configuration.embedding.dimensions?.toString() ?? '';
    _director = configuration.director;
    _initialized = true;
  }

  BiliAiRoleDraft _chatDraft() => BiliAiRoleDraft(
    baseUrl: _chatBaseUrl.text.trim(),
    model: _chatModel.text.trim(),
  );

  void _fillOllamaPreset() {
    const address = 'http://127.0.0.1:11434/v1';
    setState(() {
      _chatBaseUrl.text = address;
      _chatModel.text = 'qwen2.5:7b';
      _embeddingBaseUrl.text = address;
      _embeddingModel.text = 'bge-m3';
      _embeddingDimensions.clear();
      _chatKey.clear();
      _embeddingKey.clear();
      _clearChatKey = true;
      _clearEmbeddingKey = true;
      _chatTestResult = null;
      _embeddingTestResult = null;
    });
  }

  BiliAiRoleDraft? _embeddingDraft() {
    final raw = _embeddingDimensions.text.trim();
    final dimensions = raw.isEmpty ? null : int.tryParse(raw);
    if (raw.isNotEmpty && (dimensions == null || dimensions < 1)) {
      showAppNotice(context, '向量维数必须为大于 0 的整数');
      return null;
    }
    return BiliAiRoleDraft(
      baseUrl: _embeddingBaseUrl.text.trim(),
      model: _embeddingModel.text.trim(),
      dimensions: dimensions,
    );
  }

  Future<void> _save(BiliAiSettingsController controller) async {
    final embedding = _embeddingDraft();
    if (embedding == null) return;
    setState(() {
      _saving = true;
      _chatTestResult = null;
      _embeddingTestResult = null;
    });
    try {
      await controller.save(
        BiliAiConfigurationDraft(
          chat: _chatDraft(),
          embedding: embedding,
          director: _director,
          chatApiKey: _chatKey.text.isEmpty ? null : _chatKey.text,
          embeddingApiKey: _embeddingKey.text.isEmpty
              ? null
              : _embeddingKey.text,
          clearChatApiKey: _clearChatKey,
          clearEmbeddingApiKey: _clearEmbeddingKey,
        ),
      );
      if (!mounted) return;
      _chatKey.clear();
      _embeddingKey.clear();
      _clearChatKey = false;
      _clearEmbeddingKey = false;
      showAppNotice(context, '已保存 AI 模型设置');
    } on Object catch (error) {
      if (mounted) showAppNotice(context, 'AI 配置保存失败：${_safeMessage(error)}');
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  Future<void> _testRole(
    BiliAiSettingsController controller,
    BiliAiRole role,
  ) async {
    final embedding = role == BiliAiRole.embedding ? _embeddingDraft() : null;
    if (role == BiliAiRole.embedding && embedding == null) return;
    setState(() {
      if (role == BiliAiRole.chat) {
        _testingChat = true;
        _chatTestResult = null;
      } else {
        _testingEmbedding = true;
        _embeddingTestResult = null;
      }
    });
    try {
      final result = await controller.testRole(
        role,
        role == BiliAiRole.chat ? _chatDraft() : embedding!,
        apiKey: role == BiliAiRole.chat
            ? (_chatKey.text.isEmpty ? null : _chatKey.text)
            : (_embeddingKey.text.isEmpty ? null : _embeddingKey.text),
      );
      if (!mounted) return;
      setState(() {
        final message = '已连接 ${result.model} · ${result.latencyMs} ms';
        if (role == BiliAiRole.chat) {
          _chatTestResult = message;
        } else {
          _embeddingTestResult = message;
        }
      });
    } on Object catch (error) {
      if (mounted) {
        setState(() {
          final message = '连接测试失败：${_safeMessage(error)}';
          if (role == BiliAiRole.chat) {
            _chatTestResult = message;
          } else {
            _embeddingTestResult = message;
          }
        });
      }
    } finally {
      if (mounted) {
        setState(() {
          if (role == BiliAiRole.chat) {
            _testingChat = false;
          } else {
            _testingEmbedding = false;
          }
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final settings = ref.watch(biliAiSettingsControllerProvider);
    final controller = ref.read(biliAiSettingsControllerProvider.notifier);
    if (settings.isLoading && !settings.hasValue) {
      return const Padding(
        padding: EdgeInsets.all(20),
        child: Center(child: CircularProgressIndicator()),
      );
    }
    if (settings.hasError && !settings.hasValue) {
      return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text('读取本机 AI 配置失败：${_safeMessage(settings.error!)}'),
          TextButton(
            onPressed: () async {
              try {
                await controller.refresh();
              } on Exception {
                // The settings controller publishes this error to the page.
              }
            },
            child: const Text('重试'),
          ),
        ],
      );
    }
    final snapshot = settings.requireValue;
    _load(snapshot.configuration);
    final theme = Theme.of(context);
    final chat = _roleSection(
      title: '聊天与推理',
      status: snapshot.status.chat,
      baseUrl: _chatBaseUrl,
      model: _chatModel,
      apiKey: _chatKey,
      keyConfigured: snapshot.configuration.chat.keyConfigured,
      clearKey: _clearChatKey,
      onClearKey: (value) => setState(() => _clearChatKey = value),
      testResult: _chatTestResult,
    );
    final embedding = _roleSection(
      title: '语义向量',
      status: snapshot.status.embedding,
      baseUrl: _embeddingBaseUrl,
      model: _embeddingModel,
      apiKey: _embeddingKey,
      keyConfigured: snapshot.configuration.embedding.keyConfigured,
      clearKey: _clearEmbeddingKey,
      onClearKey: (value) => setState(() => _clearEmbeddingKey = value),
      testResult: _embeddingTestResult,
      dimensions: _embeddingDimensions,
    );
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Wrap(
          spacing: 12,
          crossAxisAlignment: WrapCrossAlignment.center,
          children: [
            Text('AI 模型', style: theme.textTheme.titleMedium),
            TextButton(
              onPressed: _saving || _testingChat || _testingEmbedding
                  ? null
                  : _fillOllamaPreset,
              child: const Text('填入本机 Ollama 示例'),
            ),
          ],
        ),
        const SizedBox(height: 6),
        const Text('远程模型会收到公开候选文本、必要的兴趣摘要或对话。使用本机 Ollama 时，这些数据留在本机。'),
        const SizedBox(height: 12),
        LayoutBuilder(
          builder: (context, constraints) => constraints.maxWidth >= 720
              ? Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Expanded(child: chat),
                    const SizedBox(width: 24),
                    Expanded(child: embedding),
                  ],
                )
              : Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [chat, const Divider(height: 28), embedding],
                ),
        ),
        const SizedBox(height: 20),
        Align(
          alignment: AlignmentDirectional.centerStart,
          child: ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 360),
            child: DropdownButtonFormField<BiliAiDirectorMode>(
              initialValue: _director.mode,
              isExpanded: true,
              decoration: const InputDecoration(
                labelText: '推荐导演',
                border: OutlineInputBorder(),
              ),
              items: const [
                DropdownMenuItem(
                  value: BiliAiDirectorMode.off,
                  child: Text('关闭'),
                ),
                DropdownMenuItem(
                  value: BiliAiDirectorMode.shadow,
                  child: Text('仅记录重排建议'),
                ),
                DropdownMenuItem(
                  value: BiliAiDirectorMode.enforce,
                  child: Text('应用重排'),
                ),
              ],
              onChanged: _saving || _testingChat || _testingEmbedding
                  ? null
                  : (mode) {
                      if (mode == null) return;
                      setState(() {
                        _director = mode == BiliAiDirectorMode.off
                            ? const BiliAiDirectorConfiguration()
                            : BiliAiDirectorConfiguration(
                                mode: mode,
                                strategy: 'agent_only',
                              );
                      });
                    },
            ),
          ),
        ),
        const SizedBox(height: 6),
        Text(
          '开启后使用聊天模型为已筛选内容建议顺序。',
          style: theme.textTheme.bodySmall?.copyWith(
            color: theme.colorScheme.onSurfaceVariant,
          ),
        ),
        const SizedBox(height: 8),
        Wrap(
          alignment: WrapAlignment.end,
          spacing: 8,
          children: [
            OutlinedButton.icon(
              onPressed: _saving || _testingChat || _testingEmbedding
                  ? null
                  : () => unawaited(_testRole(controller, BiliAiRole.chat)),
              icon: _testingChat
                  ? const SizedBox.square(
                      dimension: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.network_check),
              label: const Text('测试聊天模型'),
            ),
            OutlinedButton.icon(
              onPressed: _saving || _testingChat || _testingEmbedding
                  ? null
                  : () =>
                        unawaited(_testRole(controller, BiliAiRole.embedding)),
              icon: _testingEmbedding
                  ? const SizedBox.square(
                      dimension: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.hub_outlined),
              label: const Text('测试向量模型'),
            ),
            FilledButton.icon(
              onPressed: _saving || _testingChat || _testingEmbedding
                  ? null
                  : () => unawaited(_save(controller)),
              icon: _saving
                  ? const SizedBox.square(
                      dimension: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.save_outlined),
              label: const Text('保存 AI 设置'),
            ),
          ],
        ),
      ],
    );
  }

  Widget _roleSection({
    required String title,
    required BiliAiRoleStatus status,
    required TextEditingController baseUrl,
    required TextEditingController model,
    required TextEditingController apiKey,
    required bool keyConfigured,
    required bool clearKey,
    required ValueChanged<bool> onClearKey,
    required String? testResult,
    TextEditingController? dimensions,
  }) => Column(
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: [
      Row(
        children: [
          Expanded(
            child: Text(title, style: Theme.of(context).textTheme.titleSmall),
          ),
          _statusChip(status),
        ],
      ),
      const SizedBox(height: 8),
      TextField(
        controller: baseUrl,
        keyboardType: TextInputType.url,
        decoration: const InputDecoration(
          labelText: '兼容 API 地址',
          hintText: 'https://api.example/v1 或 http://localhost:11434/v1',
          border: OutlineInputBorder(),
        ),
      ),
      const SizedBox(height: 8),
      TextField(
        controller: model,
        decoration: const InputDecoration(
          labelText: '模型名称',
          border: OutlineInputBorder(),
        ),
      ),
      if (dimensions != null) ...[
        const SizedBox(height: 8),
        TextField(
          controller: dimensions,
          keyboardType: TextInputType.number,
          decoration: const InputDecoration(
            labelText: '向量维数（留空由模型返回值确定）',
            border: OutlineInputBorder(),
          ),
        ),
      ],
      const SizedBox(height: 8),
      TextField(
        controller: apiKey,
        obscureText: true,
        autocorrect: false,
        enableSuggestions: false,
        decoration: InputDecoration(
          labelText: 'API 密钥',
          hintText: keyConfigured && apiKey.text.isEmpty
              ? '已安全保存；留空则沿用，填入新值可替换'
              : '本机 Ollama 可留空',
          border: const OutlineInputBorder(),
        ),
      ),
      if (keyConfigured)
        CheckboxListTile(
          contentPadding: EdgeInsets.zero,
          value: clearKey,
          onChanged: (value) => onClearKey(value ?? false),
          title: const Text('保存时删除已保存的密钥'),
          controlAffinity: ListTileControlAffinity.leading,
        ),
      if (testResult != null)
        Padding(
          padding: const EdgeInsets.only(bottom: 4),
          child: Text(
            testResult,
            style: TextStyle(
              color: testResult.startsWith('已连接')
                  ? Theme.of(context).colorScheme.primary
                  : Theme.of(context).colorScheme.error,
            ),
          ),
        ),
    ],
  );

  Widget _statusChip(BiliAiRoleStatus status) {
    final label = status.errorCode != null
        ? '最近请求出错'
        : status.configured
        ? '已配置'
        : '未配置';
    return Chip(label: Text(label));
  }

  static String _safeMessage(Object error) => switch (error) {
    GoBackendApiException() => aiActionError(error),
    _ => error.toString(),
  };
}
