import test from "node:test";
import assert from "node:assert/strict";

import {
  extractBiliContentRef,
  sanitizeBiliBehaviorEvent,
} from "../src/shared/bilibili-event.ts";
import type { BehaviorEvent } from "../src/shared/types.ts";

function event(overrides: Partial<BehaviorEvent> = {}): BehaviorEvent {
  return {
    type: "click",
    url: "https://www.bilibili.com/video/BV1AB411c7mD?spm_id_from=secret&sign=private#part",
    title: "  示例\n视频  ",
    timestamp: 1,
    source_platform: "bilibili",
    context: {
      pageType: "video",
      domSnapshot: "<body>raw page summary</body>",
      viewport: { width: 1200, height: 800 },
      scrollPosition: 3,
    },
    metadata: {
      bvid: "BV1AB411c7mD",
      href: "https://www.bilibili.com/bangumi/play/ep123?from=private",
      targetText: "private DOM summary",
      text: "raw page text",
      classList: ["private"],
      topic: " 剧情 讨论 ",
      watchSeconds: 10.125,
      duration: 93,
      fromTime: 5,
      toTime: 25,
    },
    ...overrides,
  };
}

test("Bili durable events retain only safe identifiers and playback signals", () => {
  const cleaned = sanitizeBiliBehaviorEvent(event());

  assert.equal(cleaned.url, "https://www.bilibili.com/video/BV1AB411c7mD");
  assert.equal(cleaned.title, "示例 视频");
  assert.equal(cleaned.context.domSnapshot, undefined);
  assert.deepEqual(cleaned.metadata, {
    epid: "123",
    topic: "剧情 讨论",
    watch_seconds: 10.13,
    video_duration_seconds: 93,
  });
});

test("Bili clicked hrefs yield stable BV or episode IDs but reject foreign URLs", () => {
  assert.deepEqual(
    extractBiliContentRef("https://www.bilibili.com/video/BV1AB411c7mD?from=secret"),
    { bvid: "BV1AB411c7mD" },
  );
  assert.deepEqual(
    extractBiliContentRef("https://www.bilibili.com/bangumi/play/ep123?from=secret"),
    { epid: "123" },
  );
  assert.equal(extractBiliContentRef("https://bilibili.com.evil.test/video/BV1AB411c7mD"), null);
});

test("seek events preserve explicit seek bounds while deleting DOM summaries", () => {
  const cleaned = sanitizeBiliBehaviorEvent(event({
    type: "seek",
    metadata: { fromTime: 12.5, toTime: 30, targetText: "raw" },
  }));
  assert.deepEqual(cleaned.metadata, {
    from_seconds: 12.5,
    to_seconds: 30,
  });
});

test("collector playback aliases survive with a bounded, rebuilt context", () => {
  const raw = event({
    type: "view",
    context: {
      pageType: "video",
      viewport: { width: 1200, height: 800, secret: "not allowed" },
      scrollPosition: 4,
      domSnapshot: "raw",
      extra: "not allowed",
    } as unknown as BehaviorEvent["context"],
    metadata: {
      currentTime: 5,
      duration: 90,
      videoDurationSeconds: 91,
      watchSeconds: 12,
    },
  });
  const cleaned = sanitizeBiliBehaviorEvent(raw);
  assert.ok(cleaned);
  assert.deepEqual(cleaned.context, {
    pageType: "video",
    viewport: { width: 1200, height: 800 },
    scrollPosition: 4,
  });
  assert.deepEqual(cleaned.metadata, {
    video_duration_seconds: 91,
    watch_seconds: 12,
  });
});

test("credential-shaped text is redacted before Bili events enter durable storage", () => {
  const cleaned = sanitizeBiliBehaviorEvent(event({
    title: "Authorization: Bearer opaque-access-secret-0123456789; fallback Bearer abc",
    metadata: {
      topic: "Cookie: SESSDATA=session-secret-987654; bili_jct=csrf-secret-123456",
    },
  }));

  const serialized = JSON.stringify(cleaned);
  for (const secret of [
    "opaque-access-secret-0123456789",
    "abc",
    "session-secret-987654",
    "csrf-secret-123456",
  ]) {
    assert.equal(serialized.includes(secret), false);
  }
});
