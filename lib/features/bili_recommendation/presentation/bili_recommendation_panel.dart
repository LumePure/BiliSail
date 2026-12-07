import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter/services.dart';
import 'package:visibility_detector/visibility_detector.dart';

import '../../../core/network/api_requests.dart';
import '../../../core/platform/extension_pairing_config.dart';
import '../../../core/presentation/app_foreground.dart';
import '../../../core/platform/go_backend_process.dart';
import '../../../core/presentation/workspace_activity.dart';
import '../../../shared/ui/content_section_tabs.dart';
import '../../../shared/ui/responsive_card_grid.dart';
import '../../../shared/ui/state_view.dart';
import '../../../shared/ui/video_card.dart';
import '../../../shared/ui/workspace_link.dart';
import '../application/bili_recommendation_controller.dart';
import '../domain/bili_recommendation.dart';
import 'bili_recommendation_library.dart';

final class BiliRecommendationPanel extends ConsumerStatefulWidget {
  const BiliRecommendationPanel({
    super.key,
    required this.isSignedIn,
    this.onLogin,
  });

  final bool isSignedIn;
  final VoidCallback? onLogin;

  @override
  ConsumerState<BiliRecommendationPanel> createState() =>
      _BiliRecommendationPanelState();
}

final class _BiliRecommendationPanelState
    extends ConsumerState<BiliRecommendationPanel> {
  final _topicController = TextEditingController();
  String _section = 'recommendations';
  String _polarity = 'prefer';
  int _pairingFlowGeneration = 0;

  @override
  void dispose() {
    _topicController.dispose();
    super.dispose();
  }

  void _selectSection(String section) {
    setState(() => _section = section);
    if (section == 'profile' &&
        widget.isSignedIn &&
        ref.read(verifiedBiliMidProvider) != null) {
      final process = ref.read(goBackendProcessProvider);
      if (process.status.isReady) {
        unawaited(
          ref.read(biliRecommendationControllerProvider.notifier).loadProfile(),
        );
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final process = ref.watch(goBackendProcessProvider);
    final processStatus =
        ref.watch(goBackendProcessStatusProvider).asData?.value ??
        process.status;
    final state = ref.watch(biliRecommendationControllerProvider);
    final mid = ref.watch(verifiedBiliMidProvider);
    final accountId = mid == null ? null : 'bilibili-$mid';
    final signedIn = widget.isSignedIn && mid != null;
    return Column(
      children: [
        ContentSectionTabs<String>(
          entries: const [
            ('recommendations', '本机推荐'),
            ('profile', '兴趣画像'),
            ('library', '内容库'),
          ],
          value: _section,
          scrollKey: const ValueKey('bili-recommendation-sections'),
          onSelected: _selectSection,
        ),
        Expanded(
          child: switch (_section) {
            'profile' => _buildProfile(
              context,
              processStatus,
              state,
              signedIn,
              accountId,
            ),
            'library' =>
              !signedIn
                  ? _signInPrompt()
                  : !processStatus.isReady
                  ? _backendBlocked(processStatus)
                  : BiliRecommendationLibrary(key: ValueKey(accountId)),
            _ => _buildRecommendations(
              context,
              processStatus,
              state,
              signedIn,
              accountId,
            ),
          },
        ),
      ],
    );
  }

  Widget _buildRecommendations(
    BuildContext context,
    GoBackendProcessStatus processStatus,
    BiliRecommendationState state,
    bool signedIn,
    String? accountId,
  ) {
    if (!signedIn) return _signInPrompt();
    if (!processStatus.isReady) return _backendBlocked(processStatus);

    final controller = ref.read(biliRecommendationControllerProvider.notifier);
    final page = state.accountId == accountId ? state.page : null;
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 12, 16, 4),
          child: Row(
            children: [
              Expanded(
                child: Text(
                  '根据当前 B 站账号和兴趣画像生成推荐。',
                  style: Theme.of(context).textTheme.bodySmall,
                ),
              ),
              TextButton.icon(
                key: const ValueKey('bili-extension-pair'),
                onPressed: ref.read(verifiedBiliMidProvider) == null
                    ? null
                    : () => _createExtensionPairing(
                        ref.read(verifiedBiliMidProvider)!,
                      ),
                icon: const Icon(Icons.extension_outlined, size: 18),
                label: const Text('连接扩展'),
              ),
              const SizedBox(width: 12),
              FilledButton.tonalIcon(
                onPressed: state.loadingRun ? null : controller.createRun,
                icon: state.loadingRun
                    ? const SizedBox.square(
                        dimension: 16,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : const Icon(Icons.refresh),
                label: Text(page == null ? '生成一轮' : '再生成一轮'),
              ),
              IconButton(
                tooltip: '生成惊喜推荐',
                onPressed: state.loadingRun
                    ? null
                    : () => controller.createRun(surprise: true),
                icon: const Icon(Icons.auto_awesome_outlined),
              ),
            ],
          ),
        ),
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
          child: Align(
            alignment: Alignment.centerLeft,
            child: Text(
              '扩展后端地址 ${ref.read(goBackendProcessProvider).address ?? '暂不可用'}',
              style: const TextStyle(fontSize: 12),
            ),
          ),
        ),
        if (state.discoveryMessage case final message?)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
            child: Text(message),
          ),
        Expanded(
          child: state.loadingRun && page == null
              ? const Center(child: CircularProgressIndicator())
              : state.errorMessage != null && page == null
              ? StateView.error(
                  message: state.errorMessage!,
                  onAction: controller.createRun,
                )
              : page == null
              ? _emptyRun(state.emptyMessage, controller.createRun)
              : page.items.isEmpty
              ? const StateView.empty(message: '这轮暂时没有可展示的视频')
              : _recommendationGrid(page, state, controller),
        ),
      ],
    );
  }

  Future<void> _createExtensionPairing(String verifiedMid) async {
    final generation = ++_pairingFlowGeneration;
    final epoch = ref.read(sessionEpochProvider)();
    bool isCurrent() =>
        mounted &&
        generation == _pairingFlowGeneration &&
        ref.read(verifiedBiliMidProvider) == verifiedMid &&
        ref.read(sessionEpochProvider)() == epoch;

    try {
      final pairingStore = ref.read(biliExtensionPairingStoreProvider);
      final existing = await pairingStore.read();
      if (!mounted || !isCurrent()) return;
      final form = GlobalKey<FormState>();
      var input = '';
      final extensionId = await showDialog<String>(
        context: context,
        builder: (dialogContext) => AlertDialog(
          title: Text(existing == null ? '连接 Chrome / Edge 扩展' : '更换扩展密钥'),
          content: Form(
            key: form,
            child: TextFormField(
              autofocus: true,
              autocorrect: false,
              decoration: const InputDecoration(
                labelText: '扩展 ID',
                helperText: '从浏览器的扩展管理页复制本地加载的扩展 ID',
                helperMaxLines: 2,
              ),
              onChanged: (value) => input = value,
              validator: (value) =>
                  ExtensionPairingConfig.originForChromiumId(value ?? '') ==
                      null
                  ? '请输入 32 位 Chromium 扩展 ID'
                  : null,
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(dialogContext),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () {
                if (form.currentState?.validate() == true) {
                  Navigator.pop(dialogContext, input.trim());
                }
              },
              child: const Text('生成密钥'),
            ),
          ],
        ),
      );
      if (!mounted || !isCurrent() || extensionId == null) return;
      final generated = await pairingStore.generateForVerifiedMid(
        verifiedMid,
        extensionId: extensionId,
      );
      if (!mounted || !isCurrent()) {
        await pairingStore.revokeIfCurrent(generated.configuration);
        return;
      }
      await showDialog<void>(
        context: context,
        builder: (dialogContext) => AlertDialog(
          title: const Text('Chrome/Edge 扩展配对'),
          content: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                '绑定当前已验证 B 站账号 MID ${generated.configuration.platformAccountId}。密钥只显示这一次；复制后到 OpenBiliClaw 扩展设置的“设备访问密钥”中粘贴。',
              ),
              const SizedBox(height: 12),
              SelectableText(generated.oneTimeKey),
              const SizedBox(height: 12),
              const Text(
                '重启 BiliSail，在哔帆推荐页查看本次后端地址，然后在扩展设置中填写该地址和端口并粘贴密钥。配对只连接搜索与行为流。',
              ),
            ],
          ),
          actions: [
            TextButton.icon(
              onPressed: () async {
                await Clipboard.setData(
                  ClipboardData(text: generated.oneTimeKey),
                );
                if (dialogContext.mounted) Navigator.pop(dialogContext);
              },
              icon: const Icon(Icons.copy),
              label: const Text('复制一次性密钥'),
            ),
            TextButton(
              onPressed: () => Navigator.pop(dialogContext),
              child: const Text('完成'),
            ),
          ],
        ),
      );
    } on Exception {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(const SnackBar(content: Text('系统安全存储不可用，未创建配对密钥。')));
      }
    }
  }

  Widget _recommendationGrid(
    BiliRecommendationPage page,
    BiliRecommendationState state,
    BiliRecommendationController controller,
  ) {
    final appForeground = ref.watch(appForegroundProvider);
    return CustomScrollView(
      key: const PageStorageKey('bili-local-recommendations'),
      slivers: [
        SliverPadding(
          padding: const EdgeInsets.fromLTRB(16, 12, 16, 20),
          sliver: SliverResponsiveCardGrid.withColumns(
            itemCount: page.items.length,
            positionedBuilder: (context, index, columns) {
              final item = page.items[index];
              final busy = state.submittingRanks.contains(item.rank);
              final card = Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  _recommendationCard(context, item, controller),
                  Padding(
                    padding: const EdgeInsets.only(top: 4),
                    child: Wrap(
                      alignment: WrapAlignment.end,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      children: [
                        BiliLocalSaveButton(
                          item,
                          key: ValueKey(('local-save', item.candidateId)),
                        ),
                        IconButton(
                          tooltip: item.feedback == 'like'
                              ? '撤回喜欢'
                              : '喜欢这条本机推荐',
                          onPressed: busy
                              ? null
                              : () => controller.submitFeedback(
                                  item.rank,
                                  'like',
                                ),
                          isSelected: item.feedback == 'like',
                          icon: const Icon(Icons.thumb_up_outlined),
                          selectedIcon: const Icon(Icons.thumb_up),
                        ),
                        IconButton(
                          tooltip: item.feedback == 'dislike'
                              ? '撤回减少推荐'
                              : '减少这类推荐',
                          onPressed: busy
                              ? null
                              : () => controller.submitFeedback(
                                  item.rank,
                                  'dislike',
                                ),
                          isSelected: item.feedback == 'dislike',
                          icon: const Icon(Icons.thumb_down_outlined),
                          selectedIcon: const Icon(Icons.thumb_down),
                        ),
                        if (busy)
                          const Padding(
                            padding: EdgeInsets.only(left: 8, right: 4),
                            child: SizedBox.square(
                              dimension: 16,
                              child: CircularProgressIndicator(strokeWidth: 2),
                            ),
                          ),
                      ],
                    ),
                  ),
                ],
              );
              return VisibilityDetector(
                key: ValueKey(('bili-run-impression', page.runId, item.rank)),
                onVisibilityChanged:
                    !appForeground ||
                        !WorkspaceActivity.isActive(context) ||
                        ModalRoute.isCurrentOf(context) == false ||
                        state.reportedRanks.contains(item.rank)
                    ? null
                    : (info) {
                        if (mounted &&
                            appForeground &&
                            WorkspaceActivity.isActive(context) &&
                            ModalRoute.isCurrentOf(context) != false &&
                            info.visibleFraction >= 0.5) {
                          unawaited(
                            controller.recordImpression(page.runId, item.rank),
                          );
                        }
                      },
                child: card,
              );
            },
          ),
        ),
        if (state.errorMessage != null)
          SliverToBoxAdapter(
            child: Padding(
              padding: const EdgeInsets.all(16),
              child: StateView.error(
                message: state.errorMessage!,
                onAction: controller.createRun,
              ),
            ),
          ),
        if (page.nextCursor != null)
          SliverToBoxAdapter(
            child: Padding(
              padding: const EdgeInsets.only(bottom: 24),
              child: Center(
                child: state.loadingMore
                    ? const CircularProgressIndicator()
                    : OutlinedButton(
                        onPressed: controller.loadMore,
                        child: const Text('加载更多'),
                      ),
              ),
            ),
          ),
      ],
    );
  }

  Widget _recommendationCard(
    BuildContext context,
    BiliRecommendationItem item,
    BiliRecommendationController controller,
  ) {
    final video = item.video;
    if (video != null) {
      return VideoCard(
        key: ValueKey((item.candidateId, item.rank)),
        video: video,
        onTap: () {
          unawaited(controller.submitFeedback(item.rank, 'click'));
          context.openWorkspaceLink('/video/${video.id.value}');
        },
        showRecommendationReason: true,
        showWatchLaterButton: false,
      );
    }
    return Card(
      child: ListTile(
        title: Text(item.title, maxLines: 2, overflow: TextOverflow.ellipsis),
        subtitle: Text(_kindLabel(item.kind)),
        trailing: const Icon(Icons.open_in_new),
        onTap: () {
          unawaited(controller.submitFeedback(item.rank, 'click'));
          final uri = Uri.tryParse(item.url);
          if (uri != null && _isBilibiliHost(uri.host)) {
            context.openWorkspaceLink(uri.toString());
          }
        },
      ),
    );
  }

  Widget _buildProfile(
    BuildContext context,
    GoBackendProcessStatus processStatus,
    BiliRecommendationState state,
    bool signedIn,
    String? accountId,
  ) {
    if (!signedIn) return _signInPrompt();
    if (!processStatus.isReady) return _backendBlocked(processStatus);
    if (state.accountId != accountId) {
      return Center(
        child: FilledButton.tonalIcon(
          onPressed: () => unawaited(
            ref
                .read(biliRecommendationControllerProvider.notifier)
                .loadProfile(),
          ),
          icon: const Icon(Icons.person_search),
          label: const Text('读取本机画像'),
        ),
      );
    }
    if (state.loadingProfile && state.profile == null) {
      return const Center(child: CircularProgressIndicator());
    }
    if (state.profileErrorMessage != null && state.profile == null) {
      return StateView.error(
        message: state.profileErrorMessage!,
        onAction: () => ref
            .read(biliRecommendationControllerProvider.notifier)
            .loadProfile(refresh: true),
      );
    }
    final profile = state.profile;
    if (profile == null) {
      return _emptyProfile(
        () => ref
            .read(biliRecommendationControllerProvider.notifier)
            .loadProfile(),
      );
    }
    return ListView(
      padding: const EdgeInsets.fromLTRB(16, 8, 16, 24),
      children: [
        if (profile.portrait.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(bottom: 12),
            child: Text(
              profile.portrait,
              style: Theme.of(context).textTheme.bodyLarge,
            ),
          ),
        _profileGroup('核心偏好', [...profile.coreTraits, ...profile.deepNeeds]),
        _profileGroup('价值取向', [...profile.principles, ...profile.drivers]),
        if (profile.interests.isNotEmpty)
          ExpansionTile(
            title: const Text('兴趣主题'),
            subtitle: Text('${profile.interests.length} 项'),
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
                child: Wrap(
                  spacing: 8,
                  runSpacing: 4,
                  children: [
                    for (final topic in profile.interests)
                      Tooltip(
                        message:
                            '${topic.polarity} · ${topic.state} · ${topic.evidenceCount} 条依据${topic.manual ? ' · 手动确认' : ''}',
                        child: Chip(label: Text(topic.name)),
                      ),
                  ],
                ),
              ),
            ],
          ),
        _profileGroup('当前角色', [
          ...profile.roles,
          profile.lifeStage,
          profile.currentPhase,
        ]),
        _profileGroup('内容节奏', [
          ...profile.cognitiveStyle,
          profile.preferredPace,
          profile.context,
        ]),
        _profileGroup('观看偏好', [
          profile.preferredDuration,
          ...profile.favoriteCreators,
          if (profile.exploration > 0)
            '探索度 ${profile.exploration.toStringAsFixed(1)}',
        ]),
        _profileGroup('近期觉察', [
          for (final item in profile.awareness)
            '${item.topic} · ${item.state} · ${item.evidenceIds.length} 条证据',
        ]),
        _profileGroup('兴趣洞察', [
          for (final item in profile.insights)
            '${item.topic} · ${item.polarity} · ${item.verdict} · ${(item.confidence * 100).round()}%',
        ]),
        _profileGroup('五层证据引用', [
          for (final entry in profile.layerEvidence.entries)
            '${_layerLabel(entry.key)} · ${entry.value.length} 条（${entry.value.join('、')}）',
        ]),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  '用已有内容补充画像',
                  style: Theme.of(context).textTheme.titleSmall,
                ),
                const SizedBox(height: 6),
                const Text('同步 B 站当前提供的历史、默认和自建收藏夹、关注列表。已保存的条目在取消后仍会保留。'),
                if (state.sourceSyncProgress != null) ...[
                  const SizedBox(height: 8),
                  Text(state.sourceSyncProgress!),
                ],
                if (state.errorMessage != null) ...[
                  const SizedBox(height: 6),
                  Text(
                    state.errorMessage!,
                    style: TextStyle(
                      color: Theme.of(context).colorScheme.error,
                    ),
                  ),
                ],
                const SizedBox(height: 8),
                Wrap(
                  spacing: 8,
                  children: [
                    FilledButton.tonalIcon(
                      onPressed: state.syncingSources
                          ? null
                          : () => unawaited(
                              ref
                                  .read(
                                    biliRecommendationControllerProvider
                                        .notifier,
                                  )
                                  .syncSourceInputs(),
                            ),
                      icon: state.syncingSources
                          ? const SizedBox.square(
                              dimension: 16,
                              child: CircularProgressIndicator(strokeWidth: 2),
                            )
                          : const Icon(Icons.sync),
                      label: const Text('同步历史、收藏和关注'),
                    ),
                    if (state.syncingSources)
                      TextButton(
                        onPressed: () => ref
                            .read(biliRecommendationControllerProvider.notifier)
                            .cancelSourceSync(),
                        child: const Text('取消'),
                      ),
                  ],
                ),
              ],
            ),
          ),
        ),
        if (profile.probes.isNotEmpty) ...[
          const SizedBox(height: 12),
          Text('兴趣探针', style: Theme.of(context).textTheme.titleSmall),
          for (final probe in profile.probes) _probeTile(context, probe),
        ],
        if (profile.evidence.isNotEmpty)
          ExpansionTile(
            title: const Text('行为证据'),
            subtitle: Text('最近 ${profile.evidence.length} 条'),
            children: [
              for (final item in profile.evidence)
                ListTile(
                  dense: true,
                  title: Text('${item.kind} · ${item.topics.join('、')}'),
                  subtitle: Text(
                    '${DateTime.fromMillisecondsSinceEpoch(item.atMs).toLocal()} · ${item.candidateId}',
                  ),
                  trailing: item.retractedAtMs > 0
                      ? const Chip(label: Text('已撤回'))
                      : null,
                ),
            ],
          ),
        Padding(
          padding: const EdgeInsets.symmetric(vertical: 12),
          child: Wrap(
            spacing: 8,
            runSpacing: 8,
            children: [
              OutlinedButton.icon(
                onPressed: state.loadingProfile
                    ? null
                    : () => unawaited(
                        ref
                            .read(biliRecommendationControllerProvider.notifier)
                            .rebuildProfile(),
                      ),
                icon: const Icon(Icons.restart_alt),
                label: const Text('从有效证据重建'),
              ),
              OutlinedButton.icon(
                onPressed: state.loadingProfile
                    ? null
                    : () => unawaited(
                        ref
                            .read(biliRecommendationControllerProvider.notifier)
                            .generateProbes(),
                      ),
                icon: const Icon(Icons.explore_outlined),
                label: const Text('生成兴趣探针'),
              ),
              IconButton(
                tooltip: '刷新画像与证据',
                onPressed: state.loadingProfile
                    ? null
                    : () => unawaited(
                        ref
                            .read(biliRecommendationControllerProvider.notifier)
                            .loadProfile(refresh: true),
                      ),
                icon: const Icon(Icons.refresh),
              ),
            ],
          ),
        ),
        const SizedBox(height: 16),
        _topicCorrection(context),
        if (state.profileErrorMessage != null)
          Padding(
            padding: const EdgeInsets.only(top: 8),
            child: Text(
              state.profileErrorMessage!,
              style: TextStyle(color: Theme.of(context).colorScheme.error),
            ),
          ),
      ],
    );
  }

  Widget _probeTile(BuildContext context, BiliRecommendationProbe probe) {
    final controller = ref.read(biliRecommendationControllerProvider.notifier);
    final busy = ref.watch(biliRecommendationControllerProvider).loadingProfile;
    final actions = switch (probe.status) {
      'active' => const [('confirm', '确认'), ('reject', '不符合'), ('defer', '稍后')],
      'deferred' || 'expired' || 'rejected' => const [('restore', '恢复观察')],
      _ => const <(String, String)>[],
    };
    return ListTile(
      title: Text(probe.topic),
      subtitle: Text(
        '${probe.kind == 'avoidance' ? '避雷' : '兴趣'} · ${probe.status} · 推迟 ${probe.defers} 次',
      ),
      trailing: Wrap(
        spacing: 4,
        children: [
          for (final (action, label) in actions)
            TextButton(
              onPressed: busy
                  ? null
                  : () => unawaited(controller.actOnProbe(probe.id, action)),
              child: Text(label),
            ),
        ],
      ),
    );
  }

  static String _layerLabel(String layer) => switch (layer) {
    'core' => '核心特质',
    'values' => '价值取向',
    'interests' => '兴趣偏好',
    'roles' => '当前角色',
    'surface' => '表达与节奏',
    _ => layer,
  };

  Widget _topicCorrection(BuildContext context) {
    final controller = ref.read(biliRecommendationControllerProvider.notifier);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text('校正一个主题', style: Theme.of(context).textTheme.titleSmall),
        const SizedBox(height: 8),
        TextField(
          controller: _topicController,
          maxLength: 160,
          decoration: const InputDecoration(
            labelText: '主题',
            hintText: '例如：纪录片、桌游、动画',
            border: OutlineInputBorder(),
          ),
        ),
        DropdownButtonFormField<String>(
          initialValue: _polarity,
          decoration: const InputDecoration(labelText: '你的判断'),
          items: const [
            DropdownMenuItem(value: 'prefer', child: Text('更想看到')),
            DropdownMenuItem(value: 'avoid', child: Text('少推荐')),
            DropdownMenuItem(value: 'neutral', child: Text('不相关')),
            DropdownMenuItem(value: '', child: Text('恢复推断')),
          ],
          onChanged: (value) => setState(() => _polarity = value ?? 'prefer'),
        ),
        const SizedBox(height: 8),
        FilledButton.tonal(
          onPressed:
              ref.watch(biliRecommendationControllerProvider).loadingProfile
              ? null
              : () async {
                  await controller.correctTopic(
                    _topicController.text,
                    _polarity,
                  );
                  if (mounted &&
                      ref
                              .read(biliRecommendationControllerProvider)
                              .profileErrorMessage ==
                          null) {
                    _topicController.clear();
                  }
                },
          child: const Text('保存校正'),
        ),
      ],
    );
  }

  Widget _profileGroup(String title, List<String> values) {
    final visibleValues = values
        .where((value) => value.trim().isNotEmpty)
        .toList();
    if (visibleValues.isEmpty) return const SizedBox.shrink();
    return ExpansionTile(
      title: Text(title),
      subtitle: Text(visibleValues.take(2).join(' · ')),
      children: [
        for (final value in visibleValues)
          ListTile(dense: true, title: Text(value)),
      ],
    );
  }

  Widget _emptyRun(String? message, Future<void> Function() onGenerate) =>
      Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              const Icon(Icons.auto_awesome_outlined, size: 34),
              const SizedBox(height: 12),
              Text(message ?? '还没有一轮本机推荐'),
              const SizedBox(height: 8),
              const Text('生成后会从当前 B 站推荐首屏取候选，只在本机排序。'),
              const SizedBox(height: 16),
              FilledButton.icon(
                onPressed: () => onGenerate(),
                icon: const Icon(Icons.auto_awesome),
                label: const Text('生成一轮'),
              ),
            ],
          ),
        ),
      );

  Widget _emptyProfile(Future<void> Function() onLoad) => Center(
    child: Padding(
      padding: const EdgeInsets.all(24),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          const Icon(Icons.person_search_outlined, size: 34),
          const SizedBox(height: 12),
          const Text('本机画像还在等待你的反馈'),
          const SizedBox(height: 8),
          const Text('明确的喜欢、不感兴趣和主题校正会逐步形成可编辑的偏好。'),
          const SizedBox(height: 16),
          FilledButton.tonalIcon(
            onPressed: () => onLoad(),
            icon: const Icon(Icons.refresh),
            label: const Text('重新读取'),
          ),
        ],
      ),
    ),
  );

  Widget _signInPrompt() => Center(
    child: Padding(
      padding: const EdgeInsets.all(24),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          const Icon(Icons.account_circle_outlined, size: 36),
          const SizedBox(height: 12),
          const Text('先登录 BiliSail'),
          const SizedBox(height: 8),
          const Text('推荐与画像按已验证的 B 站 MID 分开保存。'),
          if (widget.onLogin != null) ...[
            const SizedBox(height: 16),
            FilledButton.tonalIcon(
              onPressed: widget.onLogin,
              icon: const Icon(Icons.login),
              label: const Text('登录'),
            ),
          ],
        ],
      ),
    ),
  );

  Widget _backendBlocked(GoBackendProcessStatus status) => Center(
    child: ConstrainedBox(
      constraints: const BoxConstraints(maxWidth: 520),
      child: Padding(
        padding: const EdgeInsets.all(24),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            const Icon(Icons.memory_outlined, size: 36),
            const SizedBox(height: 12),
            const Text('本机推荐服务尚未启动'),
            const SizedBox(height: 8),
            Text(status.message, textAlign: TextAlign.center),
          ],
        ),
      ),
    ),
  );

  static String _kindLabel(String kind) => switch (kind) {
    'bangumi' => '番剧',
    'live' => '直播',
    'dynamic' => '动态',
    'article' => '专栏',
    'creator' => 'UP 主',
    'course' => '课程',
    _ => kind,
  };

  static bool _isBilibiliHost(String host) =>
      host == 'bilibili.com' || host.endsWith('.bilibili.com');
}
