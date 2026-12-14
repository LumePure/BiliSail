# 推荐与账号画像 API v1

收藏、稍后再看和推荐历史见 [推荐内容库](recommendation-library.md)。

模型配置、候选向量化、语义搜索和流式聊天见 [AI 与语义 API](ai-v1.md)。

关键词、后台内容池与反馈学习的整链验证见[推荐闭环](../../docs/validation/bilisail-discovery-feedback-pipeline.md)。

先用[来源 API](source-api-v1.md)登记来源、绑定账号，再提交候选和行为。推荐服务读取同一份 SQLite。它不登录站点、不主动抓取，也不执行站内写入。接口沿用 v1 的 Bearer、毫秒时间和 `{apiVersion,data}`／`{apiVersion,error}`，有请求体的接口只接收一个 JSON 对象，最大 1 MiB。

## 接进 Go 服务

`recommendationapi.NewHandler` 可独立挂载；集成到现有服务时用 `Routes` 把精确的 method/path pattern 加到共享 mux：

```go
// Imports: backend/internal/recommendation, backend/internal/recommendationapi.
// store is the same *sqlite.Store used by the source API.
svc := recommendation.New(store, store, recommendation.Options{})
for pattern, handler := range recommendationapi.Routes(svc, authenticator) {
    mux.Handle(pattern, handler)
}
```

`bilisaild` 将 `Routes` 挂到主 mux，推荐和来源接口共用同一 SQLite。签发端通过 `sourceapi.Principal.RecommendationProfile` 授予推荐和画像权限。所有推荐和画像路由（含配置查询）对缺少权限的 Bearer 返回 `403 recommendation_profile_denied`，对无效凭据返回 401。业务层同时检查主体、`AllowedSources` 与账号归属。候选和行为读写继续使用 [来源 API](source-api-v1.md)，扩展使用独立的配对会话。

创建推荐轮次最多 100 秒，其中向量评分最多 25 秒、模型导演最多 60 秒。显式模型画像重建和模型探针生成各最多 65 秒，其中模型推理最多 55 秒。确定性画像重建、规则探针和其他推荐 API 仍为 10 秒。

## 一次换批、续页和反馈

下文 `A` 为 `/api/v1/sources/{source}/accounts/{account}`，`R` 为 `A/recommendations`。所有读取均需认证。创建轮次、记录曝光与写反馈分别调用；预取不会算作曝光。

| 方法与路径 | 请求与响应 `data` |
| --- | --- |
| `POST R` | `{mode?, accounts?, idempotencyKey?, discovery?}` → 201 轮次。默认 `ranked`，惊喜队列用 `surprise`。重放原请求键返回同轮次及 `replayed:true`。 |
| `GET R/{run}?cursor=&limit=20` | `{items,nextCursor?}`。游标原样回传；省略表示从第一位开始。 |
| `POST R/{run}/impressions` | `{ranks:[1,4]}` → `{ok:true}`。只提交真正可见的条目；重复确认保留首次曝光时间，无效 rank 使整批回滚。 |
| `PUT R/{run}/feedback/{rank}` | `{kind:"click"}` → `{ok:true}`。支持 `click`、`like`、`dislike`、`hide`；同一条目保存一个当前反馈，覆盖会撤回上一条反馈证据。 |
| `DELETE R/{run}/feedback/{rank}` | 撤回当前反馈和学习影响，保留实际曝光与反馈证据记录。 |
| `GET R?before=&limit=20` | `{items,nextCursor?}`。最近创建的轮次在前；下页使用 `before=nextCursor`。 |
| `GET R/{run}/history?after=&limit=20` | `{items,nextCursor?}`。读取原始条目、首次曝光和当前反馈，包含之后被屏蔽的条目；下页使用 `after=nextCursor`。 |

示例可复制自 [JSON 请求样本](../examples/recommendation-v1.json)。首次请求返回 `id`，将它用作后续路径中的 `{run}`。换批使用新的请求键。重试同一次创建应沿用原键与账号顺序；修改模式或账号后复用键返回 `409 idempotency_conflict`。读取不产生曝光。反馈撤回后原轮次可恢复该条目，但新轮次仍尊重已确认曝光。

### 排序与隔离

- 哔帆推荐传 `discovery:true`，只消费带 `metadata.discoveryStrategy` 的候选。取值为 `feed`、`trending`、`hot`、`search`、`related_chain`、`explore`、`channel`、`creator`。省略该选项继续使用原候选库存。重试同一轮次须保留该选项。
- 配置聊天模型后，发现模式每账号一次最多评估 90 条新候选，每批最多 30 条。普通候选分数至少 0.60，`explore` 至少 0.58。SQLite 按来源账号保存评分和准入所需字段。模型、相关画像或候选内容变化时重评。缺失结果只请求未返回的条目，重试耗尽返回 `evaluation_response_missing`。候选评估与推荐导演分别运行。
- 远程模型只收到公开候选文本和按权限裁剪的画像摘要。发现模式的模型评分、粗分类、风格和系列可从条目的 `discovery` 字段读取。评估诊断保存在本地，页面仍使用现有推荐理由。没有配置聊天模型时，用本地规则筛选发现候选。
- 不指定 `accounts` 时只使用路径账号。数组中的 `{sourceId,accountId}` 用于显式加入其他来源账号，一轮最多八个来源且每个来源只选一个账号。同名别名不合并；每条内容只用所属账号的画像和行为，反馈也回写该账号。候选即便标为 `public` 也不会跨账号读取。
- 每个账号按来源游标遍历全部候选并保留基础分最高的 400 条进入候选池，轮次保留最多 200 条。基础分考虑兴趣、时效、作者和时长偏好；随后应用已启用信号并打散相邻同主题／来源。分数相同时按完整候选 ID 排序。惊喜队列要求有未覆盖主题且无避雷信号，开放度 0 停用；普通轮次每第五位给满足条件的惊喜候选加分。
- 创建轮次时，所有账号共用 16 MiB 的候选快照预算，按进入排序池的候选累计元数据和所有字符串字段的字节数。超出预算立即返回 `413 candidate_snapshot_too_large`；不调用排序提供方，不截断成部分结果，也不保存轮次。可减少本轮账号，或精简来源提交的候选数据后重试。
- 过滤已完成观看、当前被隐藏／不喜欢的条目、明确屏蔽主题、过期／需复审内容，以及过去 7 天在其他轮次确认曝光的候选。弱避雷仅降低同主题分数，明确纠正才长期屏蔽该主题。时间线较老的长青内容不因年龄单独淘汰。
- 续页按原 rank 分页，并重新检查当前候选和归属账号的偏好。关闭探索后，跳过属于该账号的惊喜轮次条目，以及普通轮次中标为 `exploration` 的条目。其余条目沿用原 rank，历史照常保留。新入库候选进入下一轮。游标只适用于原轮次、原账号。当前 token 丢失轮次中某个来源时，轮次不再可读。
- `reasons` 提供可本地化的代码和可选细节，如 `fresh`、`interest`、`diversity`、`preferred_duration`、`soft_avoidance`、`exploration`、`eligible`。初选与实际可见分别记账。历史分页和证据列表的尾页可能用空页确认结束。

## 画像、证据和探针

| 方法与路径（相对 A） | 请求与响应 `data` |
| --- | --- |
| `GET /profile` | 五层视图 `core/values/interests/roles/surface`，另含偏好、觉察、洞察、探针、证据引用和 `sourceCursor`。 |
| `GET /profile/discovery` | 供来源生产者使用的 `keywords`、`relatedCandidateIds`、`explore`、`avoid` 和 `useRanking`。这是补池输入，不等于已发出任务。 |
| `GET /profile/pipeline` | 当前账号的后台状态、可展示库存 `available`、目标 `target`、待执行搜索数 `queued` 和安全错误码。 |
| `POST /profile/refresh` | `{}` 执行一次后台内容池准备，生成文案并按缺口派发来源搜索任务，返回后台状态。 |
| `PATCH /profile` | 编辑 `core`、`values`、`roles`、`surface`、`preferences`；提交某层即替换该层手动值，省略则不改。 |
| `PUT /profile/corrections` | `{topic,polarity}`。取值 `prefer`、`avoid`、`neutral`（明确否定推断）或空字符串（释放手动纠正）。 |
| `GET /profile/evidence?after=&limit=20` | `{items,nextCursor?}`。引用字段为 `id`；分页用返回的 `nextCursor`，不是 `sourceCursor`。 |
| `DELETE /profile/evidence/{sequence}` | 撤回学习投影中的一条来源事实。用证据的 `sequence`，不是 `ledgerId`，不删除来源事件。 |
| `POST /profile/rebuild` | `{}` 从仍有效的持久证据重建。显式 `{model:true}` 可调用已注入的画像模型。手动层和明确纠正继续生效。 |
| `POST /profile/probes` | `{topic,kind:"interest"}` 或 `kind:"avoidance"` → 201 探针。创建不会立即修改偏好。 |
| `POST /profile/probes:generate` | 从相邻候选主题与反复的负反馈生成各至多一个兴趣／避雷探针，返回画像。同类仍有待处理探针时不重复生成。 |
| `POST /profile/probes/{probe}` | `{action:"confirm"|"reject"|"defer"|"restore"}` → 更新后的画像。确认是明确用户裁决。 |

证据按事件 ID 和来源序号去重，消费进度与同页证据一起提交。读取画像、生成／续读推荐会消费新增事件；集成方可以借这些入口驱动，不必在每条上报后另启工作线程。证据中的来源动作撤回与推荐条目反馈撤回独立。行为不会定性用户的核心或价值观；有模型推断且引用仍有效时才显示推断层，手动层优先。觉察展示近期主题证据与状态；洞察用 `pending`、`confirmed`、`rejected` 区分弱推断和明确裁决。

配置聊天模型后，后台每 5 秒扫描当前来源账号的新反馈。3 条反馈在 5 秒去抖后触发增量学习，较少反馈按 10 分钟间隔处理。成功结果和学习游标同事务保存。撤回时按仍有效的证据重新投影，手动纠正优先。新兴趣使关键词与候选评估缓存失效，并触发后续补池。

后台内容池目标为 300 条，低于 270 条时补量，常规准备周期为 60 秒。搜索任务沿用来源任务租约。桌面执行器使用 `POST A/tasks:claim` 的 `{leaseDurationMs:120000,discoveryOnly:true}` 领取后台发现任务，原有通用领取不传该字段。已配对浏览器也可执行原搜索任务，两种执行器共享租约。账号切换暂停前一个账号的后台规划。

升级现有 BiliSail Go 数据库后，首次消费该账号时会补放旧来源游标之前的事件，以补齐旧规则漏记的证据。每次调用至多补放十页，每页 100 条，证据和独立补放进度在同一事务提交。返回 `503 source_replay_pending` 时重试同一请求即可继续，服务在补放完成后提供新投影。手动画像、明确纠正、证据手动撤回与推荐轮次反馈都保留。这次迁移的数据来源是同库的 `source_events`。

主题起于 `trial`，累计五条证据或持续至少七天并有重复证据后进入 `active`；30 天沉默后减半转 `decaying`，60 天转 `archived`；新证据唤回已衰减主题。明确纠正不按行为衰减。

兴趣探针有效 14 天，避雷探针有效 3 天。推迟到期后的首次读取会开始并保存完整的新观察窗口。显式恢复同样开启新窗口。同一探针前两次分别推迟 7／14 天，第三次及以后进入 30 天冷却，状态为 `expired`。`restore` 保留探针 ID 和累计推迟次数。显式拒绝使用 `rejected` 状态，自动生成会排除该主题。手动提出须等 30 天冷却，也可显式恢复原探针。普通到期后的冷却为 7 天，过后可再次自动提出。同一观察窗口内来自三个不同候选的相关强信号可软晋升。撤回支持信号会重算，只有明确确认才写入持久纠正。

需要查找相邻兴趣时，生成端逐页扫描同账号候选，只保留最佳主题和证据引用。单次扫描最多 2,000 条和 16 MiB（含不符合条件的候选）。超限返回 `413 candidate_scan_limit_exceeded` 或 `413 candidate_snapshot_too_large`，整次生成不提交探针。提交前若画像或证据已变更，返回 `409 profile_changed`，可重试。避雷只使用已有证据。

### 来源字段

候选 `metadata` 可提供 `topic/category`、`topics/tags`、`creator`（也读 `authorName`）、`durationMs`。缺少 `category` 时使用 BiliSail 已有的 `categoryName`。时效可提供 `validUntilMs`、`temporalState`（`expired/superseded`）、`temporalScope`、`temporalClass`、`temporalConfidence` 与 `temporalNextReviewAtMs`。标为 `hook` 的过时引子不阻断主体。对于高置信度 `breaking/current/versioned`，未显式提供复审时间时分别按 3／60／120 天判为需复审；没有准确发布时间的候选不用入库时间推断过期。适配器应只传已确认的时效状态和时间。

来源行为消费 `watch.completed`、`watch.progress`、`like`、`favorite`、`follow`、`coin`、`comment`、`view`、`click`、`search`、`dislike`、`hide`，也支持 `interaction` 加 `metadata.action` 的规范化输入。直接 `feedback` 事件兼容 OpenBiliClaw 的 `metadata.feedback_type` 与本 API 的 `feedbackType`。值 `like`、`dislike`、`comment` 会归一为对应画像信号，`dismiss` 不写长期画像。对观看或附带播放时长的点击，请传 `watchSeconds/videoDurationSeconds`。已看至少 80% 才标为完成，否则至少 30 秒才记弱观看。搜索使用 `query` 或主题字段。

来源撤回使用 `action:"feedback", feedbackType:"retraction", retractedAction:"like"`（也支持 `favorite/follow`），兼容 `feedback_type/retracted_action`。优先使用同账号已有的 `candidateId`，缺失时可通过 `metadata.platformItemId` 匹配已有候选。Bilibili 事件也可从 `metadata.bvid` 或 `metadata.url` 提取稳定 ID。支持 `bilibili.com`、`www.bilibili.com` 和 `m.bilibili.com` 下的 HTTPS 视频页，以及 `space.bilibili.com` 下的 HTTPS 用户空间。学习证据只写入经同账号候选验证的 ID，字段互相冲突时不匹配。

站内撤回只作用于同账号、同候选、同动作且在它之前的站内互动。同一毫秒按来源事件序号定先后。对撤回事件调用证据撤回接口后，按仍生效的事件重新投影。推荐条目反馈和带推荐标记的上游反馈保留独立身份。非 Bilibili 来源旧版的直接 `feedback` 撤回仍可作用于同类历史反馈。

## 可选能力与验证边界

`GET /api/v1/recommendation-features` 返回配置开关，不表示上游模型已通。导演默认 `off`，策略默认 `agent_jev`；Jev、封面、关键帧、向量和弹幕信号均独立关闭。Go 导演在前 40 条的合格窗口内执行：`agent_only` 使用 Agent 排序；`agent_jev` 先 Agent 再 Jev；`jev_recurrent` 仅 Jev。启用 Jev 导演时，逐对选择接收已选前缀、剩余候选与准确的返回数量，最多十次，余下条目按原相对顺序补齐。`shadow` 持久化对照顺序，不替换展示顺序；`enforce` 采用已校验顺序。独立打开 Jev 时仅保留决策对照。可选评分使用有界窗口的已过滤候选、有限幅度和超时，不允许提供方引入候选 ID。

运行时若提供方报错、超时或给出无效结果，`shadow` 和 `off` 对照模式仍发布确定性基线，轮次的 `shadowError` 记录 `provider_failed` 或 `invalid_provider_result`，对照顺序留空。`enforce` 直接返回提供方错误。启用但未注入对应实现时返回 `503 provider_unavailable`。取消不提交轮次。画像模型输出必须引用本次提交的证据，撤回相关证据会停止展示该推断层。

依据 OpenBiliClaw `61a2806`（MIT）中 `recommendation/engine.py`、`recommendation/director/controller.py`、`soul/profile.py`、`soul/overrides.py`、`soul/topic_lifecycle.py` 和两类 speculator 的行为独立实现。Go 版采用上游探针数据模型的 14／3 天默认值；该提交的上游部署配置默认两类都是 3 天。Go 独有的显式 `restore` 保留同一探针的累计推迟次数。

普通启动未配置模型时保留本地排序与行为画像。桌面端通过 AI API 配置 Chat 后启用 `agent_only` 模型重排；单独配置 Embedding 后，由账号向量索引给推荐加入语义分。封面、视频关键帧、弹幕向量及 Jev 提供器是独立能力，不由这两个模型设置默认开启。
