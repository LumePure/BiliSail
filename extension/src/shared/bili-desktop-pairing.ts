import type { BiliSailConnectionState } from "../../popup/bilisail-desktop.js";
import { apiUrl } from "./backend-endpoint.ts";
import { readAuthenticatedBiliMid } from "./bili-identity.ts";
import type { DeviceSession } from "./token-store.ts";

const PAIRING_KEY = "bilisail_desktop_device_key_v1";
const DEVICE_KEY_PATTERN = /^obc_ext_([0-9a-f]{12})\.([0-9a-f]{64})$/;
const REQUEST_TIMEOUT_MS = 5_000;
const PENDING_RETRY_MS = 3_000;
const SESSION_REFRESH_SKEW_SECONDS = 60;

interface Connection {
  state: BiliSailConnectionState;
  session: DeviceSession | null;
}

interface ConnectionOptions {
  force?: boolean;
  fetchImpl?: typeof fetch;
  biliMid?: string;
}

let connection: Connection = { state: "offline", session: null };
let connectionMid: string | null = null;
let generation = 0;
let lastAttemptAt = 0;
let rateLimitedUntil = 0;
let refresh: Promise<Connection> | null = null;
let deviceKey: Promise<string> | null = null;

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (value) => value.toString(16).padStart(2, "0")).join("");
}

async function loadOrCreateDeviceKey(): Promise<string> {
  const storage = globalThis.chrome?.storage?.local;
  if (!storage) throw new Error("Desktop pairing requires extension storage");
  const saved = await new Promise<unknown>((resolve, reject) => {
    storage.get(PAIRING_KEY, (items) => {
      const error = globalThis.chrome?.runtime?.lastError;
      if (error) reject(new Error("Could not read desktop pairing key"));
      else resolve(items[PAIRING_KEY]);
    });
  });
  if (typeof saved === "string" && DEVICE_KEY_PATTERN.test(saved)) return saved;
  const keyId = hex(crypto.getRandomValues(new Uint8Array(6)));
  const secret = hex(crypto.getRandomValues(new Uint8Array(32)));
  const key = `obc_ext_${keyId}.${secret}`;
  await new Promise<void>((resolve, reject) => {
    storage.set({ [PAIRING_KEY]: key }, () => {
      const error = globalThis.chrome?.runtime?.lastError;
      if (error) reject(new Error("Could not store desktop pairing key"));
      else resolve();
    });
  });
  return key;
}

function getDeviceKey(): Promise<string> {
  deviceKey ??= loadOrCreateDeviceKey().catch((error: unknown) => {
    deviceKey = null;
    throw error;
  });
  return deviceKey;
}

async function requestPairing(
  options: ConnectionOptions,
  requestGeneration: number,
): Promise<Connection> {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
  const publish = (state: BiliSailConnectionState, session: DeviceSession | null = null) => {
    if (requestGeneration === generation) connection = { state, session };
    return requestGeneration === generation ? connection : { state: "connecting" as const, session: null };
  };
  try {
    const mid = options.biliMid ?? await readAuthenticatedBiliMid(fetchImpl);
    if (requestGeneration !== generation) return publish("connecting");
    connectionMid = mid;
    if (!mid || mid === "0") return publish("browser-login-required");

    const key = await getDeviceKey();
    const [, keyId, secret] = DEVICE_KEY_PATTERN.exec(key)!;
    const digest = hex(new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(secret))));
    if (requestGeneration !== generation) return publish("connecting");
    const request = async (path: string, body: object) => fetchImpl(await apiUrl(path), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
      redirect: "error",
      credentials: "omit",
      cache: "no-store",
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
    });

    const proposal = await request("/local-extension/pairing", { mid, deviceRecord: `${keyId}:${digest}` });
    if (!proposal.ok) return publish(proposal.status === 409 ? "approval-required" : "offline");
    const payload = await proposal.json();
    if (requestGeneration !== generation) return publish("connecting");
    if (payload?.apiVersion !== "v1" || typeof payload.data?.approved !== "boolean") return publish("offline");
    if (!payload.data.approved) return publish("approval-required");
    if (Date.now() < rateLimitedUntil) return publish("connecting");

    const exchange = await request("/auth/extension-token", { key });
    if (exchange.status === 429) {
      const seconds = Number(exchange.headers.get("Retry-After"));
      const retryAfter = Number.isFinite(seconds) && seconds > 0 ? seconds : 60;
      rateLimitedUntil = Date.now() + Math.max(1, retryAfter) * 1000;
    }
    if (!exchange.ok) return publish("connecting");
    const result = await exchange.json();
    if (result?.ok !== true || typeof result.token !== "string" || !result.token ||
      !Number.isFinite(result.expires_at) || result.expires_at <= Date.now() / 1000) {
      return publish("connecting");
    }
    return publish("connected", { token: result.token, expires_at: result.expires_at });
  } catch {
    return publish("offline");
  }
}

export function readManagedDesktopToken(): string | null {
  const session = connection.session;
  return session && session.expires_at > Date.now() / 1000 ? session.token : null;
}

export function ensureManagedDesktopConnection(options: ConnectionOptions = {}): Promise<Connection> {
  const now = Date.now();
  if (options.biliMid !== undefined && connectionMid !== null && options.biliMid !== connectionMid) {
    clearManagedDesktopSession();
  }
  if (refresh) return refresh;
  if (!options.force && connection.session &&
      connection.session.expires_at > now / 1000 + SESSION_REFRESH_SKEW_SECONDS) {
    return Promise.resolve(connection);
  }
  if (!options.force && !connection.session && now - lastAttemptAt < PENDING_RETRY_MS) {
    return Promise.resolve(connection);
  }
  const requestGeneration = generation;
  lastAttemptAt = now;
  refresh = requestPairing(options, requestGeneration).finally(() => {
    if (requestGeneration === generation) refresh = null;
  });
  return refresh;
}

export function clearManagedDesktopSession(): void {
  generation += 1;
  connection = { state: "connecting", session: null };
  connectionMid = null;
  lastAttemptAt = 0;
  refresh = null;
}

export function resetManagedDesktopPairingForTests(): void {
  clearManagedDesktopSession();
  deviceKey = null;
  rateLimitedUntil = 0;
}
