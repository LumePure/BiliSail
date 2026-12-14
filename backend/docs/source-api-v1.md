# 来源 API v1

客户端先登记来源能力，再绑定账号。使用 [JSON 样本](../examples/source-api-v1.json) 时，`source` 取 `demo`，`account` 取 `reader-1`。候选、行为和任务使用同一账号路径。接口只接受已授权接入方提交的规范化数据。

## 认证与版本

- `/healthz` 与 `/api/v1` 可匿名读取。其余 v1 接口需要 `Authorization: Bearer <token>`。服务按 token 解析主体和允许的来源集合，请求体没有改写权限的字段。
- `accountId` 是主体名下的稳定别名。`platformAccountId` 是适配器核验后提供的外部账号 ID。映射由 `(principalId, sourceId, accountId)` 唯一确定。同一别名不可换绑外部账号，同一主体下的同一个外部账号不可挂到两个别名。服务返回该映射的创建和更新时间。切换账号使用另外一条映射。
- 来源标识最多 64 字节，以小写 ASCII 字母或数字开头，后续还可用 `.`, `_`, `-`。账号别名最多 128 字节，首字符必须为 ASCII 字母或数字，后续还可用 `.`, `_`, `:`, `-`。平台原始 ID 使用字符串，即使全为数字也保留文本。
- JSON 成功结构为 `{"apiVersion":"v1","data":…}`，错误结构为 `{"apiVersion":"v1","error":{"code":…, "message":…}}`。客户端按状态码与 `code` 分支，显示文本可调整。未知版本返回 `404 unsupported_api_version`。新增可选响应字段留在 `v1`，改变已有字段含义、权限或成功条件时升主版本。`sourceVersion` 随适配器发布，仅用于能力发现。
- 请求体上限 1 MiB。除标注例外，时间和时长字段使用 Unix 毫秒和毫秒。元数据和任务内容使用 JSON 对象，适配器仅提交已筛选的非凭据字段。常见凭据键会被拒绝，链接也要去掉签名、授权参数和 URL 用户信息。服务不访问提交的链接。

## 能力、账号和数据

`bilisaild` 在启动时为 `BILISAIL_ALLOWED_SOURCES` 明确允许 `bilibili` 的主体登记 `bilibili.Capabilities()`。客户端仍需先以已验证 MID 创建稳定账号映射，再按该账号提交候选；账号切换使用另一个 `bilibili-<MID>` 别名。

下表中的 `S` 表示 `/api/v1/sources/{source}`，`A` 表示 `S/accounts/{account}`。能力声明的类型列表用于校验后续写入。`operations` 是适配器提供给消费者的额外能力声明，权限来自认证主体及账号映射。

| 方法与路径 | 请求与响应 `data` |
| --- | --- |
| `GET /api/v1/sources` | `{sources: Source[]}`，只列已登记且获授权的来源 |
| `PUT S/capabilities` | `capabilities` 样本，首次登记主体持有更新权，返回 `{source}` |
| `GET S/capabilities` | `{source}`，含 `sourceId`、`capabilities`、`updatedAtMs` |
| `PUT A` / `GET A` | PUT 接受 `account` 样本，两者都返回 `{account}` |
| `POST A/candidates:batch` / `POST A/events:batch` | 1 到 100 条，全批成功才返回回执 |
| `GET A/candidates?after=&limit=50` | `{items, nextCursor?}`，按候选 ID 升序，`nextCursor` 原样传回 `after` |
| `GET A/events?after=0&limit=50` | `{items, nextCursor}`，按入库序号升序，空页保留游标 |
| `GET A/stream` | Bearer 认证的 SSE，可用 `Last-Event-ID` 或 `after` 恢复进度通知 |

- `candidateId` 由 `sourceId + ':' + platformItemId` 生成。来源 ID 不含冒号，所以完整拼接不会混淆。候选保留类型、原站链接、标题、可选发布时间和元数据。`visibility` 为 `private`（默认）或 `public`（上游公开内容）。两个可见性值都进入各自账号的候选池。
- 相同候选 ID 在本账号内只保留一行。新的批次可刷新候选元数据，计为重复项；重放同一批次不会再次刷新。候选列表用于下游候选池读取，推荐排序和曝光由对应业务接口提供。
- `eventId` 由 `sourceId + ':' + platformEventId` 生成，去重以主体、来源、账号和 `platformEventId` 为范围。事件记录含 `sequence`、`eventId`、事件输入和 `receivedAtMs`。搜词等事件可省略 `candidateId`。填写时必须指向同一账号已入库的候选。重复事件原样提交会去重，同一事件 ID 改写内容返回 `409 event_id_conflict`，整个批次回滚。
- 回执为 `{receiptId, acceptedCount, duplicateCount, itemIds, replayed}`。`itemIds` 按输入顺序返回，包含重复项。幂等键按账号和操作分别登记。相同内容和键返回原回执并置 `replayed: true`。改正文复用键返回 `409 idempotency_conflict`。JSON 对象成员顺序和空白不影响回放，保留数值字面量与数组顺序。
- 事件读取页用于画像消费。把 `nextCursor` 和已应用的学习结果一起提交到消费者自己的事务；断线后用该游标继续。SSE 的 `id` 属于独立的通知流，`data` 包含 `sourceId`、`accountId`、`eventType`、`createdAtMs` 和通知内容。批次通知提供回执，任务通知提供状态与尝试次数。两种游标都仅可在原账号、原端点继续使用。

## 任务

| 方法与路径 | 请求与响应 `data` |
| --- | --- |
| `POST A/tasks` | `task` 样本。新任务返回 `202 {task,replayed:false}`，相同请求返回 `200 {task,replayed:true}` |
| `POST A/tasks:claim` | `claim` 样本。返回 `{task, attempt, attemptId, leaseToken, leaseExpiresAtMs}`；无任务为 `200 {task:null}`。可选 `discoveryOnly:true` 仅领取后台发现的 search 任务，省略时按原队列领取。 |
| `POST A/tasks/{taskId}/renew` | `leaseDurationMs` 与且仅且一个租约身份：当前 v1 尝试的 `leaseToken`，或账号绑定扩展尝试的 `attemptId`。返回 `{taskId,attempt,leaseExpiresAtMs}` |
| `GET A/tasks/{taskId}` | 返回任务、`attempts`、`maxAttempts`、`availableAtMs`、创建、更新时间及适用的 `result` / `error` |
| `POST A/tasks/{taskId}/result` | `outcome` 样本加上当前 `leaseToken`；返回 `{taskId,status,attempt,nextRetryAtMs?,replayed}` |
| `POST A/tasks/{taskId}/cancel` | 无请求体。取消返回任务，重复取消返回同一状态 |

任务按可领取时间、创建时间、任务 ID 排序。每次领取递增尝试次数并生成新的租约，期限为 1 至 300 秒。`taskId` 在全部尝试中保持不变，`attemptId` 标识本次尝试。队列对同一任务只发一份有效租约。服务重启沿用原到期时间。领取、查询、续租和结果处理会落实过期状态；已过期或已取消的任务不能被迟到结果改写。

持续运行的 worker 必须在租约到期前续租。续租的 `leaseDurationMs` 表示从本次服务端时间起要保证的最少剩余租期；如它短于当前剩余时间，服务保留当前到期时间，不缩短租约。续租事务同步延长任务和对应尝试的租期，并提交 `source.task.lease_renewed` 流事件。v1 使用领取时的 `leaseToken`，浏览器扩展适配器使用与该任务、主体和账号绑定的 `attemptId`。每次请求仍须通过同一主体的来源与账号授权。过期返回 `409 lease_expired` 并按队列规则结算过期尝试；旧尝试或取消后返回 `409 stale_lease`，不会恢复已失效租约。

`maxAttempts` 默认为 3，可设置 1 至 10，含第一次。成功终结为 `succeeded`。失败使用 `status: failed` 和 `error: {code,message?,retryable}`。可重试失败和过期租约按 1 秒起、逐次翻倍、最多 300 秒延迟；耗尽次数或不可重试的失败进入 `failed`。过期的延迟从租约到期时间算起，显式失败从本次结果接收时间算起。

结果键按尝试编号隔离。相同结果重放返回当时的回执，即使任务已经进入下一次尝试。提交结果时当前租约已过期返回 `409 lease_expired`，旧尝试或取消后结果返回 `409 stale_lease`，已识别的迟到结果在账本登记并发出通知。未知租约直接拒绝。相同键对应不同结果返回 `409 result_id_conflict`。

网络层可对只读、带同一幂等键的提交和同一尝试的结果回传做有界重试。领取返回不明时等待租约过期或重新轮询，不猜测租约。取消支持重复提交，已成功或失败的任务返回 `409 task_already_finished`。服务只编排记录和状态，真实站内操作由下游明确授权后执行。

常用错误包括 `401 unauthenticated`、`403 source_scope_denied` / `account_scope_denied`、`404 source_not_found` / `task_not_found`、`409 account_mapping_conflict` / `platform_account_already_linked` / `lease_expired` / `stale_lease`、`422 unsupported_capability` / `candidate_not_found`、`413 payload_too_large` 和 `503 deadline_exceeded`。`400` 表示请求格式或字段无效，通过 `error.code` 定位字段。
