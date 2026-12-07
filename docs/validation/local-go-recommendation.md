# 本机推荐与扩展验证

在首页选择「推荐 → 哔帆推荐」，登录后生成本机推荐轮次，也可以选「惊喜推荐」。客户端从 B 站推荐、热门、榜单和画像提示的关键词、探索主题及一个已学过的视频的相关列表补池，每路最多保存 20 条。部分读取失败时页面显示对应来源。点亮的喜欢或减少推荐按钮可再次点击撤回。打开视频会保留已有反馈。「兴趣画像」显示五层视图、觉察、洞察与证据，并提供重建、纠正和探针操作。主动同步逐页读取 B 站提供的历史、默认和自建收藏夹及关注列表，已保存的页在取消或失败后保留。历史进度进入学习记录。搜索在首屏请求成功后记录。点赞、投币、收藏与弹幕在 B 站操作成功后写入本机学习记录。

| 目标 | Go 子进程的包内路径 | 当前验证 |
| --- | --- | --- |
| Windows x64、ARM64 | 与 `bilisail.exe` 同级的 `bilisaild.exe` | Windows x64 已构建并验证 Flutter 子进程认证和退出，ARM64 已交叉编译。Windows 安装包构建需要 MSYS2 的 UCRT64 GCC/G++ 和 make 来准备现有媒体组件 |
| macOS arm64、x64 | `BiliSail.app/Contents/MacOS/bilisaild` | Go 交叉编译通过。DMG 签名与沙盒中子进程启动待验 |
| Android arm64 | APK 内的 `lib/arm64-v8a/libbilisaild.so`，安装时提取到只读 native library 目录 | Go 交叉编译通过。APK 包入和设备运行待验 |
| Linux x64 | Flutter bundle 中的 `bilisaild` | Go 交叉编译通过。AppImage 与 Flatpak 实测待验 |

联合候选的 `go test -count=1 ./...` 和 `go vet ./...` 通过。固定 Flutter SDK 的定向测试 85 项通过，覆盖真实 Windows x64 Go 子进程认证和退出、推荐页面、账号隔离、主动补池、反馈撤回及配对安全存储。受影响 Dart 文件定向分析通过。扩展通过 Chromium 构建与 165 项定向回归，另验证了首版不自动同步其他站点的 Cookie 和登录态。CI 构建计划检查与 Windows 安装器路径检查通过。

用实际 Go 二进制和隔离 SQLite 运行 `backend/smoke.ps1`，验证候选入库、真实曝光接口、反馈学习、重启持久化、下一轮同主题推荐与撤回，以及任务租约恢复。升级回归从 Go 来源库 001 起步，应用推荐学习、行为回放和 B 站会话隔离至 004。

浏览器安装步骤见 [扩展接续](../../backend/docs/extension-boundary.md#flutter-注入)。桌面登录弹窗可以[从浏览器导入登录](browser-cookie-import.md)。推荐页的[内容库](../../backend/docs/recommendation-library.md)提供本地收藏、稍后再看、推荐历史和最近移除恢复。SQLite 005 保留旧推荐并从学习记录回填可证实的点击和反馈时间。本机测试使用实际 Go 进程和隔离数据库验证了 Cookie 一次性交接及内容库重启恢复。

本机 Windows 构建使用 MSYS2 UCRT64 GCC 16.2.0、GNU Make 4.4.1、Visual Studio C++ ATL、固定版 Flutter 和 WiX 6.0.2。依赖下载使用官方 NuGet v2 入口和 CDN。固定版 Flutter 的 Windows AOT 编译在中文路径下出现编码错误，本机打包在纯英文路径 `E:/tmp/BiliSail-Windows` 执行。

## Comet 恢复用记录

手动集成分支为 `manual/bilisail-go-bilibili/verified-integration`，基线取 Comet 集成分支的 `3456a13`。合入 B 站候选 `317bd9b`、学习候选 `16f4a0f`（文档索引 `55ad1a8`）和客户端候选 `7781d42`。其中 B 站 SQLite 迁移在集成分支从 002 调整到 004。Comet 保存的阶段为 Build，Action 11 状态为 `unknown`。Runtime 恢复后以这条手动分支及本页验证结果补录真实进度。
