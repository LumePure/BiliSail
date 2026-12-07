import 'dart:async';
import 'dart:convert';
import 'dart:io';

import '../../domain/request_cancellation.dart';

final class GoBackendApiException implements Exception {
  const GoBackendApiException({
    required this.statusCode,
    required this.code,
    required this.message,
  });

  final int statusCode;
  final String code;
  final String message;

  @override
  String toString() => message;
}

final class GoBackendApiClient {
  GoBackendApiClient({
    required Uri baseUri,
    required String bearerToken,
    HttpClient? client,
  }) {
    _baseUri = _validateBaseUri(baseUri);
    _bearerToken = bearerToken;
    _client = client ?? HttpClient();
    _client.connectionTimeout = const Duration(seconds: 2);
  }

  static const _requestTimeout = Duration(seconds: 10);

  late final Uri _baseUri;
  late final String _bearerToken;
  late final HttpClient _client;

  Future<Map<String, Object?>> request(
    String method,
    String route, {
    Map<String, Object?>? body,
    RequestCancellation? cancellation,
  }) async {
    if (cancellation?.isCancelled == true) throw const GoBackendCancelled();
    final uri = _resolve(route);
    HttpClientRequest? request;
    final removeCancelListener = cancellation?.onCancel(() {
      request?.abort(const GoBackendCancelled());
    });
    try {
      request = await _client.openUrl(method, uri).timeout(_requestTimeout);
      request.followRedirects = false;
      request.headers
        ..set(HttpHeaders.acceptHeader, ContentType.json.mimeType)
        ..set(HttpHeaders.authorizationHeader, 'Bearer $_bearerToken');
      if (body != null) {
        request.headers.contentType = ContentType.json;
        request.write(jsonEncode(body));
      }
      final response = await request.close().timeout(_requestTimeout);
      final responseText = await utf8.decoder
          .bind(response)
          .join()
          .timeout(_requestTimeout);
      if (cancellation?.isCancelled == true) throw const GoBackendCancelled();
      final Object? decoded;
      try {
        decoded = jsonDecode(responseText);
      } on FormatException {
        throw const GoBackendApiException(
          statusCode: 502,
          code: 'invalid_response',
          message: '本机推荐服务返回了无法读取的数据',
        );
      }
      final envelope = _objectMap(decoded, '响应');
      if (envelope['apiVersion'] != 'v1') {
        throw const GoBackendApiException(
          statusCode: 502,
          code: 'unsupported_api_version',
          message: '本机推荐服务 API 版本不兼容',
        );
      }
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = _objectMap(envelope['error'], '错误');
        throw GoBackendApiException(
          statusCode: response.statusCode,
          code: _string(error['code']) ?? 'request_failed',
          message: _string(error['message']) ?? '本机推荐服务请求失败',
        );
      }
      return _objectMap(envelope['data'], '数据');
    } on GoBackendCancelled {
      rethrow;
    } on TimeoutException {
      if (cancellation?.isCancelled == true) throw const GoBackendCancelled();
      throw const GoBackendApiException(
        statusCode: 504,
        code: 'timeout',
        message: '本机推荐服务响应超时',
      );
    } on SocketException {
      throw const GoBackendApiException(
        statusCode: 503,
        code: 'unavailable',
        message: '本机推荐服务已停止，请重启 BiliSail',
      );
    } on HttpException {
      if (cancellation?.isCancelled == true) throw const GoBackendCancelled();
      throw const GoBackendApiException(
        statusCode: 503,
        code: 'unavailable',
        message: '无法连接本机推荐服务',
      );
    } finally {
      removeCancelListener?.call();
    }
  }

  Uri _resolve(String route) {
    final uri = Uri.parse(route);
    if (!uri.path.startsWith('/api/v1/') ||
        uri.hasAuthority ||
        uri.hasFragment ||
        uri.pathSegments.contains('..')) {
      throw const GoBackendApiException(
        statusCode: 400,
        code: 'invalid_route',
        message: '无效的本机推荐服务路径',
      );
    }
    return _baseUri.replace(
      pathSegments: uri.pathSegments,
      query: uri.hasQuery ? uri.query : null,
    );
  }

  static Uri _validateBaseUri(Uri uri) {
    final address = InternetAddress.tryParse(uri.host);
    if (uri.scheme != 'http' ||
        address == null ||
        !address.isLoopback ||
        uri.userInfo.isNotEmpty ||
        uri.hasQuery ||
        uri.hasFragment ||
        uri.port <= 0) {
      throw ArgumentError.value(
        uri,
        'baseUri',
        'must be an HTTP loopback address',
      );
    }
    return uri;
  }

  static Map<String, Object?> _objectMap(Object? value, String field) {
    if (value is Map<String, Object?>) return value;
    throw GoBackendApiException(
      statusCode: 502,
      code: 'invalid_response',
      message: '本机推荐服务响应缺少有效的$field对象',
    );
  }

  static String? _string(Object? value) => value is String ? value : null;

  void close() => _client.close(force: true);
}

final class GoBackendCancelled implements Exception {
  const GoBackendCancelled();
}
