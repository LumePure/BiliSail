import test from "node:test";
import assert from "node:assert/strict";

import {
  BILI_EVENT_BATCH_MAX_BYTES,
  BILI_EVENT_MAX_BYTES,
  claimBiliEventBatch,
  completeBiliEventBatch,
  enqueueBiliEvent,
  splitBiliEventBatchAfter413,
  __resetBiliEventBufferForTests,
} from "../src/background/bili-event-buffer.ts";
import type { BiliRequestContext } from "../src/shared/bili-session.ts";
import type { BehaviorEvent } from "../src/shared/types.ts";

function installStorage(): Map<string, unknown> {
  const store = new Map<string, unknown>();
  globalThis.chrome = {
    storage: {
      local: {
        get(key: string, callback: (items: Record<string, unknown>) => void) {
          queueMicrotask(() => callback({ [key]: store.get(key) }));
        },
        set(items: Record<string, unknown>, callback?: () => void) {
          for (const [key, value] of Object.entries(items)) store.set(key, value);
          callback?.();
        },
      },
    },
  } as unknown as typeof chrome;
  __resetBiliEventBufferForTests();
  return store;
}

function makeEvent(url: string, title = "示例"): BehaviorEvent {
  return {
    event_id: `event-${title}-${url}`,
    type: "view",
    url,
    title,
    timestamp: Date.now(),
    source_platform: "bilibili",
    context: {
      pageType: "video",
      viewport: { width: 1200, height: 800 },
      scrollPosition: 0,
    },
    metadata: { watch_seconds: 12, targetText: "private page summary" },
  };
}

const accountA: BiliRequestContext = {
  mid: "42",
  epoch: 1,
  baseUrl: "http://127.0.0.1:8420/api",
};

test("Bili durable events are stored separately by endpoint, account and session epoch", async () => {
  installStorage();
  await enqueueBiliEvent(makeEvent("https://www.bilibili.com/video/BV1AB411c7mD?secret=1"), accountA);
  await enqueueBiliEvent(makeEvent("https://www.bilibili.com/video/BV1CD411c7mD", "second"), {
    ...accountA,
    mid: "84",
    epoch: 2,
  });

  const batch = await claimBiliEventBatch(accountA);
  assert.equal(batch.length, 1);
  assert.equal(batch[0].url, "https://www.bilibili.com/video/BV1AB411c7mD");
  assert.deepEqual(batch[0].metadata, { watch_seconds: 12 });
  assert.equal(await claimBiliEventBatch({ ...accountA, epoch: 2 }).then((events) => events.length), 0);
});

test("413 recovery splits a durable Bili attempt without losing event IDs", async () => {
  installStorage();
  await enqueueBiliEvent(makeEvent("https://www.bilibili.com/video/BV1AB411c7mD", "one"), accountA);
  await enqueueBiliEvent(makeEvent("https://www.bilibili.com/video/BV1CD411c7mD", "two"), accountA);
  await enqueueBiliEvent(makeEvent("https://www.bilibili.com/video/BV1EF411c7mD", "three"), accountA);

  const original = await claimBiliEventBatch(accountA);
  assert.equal(original.length, 3);
  assert.equal(await splitBiliEventBatchAfter413(accountA), true);
  const smaller = await claimBiliEventBatch(accountA);
  assert.deepEqual(smaller.map((event) => event.event_id), original.slice(0, 2).map((event) => event.event_id));
  await completeBiliEventBatch(accountA);
  const remainder = await claimBiliEventBatch(accountA);
  assert.deepEqual(remainder.map((event) => event.event_id), [original[2].event_id]);
});

test("large raw metadata is removed before durable sizing", async () => {
  installStorage();
  const largeRawEvent = {
    ...makeEvent("https://www.bilibili.com/video/BV1AB411c7mD"),
    title: "x".repeat(BILI_EVENT_MAX_BYTES * 2),
    metadata: { comment_text: "private".repeat(BILI_EVENT_MAX_BYTES) },
  };
  assert.equal((await enqueueBiliEvent(largeRawEvent, accountA)).accepted, true);
  const [cleaned] = await claimBiliEventBatch(accountA);
  assert.ok(cleaned);
  assert.ok(new TextEncoder().encode(JSON.stringify(cleaned)).length < BILI_EVENT_MAX_BYTES);
  assert.ok(BILI_EVENT_BATCH_MAX_BYTES > BILI_EVENT_MAX_BYTES);
});
