# B 站搜索关键词规划

`Discovery` 读取当前画像、已就绪推荐池的主题分布和近期领用词，调用聊天模型规划可以直接用于 B 站搜索的短词组合。普通词与探索词分开排队。`ClaimKeywords(ctx, principal, scope, limit)` 按 FIFO 领取，默认调用批次为 5，有探索词时为探索保留一个位置。

## 缓存和恢复

迁移 `011_keyword_plans.sql` 按主体、来源、账号保存 pending 普通词、pending 探索词、领用历史、生成状态、缓存键和短期生成租约。模型调用在 SQLite 事务外运行，返回后重新核对画像与模型配置。兴趣、负向修正、稳定画像字段或活动兴趣探针发生实质变化后，过时 pending 会失效。兴趣权重按 0.1 量化，时间戳和会话上下文变化不会单独触发失效。

`Discovery` 保留 pending。`ClaimKeywords` 在同一个事务里取出词并登记领用时间。该记录描述后台已领取的搜索任务输入。最近词参与后续生成缓存键，并在入池时执行大小写、空白、标点和通用尾词的冷却过滤。领用记录保留有界旧词，在普通队列低于 10 且本轮未明确弃权时，按最老领用时间回收过冷却期的词。最近 48 小时内使用过的同族词继续受冷却约束。

生成租约最长 1 分钟。请求取消时释放本次租约，进程中断后可在租约到期后恢复规划。模型明确返回 `[]` 时保留弃权状态。模型遗漏平台字段时使用按权重排序的兴趣词。调用失败时也使用兴趣词，并保留安全错误码，下一轮允许重新调用。

## 实际参数

| 项目 | 当前值 |
| --- | --- |
| 普通关键词高水位 | 30 |
| 普通关键词低水位 | 10 |
| 单次最大生成量 | 30 |
| 默认领取批次 | 5 |
| 领用历史 | 最近 48 小时，最多 150 词 |
| 规划缓存 TTL | 12 小时 |
| 探索方向 | 最多 5 个方向，每方向最多 3 个词 |
| 模型请求超时 | 40 秒 |
| 规划服务预算 | 42 秒 |
| BiliSail 推荐池目标 | 300 |

关键词基础参数和回退/弃权语义采用 OpenBiliClaw `61a2806` 的 `runtime/keyword_planner.py`、`config.py` 与 `tests/test_keyword_planner.py`。当前实现接入 BiliSail 的单 B 站来源，提示词采用上游稳定 query-profile summary 与 merged-keywords 的字段和规则。就绪推荐池统计复用 `readyDiscoveryPool`，纳入当前准入缓存、有效文案、时效、账号权限和最近曝光过滤。

## hints 的新增状态

`keywordState` 可为 `ready`、`declined`、`fallback_failed`、`fallback_omitted`、`unconfigured`、`planning`、`profile_changed`、`exhausted` 或 `pool_full`。`keywordErrorCode` 仅包含安全错误码。`pendingKeywords`、`pendingExplore` 表示本次操作后的队列长度，`poolAvailable` 表示读取时可消费的已就绪推荐数。

远程模型只接收可外发兴趣与内容偏好、公开内容的聚合主题统计。回环本地模型额外接收稳定五层画像摘要，本地生成词的领用历史带隐私标记，切换远程模型后会从生成请求中排除。
