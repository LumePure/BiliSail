final class ExtensionPairingConfig {
  const ExtensionPairingConfig({
    required this.deviceRecord,
    required this.origin,
    required this.sourceId,
    required this.accountId,
    required this.platformAccountId,
  });

  final String deviceRecord;
  final String origin;
  final String sourceId;
  final String accountId;
  final String platformAccountId;

  static final _chromiumExtensionId = RegExp(r'^[a-p]{32}$');
  static const _chromiumOriginPrefix = 'chrome-extension://';

  static String? originForChromiumId(String id) {
    final normalized = id.trim();
    return _chromiumExtensionId.hasMatch(normalized)
        ? '$_chromiumOriginPrefix$normalized'
        : null;
  }

  Map<String, Object?> toJson() => {
    'version': 1,
    'deviceRecord': deviceRecord,
    'origin': origin,
    'sourceId': sourceId,
    'accountId': accountId,
    'platformAccountId': platformAccountId,
  };

  static ExtensionPairingConfig? fromJson(Object? value) {
    if (value == null) return null;
    if (value is! Map<String, Object?> || value['version'] != 1) {
      throw const FormatException('Invalid extension pairing record.');
    }
    final record = value['deviceRecord'];
    final origin = value['origin'];
    final source = value['sourceId'];
    final account = value['accountId'];
    final mid = value['platformAccountId'];
    if (record is! String ||
        !RegExp(r'^[0-9a-f]{12}:[0-9a-f]{64}$').hasMatch(record) ||
        origin is! String ||
        !origin.startsWith(_chromiumOriginPrefix) ||
        !_chromiumExtensionId.hasMatch(
          origin.substring(_chromiumOriginPrefix.length),
        ) ||
        source != 'bilibili' ||
        mid is! String ||
        !RegExp(r'^[1-9][0-9]{0,19}$').hasMatch(mid) ||
        account != 'bilibili-$mid') {
      throw const FormatException('Invalid extension pairing record.');
    }
    return ExtensionPairingConfig(
      deviceRecord: record,
      origin: origin,
      sourceId: source as String,
      accountId: account as String,
      platformAccountId: mid,
    );
  }
}
