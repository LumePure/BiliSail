# OpenBiliClaw 扩展接续

扩展和共享构建输入来自 OpenBiliClaw `61a280672c3931e222407896ca8d55a32d3f83ff`，见[移植清单](../../extension/UPSTREAM.md)和 [MIT 许可](../../extension/LICENSE)。Go 桥接按原浏览器协议实现。

## 现有线协议

| 用途 | 现有接口与负载 | 上游路径 |
| --- | --- | --- |
| 存活及配对 | `GET /api/ping`、`GET /api/auth/status`、`POST /api/auth/extension-token`。交换 `{key}`，响应 `{ok,token,expires_at}`，`expires_at` 为 Unix 秒 | `src/openbiliclaw/api/auth.py`、`extension/src/shared/auth.ts`、`extension/popup/popup-device-auth.js` |
| 浏览器运行流 | `/api/runtime-stream?client=background&token=...` 使用 WebSocket，后台按消息的 `type` 分发。`bili_task_available` 触发拉取任务 | `extension/src/background/service-worker.ts`、`extension/src/shared/backend-endpoint.ts` |
| 搜索任务拉取 | `GET /api/sources/bili/next-task`；空队列 `204`，成功返回扁平对象 `{id,type,query,limit,page_size?}` | `extension/src/background/bili-task-dispatcher.ts`、`src/openbiliclaw/api/app.py` |
| 搜索结果 | `POST /api/sources/bili/task-result`，字段为 `task_id,status,videos,error?,debug?`。扩展发送 `ok/empty/failed`，上游服务也处理 `partial`。回执 `{ok,enqueued}` | `extension/src/content/bili/task-executor.ts`、`src/openbiliclaw/api/app.py` |
| 行为与登录 | `POST /api/events` 接收 `{events}`，保留事件 ID 和重试语义；Cookie 经 WebSocket 一次性授权后交给 `/api/bilibili/cookie` | `extension/src/background/service-worker.ts`、`extension/src/background/cookie-sync.ts` |

## 桌面版自动连接

桌面托管模式通过 `BILISAIL_MANAGED_EXTENSION=1` 启用，只监听 `http://127.0.0.1:18420`。首次由桌面确认浏览器请求。确认存入系统安全存储后，桌面重启会恢复绑定，浏览器自动重新建立短期会话。独立运行的服务仍可用下文的环境变量配置手动绑定。

- 扩展从内置 Origin `chrome-extension://hnmohbjlmecmednhblnfcjdhiadapdbf` 提交 `POST /api/local-extension/pairing`，请求包含 `mid` 和 `deviceRecord`（`key_id:sha256(secret)`）。服务保留两分钟内首个待确认请求，同一请求可续期。收到 `data.approved: true` 后，扩展使用自身持有的设备密钥交换令牌。服务仅在匹配的绑定已激活，或显式开启 Cookie 导入窗口时返回批准。
- 桌面通过具备推荐和画像权限的服务 Bearer 调用 `GET /api/v1/local-extension/pairing` 查看待确认请求。先登记对应来源账号，再用 `PUT` 提交 `mid` 和 `deviceRecord` 恢复或批准绑定。已登录账号须先通过 B 站核验，桌面再在私有管道发送 `BILISAIL_ACTIVATE_EXTENSION <mid> <deviceRecord>`。同一绑定重复提交保留现有会话。
- `DELETE /api/v1/local-extension/pairing` 撤销绑定和待确认请求。更换绑定时，旧连接和 Cookie 窗口停止。数据库按账号记录批准设备的指纹。更换设备后，旧浏览器代次清除，旧扩展任务按租约到期处理。相同设备重连继续使用既有代次。
- 浏览器可用 `GET /api/ping` 在配对前检查本机服务。兼容原有探测，它仍返回服务标识 `openbiliclaw-api`。只有上述 Origin 收到 CORS 许可。Cookie 导入继续由桌面登录窗口单独授权。

## 注册 B 站来源和浏览器路由

服务的配对、存活和认证状态沿用上表 HTTP 形状。默认关闭配对。启用时从受控环境向服务传入 `BILISAIL_EXTENSION_DEVICE_RECORD`（上游格式 `key_id:sha256(secret)`）、`BILISAIL_EXTENSION_ORIGIN`（浏览器实际扩展 Origin）、`BILISAIL_EXTENSION_SOURCE` 和 `BILISAIL_EXTENSION_ACCOUNT`。旧扩展持有 `obc_ext_<key_id>.<secret>`，原有交换请求可以原样使用。扩展会话有效 1 小时，绑定主体、来源、账号、扩展 Origin 与配置记录。重启使用同样配置时可继续使用，换绑或轮换后旧会话失效。服务 API Bearer 和扩展 Bearer 各自授权独立入口。当前配对 Origin 校验支持 Chrome `chrome-extension://` 和 Firefox `moz-extension://`。Safari 构建可以成功，不代表 Safari Origin 可以完成配对或已验收。

1. 从 BiliSail 已核验的账号取得 MID，调用 `bilibili.RegisterAccount(ctx, store, principalID, mid, displayName, now.UnixMilli())`。配置来源为 `bilibili`、账号为返回的 `bilibili-<MID>`，并确保服务主体允许该来源。切换账号用另一条映射。
2. 只有配对对象、repository 和明确的扩展 Origin 都存在时才注册浏览器任务/事件路由；Cookie 能力是可选项。`CookieHandoff` 与 `CookieRequests` 缺失时，配对、任务、事件和 WebSocket 仍可使用，Cookie 探测/接收以 `503 credential_handoff_unavailable` 拒绝。不能把 Cookie 不可用误作整条扩展链关闭。WebSocket 升级要求 HTTP/1.1；转发时保留 Upgrade/Connection，访问日志不记录查询或凭据。
3. 通过已绑定账号的 v1 接口入队 `search` 任务，负载包含 `query`。需要时带 `limit`、`page`、`page_size`、`order`、`pubtime_begin`、`pubtime_end`、`discovery_lane` 与 `source_keyword_id`。时间筛选为 Unix 秒；Source API 记录本身仍用毫秒。

扩展回传的是尝试 ID；业务任务 ID 和 v1 租约令牌不出现在旧任务响应中。默认租期 300 秒，覆盖扩展 90 秒的执行预算。Bilibili 浏览器登录状态由扩展从当前 B 站 `/x/web-interface/nav` 响应读取；每次账号或登录状态变化后递增持久化的 `sessionEpoch`，先 `POST /api/bilibili/session` 记录 MID（退出时为 `0`），再执行 B 站任务或上报事件。任务、事件和 Cookie 请求都携带 `X-Bili-Account-MID`、`X-Bili-Session-Epoch`。Go 端只接受与配对账号 MID 一致的当前 epoch；旧 epoch、退出状态和其他 MID 会被拒绝。事件体中的 MID 不作为身份依据。

`partial` 不结束任务；当前尝试、账号范围和浏览器 epoch 校验以及候选写入在同一数据库事务中完成。终态候选写入与 v1 任务结果回执也在同一事务提交；相同尝试与结果 ID 的重放返回原回执，修改结果会冲突。服务重启后，尚未终结的旧尝试只接受匹配原 epoch 的终态回传，不接受缺少进程内尝试状态的分片。任务失败后由 v1 账本安排重试；可领取时间仍由队列的 `available_at_ms` 决定，扩展不得绕过它提前执行。`/api/events` 保留稳定事件 ID；当前只接受 B 站事件，不将混批中的其他来源改写成 B 站。事件写入会在同一事务内再次校验浏览器 epoch，再提交事件和幂等回执；若登出或账号切换刚好与上报并发，旧 epoch 批次会整体拒绝。通用 Source API 的 `IngestEvents` 契约不变。服务器拒绝超过 1 MiB 的事件请求或超过 100 项的批次，并以 HTTP 413 返回；扩展应按序列化后的 UTF-8 字节数分批，保留超大批次的未发送事件并拆小重试。

浏览器连接是真正的共享 WebSocket。扩展连接时若能读取 B 站登录状态，就在 URL 查询中提供 `mid` 与 `epoch`；若两项都没有，仍可用配对身份建立非 Bilibili 专用流，不观察 B 站会话，也不发送 Bilibili 任务、重试或 Cookie 唤醒。只提供其中一项会被拒绝。`mid=0` 的登出状态仍记录并校验 epoch；配对 MID 也必须是当前 epoch；其他 canonical MID 仅用于保持配对流，不写入配对账号 session。以上无效于 Bilibili 唤醒，但非 Bilibili 运行时处理仍可继续。浏览器配对会话到期或服务停止时断开连接；用于 Bilibili 的过期 epoch 会关闭对应连接。v1 SSE 不变。

## Cookie 只经用户同意的本机交接

BiliSail 负责登录、播放、账号操作和凭据持久化。扩展通过浏览器已有会话核验身份。受管服务仅在用户打开两分钟的[登录窗口](../../docs/validation/browser-cookie-import.md)后接纳 Cookie。核验完成前的临时配对只处理身份和登录交接，候选、任务与行为请求返回 `403 cookie_import_only`。

若产品启用浏览器导入，组合层在用户确认后为绑定账号打开一次性接收窗口，将唤醒通道注入 `Options.CookieRequests`。后台 WebSocket 收到用户批准信号后发出 `{type:"bilibili_cookie_sync_requested",request_id,expires_at_ms}`。扩展必须先用同一配对 Bearer、MID、epoch、Origin 与服务端点请求 `GET /api/bilibili/cookie`；只有收到 `204` 后才读取 B 站登录 Cookie。接着 `POST /api/bilibili/cookie`，通过 `X-Bili-Cookie-Request-ID` 回传相同 ID。服务端把请求 ID 绑定到配对会话、主机/协议、账号、MID 和 epoch；上传前校验并一次性消费批准窗口，重复或过期 ID、账号切换、配对会话或端点不一致都拒绝。仅发送 Bilibili API 所需的 Cookie 名称，不读取或发送其他平台的 Cookie。

在 `Options.CookieHandoff` 上，`BilibiliCookieWindow` 返回账号当前开启的窗口身份。浏览器授权和提交匹配该窗口。表单由桌面父进程打开。Go 的 `AcceptBilibiliCookie` 消费该窗口，经私有管道将内存中的字节交给 `BiliSailBrowserLogin.importCookie`。Dart 通过 `SessionRepository.completeWebLoginForAccount(expectedMid: ...)` 在安全存储写入前比较服务端 `/nav` 返回的权威 MID 与配对 MID。Cookie 校验、MID 比较和安全保存完成后，Go 回 `{ok:true,authenticated:true}`。旧 Cookie header 无域、路径和过期信息，Dart 仅将必要字段用于 B 站 API 的 HTTPS 主机。

## Flutter 注入

在应用组合根创建 `BiliSailAccount.fromVerifiedMid`，给 [BiliSailDataAdapter](../../lib/bilisail_source/data_adapter.dart) 注入现有 Feed/Ranking、Search、Library、Home 和 ProfileFollowingManagement repository，以及实时的 `SessionRepository.accountScope`。账号经 BiliSail 自己的 nav 校验后，Go 使用 v1 `PUT /api/v1/sources/bilibili/capabilities` 与 `PUT /api/v1/sources/bilibili/accounts/{account}` 登记 `{account:"bilibili-<MID>", platformAccountId:"<MID>"}`；请求使用 Go 服务 Bearer，不带 B 站 Cookie。

返回的候选用 `toCandidateInput()` 编码为 v1 候选项，分页游标只供 B 站读取端继续使用。历史/稍后看、收藏和关注列表按确认的账号同步为私有候选；历史使用原始观看时间/进度，时间不冒充发布日期；收藏夹目录和失效资源仍由原收藏界面显示，不放进候选池。候选批次使用 `POST /api/v1/sources/bilibili/accounts/{account}/candidates:batch`，负载为 `{idempotencyKey, items:[{platformItemId,kind,visibility,url,title,description?,publishedAtMs?,metadata}]}`。本地候选 ID 固定为 `bilibili:<platformItemId>`。

[行为映射](../../lib/bilisail_source/source_event.dart)只收已有推荐卡曝光/点击、明确提交的搜索、已确认的播放进度，以及成功的用户互动；`eventType` 使用已注册的 `interaction`，`metadata.action` 依次使用 `exposure`、`click`、`search`、`watch_progress`／`watch_complete`、`like`／`favorite`／`coin`／`follow`／`comment`／`share`。互动必须等 BiliSail 原操作确认成功后才记，不在同步失败时重放原 B 站操作。事件批次使用 `POST /api/v1/sources/bilibili/accounts/{account}/events:batch`，负载为 `{idempotencyKey,items:[{platformEventId,candidateId,eventType:"interaction",occurredAtMs,metadata:{platformItemId,action,...}}]}`。`platformEventId` 与批次 `idempotencyKey` 必须随重试复用；相同 ID + 相同正文返回重复回执，ID 或批次 key 内容变化会冲突。`candidateId` 留空，或使用已为同账号写入的 `bilibili:<platformItemId>`；未登记候选会拒绝事件。生成及上报不得改变 BiliSail 播放、反馈或登录操作的状态，也不含 Cookie、访问 token 或任意 DOM 摘要。

从 `extension/` 使用 `npm ci` 与 `npm run build` 构建，再用 `npm run package:only -- --archive-version 0.3.241` 打包 Chromium 扩展。解压后在 Chrome 或 Edge 的扩展管理页启用开发者模式、选择「加载未打包的扩展程序」，指向含 `manifest.json` 的目录。桌面应用只需在「哔帆推荐 → 连接扩展」批准一次；之后浏览器与桌面应用会自动重连到 `127.0.0.1:18420`。不需要手工输入端口或复制设备密钥。配对 Origin 固定为 `chrome-extension://hnmohbjlmecmednhblnfcjdhiadapdbf`，扩展公钥固定在 `extension/manifest.json`。

系统安全存储保存摘要、精确扩展 Origin 和账号绑定。Go 子进程仅在明确请求时开启临时 Cookie 交接。Flutter 核验 B 站 MID、登记账号后，通过标准输入发送 `BILISAIL_ACTIVATE_EXTENSION` 开放任务和行为。退出登录停用完整配对，切换至其他账号会撤销旧配对。每次启动使用新的 `BILISAIL_EXTENSION_SESSION_EPOCH`。BiliSail 扩展构建关闭其他站点的后台 Cookie 和登录态同步。
