/**
 * Live notifications stream (GET /api/notifications/stream, Server-Sent Events).
 * Keeps the header bell snapshot and open tray history updated in real time and
 * falls back to 30s polling only when disconnected.
 */
import type { InfiniteData, QueryClient } from "@tanstack/svelte-query";
import { notificationKeys, type Entry, type Snapshot } from "./notifications.ts";

/** The part of an EventSource this reads; the demo has its own (src/demo). */
export interface NotificationStreamSource {
  readonly readyState?: number;
  addEventListener(type: string, fn: (e: Event) => void): void;
  close(): void;
  onerror: ((e: Event) => void) | null;
}

const ES_CLOSED = 2;
const RECONNECT_MIN_MS = 2_000;
const RECONNECT_MAX_MS = 10_000;

/** Inserts or updates entry in an infinite log query, keeping newest-first order. */
export function prependEntry(old: InfiniteData<Entry[], number | undefined> | undefined, entry: Entry): InfiniteData<Entry[], number | undefined> | undefined {
  if (!old || old.pages.length === 0) return old;
  let replaced = false;
  const pages = old.pages.map((page) =>
    page.map((existing) => {
      if (existing.id === entry.id) {
        replaced = true;
        return entry;
      }
      return existing;
    }),
  );
  if (!replaced) {
    pages[0] = [entry, ...pages[0]!];
  }
  return { ...old, pages };
}

export class LiveNotifications {
  connected = $state(false);
  #es: NotificationStreamSource | undefined;
  #wanted = false;
  #client: QueryClient | undefined;
  #factory: (() => NotificationStreamSource) | undefined;
  #retryTimer: ReturnType<typeof setTimeout> | undefined;
  #retryDelay = RECONNECT_MIN_MS;

  open(client: QueryClient, sourceFactory?: () => NotificationStreamSource) {
    this.#client = client;
    this.#wanted = true;
    this.#factory = sourceFactory;
    if (this.#es || this.#retryTimer) return;
    this.#connect();
  }

  #connect() {
    if (!this.#wanted || this.#es) return;
    if (this.#factory) {
      this.#listen(this.#factory());
      return;
    }
    if (import.meta.env.MODE === "demo") {
      void import("../demo/index.ts").then((m) => {
        if (this.#wanted && !this.#es) this.#listen(m.demoNotifications());
      });
      return;
    }
    this.#listen(new EventSource("/api/notifications/stream"));
  }

  #scheduleReconnect() {
    if (!this.#wanted || this.#retryTimer) return;
    const delay = this.#retryDelay;
    this.#retryDelay = Math.min(RECONNECT_MAX_MS, this.#retryDelay * 2);
    this.#retryTimer = setTimeout(() => {
      this.#retryTimer = undefined;
      this.#connect();
    }, delay);
  }

  #listen(es: NotificationStreamSource) {
    es.addEventListener("snapshot", (e) => {
      const s = JSON.parse((e as MessageEvent<string>).data) as Snapshot;
      this.#client?.setQueryData(notificationKeys.snapshot, s);
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.addEventListener("entry", (e) => {
      const entry = JSON.parse((e as MessageEvent<string>).data) as Entry;
      this.#client?.setQueryData<InfiniteData<Entry[], number | undefined>>(notificationKeys.log, (old) => prependEntry(old, entry));
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.addEventListener("ping", () => {
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.onerror = () => {
      this.connected = false;
      if (es.readyState === ES_CLOSED && this.#es === es) {
        es.close();
        this.#es = undefined;
        this.#scheduleReconnect();
      }
    };
    this.#es = es;
  }

  close() {
    this.#wanted = false;
    if (this.#retryTimer) {
      clearTimeout(this.#retryTimer);
      this.#retryTimer = undefined;
    }
    this.#es?.close();
    this.#es = undefined;
    this.#client = undefined;
    this.#factory = undefined;
    this.#retryDelay = RECONNECT_MIN_MS;
    this.connected = false;
  }
}

export const liveNotifications = new LiveNotifications();
