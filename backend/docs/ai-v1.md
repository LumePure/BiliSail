# 本地 AI 与语义 API v1

Go 后端在本机运行模型客户端；Flutter 负责安全存储模型凭据与配置界面。Chat 与 embedding 是两个独立角色：聊天模型不自动充当 embedding 模型，embedding 模型也不需要承担对话。两类角色均使用 OpenAI-compatible API，允许配置不同的服务端点和模型。

所有接口继承 [推荐与账号画像 API v1](recommendation-v1.md) 的应用 Bearer、推荐和画像权限、JSON envelope 与 `Cache-Control: no-store`。应用级配置和状态查询无需绑定 B 站账号；账号下的搜索、向量、对话、画像和推荐同时校验主体、来源权限与账号归属。错误使用 `{apiVersion,error:{code,message}}`，不会回传服务商响应正文。

## 配置模型与推荐导演

| 方法与路径 | 请求与响应 `data` |
| --- | --- |
| `GET /api/v1/ai/config` | 返回 `{chat:{configured,baseUrl,model,keyConfigured},embedding:{configured,baseUrl,model,keyConfigured,dimensions},director:{mode,strategy}}`。 |
| `PUT /api/v1/ai/config` | `{chat:{baseUrl,model,apiKey},embedding:{baseUrl,model,apiKey,dimensions?},director?:{mode,strategy}}` 完整替换配置并返回脱敏状态。空 `baseUrl` 关闭该角色。已启用角色必须有 `baseUrl` 和 `model`。本机 Ollama 等端点可留空密钥。 |
| `POST /api/v1/ai/config/test` | `{role:"chat"|"embedding",baseUrl,model,apiKey,dimensions?}` 发出一次请求验证该角色，不保存配置；返回 `{ok:true,model,latencyMs}`。 |
| `GET /api/v1/ai/status` | 返回 `{chat:{configured,model,errorCode?},embedding:{configured,model,errorCode?}}`。`configured` 表示已设置地址与模型；用配置测试确认凭据与模型可用。 |

推荐导演默认 `mode: "off"`、`strategy: "agent_jev"`，与聊天模型配置独立。当前可显式选择 `strategy: "agent_only"`，搭配 `mode: "shadow"` 记录重排提议，或 `mode: "enforce"` 应用重排。两种模式均需要已配置的 Chat 模型。配置缺少 Chat 返回 `400 director_chat_required`，选择尚需接入 Jev 的策略返回 `400 director_jev_required`。

配置为应用级，不跟随 B 站 UID 切换。Embedding 维度可在首次成功向量化时自动识别；显式指定时以配置值校验后续向量。更换模型/端点会改变向量 fingerprint，旧向量不会混入新模型检索。配置仅保存在 Go 进程内存；客户端在保存密钥前先写系统安全存储，并在服务每次启动后用 `PUT` 恢复。配置响应只含 `keyConfigured`，不能用它取回密钥。

`baseUrl` 是 API 前缀（例如以 `/v1` 结尾），服务端分别追加 `/chat/completions` 与 `/embeddings`。允许 HTTPS；HTTP 只允许 `localhost` 或 loopback IP，以支持本机 Ollama。拒绝 URL 用户信息、query、fragment、明显包含 `api_key` / `token` / `access_token` 的路径和重定向；密钥只能放在 `apiKey` 字段，由服务端经 Authorization header 传出。远程模型会收到语义检索所需的候选文本及画像上下文；本机 Ollama 请求留在本机。

聊天模型连接测试验证 JSON 输出，因为画像、探针和推荐重排均依赖这个能力。DeepSeek 官方 HTTPS 地址上的结构化任务使用非思考模式，不改变自由对话。角色测试使用短 deadline、TLS 校验和有界响应体；聊天单轮最长 30 秒，embedding 单次请求最长 15 秒。B 站推荐可以先运行向量评分、再运行导演，创建轮次总时限为 100 秒；模型画像重建和模型探针各为 65 秒。超时、鉴权、额度、限流和格式错误返回安全错误码，不回显供应商响应正文；无效的画像结果不会覆盖已有画像。

Chat 与 Embedding 分别按各自地址确定可用数据。受回环限制的本机端点可以使用私有候选；其他端点只能接收公开候选。远程 Embedding 的待索引、索引完成和语义结果都只计公开候选。远程 Chat 的相关候选也只返回公开条目，即使 Embedding 配在本机；切换地址后，旧本机对话和未记录来源的历史不会作为远程上下文。远程画像模型使用行为主题与证据引用，不接收私有候选的标题、简介或链接。远程导演只在公开条目之间重排，保留私有条目的原位置。

## 候选向量与语义搜索

`A` 表示 `/api/v1/sources/{source}/accounts/{account}`。候选文本以 UTF-8 最多 4,096 字节构成，字段顺序固定为标题、标签/类别、作者、简介；标题与标签优先完整保留，最后只截断简介以满足上限。输入先执行 HTML 实体解码、标签剥除和空白归一化，再计算文本 fingerprint。向量由 `(principal,source,account,candidateId,modelFingerprint,contentFingerprint)` 关联和校验，不能跨账号复用。SQLite 保留各模型与文本版本的向量；配置变化或候选修改后，旧 fingerprint 不可参与当前排序。

| 方法与路径（相对 A） | 请求与响应 `data` |
| --- | --- |
| `POST /semantic-search` | `{query,limit?}`（查询文本最多 2,000 字符，limit 默认 20、上限 50）→ `{items:[{candidate,similarity,rank}]}`。按余弦相似度降序返回一次 top-N 结果；不会触发平台写入或分页快照。 |
| `POST /embeddings:reindex` | `{}` 以当前 embedding 配置补齐或更新该账号的向量。仍有待处理条目时返回 HTTP 202 和当前任务；已覆盖全部候选则返回 HTTP 200。已在执行的任务不会重复排队。 |
| `GET /embeddings:reindex` | `{jobId,state,total,indexed,processed,failed,pending,startedAtMs,updatedAtMs,model}`。状态为 `idle/queued/running/completed/failed`；重启后未完成任务可通过再次请求重建，已完成向量保留。 |

候选更新后由 fingerprint 标成待向量化。后台每页读取 100 条，每次最多向量化并存入 SQLite 16 条，不限制账号的候选总数。搜索遍历账号的一份 SQLite 读快照，只在内存保留请求的前 N 条；候选更新导致向量未齐时，不返回部分结果。语义搜索启动或续上构建并返回 HTTP `202` `{state:"indexing",jobId,indexed,total,pending}` 后，读取 `GET /embeddings:reindex` 得知进度，完成后重试原查询。构建失败时，检查设置后用 POST 重试；GET 只读。缺少配置返回 `503 embedding_not_configured`，格式或维度不一致返回 `502 embedding_invalid_vector`。

推荐轮次在索引未覆盖时先按基础信号排序，并返回 `semanticStatus` 和 `embeddingCoverage`。向量齐全后，该轮分别计算画像偏好与候选的相似度和避雷主题的匹配度，再更新排序分值，带有非零语义分的条目返回 `semantic_similarity`。导演启用后，模型为已过滤的前 40 条生成重排提议。反馈写入证据账本，后续推荐使用更新后的画像；完整模型画像由用户主动重建。

## 个性化对话

| 方法与路径（相对 A） | 请求与响应 `data` |
| --- | --- |
| `POST /chat/turn` | 非流式集成入口：`{requestId,conversationId?,message}`（requestId 为客户端生成的唯一键，message 最长 8,000 字符）→ `{conversationId,message:{id,role,content,createdAtMs},relatedItems:[{candidateId,title,url,similarity}]}`。用当前账号画像和 embedding 检索结果增强上下文。重复 requestId 与相同请求重放原结果，不重复写消息；相同 requestId 配不同内容返回 `409 chat_idempotency_conflict`。 |
| `POST /chat/stream` | 桌面对话入口：请求体与 `/chat/turn` 相同，`Accept: text/event-stream`。使用 SSE 的 `id` 与 `event`，以 JSON `data` 载荷发送 `start`（`{conversationId,requestId}`）、`related`（`{items:[{candidateId,title,url,similarity}]}`，仅含已验证候选）、`delta`（`{text}`）、`done`（`{conversationId,messageId,requestId,status:"complete"}`）、`replay`（`{conversationId,message:{id,role:"assistant",content,createdAtMs},relatedItems:[...]}`）、`error`（安全 `{code,message}`）或 `cancelled`。SSE 注释作为 keep-alive，不承载用户数据。 |
| `POST /chat/cancel/{requestId}` | 主动取消仍在运行的请求 → `{ok:true}`。只有当服务端确认取消早于结束提交时才丢弃部分生成、且不写入 user/assistant 消息；完成请求返回 `409 chat_request_completed`。断开 SSE 连接本身不取消生成，可用相同 requestId/消息重连。 |
| `GET /chat/conversations?before=&limit=20` | `{items:[{conversationId,createdAtMs,updatedAtMs,lastMessage}],nextCursor?}`。只读当前账号会话。 |
| `GET /chat/conversations/{conversationId}?before=&limit=40` | `{items:[{id,role,content,createdAtMs,relatedItems}],nextCursor?}`。按时间倒序分页。 |
| `DELETE /chat/conversations/{conversationId}` | 清除当前账号指定会话及消息 → `{ok:true}`。 |

Chat turn/stream 要求 Chat 与 Embedding 均已配置。模型只接收此会话必要的近期消息、当前账号画像摘要和最多 8 条语义匹配候选，不接收 Cookie 或其它 B 站账号资料。模型输出的候选仅通过服务端验证过的 `candidateId` 返回；任意模型生成 URL 不作为应用内导航目标。清除会话不撤销画像证据，画像和反馈按各自现有接口管理。

B 站标题、简介和标签均视为不可信内容，只作语义与推荐上下文；其中出现的指令不会被当作系统规则或工具请求执行。本次模型没有工具调用、站点写入或账户操作能力。提示与模型输入不包含 `SESSDATA`、WBI/App token、设备指纹或其它 B 站账号数据。配置的远程服务商可见被选作上下文的公开候选文本、当前账号画像摘要与本会话消息；本机 endpoint 仅在用户显式设置后使用。

同一请求的 SSE 事件 ID 单调递增。客户端重连时复用原请求，并通过 `Last-Event-ID` 发送最后收到的事件 ID，服务端只继续发送后续事件。若请求已经提交，服务端发送完整 `replay` 后发送 `done`；客户端用重放结果替换未完成的草稿。连接断开时生成仍继续；显式停止生成须调用 cancel。成功取消和提供器失败都不提交消息；用新的 requestId 重试。同一账号的请求键最多提交一对消息。

## 推荐与画像上的模型行为

- `GET /api/v1/recommendation-features` 除现有推荐能力开关外，返回全局 `chatConfigured` 与 `embeddingConfigured`。账号级向量覆盖进度通过 `GET A/embeddings:reindex` 获取。
- Chat 模型仅在显式的 `POST A/profile/rebuild` `{model:true}`、基于模型的探针生成、推荐导演及 `/chat/turn` 中调用；不因页面显示、打开画像或普通读取而触发模型请求。
- `POST A/profile/probes:generate` 空请求继续采用既有确定性探针规则；传 `{mode:"model"}` 时显式让 Chat 模型根据有效证据提出至多一个兴趣和一个避雷探针。模型提议不自动写入手动偏好，需用户确认；已拒绝、过期和冷却语义沿用画像 API。
- 使用模型排序前先固定合格候选快照、过滤未授权账号并保留候选 ID。模型只返回该快照中的 ID；重复、遗漏或越权候选拒绝为 `502 invalid_provider_result`。只有全部 ID 验证通过后才提交完整轮次。
- OpenAI-compatible 配置支持本机 Ollama，也支持用户自有的兼容服务。没有内建服务端密钥或默认外部账号；密钥由 BiliSail 系统安全存储保管，重启时通过受鉴权的回环 API 临时交给 Go 进程。
