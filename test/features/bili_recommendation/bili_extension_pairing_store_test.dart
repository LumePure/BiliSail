import 'package:bilisail/core/platform/extension_pairing_config.dart';
import 'package:bilisail/core/storage/credential_store.dart';
import 'package:bilisail/features/bili_recommendation/data/bili_extension_pairing_store.dart';
import 'package:flutter_test/flutter_test.dart';

const _extensionId = 'abcdefghijklmnopabcdefghijklmnop';

void main() {
  test('restores the exact Origin of a locally loaded Chromium extension', () {
    final config = ExtensionPairingConfig.fromJson({
      'version': 1,
      'deviceRecord': '0123456789ab:${List.filled(64, 'a').join()}',
      'origin': 'chrome-extension://$_extensionId',
      'sourceId': 'bilibili',
      'accountId': 'bilibili-42',
      'platformAccountId': '42',
    });
    expect(config?.origin, 'chrome-extension://$_extensionId');
  });

  test(
    'Chrome pairing stores only a digest bound to the verified MID',
    () async {
      final credentials = _MemoryCredentials();
      final store = BiliExtensionPairingStore(credentials);
      final generated = await store.generateForVerifiedMid(
        '42',
        extensionId: _extensionId,
      );
      final restored = await store.read();

      expect(generated.oneTimeKey, startsWith('obc_ext_'));
      expect(generated.configuration.accountId, 'bilibili-42');
      expect(
        generated.configuration.origin,
        'chrome-extension://$_extensionId',
      );
      expect(restored?.deviceRecord, generated.configuration.deviceRecord);
      expect(
        credentials.value,
        isNot(contains(generated.oneTimeKey.split('.').last)),
      );
    },
  );

  test('pairing config rejects a dynamic Firefox origin', () {
    final digest = List.filled(64, 'a').join();
    expect(
      () => ExtensionPairingConfig.fromJson({
        'version': 1,
        'deviceRecord': '0123456789ab:$digest',
        'origin': 'moz-extension://00000000-0000-0000-0000-000000000000',
        'sourceId': 'bilibili',
        'accountId': 'bilibili-42',
        'platformAccountId': '42',
      }),
      throwsFormatException,
    );
  });

  test('stale account completion cannot revoke a newer pairing', () async {
    final credentials = _MemoryCredentials();
    final store = BiliExtensionPairingStore(credentials);
    final oldPairing = await store.generateForVerifiedMid(
      '42',
      extensionId: _extensionId,
    );
    final newPairing = await store.generateForVerifiedMid(
      '43',
      extensionId: _extensionId,
    );

    expect(await store.revokeIfCurrent(oldPairing.configuration), isFalse);
    expect((await store.read())?.accountId, 'bilibili-43');
    expect(await store.revokeIfCurrent(newPairing.configuration), isTrue);
    expect(await store.read(), isNull);
  });
}

final class _MemoryCredentials implements CredentialStore {
  String? value;

  @override
  Future<String?> read() async => value;

  @override
  Future<void> write(String value) async => this.value = value;

  @override
  Future<void> delete() async => value = null;
}
