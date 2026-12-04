# OpenBiliClaw 扩展接续

对照 OpenBiliClaw `61a280672c3931e222407896ca8d55a32d3f83ff` 的 MIT 源码。这个模块按协议独立实现 Go 公共边界。扩展及构建共享资产的移植由 B 站适配任务承接。上游 `extension/scripts/build.mjs` 将 `src/openbiliclaw/web/shared/` 复制至扩展的 `popup/shared/`，扩展发布流程需要保留该输入。

## 现有线协议

| 用途 | 现有接口与负载 | 上游路径 |
| --- | --- | --- |
| 存活及配对 | `GET /api/ping`、`GET /api/auth/status`、`POST /api/auth/extension-token`。交换 `{key}`，响应 `{ok,token,expires_at}`，`expires_at` 为 Unix 秒 | `src/openbiliclaw/api/auth.py`、`extension/src/shared/auth.ts`、`extension/popup/popup-device-auth.js` |
| 浏览器运行流 | `/api/runtime-stream?client=background&token=...` 使用 WebSocket，后台按消息的 `type` 分发。`bili_task_available` 触发拉取任务 | `extension/src/background/service-worker.ts`、`extension/src/shared/backend-endpoint.ts` |
| 搜索任务拉取 | `GET /api/sources/bili/next-task`；空队列 `204`，成功返回扁平对象 `{id,type,query,limit,page_size?}` | `extension/src/background/bili-task-dispatcher.ts`、`src/openbiliclaw/api/app.py` |
| 搜索结果 | `POST /api/sources/bili/task-result`，字段为 `task_id,status,videos,error?,debug?`。扩展发送 `ok/empty/failed`，上游服务也处理 `partial`。回执 `{ok,enqueued}` | `extension/src/content/bili/task-executor.ts`、`src/openbiliclaw/api/app.py` |
| 行为与登录 | `POST /api/events` 接收 `{events}`，保留事件 ID 和重试语义；`POST /api/bilibili/cookie` 接收 `{cookie,source,validate_with_bilibili}` | `extension/src/background/service-worker.ts`、`extension/src/background/cookie-sync.ts` |

## 已实现的共用入口

服务的配对、存活和认证状态沿用上表 HTTP 形状。默认关闭配对。启用时从受控环境向服务传入 `BILISAIL_EXTENSION_DEVICE_RECORD`（上游格式 `key_id:sha256(secret)`）、`BILISAIL_EXTENSION_ORIGIN`（浏览器实际扩展 Origin）、`BILISAIL_EXTENSION_SOURCE` 和 `BILISAIL_EXTENSION_ACCOUNT`。旧扩展持有 `obc_ext_<key_id>.<secret>`，原有交换请求可以原样使用。扩展会话有效 1 小时，绑定主体、来源、账号、扩展 Origin 与配置记录。重启使用同样配置时可继续使用，换绑或轮换后旧会话失效。服务 API Bearer 和扩展 Bearer 各自授权独立入口。

后续桥接可在 `httpapi.NewHandler` 返回的 mux 上登记旧路由，复用 `internal/auth.Extension.AuthorizeHTTP` 和 `AuthorizeWebSocket`。普通 HTTP 使用 Bearer。WebSocket 查询 token 仅在显式配置的扩展 Origin 上验证，握手在批准前检查授权，已连接会话由适配器在到期时关闭。连接日志省略查询和凭据。扩展进入旧路由后继续使用鉴权返回的账号范围，Cookie 校验与凭据存储由登录桥接处理。

`sourceapi.Repository.ClaimExtensionTask` 按账号和适配的任务类型领取任务。将 `TaskLease.AttemptID` 作为旧路由的 `id`，扩展按原协议回传 `task_id`。该 ID 持久关联业务 `taskId` 和尝试次数。适配器调用 `RenewTaskLease` 时以同一主体、来源、账号、任务 ID 和 `AttemptID` 续期；服务只延长仍在租期内的当前扩展尝试。`RecordExtensionTaskResult` 使用同一账号和尝试身份校验，处理过期、迟到和结果幂等；调用方提供该尝试内稳定的 `resultId`。适配器负责把 `ok`、`empty`、`failed` 与 `partial` 翻译为规范化候选及终态，并保留 `enqueued` 的新增计数。

`source.task.created` 是 Go 进度通知，可由 WebSocket 适配器映射到 `bili_task_available`。v1 SSE 和旧 WebSocket 是独立传输。完整 B 站路由、浏览器 WebSocket 升级和消息转译、扩展加载、Flutter 读取与打包入口由后续任务在联合候选上验收。
