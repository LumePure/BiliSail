import 'dart:convert';

import 'package:bili_api/bili_api.dart';

import '../domain/request_cancellation.dart';
import '../features/auth/domain/auth_repository.dart';
import 'data_adapter.dart';

typedef BrowserCookieVerifier = Future<String?> Function(
  List<LoginCookie> cookies,
  RequestCancellation cancellation,
);

/// Opt-in import for a signed-out BiliSail session. The caller must obtain
/// consent before requesting a browser Cookie, and dispose of the request bytes.
final class BiliSailBrowserLogin {
  BiliSailBrowserLogin(this._auth, {BrowserCookieVerifier? verifyCookies})
    : _verifyCookies = verifyCookies ?? _readBilibiliIdentity;

  final WebAuthRepository _auth;
  final BrowserCookieVerifier _verifyCookies;

  Future<AuthState> importCookie({
    required BiliSailAccount account,
    required List<int> bytes,
    required RequestCancellation cancellation,
  }) async {
    final initial = _auth.current;
    if (initial.status != AuthStatus.guest &&
        initial.status != AuthStatus.failed &&
        initial.status != AuthStatus.expired) {
      throw const BiliSailSourceFailure(
        'login_unavailable',
        'Finish or sign out of the current BiliSail session first.',
      );
    }
    _checkCancellation(cancellation);
    final cookies = _parseCookieHeader(bytes, account.platformAccountId);
    final mid = await _verifyCookies(cookies, cancellation);
    _checkCancellation(cancellation);
    if (mid != account.platformAccountId) {
      throw const BiliSailSourceFailure(
        'account_scope_mismatch',
        'Browser login does not match the paired Bilibili account.',
      );
    }
    if (!identical(_auth.current, initial)) {
      throw const BiliSailSourceFailure(
        'login_unavailable',
        'The BiliSail account changed during browser authentication.',
      );
    }
    final attempt = _auth.beginWebLogin();
    if (attempt == null) {
      throw const BiliSailSourceFailure(
        'login_unavailable',
        'BiliSail cannot begin login now.',
      );
    }
    final removeListener = cancellation.onCancel(_auth.cancelSignIn);
    try {
      await _auth.completeWebLoginForAccount(
        attempt,
        cookies,
        expectedMid: account.platformAccountId,
      );
      _checkCancellation(cancellation);
      final current = _auth.current;
      if (!current.isSignedIn || current.mid != account.platformAccountId) {
        throw const BiliSailSourceFailure(
          'login_rejected',
          'BiliSail could not commit the browser login.',
        );
      }
      return current;
    } finally {
      removeListener();
    }
  }
}

List<LoginCookie> _parseCookieHeader(List<int> bytes, String expectedMID) {
  const invalid = BiliSailSourceFailure(
    'invalid_browser_session',
    'The browser did not provide a usable Bilibili session.',
  );
  if (bytes.isEmpty ||
      bytes.length > 16 * 1024 ||
      bytes.any((byte) => byte < 0x20 || byte > 0x7e)) {
    throw invalid;
  }
  // The legacy header has no original domain, path or expiry attributes.
  // Limit imported values to the HTTPS API host instead of widening scope.
  const allowed = {'SESSDATA', 'bili_jct', 'DedeUserID'};
  final cookies = <String, LoginCookie>{};
  for (final field in ascii.decode(bytes).split(';')) {
    final separator = field.indexOf('=');
    if (separator <= 0) throw invalid;
    final name = field.substring(0, separator).trim();
    if (!allowed.contains(name)) continue;
    final value = field.substring(separator + 1).trim();
    if (cookies.containsKey(name) || value.isEmpty || value.length > 8192) {
      throw invalid;
    }
    cookies[name] = LoginCookie(
      name: name,
      value: value,
      domain: 'api.bilibili.com',
      path: '/',
      hostOnly: true,
      secure: true,
    );
  }
  if (!cookies.containsKey('SESSDATA') ||
      cookies['DedeUserID']?.value != expectedMID) {
    throw invalid;
  }
  return List.unmodifiable(cookies.values);
}

Future<String?> _readBilibiliIdentity(
  List<LoginCookie> cookies,
  RequestCancellation cancellation,
) async {
  final client = BiliApiClient();
  final signal = ApiCancellation();
  final removeListener = cancellation.onCancel(signal.cancel);
  try {
    client.cookieJar.receive(Uri.https('api.bilibili.com', '/'), [
      for (final cookie in cookies)
        '${cookie.name}=${cookie.value}; Path=/; Secure',
    ]);
    final nav = await client.getNav(
      context: ApiRequestContext(
        cancellation: signal,
        deadline: DateTime.now().add(const Duration(seconds: 25)),
      ),
    );
    return nav.isLogin ? nav.mid : null;
  } finally {
    removeListener();
    client.cookieJar.clear();
    client.close();
  }
}

void _checkCancellation(RequestCancellation cancellation) {
  if (cancellation.isCancelled) {
    throw const BiliSailSourceFailure(
      'cancelled',
      'Browser login was cancelled.',
    );
  }
}
