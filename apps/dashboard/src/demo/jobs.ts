import type { Schema } from "#lib/api/client.ts";
import { canCloseProblem, isFailureState, matchesFilter, type Job, type JobCounts, type JobFilter, type JobItem, type JobListResponse } from "#lib/jobs.ts";
import type { JobsStreamSource } from "#lib/live-jobs.svelte.ts";
import type { Host } from "./host.ts";
import { closeDemoProblem } from "./notifications.ts";

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;
const iso = (ms: number) => new Date(ms).toISOString();

export interface DemoJobsState {
  jobs: Job[];
  listeners: Set<(type: string, data: unknown) => void>;
}

export function seedJobs(t: number): DemoJobsState {
  const photosUpdate: JobItem = {
    key: "photos",
    label: "Photos",
    state: "completed",
    step: "done",
    wait: null,
    error: null,
    started_at: iso(t - 18 * MIN),
    finished_at: iso(t - 16 * MIN),
  };
  const homeUpdate: JobItem = {
    key: "home",
    label: "Home",
    state: "failed",
    step: "build",
    wait: null,
    error: { code: "build_failed", message: "Source unavailable" },
    started_at: iso(t - 16 * MIN),
    finished_at: iso(t - 15 * MIN),
  };
  const firstUpdate: Job = {
    id: 11,
    feature: "stacks",
    action: "stack.bulk_update",
    target: { kind: "stacks", id: "photos,home", label: "2 stacks" },
    initiator: { kind: "operator" },
    state: "partially_completed",
    outcome_code: "partial",
    step: "done",
    steps: ["fetch", "build", "switch", "health"],
    progress: { kind: "items", current: 1, total: 2 },
    wait: null,
    error: { code: "partial", message: "1 of 2 stacks failed." },
    links: { feature_path: "/stacks" },
    attempt: 1,
    retried_by: [12],
    read_at: iso(t - 13 * MIN),
    can_cancel: false,
    can_retry: true,
    item_count: 2,
    items: [photosUpdate, homeUpdate],
    created_at: iso(t - 18 * MIN),
    started_at: iso(t - 18 * MIN),
    finished_at: iso(t - 15 * MIN),
    updated_at: iso(t - 15 * MIN),
    problem_key: "job:11",
    problem_open: false,
  };
  const jobs: Job[] = [
    {
      ...firstUpdate,
      id: 12,
      state: "completed",
      outcome_code: "healthy",
      progress: { kind: "items", current: 2, total: 2 },
      error: null,
      attempt: 2,
      retry_of: 11,
      retried_by: [],
      read_at: null,
      can_retry: false,
      items: [
        {
          ...photosUpdate,
          state: "skipped",
          step: "up_to_date",
          started_at: iso(t - 12 * MIN),
          finished_at: iso(t - 12 * MIN),
        },
        {
          ...homeUpdate,
          state: "completed",
          step: "done",
          error: null,
          started_at: iso(t - 12 * MIN),
          finished_at: iso(t - 10 * MIN),
        },
      ],
      created_at: iso(t - 12 * MIN),
      started_at: iso(t - 12 * MIN),
      finished_at: iso(t - 10 * MIN),
      updated_at: iso(t - 10 * MIN),
    },
    firstUpdate,
    {
      id: 10,
      feature: "backups",
      action: "backup.run",
      target: { kind: "backup", id: "1", label: "Nightly" },
      initiator: { kind: "schedule", name: "Nightly" },
      state: "running",
      step: "copy",
      steps: ["snapshots", "copy", "cleanup"],
      progress: { kind: "bytes", current: 1_400_000_000, total: 4_000_000_000 },
      wait: null,
      error: null,
      links: {
        feature_record_kind: "backup_run",
        feature_record_id: "100",
        feature_path: "/backups/1",
        log_unit: "homelab-backup-1.service",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: false,
      item_count: 0,
      items: [],
      created_at: iso(t - 3 * MIN),
      started_at: iso(t - 3 * MIN),
      updated_at: iso(t - 10_000),
      finished_at: null,
    },
    {
      id: 9,
      feature: "backups",
      action: "backup.run",
      target: { kind: "backup", id: "4", label: "Media, weekly" },
      initiator: { kind: "operator" },
      state: "queued",
      steps: ["snapshots", "copy", "cleanup"],
      progress: null,
      wait: {
        code: "backup_destination_busy",
        detail: "Waiting for destination Offsite",
        blocking_job_id: 10,
      },
      error: null,
      links: {
        feature_path: "/backups",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: true,
      can_retry: false,
      item_count: 0,
      items: [],
      created_at: iso(t - 2 * MIN),
      started_at: null,
      updated_at: iso(t - 2 * MIN),
      finished_at: null,
    },
    {
      id: 8,
      feature: "storage",
      action: "storage.scrub",
      target: { kind: "pool", id: "tank", label: "tank" },
      initiator: { kind: "operator" },
      state: "running",
      step: "verify",
      steps: ["verify", "cleanup"],
      progress: { kind: "files", current: 184 },
      wait: null,
      error: null,
      links: {
        feature_path: "/storage",
        log_unit: "homelab-daemon.service",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: false,
      item_count: 0,
      items: [],
      created_at: iso(t - 5 * MIN),
      started_at: iso(t - 5 * MIN),
      updated_at: iso(t - 15_000),
      finished_at: null,
    },
    {
      id: 7,
      problem_key: "boot-stacks:demo",
      problem_open: true,
      feature: "system",
      action: "system.boot_stacks",
      target: { kind: "stacks", label: "Autostart stacks" },
      initiator: { kind: "system", name: "boot" },
      state: "partially_completed",
      outcome_code: "partial",
      step: "health",
      steps: ["start", "health"],
      progress: { kind: "items", current: 4, total: 4 },
      wait: null,
      error: { code: "stack_health_failed", message: "1 of 4 stacks failed health checks." },
      links: {
        feature_path: "/stacks",
        log_unit: "homelab-daemon.service",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: true,
      item_count: 4,
      items: [
        {
          key: "photos",
          label: "Photos",
          state: "completed",
          step: "health",
          wait: null,
          error: null,
          started_at: iso(t - 45 * MIN),
          finished_at: iso(t - 44 * MIN),
        },
        {
          key: "home",
          label: "Home",
          state: "completed",
          step: "health",
          wait: null,
          error: null,
          started_at: iso(t - 45 * MIN),
          finished_at: iso(t - 44 * MIN),
        },
        {
          key: "media",
          label: "Media",
          state: "failed",
          step: "health",
          wait: null,
          error: { code: "health_timeout", message: "Service jellyfin did not answer on port 8096." },
          started_at: iso(t - 45 * MIN),
          finished_at: iso(t - 42 * MIN),
        },
        {
          key: "downloads",
          label: "Downloads",
          state: "skipped",
          step: "start",
          wait: { code: "storage_wait", detail: "Pool /pool2 is not mounted." },
          error: null,
          started_at: null,
          finished_at: iso(t - 42 * MIN),
        },
      ],
      created_at: iso(t - 45 * MIN),
      started_at: iso(t - 45 * MIN),
      updated_at: iso(t - 42 * MIN),
      finished_at: iso(t - 42 * MIN),
    },
    {
      id: 6,
      problem_key: "stack:photos",
      problem_open: true,
      feature: "stacks",
      action: "stack.update",
      target: { kind: "stack", id: "photos", label: "Photos" },
      initiator: { kind: "operator" },
      state: "failed",
      outcome_code: "build_failed",
      step: "build",
      steps: ["fetch", "validate", "build", "switch", "health"],
      progress: null,
      wait: null,
      error: { code: "nix_build_failed", message: "Nix evaluation failed: attribute 'immich' missing." },
      links: {
        feature_record_kind: "stack_update",
        feature_record_id: "12",
        feature_path: "/stacks/photos",
        log_unit: "photos",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: true,
      item_count: 0,
      items: [],
      created_at: iso(t - 2 * HOUR),
      started_at: iso(t - 2 * HOUR),
      updated_at: iso(t - 2 * HOUR + 2 * MIN),
      finished_at: iso(t - 2 * HOUR + 2 * MIN),
    },
    {
      id: 5,
      problem_key: "job:5",
      problem_closed_at: iso(t - 3 * HOUR),
      feature: "restore",
      action: "restore.stacks",
      target: { kind: "stacks", label: "2 stacks" },
      initiator: { kind: "operator" },
      state: "interrupted",
      outcome_code: "interrupted",
      step: "restore",
      steps: ["prepare", "restore", "start"],
      progress: { kind: "items", current: 1, total: 2 },
      wait: null,
      error: { code: "daemon_restarted", message: "Daemon restarted while restoring data. Retry explicitly." },
      links: {
        feature_path: "/backups",
        log_unit: "homelab-daemon.service",
      },
      attempt: 1,
      retried_by: [],
      read_at: iso(t - 3 * HOUR),
      can_cancel: false,
      can_retry: true,
      item_count: 2,
      items: [
        {
          key: "photos",
          label: "Photos",
          state: "completed",
          step: "restore",
          wait: null,
          error: null,
          started_at: iso(t - 4 * HOUR),
          finished_at: iso(t - 4 * HOUR + 3 * MIN),
        },
        {
          key: "notes",
          label: "Notes",
          state: "interrupted",
          step: "restore",
          wait: null,
          error: { code: "daemon_restarted", message: "Stopped before copy finished." },
          started_at: iso(t - 4 * HOUR + 3 * MIN),
          finished_at: iso(t - 4 * HOUR + 4 * MIN),
        },
      ],
      created_at: iso(t - 4 * HOUR),
      started_at: iso(t - 4 * HOUR),
      updated_at: iso(t - 4 * HOUR + 4 * MIN),
      finished_at: iso(t - 4 * HOUR + 4 * MIN),
    },
    {
      id: 4,
      feature: "updates",
      action: "update.extension",
      target: { kind: "live_extension", id: "0.2.6", label: "Live Extension 0.2.6" },
      initiator: { kind: "operator" },
      state: "completed",
      outcome_code: "pending_restart",
      step: "stage",
      steps: ["download", "verify", "stage"],
      progress: { kind: "bytes", current: 42_000_000, total: 42_000_000 },
      wait: null,
      error: null,
      links: {
        feature_record_kind: "core_deploy",
        feature_record_id: "14",
        feature_path: "/settings/updates",
        log_unit: "homelab-daemon.service",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: false,
      item_count: 0,
      items: [],
      created_at: iso(t - 6 * HOUR),
      started_at: iso(t - 6 * HOUR),
      updated_at: iso(t - 6 * HOUR + 45_000),
      finished_at: iso(t - 6 * HOUR + 45_000),
    },
    {
      id: 3,
      feature: "updates",
      action: "update.image",
      target: { kind: "os_image", id: "0.2.6", label: "OS Image 0.2.6" },
      initiator: { kind: "operator" },
      state: "completed",
      outcome_code: "pending_reboot",
      step: "stage",
      steps: ["download", "verify", "stage"],
      progress: { kind: "bytes", current: 680_000_000, total: 680_000_000 },
      wait: null,
      error: null,
      links: {
        feature_record_kind: "core_deploy",
        feature_record_id: "13",
        feature_path: "/settings/updates",
        log_unit: "systemd-sysupdate.service",
      },
      attempt: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: false,
      item_count: 0,
      items: [],
      created_at: iso(t - DAY),
      started_at: iso(t - DAY),
      updated_at: iso(t - DAY + 3 * MIN),
      finished_at: iso(t - DAY + 3 * MIN),
    },
    {
      id: 2,
      feature: "stacks",
      action: "stack.update",
      target: { kind: "stack", id: "home", label: "Home" },
      initiator: { kind: "operator" },
      state: "completed",
      outcome_code: "healthy",
      step: "health",
      steps: ["fetch", "build", "switch", "health"],
      progress: null,
      wait: null,
      error: null,
      links: {
        feature_record_kind: "stack_update",
        feature_record_id: "9",
        feature_path: "/stacks/home",
        log_unit: "home",
      },
      attempt: 2,
      retry_of: 1,
      retried_by: [],
      read_at: null,
      can_cancel: false,
      can_retry: false,
      item_count: 0,
      items: [],
      created_at: iso(t - 2 * DAY),
      started_at: iso(t - 2 * DAY),
      updated_at: iso(t - 2 * DAY + 90_000),
      finished_at: iso(t - 2 * DAY + 90_000),
    },
    {
      id: 1,
      feature: "stacks",
      action: "stack.update",
      target: { kind: "stack", id: "home", label: "Home" },
      initiator: { kind: "operator" },
      state: "rolled_back",
      outcome_code: "rolled_back",
      step: "health",
      steps: ["fetch", "build", "switch", "health"],
      progress: null,
      wait: null,
      error: { code: "health_failed", message: "Health check failed after switch; previous generation restored." },
      links: {
        feature_record_kind: "stack_update",
        feature_record_id: "8",
        feature_path: "/stacks/home",
        log_unit: "home",
      },
      attempt: 1,
      retried_by: [2],
      read_at: iso(t - 2 * DAY + 5 * MIN),
      can_cancel: false,
      can_retry: true,
      item_count: 0,
      items: [],
      created_at: iso(t - 2 * DAY - 10 * MIN),
      started_at: iso(t - 2 * DAY - 10 * MIN),
      updated_at: iso(t - 2 * DAY - 8 * MIN),
      finished_at: iso(t - 2 * DAY - 8 * MIN),
    },
  ];
  return { jobs, listeners: new Set() };
}

function countsOf(jobs: Job[]): JobCounts {
  let running = 0;
  let queued = 0;
  let unread_failed = 0;
  for (const j of jobs) {
    if (j.state === "running") running++;
    else if (j.state === "queued") queued++;
    else if (isFailureState(j.state) && !j.read_at) unread_failed++;
  }
  return { running, queued, unread_failed };
}

export function listDemoJobs(
  h: Host,
  query: { filter?: string; state?: string; feature?: string; before?: string | number; limit?: string | number } = {},
): JobListResponse {
  const filter: JobFilter = query.filter === "active" || query.filter === "failed" ? query.filter : "all";
  const state = query.state || "";
  const feature = query.feature || "";
  const before = Number(query.before) || 0;
  const limit = Math.min(200, Math.max(1, Number(query.limit) || 50));

  let items = h.jobs.jobs.filter((j) => matchesFilter(j, filter));
  if (state) items = items.filter((j) => j.state === state);
  if (feature) items = items.filter((j) => j.feature === feature);
  if (before > 0) items = items.filter((j) => j.id < before);

  const page = items.slice(0, limit);
  return {
    jobs: page,
    counts: countsOf(h.jobs.jobs),
    has_more: items.length > limit,
  };
}

export function getDemoJob(h: Host, id: number): Job | undefined {
  return h.jobs.jobs.find((j) => j.id === id);
}

function emitDemoJob(h: Host, job: Job) {
  for (const fn of h.jobs.listeners) fn("job", job);
}

export function cancelDemoJob(h: Host, id: number): Job | null {
  const job = h.jobs.jobs.find((j) => j.id === id);
  if (!job || !job.can_cancel) return null;
  const now = iso(h.now());
  const updated: Job = {
    ...job,
    state: "canceled",
    outcome_code: "canceled",
    wait: null,
    can_cancel: false,
    updated_at: now,
    finished_at: now,
  };
  h.jobs.jobs = h.jobs.jobs.map((j) => (j.id === id ? updated : j));
  emitDemoJob(h, updated);
  return updated;
}

export function markDemoJobRead(h: Host, id: number): Job | null {
  const job = h.jobs.jobs.find((j) => j.id === id);
  if (!job) return null;
  if (job.read_at) return job;
  const now = iso(h.now());
  const updated: Job = { ...job, read_at: now, updated_at: now };
  h.jobs.jobs = h.jobs.jobs.map((j) => (j.id === id ? updated : j));
  emitDemoJob(h, updated);
  return updated;
}

export function closeDemoJobProblem(h: Host, id: number): Job | null {
  const job = h.jobs.jobs.find((j) => j.id === id);
  if (!job) return null;
  if (job.problem_closed_at) return job;
  if (!canCloseProblem(job)) return null;
  const now = iso(h.now());
  h.jobs.jobs = h.jobs.jobs.map((j) => {
    if (j.problem_key !== job.problem_key || !isFailureState(j.state) || j.problem_closed_at) return j;
    const closed: Job = { ...j, problem_open: false, problem_closed_at: now, read_at: j.read_at ?? now, updated_at: now };
    emitDemoJob(h, closed);
    return closed;
  });
  closeDemoProblem(h, job.problem_key!);
  return h.jobs.jobs.find((j) => j.id === id)!;
}

export function retryDemoJob(h: Host, id: number): Job | null {
  const prev = h.jobs.jobs.find((j) => j.id === id);
  if (!prev || !prev.can_retry) return null;
  const nextId = h.jobs.jobs.reduce((max, j) => Math.max(max, j.id), 0) + 1;
  const now = iso(h.now());
  const created: Job = {
    ...prev,
    id: nextId,
    state: "queued",
    outcome_code: undefined,
    step: undefined,
    progress: null,
    wait: { code: "resource_busy", detail: "Queued for execution" },
    error: null,
    attempt: prev.attempt + 1,
    retry_of: prev.id,
    retried_by: [],
    read_at: null,
    problem_open: false,
    problem_closed_at: undefined,
    can_cancel: true,
    can_retry: false,
    items: prev.items.map((item) => ({
      ...item,
      state: "queued",
      step: undefined,
      wait: null,
      error: null,
      started_at: null,
      finished_at: null,
    })),
    created_at: now,
    started_at: null,
    updated_at: now,
    finished_at: null,
  };
  const updatedPrev: Job = {
    ...prev,
    retried_by: [...prev.retried_by, nextId],
    updated_at: now,
  };
  h.jobs.jobs = [created, ...h.jobs.jobs.map((j) => (j.id === id ? updatedPrev : j))];
  emitDemoJob(h, updatedPrev);
  emitDemoJob(h, created);
  return created;
}

function advanceDemoRunningJobs(h: Host): Job[] {
  const updated: Job[] = [];
  const now = iso(h.now());
  for (const job of h.jobs.jobs) {
    if (job.state !== "running" || !job.progress) continue;
    if (job.progress.kind === "bytes" && job.progress.total && job.progress.current < job.progress.total) {
      const next = Math.min(job.progress.total, job.progress.current + 120_000_000);
      job.progress = { ...job.progress, current: next };
      job.updated_at = now;
      updated.push({ ...job });
    } else if (job.progress.kind === "files" && job.progress.total === undefined) {
      job.progress = { ...job.progress, current: job.progress.current + 12 };
      job.updated_at = now;
      updated.push({ ...job });
    }
  }
  return updated;
}

/** Demo SSE stream for GET /api/jobs/stream. */
export function jobsSource(h: Host): JobsStreamSource {
  const handlers = new Map<string, (e: Event) => void>();
  const dispatch = (type: string, data: unknown) => handlers.get(type)?.(new MessageEvent(type, { data: JSON.stringify(data) }));
  h.jobs.listeners.add(dispatch);
  const first = setTimeout(() => dispatch("snapshot", listDemoJobs(h)), 0);
  const tick = setInterval(() => {
    for (const job of advanceDemoRunningJobs(h)) {
      dispatch("job", job);
    }
  }, 2000);
  return {
    addEventListener: (type, fn) => void handlers.set(type, fn),
    close: () => {
      clearTimeout(first);
      clearInterval(tick);
      h.jobs.listeners.delete(dispatch);
    },
    onerror: null,
  };
}

/** Demo SSE stream for GET /api/jobs/{id}/stream. */
export function jobSource(h: Host, id: number): JobsStreamSource {
  const handlers = new Map<string, (e: Event) => void>();
  const dispatch = (type: string, data: unknown) => handlers.get(type)?.(new MessageEvent(type, { data: JSON.stringify(data) }));
  const first = setTimeout(() => {
    const cur = getDemoJob(h, id);
    if (!cur) {
      dispatch("error", { code: "job_not_found", message: "Job not found." } satisfies Schema<"JobStreamError">);
      return;
    }
    dispatch("job", cur);
  }, 0);
  const tick = setInterval(() => {
    const cur = getDemoJob(h, id);
    if (!cur || (cur.state !== "running" && cur.state !== "queued")) {
      clearInterval(tick);
      return;
    }
    dispatch("job", { ...cur });
  }, 2000);
  return {
    addEventListener: (type, fn) => void handlers.set(type, fn),
    close: () => {
      clearTimeout(first);
      clearInterval(tick);
    },
    onerror: null,
  };
}
