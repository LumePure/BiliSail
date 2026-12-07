export const BILISAIL_DESKTOP_EXTENSION_ID = "hnmohbjlmecmednhblnfcjdhiadapdbf";
export const BILISAIL_DESKTOP_ENDPOINT = Object.freeze({
  scheme: "http",
  host: "127.0.0.1",
  port: 18420,
});

export function isBiliSailDesktopExtension() {
  return globalThis.chrome?.runtime?.id === BILISAIL_DESKTOP_EXTENSION_ID;
}

const CONNECTION_LABELS = {
  offline: "请打开哔帆桌面端",
  "browser-login-required": "请先在浏览器登录哔哩哔哩",
  "approval-required": "请在哔帆桌面端确认连接",
  connecting: "正在连接哔帆…",
  connected: "已连接哔帆",
};

export function biliSailConnectionLabel(state) {
  return CONNECTION_LABELS[state] ?? CONNECTION_LABELS.offline;
}

export async function readBiliSailDesktopConnection(force = false) {
  try {
    const result = await chrome.runtime.sendMessage({ type: "BILISAIL_DESKTOP_SESSION", force });
    return result ?? { state: "offline", token: null };
  } catch {
    return { state: "offline", token: null };
  }
}
