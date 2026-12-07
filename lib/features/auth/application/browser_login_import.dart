import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../domain/request_cancellation.dart';

final browserLoginImportProvider = Provider<BrowserLoginImport?>((ref) => null);

final class BrowserLoginImport {
  const BrowserLoginImport({
    required this.address,
    required this.pairedMid,
    required this.prepare,
    required this.run,
  });

  final Uri address;
  final String? pairedMid;
  final Future<String> Function(String mid, String extensionId) prepare;
  final Future<void> Function(RequestCancellation cancellation) run;
}
