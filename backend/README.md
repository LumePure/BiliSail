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

服务在启动日志报告实际监听地址；进程由应用管理时，标准输出另发一行 `BILISAIL_READY 127.0.0.1:<port>`，供父进程确认已成功绑定。`BILISAIL_SHUTDOWN` 标准输入行请求优雅退出。用 `GET /healthz` 确认 SQLite 已就绪，`GET /api/v1` 可查看 API 入口。固定连接地址默认是 `127.0.0.1:8420`。非回环监听需要同时设置 `--tls-cert` 和 `--tls-key`。Ctrl+C、SIGTERM 或父进程关闭命令停止接入并关闭流连接，给已有请求最多 10 秒退出。用原数据库路径和同一主体 ID 重启，可继续查询记录并恢复租约。Bearer 从环境注入，重启时可轮换。接入方通过系统安全存储保留自己的认证材料。

启动时，若认证主体的 `BILISAIL_ALLOWED_SOURCES` 包含 `bilibili`，服务会在同一 SQLite 中登记 Bilibili 来源能力；推荐和画像 v1 路由也挂到主 API mux。客户端仍需用当前已验证的 MID 调用来源账号 `PUT`，之后才能写入候选或创建推荐轮次。Go 服务不访问 Bilibili，也不接收 Cookie，推荐反馈只写本机学习库。

未指定 `--db` 时，默认使用系统用户配置目录下的 `BiliSail/backend/runtime.sqlite`。该文件有独立的 SQLite `application_id`，事务内执行内嵌迁移与版本登记。现有 SQLite 存储应保留原路径，由后续导入流程迁移。

## BiliSail 应用内运行

`tool/build-release.ps1` 在支持的平台先调用 `tool/build-backend-runtime.ps1` 编译同版本 Go sidecar，再把它放入应用运行包：Windows/Linux 放在 Flutter 可执行文件旁，macOS 放在 `.app/Contents/MacOS` 并与应用一起签名，Android arm64 放入 APK 的 `arm64-v8a` native library 目录。BiliSail 从该平台目录启动子进程；开发构建可用 `BILISAIL_BACKEND_EXECUTABLE` 覆盖路径。iOS 不支持这种进程型后端。交叉编译通过不等于设备进程启动已验收；Android 和 macOS 的实机/签名启动仍以 BiliSail 记录为准。

BiliSail 默认传入本机 API token、主体和 `bilibili` 来源范围。该 token 可读写当前主体的推荐与画像。桌面应用在 `127.0.0.1:18420` 提供定向扩展候选/审批/绑定 API，获批设备浏览器 Bearer 不可访问画像；不传 Cookie 的后台候选/行为/任务，绑定 B 站账号后可用。桌面应用可在登录弹窗明确打开限时 Cookie 交接。Flutter 核验当前 B 站 MID 后，通过受管子进程管道绑定与开放窗口。登录过程与用户操作见[从浏览器登录哔帆](../docs/validation/browser-cookie-import.md)。

## 开始接入

- [来源 API v1](docs/source-api-v1.md) 说明认证、批次、游标、任务回执与租约续期。
- [可提交样本](examples/source-api-v1.json) 提供能力、账号、候选、行为、任务和结果请求体。
- Go 消费方导入 `github.com/CKopoer/BiliSail/backend/sourceapi`。`Repository` 提供候选、行为游标、任务和流端口。进程内组合使用 `internal/sqlite`，按已鉴权的主体与来源、账号传递范围。
- [OpenBiliClaw 扩展接续](docs/extension-boundary.md) 记录上游线协议和 Go 端接入点。
- [推荐与账号画像 API v1](docs/recommendation-v1.md) 说明推荐轮次、曝光、反馈、五层画像和探针的独立接入入口。
- [AI 与语义 API v1](docs/ai-v1.md) 说明模型配置、SQLite 向量索引、语义搜索和流式对话。
- [本地 AI 与语义 API v1](docs/ai-v1.md) 说明独立的模型配置、候选向量索引、语义推荐和流式对话。
- [浏览器扩展边界](docs/extension-boundary.md) 记录配对、任务、行为和 Cookie 路由各自的开启条件。

## 检查

```powershell
rtk proxy go test -count=1 ./...
rtk proxy go vet ./...
rtk proxy go build -o build/bilisaild.exe ./cmd/bilisaild
rtk proxy pwsh -NoProfile -File ./smoke.ps1
```

[本机验证记录](docs/runtime-validation.md) 包含独立进程、真实 HTTP 和重启检查结果。
