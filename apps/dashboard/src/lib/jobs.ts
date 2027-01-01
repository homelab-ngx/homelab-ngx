/**
 * Jobs view helpers: state classification, progress formatting, host component
 * and version status extraction, URL builders, and live cache updates.
 * Visible labels live in JobLabels.svelte so src/lib emits only structured codes.
 */
import type { InfiniteData } from "@tanstack/svelte-query";
import { api, call, type Schema } from "./api/client.ts";
import { keys } from "./api/queries.ts";
import type { Tone } from "./components/Pill.svelte";
import { bytes } from "./format.ts";
import { logId, stackLogId } from "./stacks.ts";

export type Job = Schema<"Job">;
export type JobItem = Schema<"JobItem">;
export type JobCounts = Schema<"JobCounts">;
export type JobListResponse = Schema<"JobListResponse">;
export type JobProgress = Schema<"JobProgress">;
export type JobWait = Schema<"JobWait">;
export type JobState = Job["state"];
export type JobSeverity = NonNullable<Job["severity"]>;
export type JobItemState = JobItem["state"];
export type JobFilter = "all" | "active" | "failed";
export type HostComponent = "os_image" | "live_extension" | "both";
export type VersionStatusCode = "active" | "staged" | "pending_reboot" | "pending_restart" | "restarting" | "fallback" | "failed" | "unknown";

export const JOBS_PAGE = 50;
export const jobKeys = keys.jobs;

export function fetchJobs(filter: JobFilter = "all", before?: number, limit = JOBS_PAGE): Promise<JobListResponse> {
  return call<JobListResponse>(api.GET("/jobs", { params: { query: { filter, before, limit } } }));
}

export function fetchJob(id: number): Promise<Job> {
  return call<Job>(api.GET("/jobs/{id}", { params: { path: { id } } }));
}

export function cancelJob(id: number): Promise<Job> {
  return call<Job>(api.POST("/jobs/{id}/cancel", { params: { path: { id } } }));
}

export function retryJob(id: number): Promise<Job> {
  return call<Job>(api.POST("/jobs/{id}/retry", { params: { path: { id } } }));
}

export function markJobRead(id: number): Promise<Job> {
  return call<Job>(api.POST("/jobs/{id}/read", { params: { path: { id } } }));
}

export function closeJobProblem(id: number): Promise<Job> {
  return call<Job>(api.POST("/jobs/{id}/close-problem", { params: { path: { id } } }));
}

/** A failed attempt whose problem is still open can close it. */
export function canCloseProblem(job: Pick<Job, "state" | "problem_open">): boolean {
  return Boolean(job.problem_open) && isFailureState(job.state);
}

export function jobSeverity(job: Pick<Job, "state" | "severity">): JobSeverity {
  if (job.severity === "info" || job.severity === "warning" || job.severity === "error" || job.severity === "critical") {
    return job.severity;
  }
  switch (job.state) {
    case "failed":
    case "rolled_back":
      return "error";
    case "partially_completed":
    case "interrupted":
    case "unknown":
      return "warning";
    default:
      return "info";
  }
}

export function severityTone(sev: JobSeverity): Tone {
  switch (sev) {
    case "critical":
    case "error":
      return "bad";
    case "warning":
      return "warn";
    case "info":
      return "info";
  }
}

export function parseJobFilter(raw: string | null): JobFilter {
  if (raw === "active" || raw === "failed") return raw;
  return "all";
}

export function parseJobId(raw: string | null): number | null {
  if (!raw) return null;
  const n = Number(raw);
  return Number.isInteger(n) && n > 0 ? n : null;
}

export function isActiveState(state: JobState): boolean {
  return state === "queued" || state === "running";
}

export function isFailureState(state: JobState): boolean {
  return state === "failed" || state === "partially_completed" || state === "rolled_back" || state === "interrupted" || state === "unknown";
}

export function isUnreadFailure(job: Job): boolean {
  return isFailureState(job.state) && !job.read_at;
}

export function matchesFilter(job: Job, filter: JobFilter): boolean {
  if (filter === "active") return isActiveState(job.state);
  if (filter === "failed") return isFailureState(job.state);
  return true;
}

export function jobTone(state: JobState): Tone {
  switch (state) {
    case "running":
      return "running";
    case "completed":
      return "ok";
    case "failed":
    case "rolled_back":
      return "bad";
    case "partially_completed":
    case "interrupted":
    case "unknown":
      return "warn";
    case "queued":
    case "canceled":
      return "idle";
  }
}

export function itemTone(state: JobItemState): Tone {
  switch (state) {
    case "running":
      return "running";
    case "completed":
      return "ok";
    case "failed":
      return "bad";
    case "interrupted":
    case "unknown":
      return "warn";
    case "queued":
    case "canceled":
    case "skipped":
      return "idle";
  }
}

export function isCoreJob(job: Job): boolean {
  return job.feature === "updates" || job.feature === "system" || job.feature === "audit";
}

/** Identifies the affected host component for update jobs so OS Image and Live Extension stay explicit. */
export function hostComponent(job: Job): HostComponent | null {
  const action = job.action.toLowerCase();
  const kind = job.target.kind.toLowerCase();
  const id = (job.target.id ?? "").toLowerCase();
  const isImage =
    action.includes("image") ||
    kind === "os_image" ||
    kind === "image" ||
    id === "os_image" ||
    id === "image";
  const isExtension =
    action.includes("extension") ||
    action.includes("core") ||
    kind === "live_extension" ||
    kind === "extension" ||
    kind === "core" ||
    id === "live_extension" ||
    id === "extension" ||
    id === "core";
  if (isImage && isExtension) return "both";
  if (isImage) return "os_image";
  if (isExtension) return "live_extension";
  if (job.feature === "updates" && (action.includes("host") || action.includes("release") || action.includes("install") || action.includes("build") || action.includes("all"))) return "both";
  return null;
}

const VERSION_STATUSES = new Set<VersionStatusCode>([
  "active",
  "staged",
  "pending_reboot",
  "pending_restart",
  "restarting",
  "fallback",
  "failed",
  "unknown",
]);

/** Extracts a separate host version status when reported by a host update job's outcome_code. */
export function versionStatusCode(job: Job): VersionStatusCode | null {
  if (job.feature !== "updates" && !hostComponent(job)) return null;
  const code = (job.outcome_code ?? "").toLowerCase() as VersionStatusCode;
  return VERSION_STATUSES.has(code) ? code : null;
}

/** Returns an integer percentage only when total is present and greater than zero. */
export function progressPercent(p: JobProgress | null | undefined): number | null {
  if (!p || p.total === undefined || p.total === null || p.total <= 0) return null;
  return Math.min(100, Math.max(0, Math.round((p.current / p.total) * 100)));
}

export interface FormattedProgress {
  kind: JobProgress["kind"];
  currentText: string;
  totalText: string | null;
  percent: number | null;
}

export function formatProgress(p: JobProgress): FormattedProgress {
  const percent = progressPercent(p);
  if (p.kind === "bytes") {
    return {
      kind: p.kind,
      currentText: bytes(p.current),
      totalText: percent !== null ? bytes(p.total) : null,
      percent,
    };
  }
  return {
    kind: p.kind,
    currentText: String(p.current),
    totalText: percent !== null ? String(p.total) : null,
    percent,
  };
}

export function featureHref(job: Job): string | null {
  const path = job.links.feature_path?.trim();
  return path && path.startsWith("/") ? path : null;
}

export function logHref(job: Job): string | null {
  const path = job.links.log_path?.trim();
  if (path && path.startsWith("/")) return path;
  const unit = job.links.log_unit?.trim();
  if (!unit) return null;
  const id = logId(unit);
  // An old container ID can also be the name of another stack's service.
  const stack = job.target.kind === "stack" && job.target.id;
  const source = stack && id === `homelab-stack-${stack}` ? stackLogId(stack) : id;
  return `/settings/logs?unit=${encodeURIComponent(source)}`;
}

function isStackItem(job: Job, item: JobItem): boolean {
  if (!item.key?.trim()) return false;
  if (item.feature_record_kind === "stack" || item.feature_record_kind === "stack_update" || item.feature_record_kind === "backup_restore_stack") {
    return true;
  }
  return job.feature === "stacks" || job.action === "system.boot_stacks" || job.action === "restore.stacks";
}

export function itemFeatureHref(job: Job, item: JobItem): string | null {
  if (!isStackItem(job, item)) return null;
  return `/stacks/${encodeURIComponent(item.key)}`;
}

export function itemLogHref(job: Job, item: JobItem): string | null {
  if (!isStackItem(job, item)) return null;
  return `/settings/logs?unit=${encodeURIComponent(stackLogId(item.key))}`;
}

export function jobHref(id: number, filter?: JobFilter): string {
  const params = new URLSearchParams();
  if (filter && filter !== "all") params.set("filter", filter);
  params.set("job", String(id));
  return `/jobs?${params.toString()}`;
}

export function badgeTotal(counts: JobCounts | undefined): number {
  if (!counts) return 0;
  return counts.running + counts.queued + counts.unread_failed;
}

export function itemSummary(items: JobItem[]): { total: number; completed: number; skipped: number; failed: number; active: number } {
  let completed = 0;
  let skipped = 0;
  let failed = 0;
  let active = 0;
  for (const item of items) {
    if (item.state === "completed") completed++;
    else if (item.state === "skipped") skipped++;
    else if (item.state === "failed" || item.state === "interrupted" || item.state === "unknown") failed++;
    else if (item.state === "running" || item.state === "queued") active++;
  }
  return { total: items.length, completed, skipped, failed, active };
}

function deltaCounts(counts: JobCounts, prev: Job | undefined, next: Job): JobCounts {
  let running = counts.running;
  let queued = counts.queued;
  let unread_failed = counts.unread_failed;
  if (prev) {
    if (prev.state === "running") running--;
    if (prev.state === "queued") queued--;
    if (isUnreadFailure(prev)) unread_failed--;
  }
  if (next.state === "running") running++;
  if (next.state === "queued") queued++;
  if (isUnreadFailure(next)) unread_failed++;
  return {
    running: Math.max(0, running),
    queued: Math.max(0, queued),
    unread_failed: Math.max(0, unread_failed),
  };
}

/** Upserts a live job event into the cached top-bar snapshot, keeping newest-first order and counts in sync. */
export function applyJobToSnapshot(snap: JobListResponse | undefined, job: Job): JobListResponse | undefined {
  if (!snap) return snap;
  const existing = snap.jobs.find((j) => j.id === job.id);
  const nextJobs = existing
    ? snap.jobs.map((j) => (j.id === job.id ? job : j))
    : [job, ...snap.jobs].sort((a, b) => b.id - a.id);
  return {
    ...snap,
    jobs: nextJobs,
    counts: deltaCounts(snap.counts, existing, job),
  };
}

/** Upserts or removes a live job event across infinite-query pages for a given filter. */
export function applyJobToPages(
  old: InfiniteData<JobListResponse, number | undefined> | undefined,
  job: Job,
  filter: JobFilter,
): InfiniteData<JobListResponse, number | undefined> | undefined {
  if (!old || old.pages.length === 0) return old;
  let prev: Job | undefined;
  for (const page of old.pages) {
    const found = page.jobs.find((j) => j.id === job.id);
    if (found) {
      prev = found;
      break;
    }
  }
  const matches = matchesFilter(job, filter);
  let replaced = false;
  const pages = old.pages.map((page, idx) => {
    const updatedCounts = idx === 0 ? deltaCounts(page.counts, prev, job) : page.counts;
    if (!matches) {
      return { ...page, counts: updatedCounts, jobs: page.jobs.filter((j) => j.id !== job.id) };
    }
    const jobs = page.jobs.map((existing) => {
      if (existing.id === job.id) {
        replaced = true;
        return job;
      }
      return existing;
    });
    return { ...page, counts: updatedCounts, jobs };
  });
  if (matches && !replaced) {
    pages[0] = {
      ...pages[0]!,
      jobs: [job, ...pages[0]!.jobs].sort((a, b) => b.id - a.id),
    };
  }
  return { ...old, pages };
}
