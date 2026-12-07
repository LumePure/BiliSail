import 'dart:convert';

import 'package:bilisail/bilisail_source/browser_login.dart';
import 'package:bilisail/bilisail_source/data_adapter.dart';
import 'package:bilisail/domain/request_cancellation.dart';
import 'package:bilisail/features/auth/domain/auth_repository.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final account = BiliSailAccount.fromVerifiedMid('42');

  test(
    'mismatched nav identity never opens the BiliSail login transaction',
    () async {
      final auth = _Auth();
      final login = BiliSailBrowserLogin(
        auth,
        verifyCookies: (_, _) async => '43',
      );
      await expectLater(
        login.importCookie(
          account: account,
          bytes: utf8.encode('SESSDATA=fixture-value; DedeUserID=42'),
          cancellation: RequestCancellation(),
        ),
        throwsA(isA<BiliSailSourceFailure>()),
      );
      expect(auth.started, isFalse);
    },
  );

  test(
    'matching browser login delegates secure commit to existing auth',
    () async {
      final auth = _Auth();
      final login = BiliSailBrowserLogin(
        auth,
        verifyCookies: (cookies, _) async {
          expect(cookies.map((cookie) => cookie.name), [
            'SESSDATA',
            'DedeUserID',
          ]);
          expect(
            cookies.every(
              (cookie) =>
                  cookie.hostOnly &&
                  cookie.secure &&
                  cookie.domain == 'api.bilibili.com',
            ),
            isTrue,
          );
          return '42';
        },
      );
      final result = await login.importCookie(
        account: account,
        bytes: utf8.encode(
          'SESSDATA=fixture-value; DedeUserID=42; other=discard',
        ),
        cancellation: RequestCancellation(),
      );
      expect(result.mid, '42');
      expect(auth.started, isTrue);
      expect(auth.expectedMid, '42');
    },
  );
}

class _Auth implements WebAuthRepository {
  @override
  AuthState current = const AuthState();
  bool started = false;
  String? expectedMid;

  @override
  WebLoginAttempt beginWebLogin() {
    started = true;
    return WebLoginAttempt();
  }

  @override
  Future<void> completeWebLogin(
    WebLoginAttempt attempt,
    List<LoginCookie> cookies,
  ) async {
    current = const AuthState(status: AuthStatus.signedIn, mid: '42');
  }

  @override
  Future<void> completeWebLoginForAccount(
    WebLoginAttempt attempt,
    List<LoginCookie> cookies, {
    required String expectedMid,
  }) async {
    this.expectedMid = expectedMid;
    await completeWebLogin(attempt, cookies);
  }

  @override
  Never noSuchMethod(Invocation invocation) =>
      throw UnsupportedError(invocation.memberName.toString());
}
