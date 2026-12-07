import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/platform/extension_pairing_config.dart';
import '../../domain/request_cancellation.dart';

final browserLoginImportProvider = Provider<BrowserConnection?>((ref) => null);
final browserExtensionConnectionProvider = Provider<BrowserConnection?>(
  (ref) => null,
);

final class BrowserConnection {
  const BrowserConnection({required this.find, required this.run});

  final Future<ExtensionPairingConfig?> Function(RequestCancellation) find;
  final Future<void> Function(ExtensionPairingConfig, RequestCancellation) run;
}
