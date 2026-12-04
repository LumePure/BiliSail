# BiliSail Go 服务

在 `backend/` 使用 Go 1.26 或更新版本构建。SQLite 使用 `modernc.org/sqlite` v1.64.0（BSD-3-Clause），依赖版本见 [go.mod](go.mod) 与 [go.sum](go.sum)。关闭 CGO 仍可构建，运行只需要服务二进制和可写数据库目录。

```powershell
$env:CGO_ENABLED = '0'
rtk proxy go build -o build/bilisaild.exe ./cmd/bilisaild
$env:BILISAIL_API_TOKEN = & ./build/bilisaild.exe token
$env:BILISAIL_PRINCIPAL_ID = 'local-owner'
$env:BILISAIL_ALLOWED_SOURCES = 'demo'
rtk proxy ./build/bilisaild.exe --listen 127.0.0.1:0 --db build/source-api/runtime.sqlite
```

服务在启动日志报告实际监听地址。用 `GET /healthz` 确认 SQLite 已就绪，`GET /api/v1` 可查看 API 入口。固定连接地址默认是 `127.0.0.1:8420`。非回环监听需要同时设置 `--tls-cert` 和 `--tls-key`。Ctrl+C 或 SIGTERM 停止接入并关闭流连接，给已有请求最多 10 秒退出。用原数据库路径和同一主体 ID 重启，可继续查询记录并恢复租约。Bearer 从环境注入，重启时可轮换。接入方通过系统安全存储保留自己的认证材料。

未指定 `--db` 时，默认使用系统用户配置目录下的 `BiliSail/backend/runtime.sqlite`。该文件有独立的 SQLite `application_id`，事务内执行内嵌迁移与版本登记。现有 SQLite 存储应保留原路径，由后续导入流程迁移。

## 开始接入

- [来源 API v1](docs/source-api-v1.md) 说明认证、批次、游标、任务回执与租约续期。
- [可提交样本](examples/source-api-v1.json) 提供能力、账号、候选、行为、任务和结果请求体。
- Go 消费方导入 `github.com/CKopoer/BiliSail/backend/sourceapi`。`Repository` 提供候选、行为游标、任务和流端口。进程内组合使用 `internal/sqlite`，按已鉴权的主体与来源、账号传递范围。
- [OpenBiliClaw 扩展接续](docs/extension-boundary.md) 记录上游线协议和 Go 端接入点。
- [推荐与账号画像 API v1](docs/recommendation-v1.md) 说明推荐轮次、曝光、反馈、五层画像和探针的独立接入入口。

## 检查

```powershell
rtk proxy go test -count=1 ./...
rtk proxy go vet ./...
rtk proxy go build -o build/bilisaild.exe ./cmd/bilisaild
rtk proxy pwsh -NoProfile -File ./smoke.ps1
```

[本机验证记录](docs/runtime-validation.md) 包含独立进程、真实 HTTP 和重启检查结果。
