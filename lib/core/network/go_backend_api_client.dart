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

final class GoBackendSseEvent {
  const GoBackendSseEvent({
    required this.id,
    required this.event,
    required this.data,
  });

  final String id;
  final String event;
  final Map<String, Object?> data;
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
  static const _streamTimeout = Duration(seconds: 40);
  static const _maxStreamBytes = 2 * 1024 * 1024;
  static const _streamDisconnected = GoBackendApiException(
    statusCode: 503,
    code: 'stream_disconnected',
    message: '与本机 AI 服务的连接中断，可继续接收回复',
  );

  late final Uri _baseUri;
  late final String _bearerToken;
  late final HttpClient _client;

  Future<Map<String, Object?>> request(
    String method,
    String route, {
    Map<String, Object?>? body,
    RequestCancellation? cancellation,
    Duration responseTimeout = _requestTimeout,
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
      final response = await request.close().timeout(responseTimeout);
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

  Stream<GoBackendSseEvent> openEventStream(
    String method,
    String route, {
    Map<String, Object?>? body,
    String? lastEventId,
    RequestCancellation? cancellation,
    Duration responseTimeout = _requestTimeout,
  }) {
    if (cancellation?.isCancelled == true) {
      return Stream.error(const GoBackendCancelled());
    }
    if (lastEventId != null &&
        (lastEventId.contains('\r') ||
            lastEventId.contains('\n') ||
            lastEventId.contains('\u0000'))) {
      return Stream.error(
        const GoBackendApiException(
          statusCode: 400,
          code: 'invalid_event_id',
          message: '无效的对话续传位置',
        ),
      );
    }

    final controller = StreamController<GoBackendSseEvent>();
    HttpClientRequest? request;
    StreamSubscription<String>? subscription;
    Timer? deadline;
    var receivedBytes = 0;
    var cancelled = false;
    final decoder = _SseEventDecoder();
    void Function()? removeCancelListener;

    void fail(Object error) {
      if (controller.isClosed) return;
      deadline?.cancel();
      subscription?.cancel();
      request?.abort(error);
      controller.addError(cancelled ? const GoBackendCancelled() : error);
      unawaited(controller.close());
    }

    removeCancelListener = cancellation?.onCancel(() {
      cancelled = true;
      fail(const GoBackendCancelled());
    });
    controller.onCancel = () {
      cancelled = true;
      deadline?.cancel();
      removeCancelListener?.call();
      subscription?.cancel();
      request?.abort(const GoBackendCancelled());
    };

    unawaited(() async {
      try {
        final uri = _resolve(route);
        request = await _client.openUrl(method, uri).timeout(_requestTimeout);
        request!.followRedirects = false;
        request!.headers
          ..set(HttpHeaders.acceptHeader, 'text/event-stream')
          ..set(HttpHeaders.authorizationHeader, 'Bearer $_bearerToken');
        if (lastEventId != null && lastEventId.isNotEmpty) {
          request!.headers.set('Last-Event-ID', lastEventId);
        }
        if (body != null) {
          request!.headers.contentType = ContentType.json;
          request!.write(jsonEncode(body));
        }
        final response = await request!.close().timeout(responseTimeout);
        if (response.statusCode < 200 || response.statusCode >= 300) {
          final responseText = await utf8.decoder
              .bind(response)
              .join()
              .timeout(_requestTimeout);
          throw _readApiError(response.statusCode, responseText);
        }
        if (response.contentLength > _maxStreamBytes ||
            response.headers.contentType?.mimeType != 'text/event-stream') {
          throw const GoBackendApiException(
            statusCode: 502,
            code: 'invalid_response',
            message: '本机推荐服务返回了无效的对话数据',
          );
        }

        deadline = Timer(_streamTimeout, () {
          fail(
            const GoBackendApiException(
              statusCode: 504,
              code: 'timeout',
              message: '本机推荐服务响应超时',
            ),
          );
        });
        final boundedResponse = response.transform(
          StreamTransformer<List<int>, List<int>>.fromHandlers(
            handleData: (chunk, sink) {
              receivedBytes += chunk.length;
              if (receivedBytes > _maxStreamBytes) {
                sink.addError(
                  const GoBackendApiException(
                    statusCode: 502,
                    code: 'response_too_large',
                    message: '本机推荐服务返回的对话内容过大',
                  ),
                );
              } else {
                sink.add(chunk);
              }
            },
          ),
        );
        subscription = utf8.decoder
            .bind(boundedResponse)
            .transform(const LineSplitter())
            .listen(
              (line) {
                if (cancelled || controller.isClosed) return;
                try {
                  final event = decoder.addLine(line);
                  if (event != null) controller.add(event);
                } on GoBackendApiException catch (error) {
                  fail(error);
                }
              },
              onError: (Object error, StackTrace stack) {
                if (error is GoBackendApiException) {
                  fail(error);
                } else if (cancelled) {
                  fail(const GoBackendCancelled());
                } else if (error is HttpException || error is SocketException) {
                  fail(_streamDisconnected);
                } else {
                  fail(
                    const GoBackendApiException(
                      statusCode: 502,
                      code: 'invalid_response',
                      message: '本机推荐服务返回了无法读取的对话内容',
                    ),
                  );
                }
              },
              onDone: () {
                if (cancelled || controller.isClosed) return;
                try {
                  final finalEvent = decoder.finish();
                  if (finalEvent != null) controller.add(finalEvent);
                } on GoBackendApiException catch (error) {
                  fail(error);
                  return;
                }
                deadline?.cancel();
                removeCancelListener?.call();
                unawaited(controller.close());
              },
              cancelOnError: true,
            );
      } on GoBackendCancelled {
        fail(const GoBackendCancelled());
      } on GoBackendApiException catch (error) {
        fail(error);
      } on TimeoutException {
        fail(
          const GoBackendApiException(
            statusCode: 504,
            code: 'timeout',
            message: '本机推荐服务响应超时',
          ),
        );
      } on SocketException {
        fail(_streamDisconnected);
      } on HttpException {
        fail(_streamDisconnected);
      } on FormatException {
        fail(
          const GoBackendApiException(
            statusCode: 502,
            code: 'invalid_response',
            message: '本机推荐服务返回了无法读取的对话内容',
          ),
        );
      }
    }());
    return controller.stream;
  }

  GoBackendApiException _readApiError(int statusCode, String responseText) {
    try {
      final decoded = jsonDecode(responseText);
      final envelope = _objectMap(decoded, '响应');
      if (envelope['apiVersion'] != 'v1') {
        return const GoBackendApiException(
          statusCode: 502,
          code: 'unsupported_api_version',
          message: '本机推荐服务 API 版本不兼容',
        );
      }
      final error = _objectMap(envelope['error'], '错误');
      return GoBackendApiException(
        statusCode: statusCode,
        code: _string(error['code']) ?? 'request_failed',
        message: _string(error['message']) ?? '本机推荐服务请求失败',
      );
    } on FormatException {
      return const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_response',
        message: '本机推荐服务返回了无法读取的数据',
      );
    } on GoBackendApiException catch (error) {
      return error;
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

final class _SseEventDecoder {
  String _event = '';
  String? _id;
  final List<String> _data = [];
  String _lastId = '';

  GoBackendSseEvent? addLine(String line) {
    if (line.isEmpty) return _takeEvent();
    if (line.startsWith(':')) return null;
    final separator = line.indexOf(':');
    final field = separator < 0 ? line : line.substring(0, separator);
    var value = separator < 0 ? '' : line.substring(separator + 1);
    if (value.startsWith(' ')) value = value.substring(1);
    switch (field) {
      case 'event':
        _event = value;
      case 'id':
        if (!value.contains('\u0000')) _id = value;
      case 'data':
        _data.add(value);
    }
    return null;
  }

  GoBackendSseEvent? finish() => _data.isEmpty ? null : _takeEvent();

  GoBackendSseEvent? _takeEvent() {
    if (_data.isEmpty) {
      _event = '';
      _id = null;
      return null;
    }
    final id = _id ?? _lastId;
    final eventName = _event.isEmpty ? 'message' : _event;
    final payload = _data.join('\n');
    _event = '';
    _id = null;
    _data.clear();
    if (id.isNotEmpty) _lastId = id;
    try {
      final decoded = jsonDecode(payload);
      if (decoded is! Map<String, Object?>) throw const FormatException();
      return GoBackendSseEvent(id: id, event: eventName, data: decoded);
    } on FormatException {
      throw const GoBackendApiException(
        statusCode: 502,
        code: 'invalid_response',
        message: '本机推荐服务返回了无法读取的对话内容',
      );
    }
  }
}

final class GoBackendCancelled implements Exception {
  const GoBackendCancelled();
}
