import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../core/platform/extension_pairing_config.dart';
import '../../core/platform/go_backend_process.dart';
import '../../domain/request_cancellation.dart';
import '../application/browser_connection.dart';

class BrowserConnectionDialog extends StatefulWidget {
  const BrowserConnectionDialog({
    super.key,
    required this.flow,
    this.connectOnly = false,
  });

  final BrowserConnection flow;
  final bool connectOnly;

  @override
  State<BrowserConnectionDialog> createState() =>
      _BrowserConnectionDialogState();
}

class _BrowserConnectionDialogState extends State<BrowserConnectionDialog> {
  final _lifetime = RequestCancellation();
  late final Timer _discovery;
  ExtensionPairingConfig? _proposal;
  bool _checking = false;
  bool _busy = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _discovery = Timer.periodic(
      const Duration(seconds: 2),
      (_) => unawaited(_findBrowser()),
    );
    unawaited(_findBrowser());
  }

  @override
  void dispose() {
    _discovery.cancel();
    _lifetime.cancel();
    super.dispose();
  }

  Future<void> _findBrowser() async {
    if (_checking || _busy) return;
    _checking = true;
    try {
      final proposal = await widget.flow.find(_lifetime);
      if (!mounted || _busy) return;
      setState(() => _proposal = proposal);
    } on Exception {
      if (mounted && !_busy) {
        setState(() {
          _proposal = null;
          _error = '暂时无法读取本机扩展状态';
        });
      }
    } finally {
      _checking = false;
    }
  }

  Future<void> _confirm(ExtensionPairingConfig proposal) async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.flow.run(proposal, _lifetime);
      if (mounted && !_lifetime.isCancelled) {
        Navigator.of(context).pop(true);
      }
    } on BrowserCookieImportError catch (error) {
      if (mounted) setState(() => _error = error.message);
    } on Exception {
      if (mounted) setState(() => _error = '连接失败，请确认浏览器和哔帆的 B 站登录状态');
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final proposal = _proposal;
    final connectOnly = widget.connectOnly;
    return AlertDialog(
      title: Text(connectOnly ? '连接浏览器扩展' : '从浏览器登录'),
      scrollable: true,
      content: SizedBox(
        width: 360,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            if (proposal == null)
              const Text('等待哔帆扩展。请在安装了哔帆扩展的浏览器中打开已登录的 B 站。')
            else ...[
              Text('浏览器 B 站账号 UID ${proposal.platformAccountId}'),
              const SizedBox(height: 8),
              Text(
                connectOnly
                    ? '允许此扩展为当前账号同步浏览行为和搜索任务。之后会自动连接。'
                    : '哔帆将从此浏览器导入登录。请先确认这是要导入的账号。',
              ),
            ],
            if (_busy) ...[
              const SizedBox(height: 12),
              const LinearProgressIndicator(),
              const SizedBox(height: 8),
              Text(connectOnly ? '正在连接' : '等待浏览器扩展'),
            ],
            if (_error case final error?) ...[
              const SizedBox(height: 8),
              Text(
                error,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            ],
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('取消'),
        ),
        FilledButton(
          onPressed: proposal == null || _busy
              ? null
              : () => _confirm(proposal),
          child: Text(connectOnly ? '允许连接' : '导入登录'),
        ),
      ],
    );
  }
}
