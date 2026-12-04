import type { BiliRequestContext } from "../shared/bili-session.ts";
import { sanitizeBiliBehaviorEvent } from "../shared/bilibili-event.ts";
import type { BehaviorEvent } from "../shared/types.js";

export const BILI_EVENT_BUFFER_MAX = 50;
export const BILI_EVENT_MAX_BYTES = 64 * 1024;
export const BILI_EVENT_BATCH_MAX_BYTES = 256 * 1024;
const STORAGE_PREFIX = "obc_bili_event_scope_v1:";

interface BiliQueueState {
  events: BehaviorEvent[];
  inflight: BehaviorEvent[];
}

interface StorageLocalLike {
  get?: (key: string, callback: (items: Record<string, unknown>) => void) => void;
  set?: (items: Record<string, unknown>, callback?: () => void) => void;
}

const mutationTails = new Map<string, Promise<void>>();

function storageLocal(): StorageLocalLike | null {
  return (globalThis as { chrome?: { storage?: { local?: StorageLocalLike } } }).chrome?.storage
    ?.local ?? null;
}

function storageKey(context: BiliRequestContext): string {
  return `${STORAGE_PREFIX}${encodeURIComponent(context.baseUrl)}:${context.mid}:${context.epoch}`;
}

function lastError(): { message?: string } | undefined {
  return (globalThis as { chrome?: { runtime?: { lastError?: { message?: string } } } }).chrome
    ?.runtime?.lastError;
}

function storageGet<T>(key: string): Promise<T | undefined> {
  const storage = storageLocal();
  if (!storage?.get) return Promise.resolve(undefined);
  return new Promise((resolve, reject) => {
    try {
      storage.get?.(key, (items) => {
        if (lastError()) reject(new Error(lastError()?.message ?? "storage.get failed"));
        else resolve(items[key] as T | undefined);
      });
    } catch (error) {
      reject(error instanceof Error ? error : new Error(String(error)));
    }
  });
}

function storageSet(key: string, state: BiliQueueState): Promise<void> {
  const storage = storageLocal();
  if (!storage?.set) return Promise.resolve();
  return new Promise((resolve, reject) => {
    try {
      storage.set?.({ [key]: state }, () => {
        if (lastError()) reject(new Error(lastError()?.message ?? "storage.set failed"));
        else resolve();
      });
    } catch (error) {
      reject(error instanceof Error ? error : new Error(String(error)));
    }
  });
}

function eventArray(value: unknown): BehaviorEvent[] {
  return Array.isArray(value) ? value.filter((item): item is BehaviorEvent =>
    Boolean(item && typeof item === "object" && typeof (item as BehaviorEvent).event_id === "string"),
  ) : [];
}

function eventBytes(event: BehaviorEvent): number {
  return new TextEncoder().encode(JSON.stringify(event)).length;
}

function newEventId(): string {
  return typeof globalThis.crypto?.randomUUID === "function"
    ? globalThis.crypto.randomUUID()
    : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
}

function normalizedState(value: unknown): BiliQueueState {
  if (!value || typeof value !== "object") return { events: [], inflight: [] };
  const record = value as Record<string, unknown>;
  return { events: eventArray(record.events), inflight: eventArray(record.inflight) };
}

async function withScopeMutation<T>(key: string, mutation: () => Promise<T>): Promise<T> {
  const previous = mutationTails.get(key) ?? Promise.resolve();
  const run = previous.then(mutation, mutation);
  const tail = run.then(() => undefined, () => undefined);
  mutationTails.set(key, tail);
  try {
    return await run;
  } finally {
    if (mutationTails.get(key) === tail) mutationTails.delete(key);
  }
}

export interface BiliEventEnqueueResult {
  length: number;
  accepted: boolean;
}

/** Persist one sanitized Bili event under a key isolated to this endpoint, MID and epoch. */
export async function enqueueBiliEvent(
  event: BehaviorEvent,
  context: BiliRequestContext,
): Promise<BiliEventEnqueueResult> {
  const cleaned = sanitizeBiliBehaviorEvent({
    ...event,
    event_id: typeof event.event_id === "string" && event.event_id ? event.event_id : newEventId(),
  });
  if (!cleaned) return { length: 0, accepted: false };
  if (!cleaned.event_id) cleaned.event_id = newEventId();
  if (eventBytes(cleaned) > BILI_EVENT_MAX_BYTES) return { length: 0, accepted: false };
  const key = storageKey(context);
  return withScopeMutation(key, async () => {
    const state = normalizedState(await storageGet<unknown>(key));
    const id = cleaned.event_id;
    if (state.events.some((candidate) => candidate.event_id === id) ||
        state.inflight.some((candidate) => candidate.event_id === id)) {
      return { length: state.events.length + state.inflight.length, accepted: true };
    }
    state.events.push(cleaned);
    if (state.events.length > BILI_EVENT_BUFFER_MAX) state.events.splice(0, state.events.length - BILI_EVENT_BUFFER_MAX);
    await storageSet(key, state);
    return { length: state.events.length + state.inflight.length, accepted: true };
  });
}

/** Move only a byte-bounded batch into its durable inflight owner. */
export async function claimBiliEventBatch(
  context: BiliRequestContext,
): Promise<BehaviorEvent[]> {
  const key = storageKey(context);
  return withScopeMutation(key, async () => {
    const state = normalizedState(await storageGet<unknown>(key));
    if (state.inflight.length > 0) return [...state.inflight];
    const batch: BehaviorEvent[] = [];
    let bytes = 2;
    const remaining: BehaviorEvent[] = [];
    for (let index = 0; index < state.events.length; index += 1) {
      const event = state.events[index];
      const size = eventBytes(event) + (batch.length > 0 ? 1 : 0);
      if (size > BILI_EVENT_MAX_BYTES) continue;
      if (batch.length >= 50 || bytes + size > BILI_EVENT_BATCH_MAX_BYTES) {
        remaining.push(...state.events.slice(index));
        break;
      }
      batch.push(event);
      bytes += size;
    }
    if (batch.length === 0 && state.events.length > 0) {
      // Oversized records are rejected at enqueue; discard corrupt legacy rows so
      // they cannot hold the FIFO head forever.
      await storageSet(key, { events: [], inflight: [] });
      return [];
    }
    await storageSet(key, { events: remaining, inflight: batch });
    return [...batch];
  });
}

export async function completeBiliEventBatch(context: BiliRequestContext): Promise<void> {
  const key = storageKey(context);
  await withScopeMutation(key, async () => {
    const state = normalizedState(await storageGet<unknown>(key));
    await storageSet(key, { events: state.events, inflight: [] });
  });
}

/** On 413, shrink the active attempt and return the first half to the queue front. */
export async function splitBiliEventBatchAfter413(
  context: BiliRequestContext,
): Promise<boolean> {
  const key = storageKey(context);
  return withScopeMutation(key, async () => {
    const state = normalizedState(await storageGet<unknown>(key));
    if (state.inflight.length <= 1) return false;
    const splitAt = Math.ceil(state.inflight.length / 2);
    const first = state.inflight.slice(0, splitAt);
    const rest = state.inflight.slice(splitAt);
    await storageSet(key, { events: [...rest, ...state.events], inflight: first });
    return true;
  });
}

export function __resetBiliEventBufferForTests(): void {
  mutationTails.clear();
}
