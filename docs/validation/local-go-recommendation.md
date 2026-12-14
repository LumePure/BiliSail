# 本机推荐与扩展验证

Windows 桌面预览包：BiliSail `1.3.3+0`，扩展 `0.3.241`，自动配对回环地址为 `http://127.0.0.1:18420`。

在首页选择「推荐 → 哔帆推荐」，登录后生成本机推荐轮次，也可以选「惊喜推荐」。客户端从 B 站推荐、热门、榜单和画像提示的关键词、探索主题及一个已学过的视频的相关列表补池，每路最多保存 20 条。部分读取失败时页面显示对应来源。点亮的喜欢或减少推荐按钮可再次点击撤回。打开视频会保留已有反馈。「兴趣画像」显示五层视图、觉察、洞察与证据，并提供重建、纠正和探针操作。主动同步逐页读取 B 站提供的历史、默认和自建收藏夹及关注列表，已保存的页在取消或失败后保留。历史进度进入学习记录。搜索在首屏请求成功后记录。点赞、投币、收藏与弹幕在 B 站操作成功后写入本机学习记录。

| 目标 | Go 子进程的包内路径 | 当前验证 |
| --- | --- | --- |
| Windows x64、ARM64 | 与 `bilisail.exe` 同级的 `bilisaild.exe` | Windows x64 的 EXE/MSI/MSIX 已打包；桌面端和 Go 服务可通过固定回环端口启动。ARM64 已交叉编译，设备联调待验 |
| macOS arm64、x64 | `BiliSail.app/Contents/MacOS/bilisaild` | Go 交叉编译通过。DMG 签名与沙盒中子进程启动待验 |
| Android arm64 | APK 内的 `lib/arm64-v8a/libbilisaild.so`，安装时提取到只读 native library 目录 | Go 交叉编译通过。APK 包入和设备运行待验 |
| Linux x64 | Flutter bundle 中的 `bilisaild` | Go 交叉编译通过。AppImage 与 Flatpak 实测待验 |

集成候选的 `go test -count=1 ./...` 和 `go vet ./...` 通过。固定 Flutter SDK 的桌面连接、固定端口重启、Cookie 一次性交接、推荐内容库和逐页同步回归通过；受影响 Dart 文件定向分析通过。扩展类型检查和 Chromium 构建通过，配对/任务/事件/桌面设置回归 167 项通过。Windows 安装器包验证通过 74 项。

用实际 Go 二进制和隔离 SQLite 运行 `backend/smoke.ps1`，验证候选入库、曝光、反馈学习、重启持久化、下一轮排序、撤回和任务租约恢复。Go 子进程自动配对回归覆盖固定端口、桌面确认、扩展令牌重启轮换及旧会话隔离。升级回归执行 Go 来源库迁移 001–006。

完整 Windows 1.3.3+0 EXE、MSI、MSIX 和 Chromium 扩展 ZIP 位于 `E:/tmp/BiliSail-AutoPair-final/artifacts/windows-x64/release`。扩展文件为 `openbiliclaw-extension-v0.3.241.zip`。退出当前旧版哔帆，安装新版后打开；在豆包扩展管理页对 OpenBiliClaw 点「重新加载」。若目录尚未加载：先解压 ZIP，启用开发者模式，点「加载未打包的扩展程序」并选目录。两端自动连接固定端口 `18420`；首次在哔帆「推荐 → 哔帆推荐 → 连接扩展」确认浏览器 B 站账号即可，不需复制密钥或手动填端口。桌面登录弹窗也可[从浏览器导入登录](browser-cookie-import.md)。[推荐内容库](../../backend/docs/recommendation-library.md)提供本地收藏、稍后再看、推荐历史和最近移除恢复。

Windows 1.3.3+0 包在 `E:/tmp/BiliSail-AutoPair-final` 构建，来源为自动配对完整候选；包含 MSYS2 UCRT64 GCC、GNU Make 4.4.1、Visual Studio ATL、固定版 Flutter 和 WiX 6.0.2。EXE/MSI/MSIX 使用预览自签名；首次安装时 Windows 可能提示确认其证书。

## Comet 恢复用记录

手动集成分支为 `manual/bilisail-go-bilibili/verified-integration`，基线取 Comet 集成分支的 `3456a13`。集成 Go B 站与推荐画像、同步分页、内容库、Cookie 导入及 Chromium 自动配对。数据库迁移至 006；Comet 阶段和 Action 11 的 `unknown` 状态保留，待 Comet 恢复后补录。
