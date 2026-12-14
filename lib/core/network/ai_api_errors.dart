import 'go_backend_api_client.dart';

String aiActionError(Object error) => switch (error) {
  GoBackendApiException(code: 'embedding_index_not_ready') =>
    '内容向量还在生成，请到「语义搜索」查看进度。',
  GoBackendApiException(code: 'ai_provider_timeout' || 'timeout') =>
    '模型响应超时。请重试，或在设置中换一个响应更快的模型。',
  GoBackendApiException(code: 'ai_provider_auth') =>
    '模型服务拒绝了密钥或模型访问权限。请到设置检查并测试连接。',
  GoBackendApiException(code: 'ai_provider_billing') =>
    '模型服务余额或额度不足。请检查模型账户，或切换到本机模型。',
  GoBackendApiException(code: 'ai_provider_rate_limited') =>
    '模型服务请求过于频繁，请稍后再试。',
  GoBackendApiException(code: 'ai_provider_not_found') =>
    '模型服务找不到接口或模型，请检查设置里的 API 地址和模型名称。',
  GoBackendApiException(code: 'ai_provider_rejected') =>
    '模型服务不接受这次请求。请在设置中测试，确认所选模型支持 JSON 输出。',
  GoBackendApiException(code: 'ai_incomplete_response') =>
    '模型没有返回完整答案，请重试或更换模型。',
  GoBackendApiException(
    code: 'ai_invalid_response' || 'invalid_provider_result',
  ) =>
    '模型返回的结果格式不正确，请重试或换一个支持结构化输出的模型。',
  GoBackendApiException(code: 'ai_provider_failed' || 'provider_failed') =>
    '模型服务未完成请求。请到设置页测试连接。',
  GoBackendApiException(code: 'director_chat_required') =>
    '启用推荐导演前，请先填写聊天模型的 API 地址和模型名称。',
  GoBackendApiException(code: 'director_jev_required') =>
    '当前推荐导演策略需要 Jev 服务。',
  GoBackendApiException(
    code: 'ai_not_configured' ||
        'embedding_not_configured' ||
        'provider_unavailable',
  ) =>
    '请先在设置中配置并测试所需模型。',
  GoBackendApiException(code: 'no_profile_evidence') =>
    '还没有可用于画像的行为记录。先同步历史、收藏和关注，再重建画像。',
  GoBackendApiException(code: 'profile_changed') => '生成时有新的行为记录，点击重建即可使用最新记录。',
  GoBackendApiException(:final message) => message,
  _ => '本机 AI 服务暂时无法完成这个操作，请重试。',
};
