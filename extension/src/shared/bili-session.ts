import { apiUrl } from "./backend-endpoint.ts";
import { authenticatedFetch, ensureSession, getSessionToken } from "./auth.ts";
import { isBiliSailDesktopExtension } from "../../popup/bilisail-desktop.js";
import { normalizeBiliMid, readAuthenticatedBiliMid } from "./bili-identity.ts";

export { normalizeBiliMid } from "./bili-identity.ts";

const SESSION_STORAGE_KEY = "obc_bili_session_scope_v1";
const AUTH_COOKIE_NAMES = new Set(["SESSDATA", "DedeUserID", "bili_jct"]);

export interface BiliSessionState {
  mid: string;
  epoch: number;
}

export interface BiliRequestContext extends BiliSessionState {
  baseUrl: string;
  /** Connection-scoped bearer token; memory only, never persisted in storage. */
  pairingToken?: string;
}

interface StoredBiliSession extends BiliSessionState {
  baseUrl: string;
}

interface StorageLocalLike {
  get?: (key: string, callback: (items: Record<string, unknown>) => void) => void;
  set?: (items: Record<string, unknown>, callback?: () => void) => void;
}

let contextTail: Promise<void> = Promise.resolve();
let sessionWatcherStarted = false;

function storageLocal(): StorageLocalLike | null {
  return (globalThis as { chrome?: { storage?: { local?: StorageLocalLike } } }).chrome?.storage
    ?.local ?? null;
}

function storageGet<T>(key: string): Promise<T | undefined> {
  const storage = storageLocal();
  if (!storage?.get) return Promise.resolve(undefined);
  return new Promise((resolve, reject) => {
    try {
      storage.get?.(key, (items) => {
        const lastError = (globalThis as { chrome?: { runtime?: { lastError?: { message?: string } } } })
          .chrome?.runtime?.lastError;
        if (lastError) reject(new Error(lastError.message ?? "storage.get failed"));
        else resolve(items[key] as T | undefined);
      });
    } catch (error) {
      reject(error instanceof Error ? error : new Error(String(error)));
    }
  });
}

function storageSet(items: Record<string, unknown>): Promise<void> {
  const storage = storageLocal();
  if (!storage?.set) return Promise.resolve();
  return new Promise((resolve, reject) => {
    try {
      storage.set?.(items, () => {
        const lastError = (globalThis as { chrome?: { runtime?: { lastError?: { message?: string } } } })
          .chrome?.runtime?.lastError;
        if (lastError) reject(new Error(lastError.message ?? "storage.set failed"));
        else resolve();
      });
    } catch (error) {
      reject(error instanceof Error ? error : new Error(String(error)));
    }
  });
}

export function advanceBiliSession(
  previous: BiliSessionState | null,
  mid: string,
  forceAdvance = false,
): BiliSessionState {
  if (previous === null) return { mid, epoch: 1 };
  const changed = forceAdvance || previous.mid !== mid;
  return { mid, epoch: previous.epoch + (changed ? 1 : 0) };
}

export function biliSessionHeaders(state: BiliSessionState): Record<string, string> {
  const mid = normalizeBiliMid(state.mid);
  if (mid === null || mid !== state.mid || !Number.isSafeInteger(state.epoch) || state.epoch <= 0) {
    throw new Error("invalid Bilibili session scope");
  }
  return {
    "X-Bili-Account-MID": state.mid,
    "X-Bili-Session-Epoch": String(state.epoch),
  };
}

function normalizeStored(value: unknown): StoredBiliSession | null {
  if (!value || typeof value !== "object") return null;
  const record = value as Record<string, unknown>;
  const mid = normalizeBiliMid(record.mid);
  const epoch = record.epoch;
  const baseUrl = typeof record.baseUrl === "string" ? record.baseUrl : "";
  if (!mid || !Number.isSafeInteger(epoch) || Number(epoch) <= 0 || !baseUrl) return null;
  return { mid, epoch: Number(epoch), baseUrl };
}

function backendBaseUrl(sessionUrl: string): string {
  const url = new URL(sessionUrl);
  return `${url.origin}/api`;
}

/** Read the real browser account from authenticated Bilibili nav and register its epoch. */
export async function getBiliRequestContext(
  fetchImpl: typeof fetch = globalThis.fetch.bind(globalThis),
): Promise<BiliRequestContext | null> {
  const run = contextTail.then(() => resolveBiliRequestContext(fetchImpl));
  contextTail = run.then(() => undefined, () => undefined);
  return run;
}

async function resolveBiliRequestContext(
  fetchImpl: typeof fetch,
): Promise<BiliRequestContext | null> {
  const mid = await readAuthenticatedBiliMid(fetchImpl);
  if (mid === null) return null;

  const sessionUrl = await apiUrl("/bilibili/session");
  const baseUrl = backendBaseUrl(sessionUrl);
  const stored = normalizeStored(await storageGet<unknown>(SESSION_STORAGE_KEY));
  const previous = stored ? { mid: stored.mid, epoch: stored.epoch } : null;
  const next = advanceBiliSession(previous, mid, stored !== null && stored.baseUrl !== baseUrl);
  const context: BiliRequestContext = { ...next, baseUrl };

  try {
    await storageSet({ [SESSION_STORAGE_KEY]: context });
    const init = {
      method: "POST",
      headers: biliSessionHeaders(context),
      signal: AbortSignal.timeout(5_000),
    };
    if (isBiliSailDesktopExtension()) {
      // A logged-out browser can invalidate its previous server epoch, but
      // never propose pairing or obtain a new token on behalf of a guest.
      if (mid === "0") {
        const token = await getSessionToken();
        if (token) await fetchImpl(sessionUrl, {
          ...init,
          headers: { ...init.headers, Authorization: `Bearer ${token}` },
          redirect: "error",
        });
        return null;
      }
      if (!(await ensureSession({ fetchImpl, biliMid: mid }))) return null;
    }
    const response = await authenticatedFetch(sessionUrl, init, fetchImpl, mid);
    return response.status === 204 ? context : null;
  } catch {
    return null;
  }
}

/** Invalidate old Bili work without ever reading a cookie value. */
export async function invalidateBiliSessionEpoch(): Promise<void> {
  const stored = normalizeStored(await storageGet<unknown>(SESSION_STORAGE_KEY));
  if (!stored) return;
  await storageSet({
    [SESSION_STORAGE_KEY]: {
      ...stored,
      epoch: stored.epoch + 1,
    },
  });
}

export function isSameBiliSession(
  first: BiliRequestContext | null,
  second: BiliRequestContext | null,
): boolean {
  return first !== null && second !== null &&
    first.mid === second.mid && first.epoch === second.epoch && first.baseUrl === second.baseUrl;
}

export function startBiliSessionWatcher(onInvalidated?: () => void): void {
  if (sessionWatcherStarted) return;
  const chromeApi = (globalThis as { chrome?: typeof chrome }).chrome;
  const onChanged = chromeApi?.cookies?.onChanged;
  if (!onChanged) return;
  sessionWatcherStarted = true;
  let timer: ReturnType<typeof setTimeout> | null = null;
  onChanged.addListener((changeInfo) => {
    const domain = (changeInfo.cookie.domain ?? "").replace(/^\./, "").toLowerCase();
    if ((domain !== "bilibili.com" && !domain.endsWith(".bilibili.com")) ||
        !AUTH_COOKIE_NAMES.has(changeInfo.cookie.name)) return;
    if (timer !== null) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = null;
      void invalidateBiliSessionEpoch().then(() => onInvalidated?.());
    }, 250);
  });
}

export function __resetBiliSessionForTests(): void {
  contextTail = Promise.resolve();
  sessionWatcherStarted = false;
}
