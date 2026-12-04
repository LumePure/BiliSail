# OpenBiliClaw 浏览器扩展

扩展源码、三份 manifest、图标、弹窗、脚本、测试和各内容平台处理器来自 OpenBiliClaw 提交 `61a280672c3931e222407896ca8d55a32d3f83ff` 的 `extension/`，保留原 TypeScript/JavaScript 和 manifest 权限。[LICENSE](LICENSE) 是同一提交根目录的 MIT 许可及版权声明，Chrome 归档和 Firefox/Safari 构建目录均携带该文件。上游根目录的 `THIRD_PARTY_NOTICES.md` 记录的是未移植的 Tailnet helper Go 依赖。

原 `src/openbiliclaw/web/shared/` 和 `src/openbiliclaw/i18n/ui/` 的 15 个文件原样保存在 `build-inputs/`。构建从这里同步到 `popup/shared/` 和 `popup/locales/`，不需要上游独立页面。锁文件的下载地址换成 npm 官方 registry，包版本和完整性校验值保持不变。

使用 Node.js 24，在本目录运行 `npm ci` 后运行 `npm run build`（Chrome/Edge）、`npm run build:firefox` 或 `npm run build:safari`。加载 Chrome/Edge 未打包扩展时选本目录；Firefox 临时加载选 `dist-firefox/manifest.json`；Safari 的 `dist-safari/` 还需在 macOS 上转换给 Xcode。配对和服务接入看[旧协议桥接](../backend/docs/extension-boundary.md)。

Safari 构建与 Xcode 转换不代表配对可用：当前本机桥接依赖 `Origin` 配对，Safari 的 Origin 配对尚不支持，不能据打包成功宣称 Safari 已配对或可连接服务。

本分支的扩展登录导入仅在 BiliSail 主动打开本机交接窗口时读取和发送 B 站 Cookie。其他内容平台的扩展代码保留，Go 接收端在本阶段只接 B 站。`npm test` 还包含依赖 OpenBiliClaw 独立页面、Python 后端及发布工作流的上游测试；这些外部原件未随扩展引入。
