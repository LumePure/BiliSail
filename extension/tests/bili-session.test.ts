import test from "node:test";
import assert from "node:assert/strict";

import {
  advanceBiliSession,
  biliSessionHeaders,
  startBiliSessionWatcher,
  __resetBiliSessionForTests,
  type BiliSessionState,
} from "../src/shared/bili-session.ts";

test("Bili session epoch advances on browser account switch and logout", () => {
  const first: BiliSessionState = { mid: "42", epoch: 1 };

  assert.deepEqual(advanceBiliSession(first, "84"), { mid: "84", epoch: 2 });
  assert.deepEqual(advanceBiliSession({ mid: "84", epoch: 2 }, "0"), { mid: "0", epoch: 3 });
  assert.deepEqual(advanceBiliSession({ mid: "0", epoch: 3 }, "42"), { mid: "42", epoch: 4 });
});

test("Bili cookie session change advances epoch even if the account MID is unchanged", () => {
  assert.deepEqual(advanceBiliSession({ mid: "42", epoch: 4 }, "42", true), {
    mid: "42",
    epoch: 5,
  });
});

test("Bili scoped requests use only the authoritative decimal MID and positive epoch headers", () => {
  assert.deepEqual(biliSessionHeaders({ mid: "42", epoch: 7 }), {
    "X-Bili-Account-MID": "42",
    "X-Bili-Session-Epoch": "7",
  });
  assert.deepEqual(biliSessionHeaders({ mid: "0", epoch: 8 }), {
    "X-Bili-Account-MID": "0",
    "X-Bili-Session-Epoch": "8",
  });
  assert.throws(() => biliSessionHeaders({ mid: "042", epoch: 8 }));
  assert.throws(() => biliSessionHeaders({ mid: "42", epoch: 0 }));
});

test("Bili cookie watcher ignores domains that merely end in the site name", async (t) => {
  let stored: Record<string, unknown> = {
    obc_bili_session_scope_v1: {
      mid: "42",
      epoch: 5,
      baseUrl: "http://127.0.0.1:8420/api",
    },
  };
  let cookieListener: ((change: { cookie: { domain?: string; name: string } }) => void) | undefined;
  const chromeApi = {
    storage: {
      local: {
        get(key: string, callback: (items: Record<string, unknown>) => void) {
          queueMicrotask(() => callback({ [key]: stored[key] }));
        },
        set(items: Record<string, unknown>, callback?: () => void) {
          stored = { ...stored, ...items };
          callback?.();
        },
      },
    },
    cookies: {
      onChanged: {
        addListener(listener: typeof cookieListener) {
          cookieListener = listener;
        },
      },
    },
  };
  (globalThis as unknown as { chrome: unknown }).chrome = chromeApi;
  __resetBiliSessionForTests();
  t.after(__resetBiliSessionForTests);

  let invalidated = 0;
  startBiliSessionWatcher(() => { invalidated += 1; });
  cookieListener?.({ cookie: { domain: ".evilbilibili.com", name: "SESSDATA" } });
  await new Promise((resolve) => setTimeout(resolve, 300));
  assert.equal((stored.obc_bili_session_scope_v1 as BiliSessionState).epoch, 5);
  assert.equal(invalidated, 0);

  cookieListener?.({ cookie: { domain: ".passport.bilibili.com", name: "SESSDATA" } });
  await new Promise((resolve) => setTimeout(resolve, 300));
  assert.equal((stored.obc_bili_session_scope_v1 as BiliSessionState).epoch, 6);
  assert.equal(invalidated, 1);
});
