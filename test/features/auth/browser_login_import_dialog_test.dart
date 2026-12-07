import 'dart:async';

import 'package:bilisail/core/platform/extension_pairing_config.dart';
import 'package:bilisail/shared/application/browser_connection.dart';
import 'package:bilisail/shared/ui/browser_connection_dialog.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

void main() {
  testWidgets('browser login imports on confirmation and cancels when closed', (
    tester,
  ) async {
    final completion = Completer<void>();
    RequestCancellation? cancellation;
    await tester.pumpWidget(
      MaterialApp(
        home: Builder(
          builder: (context) => Scaffold(
            body: TextButton(
              onPressed: () => showDialog<void>(
                context: context,
                builder: (_) => BrowserConnectionDialog(
                  flow: BrowserConnection(
                    find: (_) async => const ExtensionPairingConfig(
                      deviceRecord: 'fixture',
                      origin: ExtensionPairingConfig.bundledOrigin,
                      sourceId: 'bilibili',
                      accountId: 'bilibili-42',
                      platformAccountId: '42',
                    ),
                    run: (proposal, request) {
                      expect(proposal.platformAccountId, '42');
                      cancellation = request;
                      return completion.future;
                    },
                  ),
                ),
              ),
              child: const Text('打开'),
            ),
          ),
        ),
      ),
    );
    await tester.tap(find.text('打开'));
    await tester.pumpAndSettle();
    expect(cancellation, isNull);
    await tester.tap(find.text('导入登录'));
    await tester.pump();
    expect(find.text('等待浏览器扩展'), findsOneWidget);
    final request = cancellation!;
    expect(request.isCancelled, isFalse);
    await tester.tap(find.text('取消'));
    await tester.pumpAndSettle();
    expect(request.isCancelled, isTrue);
    completion.complete();
    await tester.pumpAndSettle();
    expect(find.text('打开'), findsOneWidget);
  });
}
