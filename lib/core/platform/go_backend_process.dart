import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'package:flutter/services.dart';
import 'package:path/path.dart' as path;

import '../../domain/request_cancellation.dart';
import 'extension_pairing_config.dart';
import '../network/go_backend_api_client.dart';
import '../storage/credential_store.dart';

enum GoBackendProcessState { ready, blocked, stopped }

enum GoBackendBlockReason {
  executableNotConfigured,
  packagedExecutableUnavailable,
  packagedExecutableNotFound,
  invalidExecutablePath,
  executableNotFound,
  credentialStoreUnavailable,
  processStartFailed,
  startupTimedOut,
  invalidReadinessAddress,
  serviceHandshakeFailed,
  bilibiliSourceMissing,
  processExited,
}

final class GoBackendProcessStatus {
  const GoBackendProcessStatus._({
    required this.state,
    this.reason,
    required this.message,
    this.diagnostic,
  });

  const GoBackendProcessStatus.ready()
    : this._(state: GoBackendProcessState.ready, message: '本机推荐服务已就绪');

  const GoBackendProcessStatus.blocked(
    GoBackendBlockReason reason,
    String message, {
    String? diagnostic,
  }) : this._(
         state: GoBackendProcessState.blocked,
         reason: reason,
         message: message,
         diagnostic: diagnostic,
       );

  const GoBackendProcessStatus.stopped()
    : this._(state: GoBackendProcessState.stopped, message: '本机推荐服务已停止');

  final GoBackendProcessState state;
  final GoBackendBlockReason? reason;
  final String message;
  final String? diagnostic;

  bool get isReady => state == GoBackendProcessState.ready;
}

final class GoBackendProcess {
  GoBackendProcess._({required this._status, this._process});

  static const executableEnvironmentKey = 'BILISAIL_BACKEND_EXECUTABLE';
  static const localExtensionPort = 18420;
  static const _localExtensionPairingRoute = '/api/v1/local-extension/pairing';
  static const _androidBackendChannel = MethodChannel('bilisail/go_backend');
  static const _apiTokenEnvironmentKey = 'BILISAIL_API_TOKEN';
  static const _principalIDEnvironmentKey = 'BILISAIL_PRINCIPAL_ID';
  static const _allowedSourcesEnvironmentKey = 'BILISAIL_ALLOWED_SOURCES';
  static const _extensionRecordEnvironmentKey =
      'BILISAIL_EXTENSION_DEVICE_RECORD';
  static const _extensionOriginEnvironmentKey = 'BILISAIL_EXTENSION_ORIGIN';
  static const _extensionSourceEnvironmentKey = 'BILISAIL_EXTENSION_SOURCE';
  static const _extensionAccountEnvironmentKey = 'BILISAIL_EXTENSION_ACCOUNT';
  static const _extensionSessionEpochEnvironmentKey =
      'BILISAIL_EXTENSION_SESSION_EPOCH';
  static const _databaseFileName = 'runtime.sqlite';
  static const _startupTimeout = Duration(seconds: 10);
  static const _shutdownTimeout = Duration(seconds: 10);

  final StreamController<GoBackendProcessStatus> _changes =
      StreamController<GoBackendProcessStatus>.broadcast();
  Process? _process;
  GoBackendApiClient? _apiClient;
  Uri? _baseUri;
  StreamSubscription<String>? _stdoutSubscription;
  StreamSubscription<String>? _stderrSubscription;
  Future<void>? _closing;
  bool _isClosing = false;
  GoBackendProcessStatus _status;
  int _cookieWindowID = 0;
  _CookieWindow? _cookieWindow;
  Future<void> _commandQueue = Future<void>.value();

  GoBackendProcessStatus get status => _status;
  Stream<GoBackendProcessStatus> get changes => _changes.stream;
  GoBackendApiClient? get apiClient => _apiClient;
  Uri? get address => _baseUri;

  static Future<GoBackendProcess> start({
    String? executablePath,
    required CredentialStore credentials,
    required Directory databaseDirectory,
    ExtensionPairingConfig? extensionPairing,
    bool manageBundledExtension = false,
    Duration startupTimeout = _startupTimeout,
  }) async {
    final configuredPath =
        executablePath ?? Platform.environment[executableEnvironmentKey];
    final usesPackagedPath = configuredPath == null;
    final resolvedPath = configuredPath ?? await _packagedExecutablePath();
    final normalizedPath = resolvedPath?.trim() ?? '';
    if (normalizedPath.isEmpty) {
      return GoBackendProcess._(
        status: usesPackagedPath
            ? const GoBackendProcessStatus.blocked(
                GoBackendBlockReason.packagedExecutableUnavailable,
                '当前平台未提供可启动的本机 Go 服务。',
              )
            : const GoBackendProcessStatus.blocked(
                GoBackendBlockReason.executableNotConfigured,
                '本机 Go 服务未配置。开发构建可设置 BILISAIL_BACKEND_EXECUTABLE。',
              ),
      );
    }
    if (!path.isAbsolute(normalizedPath) || _isShellLauncher(normalizedPath)) {
      return GoBackendProcess._(
        status: const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.invalidExecutablePath,
          '本机 Go 服务路径必须是原生可执行文件的绝对路径。',
        ),
      );
    }
    if (!await File(normalizedPath).exists()) {
      return GoBackendProcess._(
        status: usesPackagedPath
            ? GoBackendProcessStatus.blocked(
                GoBackendBlockReason.packagedExecutableNotFound,
                '当前安装包未包含 bilisaild。请安装包含本机服务的构建版本。',
                diagnostic: normalizedPath,
              )
            : GoBackendProcessStatus.blocked(
                GoBackendBlockReason.executableNotFound,
                '找不到配置的 bilisaild 文件。请检查路径并重启 BiliSail。',
                diagnostic: normalizedPath,
              ),
      );
    }

    try {
      await databaseDirectory.create(recursive: true);
    } on FileSystemException {
      return GoBackendProcess._(
        status: const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.processStartFailed,
          '无法创建本机推荐服务的数据目录。',
        ),
      );
    }

    final String token;
    try {
      final saved = await credentials.read();
      if (saved == null) {
        token = _newToken();
        await credentials.write(token);
      } else if (saved.length >= 32 && !saved.contains(RegExp(r'\s'))) {
        token = saved;
      } else {
        return GoBackendProcess._(
          status: const GoBackendProcessStatus.blocked(
            GoBackendBlockReason.credentialStoreUnavailable,
            '本机服务凭据无效，无法安全启动推荐服务。',
          ),
        );
      }
    } on Exception {
      return GoBackendProcess._(
        status: const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.credentialStoreUnavailable,
          '系统安全存储不可用，未启动本机推荐服务。',
        ),
      );
    }

    final Process process;
    try {
      final childEnvironment = <String, String>{
        _apiTokenEnvironmentKey: token,
        _principalIDEnvironmentKey: 'bilisail-local',
        _allowedSourcesEnvironmentKey: 'bilibili',
      };
      if (extensionPairing != null) {
        childEnvironment
          ..[_extensionRecordEnvironmentKey] = extensionPairing.deviceRecord
          ..[_extensionOriginEnvironmentKey] = extensionPairing.origin
          ..[_extensionSourceEnvironmentKey] = extensionPairing.sourceId
          ..[_extensionAccountEnvironmentKey] = extensionPairing.accountId
          ..[_extensionSessionEpochEnvironmentKey] = _newToken();
      }
      if (manageBundledExtension) {
        childEnvironment['BILISAIL_MANAGED_EXTENSION'] = '1';
      }
      if (Platform.isWindows) {
        final systemRoot =
            Platform.environment['SystemRoot'] ??
            Platform.environment['SYSTEMROOT'];
        if (systemRoot != null) childEnvironment['SystemRoot'] = systemRoot;
        final windowsDirectory = Platform.environment['WINDIR'];
        if (windowsDirectory != null) {
          childEnvironment['WINDIR'] = windowsDirectory;
        }
      }
      process = await Process.start(
        normalizedPath,
        [
          '--listen=127.0.0.1:${manageBundledExtension ? localExtensionPort : 0}',
          '--db=${path.join(databaseDirectory.path, _databaseFileName)}',
        ],
        environment: childEnvironment,
        includeParentEnvironment: false,
        runInShell: false,
      );
    } on ProcessException catch (error) {
      return GoBackendProcess._(
        status: GoBackendProcessStatus.blocked(
          GoBackendBlockReason.processStartFailed,
          '无法启动配置的本机 Go 服务。',
          diagnostic: error.message,
        ),
      );
    }

    final backend = GoBackendProcess._(
      status: const GoBackendProcessStatus.blocked(
        GoBackendBlockReason.startupTimedOut,
        '本机推荐服务正在启动。',
      ),
      process: process,
    );
    final readiness = Completer<Uri>();
    final stderrText = StringBuffer();
    final stderrDone = Completer<void>();
    backend._stdoutSubscription = process.stdout
        .transform(utf8.decoder)
        .transform(const LineSplitter())
        .listen((line) {
          if (line.startsWith('BILISAIL_COOKIE_OFFER ')) {
            unawaited(backend._acceptCookieOffer(line));
            return;
          }
          final importWindow = backend._cookieWindow;
          if (importWindow != null &&
              line == 'BILISAIL_COOKIE_WITHDRAWN ${importWindow.id}') {
            importWindow.cancellation.cancel();
            return;
          }
          if (!line.startsWith('BILISAIL_READY ')) return;
          final address = line.substring('BILISAIL_READY '.length).trim();
          final uri = Uri.tryParse('http://$address');
          if (uri == null ||
              uri.host != '127.0.0.1' ||
              uri.port <= 0 ||
              uri.path.isNotEmpty ||
              uri.hasQuery ||
              uri.hasFragment) {
            if (!readiness.isCompleted) {
              readiness.completeError(const _InvalidReadinessAddress());
            }
            return;
          }
          if (!readiness.isCompleted) readiness.complete(uri);
        });
    backend._stderrSubscription = process.stderr
        .transform(utf8.decoder)
        .transform(const LineSplitter())
        .listen(
          (line) {
            if (stderrText.length < 2048) {
              final remaining = 2048 - stderrText.length;
              stderrText.write(line.substring(0, min(line.length, remaining)));
              stderrText.write('\n');
            }
          },
          onDone: () {
            if (!stderrDone.isCompleted) stderrDone.complete();
          },
          onError: (Object _) {
            if (!stderrDone.isCompleted) stderrDone.complete();
          },
        );
    unawaited(
      process.exitCode.then((code) async {
        if (!readiness.isCompleted) {
          await stderrDone.future.timeout(
            const Duration(seconds: 1),
            onTimeout: () {},
          );
          readiness.completeError(
            _BackendExitedBeforeReady(code, stderrText.toString().trim()),
          );
        }
        if (!backend._isClosing) {
          backend._cookieWindow?.cancellation.cancel();
          backend._apiClient?.close();
          backend._apiClient = null;
          backend._setStatus(
            const GoBackendProcessStatus.blocked(
              GoBackendBlockReason.processExited,
              '本机推荐服务已意外退出。请重启 BiliSail。',
            ),
          );
        }
      }),
    );

    final Uri baseUri;
    try {
      baseUri = await readiness.future.timeout(startupTimeout);
    } on TimeoutException {
      await backend.close();
      backend._setStatus(
        const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.startupTimedOut,
          '本机推荐服务启动超时。请检查 bilisaild 版本后重启。',
        ),
      );
      return backend;
    } on _InvalidReadinessAddress {
      await backend.close();
      backend._setStatus(
        const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.invalidReadinessAddress,
          '本机 Go 服务返回了无效的回环地址。',
        ),
      );
      return backend;
    } on _BackendExitedBeforeReady catch (error) {
      await backend.close();
      final portBusy =
          manageBundledExtension &&
          error.diagnostic.contains('127.0.0.1:$localExtensionPort') &&
          (error.diagnostic.contains('address already in use') ||
              error.diagnostic.contains('Only one usage'));
      backend._setStatus(
        GoBackendProcessStatus.blocked(
          GoBackendBlockReason.processStartFailed,
          portBusy
              ? '本机端口 $localExtensionPort 已被占用。请退出正在运行的哔帆，再重开。'
              : '本机 Go 服务启动失败。',
          diagnostic: error.diagnostic.isEmpty
              ? 'bilisaild exited with code ${error.exitCode}'
              : error.diagnostic,
        ),
      );
      return backend;
    }

    final client = GoBackendApiClient(baseUri: baseUri, bearerToken: token);
    try {
      await client.request('GET', '/api/v1/recommendation-features');
      final sources = await client.request('GET', '/api/v1/sources');
      final sourceItems = sources['sources'];
      if (sourceItems is! List<Object?> ||
          !sourceItems.any(
            (source) =>
                source is Map<String, Object?> &&
                source['sourceId'] == 'bilibili',
          )) {
        throw const _MissingBilibiliSource();
      }
    } on GoBackendApiException {
      client.close();
      await backend.close();
      backend._setStatus(
        const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.serviceHandshakeFailed,
          '本机 Go 服务认证或 API 校验失败。',
        ),
      );
      return backend;
    } on _MissingBilibiliSource {
      client.close();
      await backend.close();
      backend._setStatus(
        const GoBackendProcessStatus.blocked(
          GoBackendBlockReason.bilibiliSourceMissing,
          '本机 Go 服务未登记 Bilibili 来源能力。',
        ),
      );
      return backend;
    }

    backend._apiClient = client;
    backend._baseUri = baseUri;
    backend._setStatus(const GoBackendProcessStatus.ready());
    return backend;
  }

  static Future<String?> _packagedExecutablePath() async {
    if (Platform.isAndroid) {
      final String? libraryDirectory;
      try {
        libraryDirectory = await _androidBackendChannel.invokeMethod<String>(
          'nativeLibraryDirectory',
        );
      } on MissingPluginException {
        return null;
      } on PlatformException {
        return null;
      }
      if (libraryDirectory == null || libraryDirectory.isEmpty) return null;
      return path.join(libraryDirectory, 'libbilisaild.so');
    }
    if (Platform.isWindows) {
      return path.join(
        path.dirname(Platform.resolvedExecutable),
        'bilisaild.exe',
      );
    }
    if (Platform.isMacOS || Platform.isLinux) {
      return path.join(path.dirname(Platform.resolvedExecutable), 'bilisaild');
    }
    return null;
  }

  static bool _isShellLauncher(String executablePath) {
    final extension = path.extension(executablePath).toLowerCase();
    return extension == '.bat' || extension == '.cmd' || extension == '.ps1';
  }

  static String _newToken() {
    final random = Random.secure();
    return base64Url
        .encode(List<int>.generate(32, (_) => random.nextInt(256)))
        .replaceAll('=', '');
  }

  void _setStatus(GoBackendProcessStatus status) {
    _status = status;
    if (!_changes.isClosed) _changes.add(status);
  }

  Future<void> close() => _closing ??= _close();

  Future<void> importBrowserCookie({
    required RequestCancellation cancellation,
    required Future<void> Function(List<int> bytes) accept,
  }) async {
    final process = _process;
    if (process == null || _isClosing || _cookieWindow != null) {
      throw const BrowserCookieImportError('本机浏览器登录暂不可用');
    }
    if (cancellation.isCancelled) return;
    final window = _CookieWindow(++_cookieWindowID, cancellation, accept);
    _cookieWindow = window;
    final stop = cancellation.onCancel(() {
      if (!window.result.isCompleted) {
        window.result.completeError(const BrowserCookieImportError('已取消浏览器登录'));
      }
    });
    var accepted = false;
    try {
      await Future.wait([
        _writeCommand(process, 'BILISAIL_REQUEST_COOKIE ${window.id}'),
        window.result.future,
      ], eagerError: true).timeout(const Duration(minutes: 2));
      accepted = true;
    } on TimeoutException {
      throw const BrowserCookieImportError('等待浏览器登录超时，请检查扩展地址和账号后重试');
    } on IOException {
      throw const BrowserCookieImportError('无法与本机浏览器登录服务通信');
    } finally {
      stop();
      if (!accepted) cancellation.cancel();
      _cookieWindow = null;
      if (!_isClosing) {
        try {
          await _writeCommand(process, 'BILISAIL_CANCEL_COOKIE ${window.id}');
        } on IOException {
          // Exiting the child also closes the import window.
        }
      }
    }
  }

  Future<void> _acceptCookieOffer(String line) async {
    final process = _process;
    final window = _cookieWindow;
    if (process == null ||
        window == null ||
        window.offered ||
        window.cancellation.isCancelled ||
        window.result.isCompleted) {
      return;
    }
    final prefix = 'BILISAIL_COOKIE_OFFER ${window.id} ';
    if (!line.startsWith(prefix) || line.length > prefix.length + 21848) {
      return;
    }
    window.offered = true;
    List<int>? credential;
    try {
      credential = base64Decode(line.substring(prefix.length));
      await window.accept(credential);
      if (!window.cancellation.isCancelled && !window.result.isCompleted) {
        await _writeCommand(
          process,
          'BILISAIL_COOKIE_ACCEPTED ${window.id}',
          isCurrent: () => !_isClosing && !window.cancellation.isCancelled,
        );
        if (!window.result.isCompleted) window.result.complete();
      }
    } on Exception {
      if (!window.result.isCompleted) {
        window.result.completeError(
          const BrowserCookieImportError('浏览器登录验证失败，请确认 B 站账号一致后重试'),
        );
      }
    } finally {
      if (credential != null) credential.fillRange(0, credential.length, 0);
    }
  }

  Future<void> _writeCommand(
    Process process,
    String command, {
    bool Function()? isCurrent,
  }) {
    final write = _commandQueue.then((_) async {
      if (isCurrent != null && !isCurrent()) return;
      process.stdin.writeln(command);
      await process.stdin.flush();
    });
    _commandQueue = write.then<void>(
      (_) {},
      onError: (Object _, StackTrace _) {},
    );
    return write;
  }

  Future<void> activateExtension(
    ExtensionPairingConfig pairing, {
    required bool Function() isCurrent,
    bool managed = false,
  }) async {
    final process = _process;
    final client = _apiClient;
    if (process == null || client == null || _isClosing) return;
    await client.request(
      'PUT',
      '/api/v1/sources/${pairing.sourceId}/accounts/${pairing.accountId}',
      body: {'platformAccountId': pairing.platformAccountId},
    );
    if (_isClosing || !isCurrent()) return;
    await _writeCommand(
      process,
      managed
          ? 'BILISAIL_ACTIVATE_EXTENSION ${pairing.platformAccountId} ${pairing.deviceRecord}'
          : 'BILISAIL_ACTIVATE_EXTENSION',
      isCurrent: () => !_isClosing && isCurrent(),
    );
  }

  Future<ExtensionPairingConfig?> readExtensionProposal({
    RequestCancellation? cancellation,
  }) async {
    final data = await _requireExtensionClient().request(
      'GET',
      _localExtensionPairingRoute,
      cancellation: cancellation,
    );
    return ExtensionPairingConfig.fromLocalProposal(data['proposal']);
  }

  Future<void> configureBundledExtension(
    ExtensionPairingConfig pairing, {
    required RequestCancellation cancellation,
  }) async {
    final client = _requireExtensionClient();
    await client.request(
      'PUT',
      '/api/v1/sources/${pairing.sourceId}/accounts/${pairing.accountId}',
      body: {'platformAccountId': pairing.platformAccountId},
      cancellation: cancellation,
    );
    await client.request(
      'PUT',
      _localExtensionPairingRoute,
      body: {
        'mid': pairing.platformAccountId,
        'deviceRecord': pairing.deviceRecord,
      },
      cancellation: cancellation,
    );
  }

  Future<void> revokeBundledExtension() async {
    await _requireExtensionClient().request(
      'DELETE',
      _localExtensionPairingRoute,
    );
  }

  GoBackendApiClient _requireExtensionClient() =>
      _apiClient ?? (throw const BrowserCookieImportError('本机推荐服务尚未就绪'));

  Future<void> _close() async {
    _isClosing = true;
    _cookieWindow?.cancellation.cancel();
    _apiClient?.close();
    _apiClient = null;
    final process = _process;
    if (process != null) {
      try {
        await _writeCommand(process, 'BILISAIL_SHUTDOWN');
      } on Exception {
        // A child that already exited has no stdin to notify.
      }
      try {
        await process.exitCode.timeout(_shutdownTimeout);
      } on TimeoutException {
        process.kill();
        await process.exitCode.timeout(const Duration(seconds: 2));
      }
    }
    await _stdoutSubscription?.cancel();
    await _stderrSubscription?.cancel();
    _process = null;
    _setStatus(const GoBackendProcessStatus.stopped());
    await _changes.close();
  }
}

final class BrowserCookieImportError implements Exception {
  const BrowserCookieImportError(this.message);

  final String message;
}

final class _CookieWindow {
  _CookieWindow(this.id, this.cancellation, this.accept);

  final int id;
  final RequestCancellation cancellation;
  final Future<void> Function(List<int> bytes) accept;
  final result = Completer<void>();
  bool offered = false;
}

final class _InvalidReadinessAddress implements Exception {
  const _InvalidReadinessAddress();
}

final class _BackendExitedBeforeReady implements Exception {
  const _BackendExitedBeforeReady(this.exitCode, this.diagnostic);

  final int exitCode;
  final String diagnostic;
}

final class _MissingBilibiliSource implements Exception {
  const _MissingBilibiliSource();
}
