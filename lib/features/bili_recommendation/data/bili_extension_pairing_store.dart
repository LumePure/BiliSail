import 'dart:convert';
import 'dart:math';

import 'package:crypto/crypto.dart';

import '../../../bilisail_source/data_adapter.dart';
import '../../../core/platform/extension_pairing_config.dart';
import '../../../core/storage/credential_store.dart';

final class GeneratedBiliExtensionPairing {
  const GeneratedBiliExtensionPairing({
    required this.oneTimeKey,
    required this.configuration,
  });

  final String oneTimeKey;
  final ExtensionPairingConfig configuration;
}

/// Persists only the key digest and account scope; the secret is returned once.
final class BiliExtensionPairingStore {
  const BiliExtensionPairingStore(this._credentials);

  final CredentialStore _credentials;
  static Future<void> _writeQueue = Future<void>.value();

  Future<ExtensionPairingConfig?> read() async {
    final saved = await _credentials.read();
    if (saved == null) return null;
    return ExtensionPairingConfig.fromJson(jsonDecode(saved));
  }

  Future<GeneratedBiliExtensionPairing> generateForVerifiedMid(
    String verifiedMid, {
    required String extensionId,
  }) => generateForBrowserLogin(verifiedMid, extensionId: extensionId);

  /// The claimed MID only restricts the import until login verifies it.
  Future<GeneratedBiliExtensionPairing> generateForBrowserLogin(
    String requestedMid, {
    required String extensionId,
  }) => _serialize(() async {
    final account = BiliSailAccount.fromVerifiedMid(requestedMid);
    final origin = ExtensionPairingConfig.originForChromiumId(extensionId);
    if (origin == null) throw const FormatException('Invalid extension ID.');
    final random = Random.secure();
    final keyId = _randomHex(random, 6);
    final secret = _randomHex(random, 32);
    final digest = sha256.convert(utf8.encode(secret)).toString();
    final configuration = ExtensionPairingConfig(
      deviceRecord: '$keyId:$digest',
      origin: origin,
      sourceId: bilisailSourceId,
      accountId: account.accountId,
      platformAccountId: account.platformAccountId,
    );
    await _credentials.write(jsonEncode(configuration.toJson()));
    return GeneratedBiliExtensionPairing(
      oneTimeKey: 'obc_ext_$keyId.$secret',
      configuration: configuration,
    );
  });

  Future<void> revoke() => _serialize(_credentials.delete);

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

  static String _randomHex(Random random, int byteCount) => List.generate(
    byteCount,
    (_) => random.nextInt(256).toRadixString(16).padLeft(2, '0'),
  ).join();
}
