/**
 * Live Jobs streams (GET /api/jobs/stream and GET /api/jobs/{id}/stream).
 * Keeps the top-bar panel and Jobs page updated in real time and falls back to
 * polling when disconnected.
 */
import type { InfiniteData, QueryClient } from "@tanstack/svelte-query";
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
  addEventListener(type: string, fn: (e: Event) => void): void;
  close(): void;
  onerror: ((e: Event) => void) | null;
}

const FILTERS: JobFilter[] = ["all", "active", "failed"];

/** Shared open state for the header Jobs panel. */
export const jobsPanel = $state({ open: false });

export class LiveJobs {
  connected = $state(false);
  #es: JobsStreamSource | undefined;
  #wanted = false;
  #client: QueryClient | undefined;

  open(client: QueryClient, sourceFactory?: () => JobsStreamSource) {
    this.#client = client;
    this.#wanted = true;
    if (this.#es) return;
    if (sourceFactory) {
      this.#listen(sourceFactory());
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

  #listen(es: JobsStreamSource) {
    es.addEventListener("snapshot", (e) => {
      const snap = JSON.parse((e as MessageEvent<string>).data) as JobListResponse;
      this.#client?.setQueryData(jobKeys.snapshot, snap);
      for (const job of snap.jobs) {
        if (this.#client?.getQueryData(jobKeys.detail(job.id))) {
          this.#client.setQueryData(jobKeys.detail(job.id), job);
        }
      }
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
      this.connected = true;
    });
    es.addEventListener("ping", () => {
      this.connected = true;
    });
    es.onerror = () => {
      this.connected = false;
    };
    this.#es = es;
  }

  close() {
    this.#wanted = false;
    this.#es?.close();
    this.#es = undefined;
    this.#client = undefined;
    this.connected = false;
  }
}

export class LiveJobFollow {
  connected = $state(false);
  streamError = $state("");
  #es: JobsStreamSource | undefined;
  #wantedId: number | null = null;
  #client: QueryClient | undefined;

  open(client: QueryClient, id: number, sourceFactory?: (jobId: number) => JobsStreamSource) {
    if (this.#wantedId === id && this.#es) return;
    this.close();
    this.#client = client;
    this.#wantedId = id;
    this.streamError = "";
    if (sourceFactory) {
      this.#listen(id, sourceFactory(id));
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
      this.connected = true;
      if (!isActiveState(job.state)) {
        this.close();
      }
    });
    es.addEventListener("ping", () => {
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
    };
    this.#es = es;
  }

  close() {
    this.#wantedId = null;
    this.#es?.close();
    this.#es = undefined;
    this.#client = undefined;
    this.connected = false;
  }
}

export const liveJobs = new LiveJobs();
