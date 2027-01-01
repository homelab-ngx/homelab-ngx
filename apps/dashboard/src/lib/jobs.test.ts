import type { InfiniteData } from "@tanstack/svelte-query";
import { describe, expect, it } from "vitest";
import {
  applyJobToPages,
  applyJobToSnapshot,
  canCloseProblem,
  badgeTotal,
  featureHref,
  formatProgress,
  hostComponent,
  isActiveState,
  isFailureState,
  isUnreadFailure,
  itemFeatureHref,
  itemLogHref,
  itemSummary,
  jobHref,
  jobSeverity,
  jobTone,
  logHref,
  matchesFilter,
  parseJobFilter,
  parseJobId,
  progressPercent,
  severityTone,
  versionStatusCode,
  type Job,
  type JobListResponse,
} from "./jobs.ts";

function makeJob(overrides: Partial<Job> = {}): Job {
  return {
    id: 1,
    feature: "backups",
    action: "backup.run",
    target: { kind: "backup", id: "1", label: "Nightly" },
    initiator: { kind: "operator" },
    state: "completed",
    steps: [],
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
    started_at: "2026-12-15T10:00:00Z",
    updated_at: "2026-12-15T10:01:00Z",
    finished_at: "2026-12-15T10:01:00Z",
    ...overrides,
  };
}

describe("jobs state helpers", () => {
  it("classifies active, failure, and unread failure states", () => {
    expect(isActiveState("queued")).toBe(true);
    expect(isActiveState("running")).toBe(true);
    expect(isActiveState("completed")).toBe(false);

    for (const s of ["failed", "partially_completed", "rolled_back", "interrupted", "unknown"] as const) {
      expect(isFailureState(s)).toBe(true);
    }
    expect(isFailureState("completed")).toBe(false);
    expect(isFailureState("canceled")).toBe(false);

    expect(isUnreadFailure(makeJob({ state: "failed", read_at: null }))).toBe(true);
    expect(isUnreadFailure(makeJob({ state: "failed", read_at: "2026-12-15T10:02:00Z" }))).toBe(false);
    expect(isUnreadFailure(makeJob({ state: "completed", read_at: null }))).toBe(false);
  });

  it("matches All, Active, and Failed filters", () => {
    const running = makeJob({ state: "running" });
    const failed = makeJob({ state: "interrupted" });
    const done = makeJob({ state: "completed" });

    expect(matchesFilter(running, "active")).toBe(true);
    expect(matchesFilter(failed, "active")).toBe(false);
    expect(matchesFilter(failed, "failed")).toBe(true);
    expect(matchesFilter(done, "failed")).toBe(false);
    expect(matchesFilter(done, "all")).toBe(true);
  });

  it("maps job states to semantic status tones", () => {
    expect(jobTone("running")).toBe("running");
    expect(jobTone("queued")).toBe("idle");
    expect(jobTone("completed")).toBe("ok");
    expect(jobTone("failed")).toBe("bad");
    expect(jobTone("rolled_back")).toBe("bad");
    expect(jobTone("partially_completed")).toBe("warn");
    expect(jobTone("interrupted")).toBe("warn");
    expect(jobTone("unknown")).toBe("warn");
    expect(jobTone("canceled")).toBe("idle");
  });

  it("parses filter and job id query parameters safely", () => {
    expect(parseJobFilter("active")).toBe("active");
    expect(parseJobFilter("failed")).toBe("failed");
    expect(parseJobFilter("other")).toBe("all");
    expect(parseJobFilter(null)).toBe("all");

    expect(parseJobId("42")).toBe(42);
    expect(parseJobId("0")).toBeNull();
    expect(parseJobId("-1")).toBeNull();
    expect(parseJobId("abc")).toBeNull();
    expect(parseJobId(null)).toBeNull();
  });
});

describe("host component and version status", () => {
  it("distinguishes OS Image and Live Extension and keeps version status separate", () => {
    const ext = makeJob({
      feature: "updates",
      action: "update.extension",
      target: { kind: "live_extension", id: "0.2.6" },
      state: "completed",
      outcome_code: "pending_restart",
    });
    expect(hostComponent(ext)).toBe("live_extension");
    expect(versionStatusCode(ext)).toBe("pending_restart");

    const img = makeJob({
      feature: "updates",
      action: "update.image",
      target: { kind: "os_image", id: "0.2.6" },
      state: "completed",
      outcome_code: "pending_reboot",
    });
    expect(hostComponent(img)).toBe("os_image");
    expect(versionStatusCode(img)).toBe("pending_reboot");

    const backup = makeJob({ feature: "backups", action: "backup.run", outcome_code: "healthy" });
    expect(hostComponent(backup)).toBeNull();
    expect(versionStatusCode(backup)).toBeNull();

    const combined = makeJob({ feature: "updates", action: "update.install", target: { kind: "host", id: "release" } });
    expect(hostComponent(combined)).toBe("both");
    const build = makeJob({ feature: "updates", action: "update.build", target: { kind: "host", id: "build" } });
    expect(hostComponent(build)).toBe("both");
  });
});

describe("progress formatting", () => {
  it("computes percentages only when total is known and positive", () => {
    expect(progressPercent({ kind: "bytes", current: 500, total: 1000 })).toBe(50);
    expect(progressPercent({ kind: "items", current: 3, total: 0 })).toBeNull();
    expect(progressPercent({ kind: "files", current: 184 })).toBeNull();

    expect(formatProgress({ kind: "bytes", current: 1_500_000, total: 3_000_000 })).toEqual({
      kind: "bytes",
      currentText: "1.5 MB",
      totalText: "3.0 MB",
      percent: 50,
    });
    expect(formatProgress({ kind: "files", current: 184 })).toEqual({
      kind: "files",
      currentText: "184",
      totalText: null,
      percent: null,
    });
  });
});

describe("links and summaries", () => {
  it("distinguishes an old stack job link from a service with the same log ID", () => {
    const links = { log_unit: "homelab-stack-media.service" };
    const job = makeJob({ feature: "stacks", action: "stack.install", target: { kind: "stack", id: "media" }, links });
    expect(logHref(job)).toBe("/settings/logs?unit=media.stack");
    expect(logHref({ ...job, target: { kind: "stack", id: "homelab" } })).toBe("/settings/logs?unit=homelab-stack-media");
  });

  it("builds safe feature, log, and job URLs", () => {
    expect(featureHref(makeJob({ links: { feature_path: "/backups/1" } }))).toBe("/backups/1");
    expect(featureHref(makeJob({ links: { feature_path: "https://example.com" } }))).toBeNull();

    expect(logHref(makeJob({ links: { log_path: "/settings/logs?unit=caddy" } }))).toBe("/settings/logs?unit=caddy");
    expect(logHref(makeJob({ links: { log_unit: "homelab-daemon.service" } }))).toBe("/settings/logs?unit=homelab-daemon");
    expect(logHref(makeJob({ links: {} }))).toBeNull();

    expect(jobHref(7)).toBe("/jobs?job=7");
    expect(jobHref(7, "failed")).toBe("/jobs?filter=failed&job=7");

    const bootJob = makeJob({ feature: "stacks", action: "system.boot_stacks" });
    const stackItem = {
      key: "immich",
      label: "Immich",
      state: "failed" as const,
      wait: null,
      error: { code: "unhealthy", message: "Health check timed out." },
      feature_record_kind: "stack",
      feature_record_id: "immich",
      started_at: null,
      finished_at: null,
    };
    expect(itemFeatureHref(bootJob, stackItem)).toBe("/stacks/immich");
    expect(itemLogHref(bootJob, stackItem)).toBe("/settings/logs?unit=immich.stack");

    const serverRestore = makeJob({ feature: "restore", action: "restore.server" });
    const sectionItem = { key: "arrays", state: "completed" as const, wait: null, error: null, started_at: null, finished_at: null };
    expect(itemFeatureHref(serverRestore, sectionItem)).toBeNull();
    expect(itemLogHref(serverRestore, sectionItem)).toBeNull();
  });

  it("summarizes grouped job items and badge counts", () => {
    expect(badgeTotal({ running: 1, queued: 2, unread_failed: 3 })).toBe(6);
    expect(badgeTotal(undefined)).toBe(0);

    expect(
      itemSummary([
        { key: "a", state: "completed", wait: null, error: null, started_at: null, finished_at: null },
        { key: "b", state: "failed", wait: null, error: null, started_at: null, finished_at: null },
        { key: "c", state: "running", wait: null, error: null, started_at: null, finished_at: null },
        { key: "d", state: "skipped", step: "up_to_date", wait: null, error: null, started_at: null, finished_at: null },
      ]),
    ).toEqual({ total: 4, completed: 1, skipped: 1, failed: 1, active: 1 });
  });
});

describe("live cache updates", () => {
  it("updates snapshot counts and newest-first order when a job transitions", () => {
    const running = makeJob({ id: 2, state: "running" });
    const queued = makeJob({ id: 1, state: "queued" });
    const snap: JobListResponse = {
      jobs: [running, queued],
      counts: { running: 1, queued: 1, unread_failed: 0 },
      has_more: false,
    };

    const failed = makeJob({ id: 2, state: "failed", read_at: null });
    const next = applyJobToSnapshot(snap, failed);
    expect(next?.counts).toEqual({ running: 0, queued: 1, unread_failed: 1 });
    expect(next?.jobs.map((j) => j.id)).toEqual([2, 1]);

    const added = makeJob({ id: 3, state: "running" });
    const withNew = applyJobToSnapshot(next, added);
    expect(withNew?.counts).toEqual({ running: 1, queued: 1, unread_failed: 1 });
    expect(withNew?.jobs.map((j) => j.id)).toEqual([3, 2, 1]);
  });

  it("removes finished jobs from active pages and adds them to failed pages", () => {
    const running = makeJob({ id: 5, state: "running" });
    const activePages: InfiniteData<JobListResponse, number | undefined> = {
      pages: [{ jobs: [running], counts: { running: 1, queued: 0, unread_failed: 0 }, has_more: false }],
      pageParams: [undefined],
    };
    const failedPages: InfiniteData<JobListResponse, number | undefined> = {
      pages: [{ jobs: [], counts: { running: 1, queued: 0, unread_failed: 0 }, has_more: false }],
      pageParams: [undefined],
    };

    const failed = makeJob({ id: 5, state: "failed", read_at: null });
    const nextActive = applyJobToPages(activePages, failed, "active");
    expect(nextActive?.pages[0]?.jobs).toEqual([]);
    expect(nextActive?.pages[0]?.counts).toEqual({ running: 0, queued: 0, unread_failed: 1 });

    const nextFailed = applyJobToPages(failedPages, failed, "failed");
    expect(nextFailed?.pages[0]?.jobs.map((j) => j.id)).toEqual([5]);

    // Marking a failed job read decrements unread_failed without removing it from failed history.
    const read = makeJob({ id: 5, state: "failed", read_at: "2026-12-15T12:00:00Z" });
    const afterRead = applyJobToPages(nextFailed, read, "failed");
    expect(afterRead?.pages[0]?.counts.unread_failed).toBe(0);
    expect(afterRead?.pages[0]?.jobs[0]?.read_at).toBe("2026-12-15T12:00:00Z");
  });

  it("keeps severity separate from job outcome and maps tones consistently", () => {
    expect(jobSeverity({ state: "partially_completed", severity: "critical" })).toBe("critical");
    expect(jobSeverity({ state: "partially_completed", severity: "error" })).toBe("error");
    expect(jobSeverity({ state: "partially_completed" })).toBe("warning");
    expect(jobSeverity({ state: "failed" })).toBe("error");
    expect(jobSeverity({ state: "completed" })).toBe("info");
    expect(severityTone("critical")).toBe("bad");
    expect(severityTone("error")).toBe("bad");
    expect(severityTone("warning")).toBe("warn");
    expect(severityTone("info")).toBe("info");
  });
});

describe("closing a job's problem", () => {
  it("is offered only on a failed attempt with an open problem", () => {
    expect(canCloseProblem(makeJob({ state: "failed", problem_open: true }))).toBe(true);
    expect(canCloseProblem(makeJob({ state: "partially_completed", problem_open: true }))).toBe(true);
    expect(canCloseProblem(makeJob({ state: "failed" }))).toBe(false);
    expect(canCloseProblem(makeJob({ state: "queued", problem_open: true }))).toBe(false);
  });
});
