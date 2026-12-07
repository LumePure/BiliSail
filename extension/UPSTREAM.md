# OpenBiliClaw 浏览器扩展

扩展源码、三份 manifest、图标、弹窗、脚本、测试和各内容平台处理器来自 OpenBiliClaw 提交 `61a280672c3931e222407896ca8d55a32d3f83ff` 的 `extension/`，保留原 TypeScript/JavaScript 和 manifest 权限。[LICENSE](LICENSE) 是同一提交根目录的 MIT 许可及版权声明，Chrome 归档和 Firefox/Safari 构建目录均携带该文件。上游根目录的 `THIRD_PARTY_NOTICES.md` 记录的是未移植的 Tailnet helper Go 依赖。

原 `src/openbiliclaw/web/shared/` 和 `src/openbiliclaw/i18n/ui/` 的 15 个文件原样保存在 `build-inputs/`。构建从这里同步到 `popup/shared/` 和 `popup/locales/`，不需要上游独立页面。锁文件的下载地址换成 npm 官方 registry，包版本和完整性校验值保持不变。

使用 Node.js 24，在本目录运行 `npm ci` 后运行 `npm run build`（Chrome/Edge）、`npm run build:firefox` 或 `npm run build:safari`。加载 Chrome/Edge 未打包扩展时选本目录；Firefox 临时加载选 `dist-firefox/manifest.json`；Safari 的 `dist-safari/` 还需在 macOS 上转换给 Xcode。配对和服务接入看[旧协议桥接](../backend/docs/extension-boundary.md)。

Safari 构建与 Xcode 转换不代表配对可用：当前本机桥接依赖 `Origin` 配对，Safari 的 Origin 配对尚不支持，不能据打包成功宣称 Safari 已配对或可连接服务。

本分支的扩展登录导入仅在 BiliSail 主动打开本机交接窗口时读取和发送 B 站 Cookie。其他内容平台的扩展代码保留，Go 接收端在本阶段只接 B 站。`npm test` 还包含依赖 OpenBiliClaw 独立页面、Python 后端及发布工作流的上游测试；这些外部原件未随扩展引入。

### 哔帆桌面端

本仓构建的 Chromium 扩展使用固定扩展 ID 和 `127.0.0.1:18420`，随桌面端启动自动发起连接。第一次使用时，在哔帆中确认浏览器的 B 站账号。之后只要两个端都在运行，就会自动重连。扩展面板显示当前连接状态，推荐和画像在哔帆桌面端查看。

安装旧预览版的浏览器需要加载一次本仓的新扩展目录。浏览器保存的设备密钥由扩展独立生成，确认前只传摘要。Cookie 导入仍需在哔帆打开一次性登录窗口。
