import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:material_ui/material_ui.dart';

import '../../../shared/ui/content_section_tabs.dart';
import '../../../shared/ui/state_view.dart';
import '../../../shared/ui/workspace_link.dart';
import '../../video/domain/video_actions_repository.dart';
import '../application/bili_library_controller.dart';
import '../domain/bili_recommendation.dart';

const _sections = [
  (BiliLibrarySection.favorite, '本地收藏'),
  (BiliLibrarySection.watchLater, '本地稍后再看'),
  (BiliLibrarySection.opened, '点开过'),
  (BiliLibrarySection.shown, '出现过'),
  (BiliLibrarySection.removed, '最近移除'),
  (BiliLibrarySection.dismissed, '不感兴趣'),
];

final class BiliLocalSaveButton extends ConsumerWidget {
  const BiliLocalSaveButton(this.item, {super.key});

  final BiliRecommendationItem item;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final state = ref.watch(
      biliLibraryControllerProvider(BiliLibrarySection.favorite),
    );
    return PopupMenuButton<BiliLibrarySection>(
      tooltip: '保存到本机',
      icon: const Icon(Icons.bookmark_add_outlined),
      enabled: !state.busy,
      itemBuilder: (context) => const [
        PopupMenuItem(
          value: BiliLibrarySection.favorite,
          child: Text('加入本地收藏'),
        ),
        PopupMenuItem(
          value: BiliLibrarySection.watchLater,
          child: Text('加入本地稍后再看'),
        ),
      ],
      onSelected: (collection) async {
        final provider = biliLibraryControllerProvider(
          BiliLibrarySection.favorite,
        );
        final saved = await ref.read(provider.notifier).save(item, collection);
        if (!context.mounted) return;
        final message = saved
            ? collection == BiliLibrarySection.favorite
                  ? '已加入本地收藏'
                  : '已加入本地稍后再看'
            : ref.read(provider).error;
        if (message != null) {
          ScaffoldMessenger.of(context)
              .showSnackBar(SnackBar(content: Text(message)));
        }
      },
    );
  }
}

final class BiliRecommendationLibrary extends ConsumerStatefulWidget {
  const BiliRecommendationLibrary({super.key});

  @override
  ConsumerState<BiliRecommendationLibrary> createState() =>
      _BiliRecommendationLibraryState();
}

final class _BiliRecommendationLibraryState
    extends ConsumerState<BiliRecommendationLibrary> {
  BiliLibrarySection _section = BiliLibrarySection.favorite;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) {
        unawaited(
          ref.read(biliLibraryControllerProvider(_section).notifier).load(),
        );
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final state = ref.watch(biliLibraryControllerProvider(_section));
    final controller = ref.read(
      biliLibraryControllerProvider(_section).notifier,
    );
    final items = state.page?.items;
    return Column(
      children: [
        Row(
          children: [
            Expanded(
              child: ContentSectionTabs<BiliLibrarySection>(
                entries: _sections,
                value: _section,
                onSelected: state.busy
                    ? null
                    : (next) {
                        if (next == _section) return;
                        setState(() => _section = next);
                        unawaited(
                          ref
                              .read(
                                biliLibraryControllerProvider(next).notifier,
                              )
                              .load(),
                        );
                      },
              ),
            ),
            IconButton(
              tooltip: '刷新内容库',
              icon: const Icon(Icons.refresh),
              onPressed: state.busy ? null : controller.load,
            ),
          ],
        ),
        if (state.busy) const LinearProgressIndicator(),
        if (state.error case final error?)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
            child: Text(
              error,
              style: TextStyle(color: Theme.of(context).colorScheme.error),
            ),
          ),
        Expanded(
          child: items == null && state.busy
              ? const SizedBox.shrink()
              : items == null || items.isEmpty
              ? StateView.empty(message: _emptyLabel())
              : ListView.builder(
                  key: PageStorageKey(_section),
                  itemCount:
                      items.length + (state.page?.nextCursor == null ? 0 : 1),
                  itemBuilder: (context, index) {
                    if (index == items.length) {
                      return Center(
                        child: OutlinedButton(
                          onPressed: state.busy
                              ? null
                              : () => controller.load(more: true),
                          child: const Text('加载更多'),
                        ),
                      );
                    }
                    return _itemTile(items[index], state, controller);
                  },
                ),
        ),
      ],
    );
  }

  Widget _itemTile(
    BiliLibraryItem row,
    BiliLibraryState state,
    BiliLibraryController controller,
  ) {
    final item = row.content;
    final uri = Uri.tryParse(item.url);
    final host = uri?.host ?? '';
    final openable =
        uri?.scheme == 'https' &&
        (host == 'bilibili.com' || host.endsWith('.bilibili.com'));
    final date = MaterialLocalizations.of(context)
        .formatShortDate(row.occurredAt.toLocal());
    final nativeStatus = switch (row.nativeStatus) {
      'succeeded' => '成功',
      'failed' => '失败',
      'unknown' => '结果待核对',
      _ => '',
    };
    final nativeAction = row.nativeAction == 'remove' ? 'B 站移除' : 'B 站添加';
    final subtitle = [
      date,
      if (_section == BiliLibrarySection.removed)
        row.collection == BiliLibrarySection.favorite ? '从本地收藏移除' : '从本地稍后再看移除',
      if (nativeStatus.isNotEmpty) '$nativeAction$nativeStatus',
    ].join(' · ');
    return ListTile(
      title: Text(item.title, maxLines: 2, overflow: TextOverflow.ellipsis),
      subtitle: Text(subtitle),
      onTap: item.video == null && !openable
          ? null
          : () {
              if (row.runId != null) unawaited(controller.recordOpen(row));
              context.openWorkspaceLink(
                item.video != null ? '/video/${item.platformItemId}' : item.url,
              );
            },
      trailing: switch (_section) {
        BiliLibrarySection.opened ||
        BiliLibrarySection.shown => BiliLocalSaveButton(item),
        BiliLibrarySection.dismissed => TextButton(
          onPressed: state.busy ? null : () => controller.restoreFeedback(row),
          child: const Text('撤回不感兴趣'),
        ),
        _ => PopupMenuButton<String>(
          enabled: !state.busy,
          tooltip: '管理保存项',
          itemBuilder: (context) => [
            if (_section == BiliLibrarySection.removed)
              const PopupMenuItem(value: 'restore', child: Text('恢复到本机'))
            else
              const PopupMenuItem(value: 'remove', child: Text('从本机移除')),
            if (item.video != null) ...[
              if (_section != BiliLibrarySection.removed)
                const PopupMenuItem(
                  value: 'native-add',
                  child: Text('添加到 B 站'),
                ),
              const PopupMenuItem(
                value: 'native-remove',
                child: Text('从 B 站移除'),
              ),
            ],
          ],
          onSelected: (action) async {
            if (action == 'restore' || action == 'remove') {
              await controller.changeLocal(row, remove: action == 'remove');
              return;
            }
            final removing = action == 'native-remove';
            await controller.syncNative(
              row,
              remove: removing,
              selectFolder: _pickFolder,
              confirmWatchLater: () => _confirmWatchLater(item.title, removing),
            );
          },
        ),
      },
    );
  }

  Future<bool> _confirmWatchLater(String title, bool remove) async =>
      await showDialog<bool>(
        context: context,
        builder: (dialog) => AlertDialog(
          title: Text(remove ? '从 B 站稍后再看移除？' : '添加到 B 站稍后再看？'),
          content: Text(title),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(dialog),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(dialog, true),
              child: const Text('确认'),
            ),
          ],
        ),
      ) ??
      false;

  Future<String?> _pickFolder(List<FavoriteFolder> folders) {
    if (!mounted) return Future.value();
    return showDialog<String>(
      context: context,
      builder: (dialog) => SimpleDialog(
        title: const Text('选择要操作的 B 站收藏夹'),
        children: [
          for (final folder in folders)
            SimpleDialogOption(
              onPressed: () => Navigator.pop(dialog, folder.id),
              child: Text(folder.title),
            ),
        ],
      ),
    );
  }

  String _emptyLabel() => switch (_section) {
    BiliLibrarySection.favorite => '还没有本地收藏',
    BiliLibrarySection.watchLater => '还没有本地稍后再看',
    BiliLibrarySection.opened => '近 30 天没有点开过的推荐',
    BiliLibrarySection.shown => '近 30 天没有仅曝光的推荐',
    BiliLibrarySection.removed => '近 30 天没有从本机移除的内容',
    BiliLibrarySection.dismissed => '近 30 天没有标为不感兴趣的推荐',
  };
}
