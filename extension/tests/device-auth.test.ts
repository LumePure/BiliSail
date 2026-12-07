import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import test from "node:test";

import { __resetBackendEndpointForTests, apiUrl } from "../src/shared/backend-endpoint.ts";
import { getBackendBaseUrl, updateBackendEndpoint } from "../popup/popup-backend-config.js";
import {
  __resetAuthForTests,
  authenticatedFetch,
  ensureSession,
  getSessionToken,
} from "../src/shared/auth.ts";
import {
  __resetTokenStoreForTests,
  clearLegacyCredentials,
  loadSession,
  saveSession,
} from "../src/shared/token-store.ts";

function installStorage(initial: Record<string, unknown> = {}) {
  const values = { ...initial };
  const listeners: Array<(
    changes: Record<string, { newValue?: unknown }>,
    areaName: string,
  ) => void> = [];
  const originalChrome = (globalThis as { chrome?: unknown }).chrome;
  (globalThis as { chrome?: unknown }).chrome = {
    storage: {
      onChanged: {
        addListener(callback: typeof listeners[number]) { listeners.push(callback); },
      },
      local: {
        get(keys: string | string[], callback: (items: Record<string, unknown>) => void) {
          const selected = Array.isArray(keys) ? keys : [keys];
          callback(Object.fromEntries(selected.filter((key) => key in values).map((key) => [key, values[key]])));
        },
        set(items: Record<string, unknown>, callback: () => void) {
          Object.assign(values, items);
          callback();
          const changes = Object.fromEntries(
            Object.entries(items).map(([key, newValue]) => [key, { newValue }]),
          );
          for (const listener of listeners) listener(changes, "local");
        },
        remove(keys: string | string[], callback: () => void) {
          for (const key of Array.isArray(keys) ? keys : [keys]) delete values[key];
          callback();
        },
      },
    },
  };
  __resetTokenStoreForTests();
  __resetAuthForTests();
  __resetBackendEndpointForTests();
  return {
    values,
    restore() {
      (globalThis as { chrome?: unknown }).chrome = originalChrome;
      __resetTokenStoreForTests();
      __resetAuthForTests();
      __resetBackendEndpointForTests();
    },
  };
}

test("the bundled Chromium identity ignores previously saved manual endpoints", async () => {
  const { key } = JSON.parse(readFileSync(new URL("../manifest.json", import.meta.url), "utf8"));
  const id = createHash("sha256").update(Buffer.from(key ?? "", "base64")).digest("hex")
    .slice(0, 32).replace(/[0-9a-f]/g, (digit) => String.fromCharCode(97 + parseInt(digit, 16)));
  assert.equal(id, "hnmohbjlmecmednhblnfcjdhiadapdbf");
  const stored = { scheme: "https", host: "old.example", port: 8420 };
  const storage = installStorage({ popup_backend_endpoint: stored });
  try {
    Object.assign(globalThis.chrome, { runtime: { id } });
    assert.equal(await apiUrl("/ping"), "http://127.0.0.1:18420/api/ping");
    assert.equal(await getBackendBaseUrl(), "http://127.0.0.1:18420/api");
    await updateBackendEndpoint("http", "127.0.0.1", 8458);
    assert.equal(await getBackendBaseUrl(), "http://127.0.0.1:18420/api");
    assert.deepEqual(storage.values.popup_backend_endpoint, stored);
  } finally {
    storage.restore();
  }
});

test("automatic pairing shares one browser key and waits for desktop approval", async () => {
  const storage = installStorage({ obc_extension_device_key: "legacy-key" });
  const bodies: Array<Record<string, string>> = [];
  const keys: string[] = [];
  let approved = false;
  try {
    Object.assign(globalThis.chrome, { runtime: { id: "hnmohbjlmecmednhblnfcjdhiadapdbf" } });
    const fetchImpl: typeof fetch = async (url, init) => {
      if (String(url).endsWith("/nav")) {
        assert.equal(init?.credentials, "include");
        return Response.json({ code: 0, data: { isLogin: true, mid: "42" } });
      }
      assert.equal(new URL(String(url)).origin, "http://127.0.0.1:18420");
      assert.equal(init?.redirect, "error");
      const body = JSON.parse(String(init?.body));
      if (String(url).endsWith("/local-extension/pairing")) {
        bodies.push(body);
        return Response.json({ apiVersion: "v1", data: { approved } }, { status: approved ? 200 : 202 });
      }
      assert.equal(new URL(String(url)).pathname, "/api/auth/extension-token");
      keys.push(body.key);
      return Response.json({ ok: true, token: "paired-token", expires_at: Date.now() / 1000 + 3600 });
    };
    assert.deepEqual(await Promise.all([ensureSession({ fetchImpl }), ensureSession({ fetchImpl })]), [null, null]);
    assert.equal(keys.length, 0);
    assert.equal(bodies.length, 1);
    assert.equal(bodies[0].mid, "42");
    assert.match(bodies[0].deviceRecord, /^[a-f0-9]{12}:[a-f0-9]{64}$/);
    approved = true;
    assert.equal(await ensureSession({ fetchImpl, force: true }), "paired-token");
    __resetAuthForTests();
    assert.equal(await ensureSession({ fetchImpl }), "paired-token");
    assert.equal(keys.length, 2);
    assert.equal(keys[0], keys[1]);
    assert.notEqual(keys[0], storage.values.obc_extension_device_key);
    const [, keyId, secret] = /^obc_ext_([a-f0-9]{12})\.([a-f0-9]{64})$/.exec(keys[0]) ?? [];
    assert.ok(secret);
    const digest = createHash("sha256").update(secret).digest("hex");
    assert.ok(bodies.every((body) => body.deviceRecord === `${keyId}:${digest}` && !JSON.stringify(body).includes(secret)));
  } finally {
    storage.restore();
  }
});

test("automatic pairing never sends a key for a signed-out browser or an unapproved account", async () => {
  const storage = installStorage();
  let navCode = -101;
  let mid = "42";
  let approved = true;
  const destinations: string[] = [];
  const fetchImpl: typeof fetch = async (input) => {
    const path = new URL(String(input)).pathname;
    destinations.push(path);
    if (path.endsWith("/nav")) {
      return Response.json({ code: navCode, data: { isLogin: navCode === 0, mid } });
    }
    if (path === "/api/local-extension/pairing") {
      return Response.json({ apiVersion: "v1", data: { approved } });
    }
    if (path === "/api/auth/extension-token") {
      return Response.json({ ok: true, token: "desktop-session", expires_at: Date.now() / 1000 + 3600 });
    }
    throw new Error(`Unexpected test request: ${path}`);
  };
  try {
    Object.assign(globalThis.chrome, { runtime: { id: "hnmohbjlmecmednhblnfcjdhiadapdbf" } });
    assert.equal(await ensureSession({ fetchImpl }), null);
    assert.deepEqual(destinations, ["/x/web-interface/nav"]);
    navCode = 0;
    assert.equal(await ensureSession({ fetchImpl, force: true }), "desktop-session");
    mid = "43";
    approved = false;
    assert.equal(await ensureSession({ fetchImpl, biliMid: "43" }), null);
    assert.equal(await getSessionToken(), null);
    await assert.rejects(() => authenticatedFetch("https://example.test/api", {}, fetchImpl));
    assert.equal(destinations.filter((path) => path === "/api/auth/extension-token").length, 1);
  } finally {
    storage.restore();
  }
});

test("token store adopts sessions written by another extension context", async () => {
  const storage = installStorage();
  try {
    assert.equal(await loadSession(), null);
    const chromeApi = (globalThis as unknown as {
      chrome: { storage: { local: { set: (items: object, callback: () => void) => void } } };
    }).chrome;
    await new Promise<void>((resolve) => chromeApi.storage.local.set({
      obc_auth_session: { token: "peer-session", expires_at: 2_000_000_000 },
    }, resolve));
    assert.deepEqual(await loadSession(), {
      token: "peer-session", expires_at: 2_000_000_000,
    });
  } finally {
    storage.restore();
  }
});

test("structured sessions round-trip and legacy credentials are removed", async () => {
  const storage = installStorage({ obc_auth_password: "pw", obc_auth_token: "legacy" });
  try {
    await saveSession({ token: "session", expires_at: 2_000_000_000 });
    assert.deepEqual(await loadSession(), { token: "session", expires_at: 2_000_000_000 });
    await clearLegacyCredentials();
    assert.equal("obc_auth_password" in storage.values, false);
    assert.equal("obc_auth_token" in storage.values, false);
  } finally {
    storage.restore();
  }
});

test("ensureSession refreshes within 60 seconds and returns null without a device key", async () => {
  const storage = installStorage();
  try {
    assert.equal(await ensureSession({ fetchImpl: async () => { throw new Error("unused"); } }), null);
    storage.values.obc_extension_device_key = "device-key";
    storage.values.obc_auth_session = { token: "expiring", expires_at: Date.now() / 1000 + 30 };
    __resetTokenStoreForTests();
    let calls = 0;
    const token = await ensureSession({ fetchImpl: async () => {
      calls += 1;
      return Response.json({ ok: true, token: "fresh", expires_at: Date.now() / 1000 + 3600 });
    } });
    assert.equal(token, "fresh");
    assert.equal(calls, 1);
    assert.equal(await getSessionToken(), "fresh");
  } finally {
    storage.restore();
  }
});

test("invalid exchange clears the short session", async () => {
  const storage = installStorage({
    obc_extension_device_key: "bad-key",
    obc_auth_session: { token: "old", expires_at: 2_000_000_000 },
  });
  try {
    assert.equal(await ensureSession({ force: true, fetchImpl: async () => new Response("", { status: 401 }) }), null);
    assert.equal("obc_auth_session" in storage.values, false);
  } finally {
    storage.restore();
  }
});

test("authenticatedFetch uses a Bearer header and no token query", async () => {
  const storage = installStorage({
    obc_auth_session: { token: "session-1", expires_at: 2_000_000_000 },
  });
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  try {
    const response = await authenticatedFetch("https://backend/api/runtime-status", {}, async (url, init) => {
      calls.push({ url: String(url), init });
      return Response.json({ ok: true });
    });
    assert.equal(response.status, 200);
    assert.equal(calls[0].url.includes("token="), false);
    assert.equal(new Headers(calls[0].init?.headers).get("authorization"), "Bearer session-1");
  } finally {
    storage.restore();
  }
});

test("concurrent 401 responses share one refresh and each replay once", async () => {
  const storage = installStorage({
    obc_extension_device_key: "device-key",
    obc_auth_session: { token: "session-1", expires_at: 2_000_000_000 },
  });
  let exchanges = 0;
  let protectedCalls = 0;
  const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    if (String(url).endsWith("/auth/extension-token")) {
      exchanges += 1;
      await new Promise((resolve) => setTimeout(resolve, 10));
      return Response.json({ ok: true, token: "session-2", expires_at: 2_000_000_000 });
    }
    protectedCalls += 1;
    const token = new Headers(init?.headers).get("authorization");
    return new Response("", { status: token === "Bearer session-2" ? 200 : 401 });
  };
  try {
    const [first, second] = await Promise.all([
      authenticatedFetch("https://backend/api/a", {}, fetchImpl),
      authenticatedFetch("https://backend/api/b", {}, fetchImpl),
    ]);
    assert.equal(first.status, 200);
    assert.equal(second.status, 200);
    assert.equal(exchanges, 1);
    assert.equal(protectedCalls, 4);
  } finally {
    storage.restore();
  }
});

test("authenticatedFetch never retries a second 401", async () => {
  const storage = installStorage({
    obc_extension_device_key: "device-key",
    obc_auth_session: { token: "session-1", expires_at: 2_000_000_000 },
  });
  let protectedCalls = 0;
  try {
    const response = await authenticatedFetch("https://backend/api/config", {}, async (url) => {
      if (String(url).endsWith("/auth/extension-token")) {
        return Response.json({ ok: true, token: "session-2", expires_at: 2_000_000_000 });
      }
      protectedCalls += 1;
      return new Response("", { status: 401 });
    });
    assert.equal(response.status, 401);
    assert.equal(protectedCalls, 2);
  } finally {
    storage.restore();
  }
});
