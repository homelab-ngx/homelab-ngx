/**
 * Live Jobs streams (GET /api/jobs/stream and GET /api/jobs/{id}/stream).
 * Keeps the top-bar panel and Jobs page updated in real time and falls back to
 * polling when disconnected.
 */
import type { InfiniteData, QueryClient } from "@tanstack/svelte-query";
import { reread } from "./api/queries.ts";
import {
  applyJobToPages,
  applyJobToSnapshot,
  isActiveState,
  jobKeys,
  type Job,
  type JobFilter,
  type JobListResponse,
} from "./jobs.ts";

/** The part of an EventSource this reads; the demo provides its own (src/demo/jobs.ts). */
export interface JobsStreamSource {
  readonly readyState?: number;
  addEventListener(type: string, fn: (e: Event) => void): void;
  close(): void;
  onerror: ((e: Event) => void) | null;
}

const FILTERS: JobFilter[] = ["all", "active", "failed"];
const ES_CLOSED = 2;
const RECONNECT_MIN_MS = 2_000;
const RECONNECT_MAX_MS = 10_000;

/** Shared open state for the header Jobs panel. */
export const jobsPanel = $state({ open: false });

export class LiveJobs {
  connected = $state(false);
  #es: JobsStreamSource | undefined;
  #wanted = false;
  #client: QueryClient | undefined;
  #factory: (() => JobsStreamSource) | undefined;
  #retryTimer: ReturnType<typeof setTimeout> | undefined;
  #retryDelay = RECONNECT_MIN_MS;

  open(client: QueryClient, sourceFactory?: () => JobsStreamSource) {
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
        if (this.#wanted && !this.#es) this.#listen(m.demoJobs());
      });
      return;
    }
    this.#listen(new EventSource("/api/jobs/stream"));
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

  #listen(es: JobsStreamSource) {
    es.addEventListener("snapshot", (e) => {
      const snap = JSON.parse((e as MessageEvent<string>).data) as JobListResponse;
      this.#client?.setQueryData(jobKeys.snapshot, snap);
      for (const filter of FILTERS) {
        this.#client?.setQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list(filter), (old) => {
          if (!old || old.pages.length === 0) return old;
          let next: InfiniteData<JobListResponse, number | undefined> | undefined = old;
          for (const job of snap.jobs) {
            next = applyJobToPages(next, job, filter);
          }
          if (!next || next.pages.length === 0) return next;
          const pages = next.pages.map((p, idx) => (idx === 0 ? { ...p, counts: snap.counts } : p));
          return { ...next, pages };
        });
        if (this.#client) void reread(this.#client, jobKeys.list(filter));
      }
      for (const job of snap.jobs) {
        if (this.#client?.getQueryData(jobKeys.detail(job.id))) {
          this.#client.setQueryData(jobKeys.detail(job.id), job);
        }
      }
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.addEventListener("job", (e) => {
      const job = JSON.parse((e as MessageEvent<string>).data) as Job;
      this.#client?.setQueryData<JobListResponse>(jobKeys.snapshot, (cur) => applyJobToSnapshot(cur, job));
      for (const filter of FILTERS) {
        this.#client?.setQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list(filter), (old) =>
          applyJobToPages(old, job, filter),
        );
      }
      if (this.#client?.getQueryData(jobKeys.detail(job.id))) {
        this.#client.setQueryData(jobKeys.detail(job.id), job);
      }
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.addEventListener("ping", () => {
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.onerror = () => {
      this.connected = false;
      // Browser EventSource closes permanently (readyState === 2) on HTTP 502/503
      // from Caddy during a daemon restart; reopen with backoff.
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

export class LiveJobFollow {
  connected = $state(false);
  streamError = $state("");
  #es: JobsStreamSource | undefined;
  #wantedId: number | null = null;
  #client: QueryClient | undefined;
  #factory: ((jobId: number) => JobsStreamSource) | undefined;
  #retryTimer: ReturnType<typeof setTimeout> | undefined;
  #retryDelay = RECONNECT_MIN_MS;

  open(client: QueryClient, id: number, sourceFactory?: (jobId: number) => JobsStreamSource) {
    if (this.#wantedId === id && (this.#es || this.#retryTimer)) return;
    this.close();
    this.#client = client;
    this.#wantedId = id;
    this.#factory = sourceFactory;
    this.streamError = "";
    this.#connect(id);
  }

  #connect(id: number) {
    if (this.#wantedId !== id || this.#es) return;
    if (this.#factory) {
      this.#listen(id, this.#factory(id));
      return;
    }
    if (import.meta.env.MODE === "demo") {
      void import("../demo/index.ts").then((m) => {
        if (this.#wantedId === id && !this.#es) this.#listen(id, m.demoJob(id));
      });
      return;
    }
    this.#listen(id, new EventSource(`/api/jobs/${id}/stream`));
  }

  #scheduleReconnect(id: number) {
    if (this.#wantedId !== id || this.#retryTimer) return;
    const delay = this.#retryDelay;
    this.#retryDelay = Math.min(RECONNECT_MAX_MS, this.#retryDelay * 2);
    this.#retryTimer = setTimeout(() => {
      this.#retryTimer = undefined;
      this.#connect(id);
    }, delay);
  }

  #listen(id: number, es: JobsStreamSource) {
    es.addEventListener("job", (e) => {
      const job = JSON.parse((e as MessageEvent<string>).data) as Job;
      this.#client?.setQueryData(jobKeys.detail(id), job);
      this.#client?.setQueryData<JobListResponse>(jobKeys.snapshot, (cur) => applyJobToSnapshot(cur, job));
      for (const filter of FILTERS) {
        this.#client?.setQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list(filter), (old) =>
          applyJobToPages(old, job, filter),
        );
      }
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
      if (!isActiveState(job.state)) {
        this.close();
      }
    });
    es.addEventListener("ping", () => {
      this.#retryDelay = RECONNECT_MIN_MS;
      this.connected = true;
    });
    es.addEventListener("error", (e) => {
      const raw = (e as MessageEvent<string>).data;
      if (raw) {
        try {
          const parsed = JSON.parse(raw) as { message?: string };
          if (parsed.message) this.streamError = parsed.message;
        } catch {
          // Ignore non-JSON browser EventSource error events; onerror handles reconnect state.
        }
      }
    });
    es.onerror = () => {
      this.connected = false;
      if (es.readyState === ES_CLOSED && this.#es === es) {
        es.close();
        this.#es = undefined;
        this.#scheduleReconnect(id);
      }
    };
    this.#es = es;
  }

  close() {
    this.#wantedId = null;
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

export const liveJobs = new LiveJobs();
