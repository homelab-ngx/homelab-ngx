import { QueryClient, type InfiniteData } from "@tanstack/svelte-query";
import { describe, expect, it, vi } from "vitest";
import { jobKeys, type Job, type JobListResponse } from "./jobs.ts";
import { LiveJobFollow, LiveJobs, type JobsStreamSource } from "./live-jobs.svelte.ts";

class FakeSource implements JobsStreamSource {
  readyState = 1;
  listeners = new Map<string, (e: Event) => void>();
  onerror: ((e: Event) => void) | null = null;
  closed = false;

  addEventListener(type: string, fn: (e: Event) => void) {
    this.listeners.set(type, fn);
  }
  close() {
    this.closed = true;
    this.readyState = 2;
  }
  emit(type: string, payload: unknown) {
    this.listeners.get(type)?.(new MessageEvent(type, { data: JSON.stringify(payload) }));
  }
  fail(closed = false) {
    if (closed) this.readyState = 2;
    this.onerror?.(new Event("error"));
  }
}

function makeJob(id: number, state: Job["state"], overrides: Partial<Job> = {}): Job {
  return {
    id,
    feature: "backups",
    action: "backup.run",
    target: { kind: "backup", id: String(id), label: `Backup ${id}` },
    initiator: { kind: "operator" },
    state,
    steps: ["copy"],
    progress: null,
    wait: null,
    error: null,
    links: {},
    attempt: 1,
    retried_by: [],
    read_at: null,
    can_cancel: false,
    can_retry: false,
    item_count: 0,
    items: [],
    created_at: "2026-12-15T10:00:00Z",
    started_at: state === "queued" ? null : "2026-12-15T10:00:00Z",
    updated_at: "2026-12-15T10:01:00Z",
    finished_at: state === "running" || state === "queued" ? null : "2026-12-15T10:01:00Z",
    ...overrides,
  };
}

describe("LiveJobs", () => {
  it("syncs snapshot, live job transitions, and reconnect state over SSE", () => {
    const client = new QueryClient();
    const fake = new FakeSource();
    const live = new LiveJobs();

    const initialJob = makeJob(2, "running");
    const seededList: InfiniteData<JobListResponse, number | undefined> = {
      pages: [{ jobs: [initialJob], counts: { running: 1, queued: 0, unread_failed: 0 }, has_more: false }],
      pageParams: [undefined],
    };
    client.setQueryData(jobKeys.list("active"), seededList);

    live.open(client, () => fake);
    expect(live.connected).toBe(false);

    const snap: JobListResponse = {
      jobs: [initialJob],
      counts: { running: 1, queued: 0, unread_failed: 0 },
      has_more: false,
    };
    fake.emit("snapshot", snap);
    expect(live.connected).toBe(true);
    expect(client.getQueryData(jobKeys.snapshot)).toEqual(snap);

    const finished = makeJob(2, "completed");
    fake.emit("job", finished);
    expect(client.getQueryData<JobListResponse>(jobKeys.snapshot)?.counts.running).toBe(0);
    expect(client.getQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list("active"))?.pages[0]?.jobs).toEqual([]);

    fake.fail();
    expect(live.connected).toBe(false);
    fake.emit("ping", { time: "2026-12-15T10:02:00Z" });
    expect(live.connected).toBe(true);

    live.close();
    expect(fake.closed).toBe(true);
    expect(live.connected).toBe(false);
  });

  it("refreshes cached job list pages when a reconnect snapshot reports post-restart state changes", () => {
    const client = new QueryClient();
    const fake = new FakeSource();
    const live = new LiveJobs();

    const runningRestore = makeJob(7, "running", { feature: "restore", action: "restore.stacks" });
    const seededAll: InfiniteData<JobListResponse, number | undefined> = {
      pages: [{ jobs: [runningRestore], counts: { running: 1, queued: 0, unread_failed: 0 }, has_more: false }],
      pageParams: [undefined],
    };
    const seededActive: InfiniteData<JobListResponse, number | undefined> = {
      pages: [{ jobs: [runningRestore], counts: { running: 1, queued: 0, unread_failed: 0 }, has_more: false }],
      pageParams: [undefined],
    };
    client.setQueryData(jobKeys.list("all"), seededAll);
    client.setQueryData(jobKeys.list("active"), seededActive);

    live.open(client, () => fake);
    const interruptedRestore = makeJob(7, "interrupted", { feature: "restore", action: "restore.stacks" });
    fake.emit("snapshot", {
      jobs: [interruptedRestore],
      counts: { running: 0, queued: 0, unread_failed: 1 },
      has_more: false,
    });

    expect(client.getQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list("all"))?.pages[0]?.jobs[0]?.state).toBe("interrupted");
    expect(client.getQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list("all"))?.pages[0]?.counts.unread_failed).toBe(1);
    expect(client.getQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list("active"))?.pages[0]?.jobs).toEqual([]);
    live.close();
  });

  it("reopens EventSource with backoff after permanent close (502 during daemon restart)", () => {
    vi.useFakeTimers();
    try {
      const client = new QueryClient();
      const sources: FakeSource[] = [];
      const live = new LiveJobs();
      live.open(client, () => {
        const s = new FakeSource();
        sources.push(s);
        return s;
      });
      expect(sources).toHaveLength(1);
      sources[0]!.emit("snapshot", { jobs: [makeJob(7, "running")], counts: { running: 1, queued: 0, unread_failed: 0 }, has_more: false });
      expect(live.connected).toBe(true);

      // Simulate 502 Bad Gateway from Caddy while daemon restarts (readyState === 2).
      sources[0]!.fail(true);
      expect(live.connected).toBe(false);
      expect(sources[0]!.closed).toBe(true);

      vi.advanceTimersByTime(2_000);
      expect(sources).toHaveLength(2);
      sources[1]!.emit("snapshot", { jobs: [makeJob(7, "interrupted")], counts: { running: 0, queued: 0, unread_failed: 1 }, has_more: false });
      expect(live.connected).toBe(true);
      expect(client.getQueryData<JobListResponse>(jobKeys.snapshot)?.jobs[0]?.state).toBe("interrupted");
      live.close();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("LiveJobFollow", () => {
  it("follows one active job and closes automatically when terminal", () => {
    const client = new QueryClient();
    const fake = new FakeSource();
    const follow = new LiveJobFollow();

    follow.open(client, 10, () => fake);
    const running = makeJob(10, "running", { progress: { kind: "bytes", current: 500, total: 1000 } });
    fake.emit("job", running);
    expect(follow.connected).toBe(true);
    expect(fake.closed).toBe(false);
    expect(client.getQueryData<Job>(jobKeys.detail(10))?.progress?.current).toBe(500);

    const done = makeJob(10, "completed", { progress: { kind: "bytes", current: 1000, total: 1000 } });
    fake.emit("job", done);
    expect(fake.closed).toBe(true);
    expect(follow.connected).toBe(false);
    expect(client.getQueryData<Job>(jobKeys.detail(10))?.state).toBe("completed");
  });
});
