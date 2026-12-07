import 'dart:convert';

import '../../../core/platform/extension_pairing_config.dart';
import '../../../core/storage/credential_store.dart';

/// The browser owns the secret. Desktop stores the approved digest and account.
final class BiliExtensionPairingStore {
  const BiliExtensionPairingStore(this._credentials);

  final CredentialStore _credentials;
  static Future<void> _writeQueue = Future<void>.value();

  Future<ExtensionPairingConfig?> read() async {
    final saved = await _credentials.read();
    if (saved == null) return null;
    return ExtensionPairingConfig.fromJson(jsonDecode(saved));
  }

  Future<void> saveApproved(ExtensionPairingConfig pairing) =>
      _serialize(() => _credentials.write(jsonEncode(pairing.toJson())));

  Future<bool> revokeIfCurrent(ExtensionPairingConfig expected) =>
      _serialize(() async {
        final saved = ExtensionPairingConfig.fromJson(
          jsonDecode((await _credentials.read()) ?? 'null'),
        );
        if (saved?.deviceRecord != expected.deviceRecord ||
            saved?.platformAccountId != expected.platformAccountId) {
          return false;
        }
        await _credentials.delete();
        return true;
      });

  Future<T> _serialize<T>(Future<T> Function() operation) {
    final result = _writeQueue.then((_) => operation());
    _writeQueue = result.then<void>(
      (_) {},
      onError: (Object _, StackTrace _) {},
    );
    return result;
  }
}
