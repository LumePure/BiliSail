# 本机推荐与扩展验证

在首页选择「推荐 → 哔帆推荐」，登录后生成本机推荐轮次。「兴趣画像」显示五层视图、觉察、洞察与证据，并提供重建、纠正和探针操作。主动同步读取当前账号最近一页历史、收藏和关注。搜索在首屏请求成功后记录。点赞、投币、收藏与弹幕在 B 站操作成功后写入本机学习记录。

| 目标 | Go 子进程的包内路径 | 当前验证 |
| --- | --- | --- |
| Windows x64、ARM64 | 与 `bilisail.exe` 同级的 `bilisaild.exe` | Go 交叉编译通过。Windows x64 本地 Flutter 子进程验证见定向测试 |
| macOS arm64、x64 | `BiliSail.app/Contents/MacOS/bilisaild` | Go 交叉编译通过。DMG 签名与沙盒中子进程启动待验 |
| Android arm64 | APK 内的 `lib/arm64-v8a/libbilisaild.so`，安装时提取到只读 native library 目录 | Go 交叉编译通过。APK 包入和设备运行待验 |
| Linux x64 | Flutter bundle 中的 `bilisaild` | Go 交叉编译通过。AppImage 与 Flatpak 实测待验 |

Go 后端的 `go test ./...` 和 `go vet ./...` 通过。固定 Flutter SDK 的定向测试 50 项通过，含 Windows x64 Go 子进程认证和退出、推荐页面、Source API 客户端、配对安全存储及会话取消。受影响 Dart 文件定向分析通过。Node 扩展配对、任务和 Cookie 定向测试 80 项通过。

单独验收浏览器扩展时，需要安装与仓库 Go 桥接协议匹配的 Chromium 扩展，并配置浏览器实际 Origin。当前产品候选的按钮绑定上游商店 Origin，仓库本地加载的 ID 待集成调整。真实 B 站账号、浏览器任务和扩展行为入库仍待在线验收。扩展使用本机独立访问密钥，Cookie 交接保持关闭。
