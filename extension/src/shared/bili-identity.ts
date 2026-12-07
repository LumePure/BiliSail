const BILIBILI_NAV_URL = "https://api.bilibili.com/x/web-interface/nav";

interface BiliNavPayload {
  code?: number;
  data?: { isLogin?: boolean; mid?: string | number };
}

export function normalizeBiliMid(value: unknown): string | null {
  if (typeof value === "number") {
    return Number.isSafeInteger(value) && value >= 0 ? String(value) : null;
  }
  if (typeof value !== "string" || !/^\d+$/.test(value)) return null;
  return value.replace(/^0+(?=\d)/, "");
}

export async function readAuthenticatedBiliMid(fetchImpl: typeof fetch): Promise<string | null> {
  try {
    const response = await fetchImpl(BILIBILI_NAV_URL, {
      method: "GET",
      credentials: "include",
      cache: "no-store",
      redirect: "error",
      signal: AbortSignal.timeout(5_000),
    });
    if (!response.ok) return null;
    const payload = await response.json() as BiliNavPayload;
    if (payload.code === -101) return "0";
    if (payload.code !== 0) return null;
    if (payload.data?.isLogin !== true) return "0";
    const mid = normalizeBiliMid(payload.data.mid);
    return mid && mid !== "0" ? mid : null;
  } catch {
    return null;
  }
}
