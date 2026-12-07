# OpenBiliClaw 扩展接续

扩展和共享构建输入来自 OpenBiliClaw `61a280672c3931e222407896ca8d55a32d3f83ff`，见[移植清单](../../extension/UPSTREAM.md)和 [MIT 许可](../../extension/LICENSE)。Go 桥接按原浏览器协议实现。

## 现有线协议

| 用途 | 现有接口与负载 | 上游路径 |
| --- | --- | --- |
| 存活及配对 | `GET /api/ping`、`GET /api/auth/status`、`POST /api/auth/extension-token`。交换 `{key}`，响应 `{ok,token,expires_at}`，`expires_at` 为 Unix 秒 | `src/openbiliclaw/api/auth.py`、`extension/src/shared/auth.ts`、`extension/popup/popup-device-auth.js` |
| 浏览器运行流 | `/api/runtime-stream?client=background&token=...` 使用 WebSocket，后台按消息的 `type` 分发。`bili_task_available` 触发拉取任务 | `extension/src/background/service-worker.ts`、`extension/src/shared/backend-endpoint.ts` |
| 搜索任务拉取 | `GET /api/sources/bili/next-task`；空队列 `204`，成功返回扁平对象 `{id,type,query,limit,page_size?}` | `extension/src/background/bili-task-dispatcher.ts`、`src/openbiliclaw/api/app.py` |
| 搜索结果 | `POST /api/sources/bili/task-result`，字段为 `task_id,status,videos,error?,debug?`。扩展发送 `ok/empty/failed`，上游服务也处理 `partial`。回执 `{ok,enqueued}` | `extension/src/content/bili/task-executor.ts`、`src/openbiliclaw/api/app.py` |
| 行为与登录 | `POST /api/events` 接收 `{events}`，保留事件 ID 和重试语义；`POST /api/bilibili/cookie` 接收 `{cookie,source,validate_with_bilibili}` | `extension/src/background/service-worker.ts`、`extension/src/background/cookie-sync.ts` |

## 注册 B 站来源和浏览器路由

服务的配对、存活和认证状态沿用上表 HTTP 形状。默认关闭配对。启用时从受控环境向服务传入 `BILISAIL_EXTENSION_DEVICE_RECORD`（上游格式 `key_id:sha256(secret)`）、`BILISAIL_EXTENSION_ORIGIN`（浏览器实际扩展 Origin）、`BILISAIL_EXTENSION_SOURCE` 和 `BILISAIL_EXTENSION_ACCOUNT`。旧扩展持有 `obc_ext_<key_id>.<secret>`，原有交换请求可以原样使用。扩展会话有效 1 小时，绑定主体、来源、账号、扩展 Origin 与配置记录。重启使用同样配置时可继续使用，换绑或轮换后旧会话失效。服务 API Bearer 和扩展 Bearer 各自授权独立入口。

1. 从 BiliSail 已核验的账号取得 MID，调用 `bilibili.RegisterAccount(ctx, store, principalID, mid, displayName, now.UnixMilli())`。配置来源为 `bilibili`、账号为返回的 `bilibili-<MID>`，并确保服务主体允许该来源。切换账号用另一条映射。
2. 只有配对对象、repository 和明确的扩展 Origin 都存在时才注册浏览器任务/事件路由；Cookie 能力是可选项。`CookieHandoff` 与 `CookieRequests` 缺失时，配对、任务、事件和 WebSocket 仍可使用，Cookie 探测/接收以 `503 credential_handoff_unavailable` 拒绝。不能把 Cookie 不可用误作整条扩展链关闭。WebSocket 升级要求 HTTP/1.1；转发时保留 Upgrade/Connection，访问日志不记录查询或凭据。
3. 通过已绑定账号的 v1 接口入队 `search` 任务，负载包含 `query`。需要时带 `limit`、`page`、`page_size`、`order`、`pubtime_begin`、`pubtime_end`、`discovery_lane` 与 `source_keyword_id`。时间筛选为 Unix 秒；Source API 记录本身仍用毫秒。

扩展回传的是尝试 ID；业务任务 ID 和 v1 租约令牌不出现在旧任务响应中。默认租期 300 秒，覆盖扩展 90 秒的执行预算。`partial` 不结束任务，通过当前租约校验后写入候选；服务重启后，尚未终结的旧尝试只接受终态回传，不接受无法校验的分片。终态先写任务账本，再用确定性的批次键入库，`enqueued` 返回首次入库的新增数。若两个步骤之间断线，原样重发可补写候选；共用存储目前没有跨两步的原子提交。取消、过期、重试和终态结果冲突由 v1 账本处理。`/api/events` 保留原事件 ID；当前只接受 B 站事件，不将混批中的其他来源改写成 B 站。

浏览器连接是真正的 WebSocket。桥接将入队及重试通知映射为 `bili_task_available`；可领时间仍由队列决定，扩展保留定时拉取。关闭服务上下文或会话到期都会断开连接。v1 SSE 不变。

## Cookie 只经用户同意的本机交接

正常登录、播放、账号操作和凭据持久化仍由 BiliSail 负责。扩展在主动登录导入时才响应 `bilibili_cookie_sync_requested`，先向同一回环地址探测 `GET /api/bilibili/cookie`，收到 `204` 再向原 POST 路径发送。当前 App 运行方式没有 Cookie 交接窗口，Cookie 探测和接收返回 `503 credential_handoff_unavailable`。

若产品启用浏览器导入，组合层在用户确认后为绑定账号打开一次性接收窗口，将唤醒通道注入 `Options.CookieRequests`。在 `Options.CookieHandoff` 上，`ReadyForBilibiliCookie` 回报该账号窗口是否开放；`AcceptBilibiliCookie` 重新核对并消费窗口，再把内存中的字节交给 `BiliSailBrowserLogin.importCookie`。窗口过期、取消、账号变化或已消费时须拒绝。接收窗与 Dart 调用由产品组合层管理；Go 只有在 Dart 校验并经 `WebAuthRepository.completeWebLogin` 完成安全保存后才回 `{ok:true,authenticated:true}`。旧 Cookie header 无域、路径和过期信息，Dart 只允许必要字段用于 B 站 API 的 HTTPS 主机；已登录时不覆盖现有会话。对处于初始登录状态的客户端，直接用 BiliSail 登录也不需要扩展导入。

## Flutter 注入

在应用组合根创建 `BiliSailAccount.fromVerifiedMid`，给 [BiliSailDataAdapter](../../lib/bilisail_source/data_adapter.dart) 注入现有 Feed/Ranking、Search、Library、Home 和 ProfileFollowingManagement repository，以及实时的 `SessionRepository.accountScope`。返回的候选用 `toCandidateInput()` 编码为 v1 候选项，分页游标只供 B 站读取端继续使用。历史使用原始观看时间/进度，时间不冒充发布日期；收藏夹、失效资源仍由原收藏界面显示，不放进候选池。 [行为映射](../../lib/bilisail_source/source_event.dart)只接收现有曝光/点击、或已确认的业务动作，调用者生成并在重发时复用事件 ID。映射不触发播放、写入 B 站或自动上报。

应用内「连接扩展」生成一次显示的设备密钥，安全存储保存摘要与账号绑定。App 子进程生成新的 `BILISAIL_EXTENSION_SESSION_EPOCH`，并保持扩展鉴权暂停，直到 Flutter 核验 B 站 MID、登记账号并通过标准输入发送 `BILISAIL_ACTIVATE_EXTENSION`。本次启动的端口显示在「哔帆推荐」页。换号会关闭旧的扩展服务，重启后的新会话只接受本次启动签发的 Bearer。
