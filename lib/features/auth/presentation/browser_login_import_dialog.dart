import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../../../core/platform/extension_pairing_config.dart';
import '../../../core/platform/go_backend_process.dart';
import '../../../domain/request_cancellation.dart';
import '../application/browser_login_import.dart';

class BrowserLoginImportDialog extends StatefulWidget {
  const BrowserLoginImportDialog({super.key, required this.flow});

  final BrowserLoginImport flow;

  @override
  State<BrowserLoginImportDialog> createState() =>
      _BrowserLoginImportDialogState();
}

class _BrowserLoginImportDialogState extends State<BrowserLoginImportDialog> {
  final _mid = TextEditingController();
  final _extensionID = TextEditingController();
  final _form = GlobalKey<FormState>();
  RequestCancellation? _cancellation;
  bool _busy = false;
  bool _reconfigure = false;
  String? _deviceKey;
  String? _error;

  bool get _setup => widget.flow.pairedMid == null || _reconfigure;

  @override
  void dispose() {
    _cancellation?.cancel();
    _mid.dispose();
    _extensionID.dispose();
    super.dispose();
  }

  Future<void> _prepare() async {
    if (_busy || !(_form.currentState?.validate() ?? false)) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final key = await widget.flow.prepare(_mid.text, _extensionID.text);
      if (mounted) setState(() => _deviceKey = key);
    } on Exception {
      if (mounted) setState(() => _error = '无法保存扩展配对，请检查账号和系统安全存储');
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _import() async {
    if (_busy) return;
    final cancellation = RequestCancellation();
    _cancellation = cancellation;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.flow.run(cancellation);
      if (mounted && !cancellation.isCancelled) Navigator.of(context).pop();
    } on BrowserCookieImportError catch (error) {
      if (mounted) setState(() => _error = error.message);
    } on Exception {
      if (mounted) setState(() => _error = '浏览器登录失败，请检查扩展连接和 B 站会话');
    } finally {
      _cancellation = null;
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final key = _deviceKey;
    final colors = Theme.of(context).colorScheme;
    return AlertDialog(
      title: const Text('从浏览器登录'),
      scrollable: true,
      content: SizedBox(
        width: 360,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            if (key != null) ...[
              const Text('复制设备密钥，重启哔帆后在扩展设置中完成配对。'),
              const SizedBox(height: 12),
              SelectableText(key),
            ] else if (_setup) ...[
              const Text(
                '填写浏览器当前登录的 B 站账号 UID，以及 Chrome 或 Edge 扩展管理页中的本地扩展 ID。',
              ),
              const SizedBox(height: 12),
              Form(
                key: _form,
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    TextFormField(
                      controller: _mid,
                      enabled: !_busy,
                      keyboardType: TextInputType.number,
                      decoration: const InputDecoration(labelText: 'B 站账号 UID'),
                      validator: (value) {
                        final mid = value?.trim() ?? '';
                        final number = BigInt.tryParse(mid);
                        if (!RegExp(r'^[1-9][0-9]{0,19}$').hasMatch(mid) ||
                            number == null ||
                            number.bitLength > 64) {
                          return '请输入有效的 B 站账号 UID';
                        }
                        return null;
                      },
                    ),
                    TextFormField(
                      controller: _extensionID,
                      enabled: !_busy,
                      autocorrect: false,
                      decoration: const InputDecoration(labelText: '扩展 ID'),
                      validator: (value) =>
                          ExtensionPairingConfig.originForChromiumId(
                                value ?? '',
                              ) ==
                              null
                          ? '请输入 32 位扩展 ID'
                          : null,
                    ),
                  ],
                ),
              ),
            ] else ...[
              Text('账号 UID ${widget.flow.pairedMid}'),
              SelectableText('扩展后端 ${widget.flow.address}'),
              const SizedBox(height: 12),
              const Text(
                '请在浏览器登录该 B 站账号。点击导入后，使用设备密钥连接扩展。两分钟内，扩展可以将该账号的网页登录凭据交给哔帆。',
              ),
              if (_busy) ...[
                const SizedBox(height: 12),
                const LinearProgressIndicator(),
                const SizedBox(height: 8),
                const Text('等待浏览器扩展'),
              ],
            ],
            if (_error case final error?) ...[
              const SizedBox(height: 12),
              Text(error, style: TextStyle(color: colors.error)),
            ],
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: () {
            _cancellation?.cancel();
            Navigator.of(context).pop();
          },
          child: Text(key == null ? '取消' : '关闭'),
        ),
        if (!_setup && key == null)
          TextButton(
            onPressed: _busy ? null : () => setState(() => _reconfigure = true),
            child: const Text('更换扩展'),
          ),
        if (key != null)
          FilledButton(
            onPressed: () => Clipboard.setData(ClipboardData(text: key)),
            child: const Text('复制设备密钥'),
          )
        else
          FilledButton(
            onPressed: _busy ? null : (_setup ? _prepare : _import),
            child: Text(_setup ? '生成设备密钥' : '导入登录'),
          ),
      ],
    );
  }
}
