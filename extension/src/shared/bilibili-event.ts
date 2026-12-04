import type { BehaviorEvent } from "./types.js";

const BILIBILI_HOST = /(^|\.)bilibili\.com$/i;
const BVID_PATTERN = /^BV[0-9A-Za-z]{10}$/;
const SAFE_EVENT_TYPES = new Set([
  "view", "pause", "seek", "click", "scroll", "hover", "search", "snapshot",
  "comment", "like", "favorite", "coin", "feedback", "share", "follow",
]);
const SAFE_METADATA_KEYS = new Set([
  "bvid",
  "epid",
  "cid",
  "aid",
  "content_id",
  "content_type",
  "topic",
  "watch_seconds",
  "page_dwell_seconds",
  "video_duration_seconds",
  "videoDurationSeconds",
  "from_seconds",
  "to_seconds",
  "fromTime",
  "toTime",
  "feedback_type",
  "retracted_action",
  "signal_strength",
  "comment_kind",
]);
const CREDENTIAL_HEADER_PATTERN = /\b(authorization|cookie|set-cookie)\s*[:=][^\r\n]*/gi;
const CREDENTIAL_VALUE_PATTERN = /\b(sessdata|bili[_-]?jct|csrf(?:token)?|(?:access|refresh|id)[_-]?token|token|sign(?:ature)?)\s*[:=][^\s&;,]+/gi;
const BEARER_VALUE_PATTERN = /\bbearer\s+[A-Za-z0-9._~+/-]+={0,2}/gi;

export interface BiliContentRef {
  bvid?: string;
  epid?: string;
}

function safeText(value: unknown, maxLength: number): string | null {
  if (typeof value !== "string") return null;
  const text = value
    .replace(/[\u0000-\u001f\u007f]/g, " ")
    .replace(CREDENTIAL_HEADER_PATTERN, "$1=[redacted]")
    .replace(BEARER_VALUE_PATTERN, "Bearer [redacted]")
    .replace(CREDENTIAL_VALUE_PATTERN, "$1=[redacted]")
    .replace(/\s+/g, " ")
    .trim();
  return text ? text.slice(0, maxLength) : null;
}

export function extractBiliContentRef(href: string, base?: string): BiliContentRef | null {
  if (!href || href.length > 4_096) return null;
  try {
    const url = new URL(href, base);
    if (url.protocol !== "https:" || !BILIBILI_HOST.test(url.hostname)) return null;
    const video = url.pathname.match(/^\/video\/(BV[0-9A-Za-z]{10})(?:\/|$)/);
    if (video) return { bvid: video[1] };
    const episode = url.pathname.match(/^\/bangumi\/play\/ep(\d+)(?:\/|$)/);
    if (episode) {
      const epid = episode[1].replace(/^0+(?=\d)/, "");
      if (epid !== "0") return { epid };
    }
    return null;
  } catch {
    return null;
  }
}

function safeBiliUrl(rawUrl: string): string {
  try {
    const url = new URL(rawUrl);
    if (!BILIBILI_HOST.test(url.hostname) || !["http:", "https:"].includes(url.protocol)) return "";
    url.protocol = "https:";
    url.username = "";
    url.password = "";
    url.search = "";
    url.hash = "";
    return url.toString();
  } catch {
    return "";
  }
}

function safeMetadata(
  raw: Record<string, unknown>,
  eventType: string,
  baseUrl: string,
): Record<string, unknown> {
  const metadata: Record<string, unknown> = {};
  const hrefRef = typeof raw.href === "string" ? extractBiliContentRef(raw.href, baseUrl) : null;
  if (hrefRef?.bvid) {
    metadata.bvid = hrefRef.bvid;
  } else if (hrefRef?.epid) {
    metadata.epid = hrefRef.epid;
  } else {
    const bvid = typeof raw.bvid === "string" && BVID_PATTERN.test(raw.bvid) ? raw.bvid : null;
    if (bvid) metadata.bvid = bvid;
    const epid = typeof raw.epid === "string" && /^\d+$/.test(raw.epid)
      ? raw.epid.replace(/^0+(?=\d)/, "")
      : null;
    if (epid && epid !== "0") metadata.epid = epid;
  }

  for (const [key, value] of Object.entries(raw)) {
    if (!SAFE_METADATA_KEYS.has(key) || key === "bvid" || key === "epid" || key === "fromTime" || key === "toTime") continue;
    if (["cid", "aid", "content_id"].includes(key)) {
      if ((typeof value === "string" && /^\d+$/.test(value)) ||
          (typeof value === "number" && Number.isSafeInteger(value) && value >= 0)) {
        metadata[key] = String(value);
      }
      continue;
    }
    if (["watch_seconds", "page_dwell_seconds", "video_duration_seconds", "videoDurationSeconds", "from_seconds", "to_seconds", "fromTime", "toTime", "signal_strength"].includes(key)) {
      if (typeof value === "number" && Number.isFinite(value) && value >= 0) {
        const outputKey = key === "videoDurationSeconds" ? "video_duration_seconds" : key;
        metadata[outputKey] = Number(value.toFixed(2));
      }
      continue;
    }
    if (key === "topic" || key === "comment_kind" || key === "feedback_type" || key === "retracted_action" || key === "content_type") {
      const text = safeText(value, key === "topic" ? 120 : 40);
      if (text) metadata[key] = text;
    }
  }

  if (eventType === "seek") {
    const fromSeconds = raw.from_seconds ?? raw.fromTime;
    const toSeconds = raw.to_seconds ?? raw.toTime;
    if (typeof fromSeconds === "number" && Number.isFinite(fromSeconds) && fromSeconds >= 0) {
      metadata.from_seconds = Number(fromSeconds.toFixed(2));
    }
    if (typeof toSeconds === "number" && Number.isFinite(toSeconds) && toSeconds >= 0) {
      metadata.to_seconds = Number(toSeconds.toFixed(2));
    }
  }
  if (metadata.video_duration_seconds === undefined && typeof raw.duration === "number" &&
      Number.isFinite(raw.duration) && raw.duration >= 0) {
    metadata.video_duration_seconds = Number(raw.duration.toFixed(2));
  }
  if (metadata.watch_seconds === undefined && typeof raw.watchSeconds === "number" &&
      Number.isFinite(raw.watchSeconds) && raw.watchSeconds >= 0) {
    metadata.watch_seconds = Number(raw.watchSeconds.toFixed(2));
  }
  return metadata;
}

/** Remove Bilibili URL secrets and DOM summaries before an event is persisted. */
export function sanitizeBiliBehaviorEvent(event: BehaviorEvent): BehaviorEvent | null {
  if (!SAFE_EVENT_TYPES.has(event.type)) return null;
  const title = safeText(event.title, 200) ?? "";
  const viewport = event.context?.viewport;
  const safeDimension = (value: unknown): number =>
    typeof value === "number" && Number.isFinite(value) && value >= 0
      ? Math.min(Math.floor(value), 10_000)
      : 0;
  const pageType = ["home", "video", "search", "user", "category"].includes(event.context?.pageType)
    ? event.context.pageType
    : "home";
  const timestamp = Number.isFinite(event.timestamp) && event.timestamp > 0
    ? event.timestamp
    : Date.now();
  const eventId = typeof event.event_id === "string" &&
      /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(event.event_id)
    ? event.event_id
    : undefined;
  return {
    ...(eventId ? { event_id: eventId } : {}),
    type: event.type,
    url: safeBiliUrl(event.url),
    title,
    timestamp,
    source_platform: "bilibili",
    context: {
      pageType,
      viewport: {
        width: safeDimension(viewport?.width),
        height: safeDimension(viewport?.height),
      },
      scrollPosition: typeof event.context?.scrollPosition === "number" &&
          Number.isFinite(event.context.scrollPosition)
        ? Math.max(0, Math.min(event.context.scrollPosition, 10_000_000))
        : 0,
    },
    metadata: safeMetadata(event.metadata ?? {}, event.type, event.url),
  };
}
