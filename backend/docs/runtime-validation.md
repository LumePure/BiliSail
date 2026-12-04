# Go 服务本机验证

2026-12-03，Windows x64，Go 1.27.0，`CGO_ENABLED=0`。命令在 `backend/` 执行。

| 命令或场景 | 实际结果 |
| --- | --- |
| `rtk proxy go test -count=1 ./...` | 通过。真实 TCP HTTP 服务和 SQLite 验证能力发现、跨主体隔离、批次重放、事件回滚和游标、SSE、并发领取、租约到期、结果回放及取消。另验证拒绝接管其他 SQLite、旧配对线格式、会话限制和扩展尝试 ID 重启恢复 |
| `rtk proxy go vet ./...` | 通过 |
| `rtk proxy go build -o build/bilisaild.exe ./cmd/bilisaild` | 通过。构建纯 Go Windows x64 二进制 |
| `rtk proxy pwsh -NoProfile -File ./smoke.ps1` | 通过。使用临时回环端口和独立 SQLite，验证匿名健康、未认证访问拒绝、根路由 404、已提交数据及回执重启恢复、过期任务再领取、迟到结果拒绝及本轮结果可查 |
| 以前台控制台信号关闭独立服务 | 真实回环 `/healthz` 为 `200`、`status: ok`。向仅包含该测试进程和验证器的 Windows 控制台发送 Ctrl+C，服务以退出码 0 结束 |

## 租约续期修复验收（2026-12-04）

独立审查发现 Source API 的任务租约不能续期，长任务会到期并允许重领。本次在 Go 端补上按来源／账号授权、当前尝试身份校验和事务内任务与尝试到期时间更新。`backend/internal/httpapi/server_test.go` 使用可控时钟验证续租后不提前重领、过期续租进入正常重试、旧尝试和取消后拒绝续租、扩展 `attemptId` 续租及跨主体隔离。`smoke.ps1` 则验证期限续租跨 Go 服务重启持久化，之后按新期限过期并可按原重试规则领取。

2026-12-04 再次执行 `CGO_ENABLED=0 go test -count=1 ./...`、`CGO_ENABLED=0 go vet ./...`、`CGO_ENABLED=0 go build -o build/bilisaild.exe ./cmd/bilisaild` 和 `pwsh -NoProfile -File ./smoke.ps1`，均通过。

Flutter 读取与打包入口、浏览器扩展构建和真实 WebSocket、B 站真实取数由各适配任务与父级联合验收跟进。这里的 `demo` 样本用于验证通用协议。
