import 'dart:async';

import 'package:bili_api/bili_api.dart';

import '../bilisail_source/browser_login.dart';
import '../bilisail_source/data_adapter.dart';
import '../core/network/api_requests.dart';
import '../core/platform/extension_pairing_config.dart';
import '../core/platform/go_backend_process.dart';
import '../domain/request_cancellation.dart';
import '../shared/application/browser_connection.dart';
import '../features/auth/data/session_repository.dart';
import '../features/auth/domain/auth_repository.dart';
import '../features/bili_recommendation/data/bili_extension_pairing_store.dart';

final class BrowserExtensionConnection {
  BrowserExtensionConnection({
    required this.backend,
    required this.session,
    required this.requests,
    required this.api,
    required this.credentials,
  }) {
    _subscription = session.changes.listen((auth) {
      unawaited(_serialize(() => _restore(auth)).catchError((Object _) {}));
    });
  }

  final GoBackendProcess backend;
  final SessionRepository session;
  final ApiRequests requests;
  final BiliApiClient api;
  final BiliExtensionPairingStore credentials;
  late final StreamSubscription<AuthState> _subscription;
  Future<void> _queue = Future.value();
  bool _closed = false;

  BrowserConnection get connection =>
      BrowserConnection(find: _find, run: _approve);
  BrowserConnection get login =>
      BrowserConnection(find: _find, run: _importLogin);

  Future<ExtensionPairingConfig?> _find(RequestCancellation cancellation) =>
      backend.readExtensionProposal(cancellation: cancellation);

  Future<void> _serialize(Future<void> Function() operation) {
    final task = _queue.then((_) => operation());
    _queue = task.then((_) {}, onError: (Object _, StackTrace _) {});
    return task;
  }

  bool _current(AuthState auth, int epoch) =>
      !_closed &&
      identical(session.current, auth) &&
      requests.sessionEpoch == epoch;

  Future<void> _verify(
    AuthState auth,
    int epoch,
    ExtensionPairingConfig pairing,
    RequestCancellation cancellation,
  ) async {
    if (!auth.isSignedIn || auth.mid != pairing.platformAccountId) {
      throw const BrowserCookieImportError('浏览器和哔帆需要登录同一个 B 站账号');
    }
    final nav = await requests.run(
      (context) => api.getNav(context: context),
      cancellation: cancellation,
    );
    if (cancellation.isCancelled ||
        !_current(auth, epoch) ||
        !nav.isLogin ||
        nav.mid != pairing.platformAccountId) {
      throw const BrowserCookieImportError('当前 B 站登录已改变，请重新确认');
    }
  }

  Future<void> _restore(AuthState auth) async {
    final epoch = requests.sessionEpoch;
    if (!_current(auth, epoch)) return;
    if (!auth.isSignedIn) {
      await backend.revokeBundledExtension();
      return;
    }
    final saved = await credentials.read();
    if (!_current(auth, epoch)) return;
    if (saved?.origin != ExtensionPairingConfig.bundledOrigin ||
        saved?.platformAccountId != auth.mid) {
      await backend.revokeBundledExtension();
      return;
    }
    final pairing = saved!;
    final cancellation = RequestCancellation();
    try {
      await _verify(auth, epoch, pairing, cancellation);
      await backend.configureBundledExtension(
        pairing,
        cancellation: cancellation,
      );
      if (_current(auth, epoch)) {
        await backend.activateExtension(
          pairing,
          managed: true,
          isCurrent: () => _current(auth, epoch),
        );
      }
    } on Exception {
      await backend.revokeBundledExtension();
      rethrow;
    }
  }

  Future<void> _checkProposal(
    ExtensionPairingConfig proposal,
    RequestCancellation cancellation,
  ) async {
    final latest = await _find(cancellation);
    if (latest?.platformAccountId != proposal.platformAccountId ||
        latest?.deviceRecord != proposal.deviceRecord) {
      throw const BrowserCookieImportError('扩展请求已变化，请确认新的连接请求');
    }
  }

  Future<void> _approve(
    ExtensionPairingConfig proposal,
    RequestCancellation cancellation,
  ) => _serialize(() async {
    final auth = session.current;
    final epoch = requests.sessionEpoch;
    await _verify(auth, epoch, proposal, cancellation);
    await _checkProposal(proposal, cancellation);
    if (!_current(auth, epoch) || cancellation.isCancelled) {
      throw const BrowserCookieImportError('当前 B 站登录已改变，请重新确认');
    }
    await backend.configureBundledExtension(
      proposal,
      cancellation: cancellation,
    );
    try {
      await credentials.saveApproved(proposal);
      if (_current(auth, epoch) && !cancellation.isCancelled) {
        await backend.activateExtension(
          proposal,
          managed: true,
          isCurrent: () => _current(auth, epoch) && !cancellation.isCancelled,
        );
        return;
      }
      await credentials.revokeIfCurrent(proposal);
      throw const BrowserCookieImportError('连接已取消，请重新确认');
    } on Exception {
      await credentials.revokeIfCurrent(proposal);
      await backend.revokeBundledExtension();
      rethrow;
    }
  });

  Future<void> _importLogin(
    ExtensionPairingConfig proposal,
    RequestCancellation cancellation,
  ) => _serialize(() async {
    final auth = session.current;
    final epoch = requests.sessionEpoch;
    if (auth.isSignedIn || auth.isBusy || cancellation.isCancelled) {
      throw const BrowserCookieImportError('请先结束当前登录');
    }
    await _checkProposal(proposal, cancellation);
    if (!_current(auth, epoch)) {
      throw const BrowserCookieImportError('登录状态已改变，请重试');
    }
    var importing = false;
    var completed = false;
    final subscription = session.changes.listen((next) {
      if ((!importing && !identical(next, auth)) ||
          (next.isSignedIn && next.mid != proposal.platformAccountId)) {
        cancellation.cancel();
      }
    });
    try {
      await backend.configureBundledExtension(
        proposal,
        cancellation: cancellation,
      );
      await backend.importBrowserCookie(
        cancellation: cancellation,
        accept: (bytes) async {
          importing = true;
          await BiliSailBrowserLogin(session).importCookie(
            account: BiliSailAccount.fromVerifiedMid(
              proposal.platformAccountId,
            ),
            bytes: bytes,
            cancellation: cancellation,
          );
        },
      );
      if (cancellation.isCancelled ||
          !session.current.isSignedIn ||
          session.current.mid != proposal.platformAccountId) {
        throw const BrowserCookieImportError('浏览器登录已取消或账号已改变');
      }
      await credentials.saveApproved(proposal);
      completed = true;
      await backend.activateExtension(
        proposal,
        managed: true,
        isCurrent: () =>
            !_closed &&
            !cancellation.isCancelled &&
            session.current.isSignedIn &&
            session.current.mid == proposal.platformAccountId,
      );
    } finally {
      await subscription.cancel();
      if (!completed) await backend.revokeBundledExtension();
    }
  });

  Future<void> close() async {
    _closed = true;
    await _subscription.cancel();
  }
}
