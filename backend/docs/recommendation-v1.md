# 推荐与账号画像 API v1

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

`bilisaild` 主入口以同一个 SQLite store 构造 `recommendation.New(store, store, recommendation.Options{})`，并把 `Routes` 注册到主 mux。Bearer 提供主体和来源权限；业务层再校验完整账号三元组。组合根要确保 Bearer 由拥有推荐和画像权限的客户端持有；来源协议的 `AllowedSources` 只表达来源范围，不区分终端用户和写入适配器。候选和行为读写仍由现有来源 API 提供。

## 一次换批、续页和反馈

下文 `A` 为 `/api/v1/sources/{source}/accounts/{account}`，`R` 为 `A/recommendations`。所有读取均需认证。创建轮次、记录曝光与写反馈分别调用；预取不会算作曝光。

| 方法与路径 | 请求与响应 `data` |
| --- | --- |
| `POST R` | `{mode?, accounts?, idempotencyKey?}` → 201 轮次。默认 `ranked`，惊喜队列用 `surprise`。重放原请求键返回同轮次及 `replayed:true`。 |
| `GET R/{run}?cursor=&limit=20` | `{items,nextCursor?}`。游标原样回传；省略表示从第一位开始。 |
| `POST R/{run}/impressions` | `{ranks:[1,4]}` → `{ok:true}`。只提交真正可见的条目；重复确认保留首次曝光时间，无效 rank 使整批回滚。 |
| `PUT R/{run}/feedback/{rank}` | `{kind:"click"}` → `{ok:true}`。支持 `click`、`like`、`dislike`、`hide`；同一条目保存一个当前反馈，覆盖会撤回上一条反馈证据。 |
| `DELETE R/{run}/feedback/{rank}` | 撤回当前反馈和学习影响，保留实际曝光与反馈证据记录。 |
| `GET R?before=&limit=20` | `{items,nextCursor?}`。最近创建的轮次在前；下页使用 `before=nextCursor`。 |
| `GET R/{run}/history?after=&limit=20` | `{items,nextCursor?}`。读取原始条目、首次曝光和当前反馈，包含之后被屏蔽的条目；下页使用 `after=nextCursor`。 |

示例可复制自 [JSON 请求样本](../examples/recommendation-v1.json)。首次请求返回 `id`，将它用作后续路径中的 `{run}`。换批使用新的请求键。重试同一次创建应沿用原键与账号顺序；修改模式或账号后复用键返回 `409 idempotency_conflict`。读取不产生曝光。反馈撤回后原轮次可恢复该条目，但新轮次仍尊重已确认曝光。

### 排序与隔离

- 不指定 `accounts` 时只使用路径账号。数组中的 `{sourceId,accountId}` 用于显式加入其他来源账号，一轮最多八个来源且每个来源只选一个账号。同名别名不合并；每条内容只用所属账号的画像和行为，反馈也回写该账号。候选即便标为 `public` 也不会跨账号读取。
- 每个账号按来源游标最多读取 2,000 条候选，轮次保留最多 200 条。排序先按兴趣、时效、作者和时长偏好，再打散相邻同主题／来源。分数相同时按完整候选 ID 排序。惊喜队列要求有未覆盖主题且无避雷信号，开放度 0 停用；普通轮次每第五位给满足条件的惊喜候选加分。
- 创建轮次时，所有账号共用 16 MiB 的候选快照预算，按进入排序池的候选累计元数据和所有字符串字段的字节数。超出预算立即返回 `413 candidate_snapshot_too_large`；不调用排序提供方，不截断成部分结果，也不保存轮次。可减少本轮账号，或精简来源提交的候选数据后重试。
- 过滤已完成观看、当前被隐藏／不喜欢的条目、明确屏蔽主题、过期／需复审内容，以及过去 7 天在其他轮次确认曝光的候选。弱避雷仅降低同主题分数，明确纠正才长期屏蔽该主题。时间线较老的长青内容不因年龄单独淘汰。
- 续页保留轮次条目和 rank，用原排序快照分页，同时重新检查当前候选和账号限制；被屏蔽的 rank 会跳过。新入库候选进入下一轮。游标只适用于各自原轮次、原账号；当前 token 丢失轮次中某个来源时，轮次不再可读。
- `reasons` 提供可本地化的代码和可选细节，如 `fresh`、`interest`、`diversity`、`preferred_duration`、`soft_avoidance`、`exploration`、`eligible`。初选与实际可见分别记账。历史分页和证据列表的尾页可能用空页确认结束。

## 画像、证据和探针

| 方法与路径（相对 A） | 请求与响应 `data` |
| --- | --- |
| `GET /profile` | 五层视图 `core/values/interests/roles/surface`，另含偏好、觉察、洞察、探针、证据引用和 `sourceCursor`。 |
| `GET /profile/discovery` | 供来源生产者使用的 `keywords`、`relatedCandidateIds`、`explore`、`avoid` 和 `useRanking`。这是补池输入，不等于已发出任务。 |
| `PATCH /profile` | 编辑 `core`、`values`、`roles`、`surface`、`preferences`；提交某层即替换该层手动值，省略则不改。 |
| `PUT /profile/corrections` | `{topic,polarity}`。取值 `prefer`、`avoid`、`neutral`（明确否定推断）或空字符串（释放手动纠正）。 |
| `GET /profile/evidence?after=&limit=20` | `{items,nextCursor?}`。引用字段为 `id`；分页用返回的 `nextCursor`，不是 `sourceCursor`。 |
| `DELETE /profile/evidence/{sequence}` | 撤回学习投影中的一条来源事实。用证据的 `sequence`，不是 `ledgerId`，不删除来源事件。 |
| `POST /profile/rebuild` | `{}` 从仍有效的持久证据重建。显式 `{model:true}` 可调用已注入的画像模型。手动层和明确纠正继续生效。 |
| `POST /profile/probes` | `{topic,kind:"interest"}` 或 `kind:"avoidance"` → 201 探针。创建不会立即修改偏好。 |
| `POST /profile/probes:generate` | 从相邻候选主题与反复的负反馈生成各至多一个兴趣／避雷探针，返回画像。同类仍有待处理探针时不重复生成。 |
| `POST /profile/probes/{probe}` | `{action:"confirm"|"reject"|"defer"|"restore"}` → 更新后的画像。确认是明确用户裁决。 |

证据按事件 ID 和来源序号去重，消费进度与同页证据一起提交。读取画像、生成／续读推荐会消费新增事件；集成方可以借这些入口驱动，不必在每条上报后另启工作线程。证据中的来源动作撤回与推荐条目反馈撤回独立。行为不会定性用户的核心或价值观；有模型推断且引用仍有效时才显示推断层，手动层优先。觉察展示近期主题证据与状态；洞察用 `pending`、`confirmed`、`rejected` 区分弱推断和明确裁决。

主题起于 `trial`，累计五条证据或持续至少七天并有重复证据后进入 `active`；30 天沉默后减半转 `decaying`，60 天转 `archived`；新证据唤回已衰减主题。明确纠正不按行为衰减。

兴趣探针有效 14 天，避雷探针有效 3 天。推迟到期或显式恢复时，按类型开启新的观察窗口，已保存的活跃探针截止时间不重写。同一探针的推迟次数累计：前两次分别推迟 7／14 天，第三次及以后进入 30 天冷却，状态为 `expired`。`restore` 可重新激活探针，但不清零推迟次数。显式拒绝冷却 30 天，普通过期冷却 7 天；冷却期间不重复提同一主题。同一观察窗口内来自三个不同候选的相关强信号可软晋升；撤回支持信号会重算，只有明确确认才写入持久纠正。

### 来源字段

候选 `metadata` 可提供 `topic/category`、`topics/tags`、`creator`（也读 `authorName`）、`durationMs`。时效可提供 `validUntilMs`、`temporalState`（`expired/superseded`）、`temporalScope`、`temporalClass`、`temporalConfidence` 与 `temporalNextReviewAtMs`。标为 `hook` 的过时引子不阻断主体。对于高置信度 `breaking/current/versioned`，未显式提供复审时间时分别按 3／60／120 天判为需复审；没有准确发布时间的候选不用入库时间推断过期。适配器应只传已确认的时效状态和时间。

来源行为消费 `watch.completed`、`watch.progress`、`like`、`favorite`、`follow`、`coin`、`comment`、`view`、`click`、`search`、`dislike`、`hide`，也支持 `interaction` 加 `metadata.action` 的规范化输入。直接 `feedback` 事件兼容上游 OpenBiliClaw 的 `metadata.feedback_type`，值 `like`、`dislike`、`comment` 会归一为对应画像信号，`dismiss` 是只影响单条候选的软移除，不写长期画像；同时也接受本 API 的 camelCase `feedbackType`。对观看或附带播放时长的点击，请传 `watchSeconds/videoDurationSeconds`：已看至少 80% 才标为完成，否则至少 30 秒才记弱观看。曝光、页面打开、暂停不等于完成观看。搜索使用 `query` 或主题字段；浏览器互动带 `candidateId` 时用同账号候选，缺失时可用 `metadata.platformItemId` 补充同来源身份。来源撤回使用 `action:"feedback", feedbackType:"retraction", retractedAction:"like"`（也支持 `favorite/follow`）；`feedback_type/retracted_action` 兼容上游旧字段。撤回的字段和值必须由接入方保留，否则不能从普通 `feedback` 推断撤回。

## 可选能力与验证边界

`GET /api/v1/recommendation-features` 返回配置开关，不表示上游模型已通。导演默认 `off`，策略默认 `agent_jev`；Jev、封面、关键帧、向量和弹幕信号均独立关闭。Go 导演在前 40 条的合格窗口内执行：`agent_only` 使用 Agent 排序；`agent_jev` 先 Agent 再 Jev；`jev_recurrent` 仅 Jev。启用 Jev 导演时，逐对选择接收已选前缀、剩余候选与准确的返回数量，最多十次，余下条目按原相对顺序补齐。`shadow` 保留基线并持久化对照顺序；`enforce` 采用已校验顺序。独立打开 Jev 时保留决策对照，不改变基线。可选评分使用有界窗口的已过滤候选、有限幅度和超时，不允许提供方引入候选 ID。启用但未注入对应实现时返回 `503 provider_unavailable`；提供方失败或结果无效不发布轮次。画像模型输出必须引用本次提交的证据，撤回相关证据会停止展示该推断层。

依据 OpenBiliClaw `61a2806`（MIT）中 `recommendation/engine.py`、`recommendation/director/controller.py`、`soul/profile.py`、`soul/overrides.py`、`soul/topic_lifecycle.py` 和两类 speculator 的行为独立实现。Go 版采用上游探针数据模型的 14／3 天默认值；该提交的上游部署配置默认两类都是 3 天。Go 独有的显式 `restore` 保留同一探针的累计推迟次数。

Go 版在单轮候选窗口编排，不复用上游跨屏规划缓存和修复轨迹；模型传输、视觉／关键帧计算和向量索引由注入的提供方负责。基础排序和画像不需要模型提供方；配置启用但未注入的可选提供方会按契约返回 `503 provider_unavailable`。
