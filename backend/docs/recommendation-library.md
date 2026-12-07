# 推荐内容库

在 BiliSail 首页打开「推荐 → 哔帆推荐」。推荐卡的保存菜单可加入本地收藏或稍后再看。「内容库」可查已保存内容、点开过的推荐、仅曝光的推荐、最近移除和不感兴趣。最近从本地移除的内容可恢复到原列表。不感兴趣页撤回当前列出的那轮反馈。

点击「添加到 B 站」或「从 B 站移除」时，稍后再看先确认，收藏先选要操作的 B 站收藏夹。操作复用 BiliSail 的视频和列表仓储。状态回执记录最近一次站内操作的方向与成功、失败或未知结果。本地添加、删除、恢复和刷新均独立于站内操作。站内写入结果未知时需先在 B 站核对。

## v1 路由

下列路径相对于 `/api/v1/sources/{source}/accounts/{account}`。使用有推荐与画像权限的 Bearer，服务按主体、来源、账号隔离记录。扩展 Bearer 沿用现有权限。

| 路径 | 用途 |
| --- | --- |
| `POST /recommendations/{run}/opens/{rank}` | 记录主动打开。保留该条已有反馈。 |
| `GET /recommendation-library/{collection}` | 查看 `favorite`、`watch-later`、`removed`、`opened`、`shown` 或 `dismissed`。传回 `nextCursor` 作为 `before` 续页。 |
| `PUT /recommendation-library/{collection}/{candidate}` | 保存或恢复内容。集合为 `favorite` 或 `watch-later`，候选可用账号内现有候选或此前保存的快照。 |
| `DELETE /recommendation-library/{collection}/{candidate}` | 本地移除，保留可恢复记录。 |
| `PATCH /recommendation-library/{collection}/{candidate}` | 保存已处理的站内回执，字段为 `nativeAction`（`add` 或 `remove`）与 `nativeStatus`（`succeeded`、`failed` 或 `unknown`）。 |

保存项含账号内候选快照、保存或移除时间和最近一次站内回执。Go 端处理本地状态和回执记录，站内动作由 Flutter 在已确认账号下执行。本地写入可重复提交，重复保存或移除保留首次时间。分页按时间与内容 ID 稳定排序。历史只显示近 30 天，并在各组内按候选去重。历史的曝光时间来自可见曝光确认，点开记录独立于现行反馈。恢复负反馈使用已有的 `DELETE /recommendations/{run}/feedback/{rank}`。

SQLite 从 004 升到 005 时添加保存表和推荐历史时间列，并用旧推荐学习证据回填可证实的点击时间与反馈时间。旧推荐、画像和来源记录保留。
