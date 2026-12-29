/** Backups: the pure logic behind the Backups page and its forms. */
import type { Schema } from "./api/client.ts";
import type { Tone } from "./components/Pill.svelte";
import { bytes, dayKey, duration, hostParts } from "./format.ts";
import { keys } from "#lib/api/sync.ts";

export type Backup = Schema<"Backup">;
export type Run = Schema<"BackupRun">;
export type RunDetail = Schema<"BackupRunDetail">;
export type RunItem = Schema<"BackupRunItem">;
export type RunStep = Schema<"BackupRunStep">;
export type Preview = Schema<"BackupPreview">;
export type PreviewItem = Schema<"BackupPreviewItem">;
export type Destination = Schema<"Destination">;
export type DestinationCheck = Schema<"DestinationCheck">;
export type DestinationInput = Schema<"DestinationInput">;
export type DestinationIntent = NonNullable<Schema<"ResticInput">["intent"]>;
export type DestinationProbe = Schema<"DestinationProbe">;
export type DestinationProbeInput = Schema<"DestinationProbeInput">;
export type DestinationSummary = Schema<"DestinationSummary">;
export type DestinationServerSummary = Schema<"DestinationServerSummary">;
export type Coverage = Schema<"Coverage">;
export type Exclude = Schema<"Exclude">;
export type Keep = Schema<"Keep">;
export type SourceInput = Schema<"SourceInput">;
export type DestinationBrowse = Schema<"DestinationBrowse">;
export type BrowseServer = Schema<"BrowseServer">;
export type BrowseServerDetail = Schema<"BrowseServerDetail">;
export type BrowseStack = Schema<"BrowseStack">;
export type BrowseCustomPath = Schema<"BrowseCustomPath">;
export type BrowseStackDetail = Schema<"BrowseStackDetail">;
export type BrowseSnapshot = Schema<"BrowseSnapshot">;
export type BrowseSnapshotDetail = Schema<"BrowseSnapshotDetail">;
export type BrowseSnapshotFolder = Schema<"BrowseSnapshotFolder">;
export type BrowseServerSection = Schema<"BrowseServerSection">;
export type ServerSettingsRestore = Schema<"ServerSettingsRestore">;
export type RestorePlan = Schema<"RestorePlan">;
export type RestorePlanStack = Schema<"RestorePlanStack">;
export type RestorePlanFolder = Schema<"RestorePlanFolder">;
export type RestoreStartInput = Schema<"RestoreStartInput">;
export type RestoreStackRequest = Schema<"RestoreStackRequest">;
export type RestoreFolderOverride = Schema<"RestoreFolderOverride">;
export type RestoreOperation = Schema<"BackupRestoreOperation">;
export type RestoreStackItem = Schema<"BackupRestoreStackItem">;

export const FOLDER_KIND_LABEL: Record<string, string> = {
  state: "State",
  path_variable: "Path variable",
};

export const SERVER_SECTION_LABEL: Record<BrowseServerSection["kind"], string> = {
  backups: "Backups",
  notifications: "Notification Channels",
  host_settings: "Host Settings",
  arrays: "Arrays",
  ssh_keys: "SSH Deploy Keys",
};

export function shortRev(rev: string): string {
  const s = rev.trim();
  if (!s) return "–";
  return s.length > 7 ? s.slice(0, 7) : s;
}

export const backupKeys = keys.backups;

// ---- schedule ----

export type ScheduleMode = "daily" | "weekly" | "manual" | "custom";

/** A schedule as the picker shows it. cron is kept for a custom one. */
export interface Schedule {
  mode: ScheduleMode;
  /** HH:MM, 24-hour. */
  time: string;
  /** 0 is Sunday. */
  weekday: number;
  cron: string;
}

export const WEEKDAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"] as const;

const pad = (n: number) => String(n).padStart(2, "0");

/** Reads 5-field cron into the picker: `M H * * *` is daily, `M H * * D` weekly, empty by hand. */
export function parseSchedule(cron: string): Schedule {
  const base: Schedule = { mode: "manual", time: "04:00", weekday: 1, cron: cron.trim() };
  if (base.cron === "") return base;
  const m = /^(\d{1,2}) (\d{1,2}) \* \* (\*|[0-7])$/.exec(base.cron.replace(/\s+/g, " "));
  if (!m || Number(m[1]) > 59 || Number(m[2]) > 23) return { ...base, mode: "custom" };
  const time = `${pad(Number(m[2]))}:${pad(Number(m[1]))}`;
  if (m[3] === "*") return { ...base, mode: "daily", time };
  return { ...base, mode: "weekly", time, weekday: Number(m[3]) % 7 };
}

/** The cron a picker state stands for. */
export function toCron(s: Schedule): string {
  if (s.mode === "manual") return "";
  if (s.mode === "custom") return s.cron.trim();
  const [h, m] = s.time.split(":").map(Number);
  const at = `${m || 0} ${h || 0} * *`;
  return s.mode === "daily" ? `${at} *` : `${at} ${s.weekday}`;
}

const DESCRIPTORS: Record<string, string> = {
  "@hourly": "0 * * * *",
  "@daily": "0 0 * * *",
  "@midnight": "0 0 * * *",
  "@weekly": "0 0 * * 0",
  "@monthly": "0 0 1 * *",
};

/** The days a cron weekday field names (lists and ranges of 0-7), Sunday as 0; null if it isn't one. */
function weekdaySet(field: string): Set<number> | null {
  const days = new Set<number>();
  for (const part of field.split(",")) {
    const m = /^([0-7])(?:-([0-7]))?$/.exec(part);
    if (!m) return null;
    const from = Number(m[1]);
    const to = m[2] === undefined ? from : Number(m[2]);
    if (to < from) return null;
    for (let d = from; d <= to; d++) days.add(d % 7);
  }
  return days;
}

const num = (field: string, max: number) => (/^\d{1,2}$/.test(field) && Number(field) <= max ? Number(field) : null);

export type ScheduleInfo =
  | { kind: "manual" }
  | { kind: "daily"; time: string }
  | { kind: "weekly"; weekday: number; time: string }
  | { kind: "weekdays"; time: string }
  | { kind: "weekends"; time: string }
  | { kind: "days"; weekdays: number[]; time: string }
  | { kind: "hourly"; minute: number }
  | { kind: "every_hours"; hours: number }
  | { kind: "monthly"; day: number; time: string }
  | { kind: "raw"; cron: string };

/** Parses a cron string into structured schedule fields for display; unknown shapes return kind "raw". */
export function scheduleInfo(cron: string): ScheduleInfo {
  const raw = cron.trim();
  const expanded = DESCRIPTORS[raw.toLowerCase()] ?? raw;
  const s = parseSchedule(expanded);
  if (s.mode === "manual") return { kind: "manual" };
  if (s.mode === "daily") return { kind: "daily", time: s.time };
  if (s.mode === "weekly") return { kind: "weekly", weekday: s.weekday, time: s.time };

  const f = expanded.split(/\s+/);
  const [min = "", hour = "", dom = "", month, dow = ""] = f;
  if (f.length !== 5 || month !== "*") return { kind: "raw", cron: raw };
  const minute = num(min, 59);
  if (minute === null) return { kind: "raw", cron: raw };

  if (dom === "*" && dow === "*") {
    if (hour === "*" || hour === "*/1") return { kind: "hourly", minute };
    const every = /^\*\/(\d{1,2})$/.exec(hour);
    if (every && Number(every[1]) >= 2 && Number(every[1]) <= 23) return { kind: "every_hours", hours: Number(every[1]) };
    return { kind: "raw", cron: raw };
  }

  const h = num(hour, 23);
  if (h === null) return { kind: "raw", cron: raw };
  const time = `${pad(h)}:${pad(minute)}`;
  const day = num(dom, 31);
  if (day !== null && day >= 1 && dow === "*") return { kind: "monthly", day, time };
  if (dom !== "*") return { kind: "raw", cron: raw };
  const days = weekdaySet(dow);
  if (!days) return { kind: "raw", cron: raw };
  if (days.size === 7) return { kind: "daily", time };
  const sorted = [...days].sort((a, b) => ((a + 6) % 7) - ((b + 6) % 7));
  const key = sorted.join(",");
  if (key === "1,2,3,4,5") return { kind: "weekdays", time };
  if (key === "6,0") return { kind: "weekends", time };
  if (sorted.length === 1) return { kind: "weekly", weekday: sorted[0]!, time };
  return { kind: "days", weekdays: sorted, time };
}

// ---- restic keep ----

export type KeepPreset = "short" | "standard" | "long";

export const KEEP_PRESETS: Record<KeepPreset, { label: string; keep: Keep }> = {
  short: { label: "Short", keep: { daily: 7, weekly: 0, monthly: 0, yearly: 0 } },
  standard: { label: "Standard", keep: { daily: 7, weekly: 4, monthly: 6, yearly: 0 } },
  long: { label: "Long", keep: { daily: 7, weekly: 4, monthly: 6, yearly: 3 } },
};

/** The preset whose numbers these are, or "custom". */
export function presetOf(k: Keep): KeepPreset | "custom" {
  for (const name of Object.keys(KEEP_PRESETS) as KeepPreset[]) {
    const p = KEEP_PRESETS[name].keep;
    if (p.daily === k.daily && p.weekly === k.weekly && p.monthly === k.monthly && p.yearly === k.yearly) return name;
  }
  return "custom";
}

/** A keep rule as counts per period: "7 daily, 4 weekly". */
export function describeKeep(k: Keep): string {
  const parts = [
    k.daily ? `${k.daily} daily` : "",
    k.weekly ? `${k.weekly} weekly` : "",
    k.monthly ? `${k.monthly} monthly` : "",
    k.yearly ? `${k.yearly} yearly` : "",
  ].filter(Boolean);
  return parts.length ? parts.join(", ") : "Every snapshot";
}

/** A keep rule in one short line: "7d, 4w, 6m". */
export function describeKeepShort(k: Keep): string {
  const parts = [
    k.daily ? `${k.daily}d` : "",
    k.weekly ? `${k.weekly}w` : "",
    k.monthly ? `${k.monthly}m` : "",
    k.yearly ? `${k.yearly}y` : "",
  ].filter(Boolean);
  return parts.length ? parts.join(", ") : "Every snapshot";
}

// ---- state ----

export interface State {
  tone: Tone;
  label: string;
}

/** What a backup's row says first. */
export function backupState(b: Backup): State {
  if (b.running) return { tone: "running", label: "Running" };
  if (b.previewing) return { tone: "running", label: "Previewing" };
  if (!b.enabled) return { tone: "idle", label: "Disabled" };
  switch (b.last_run?.result) {
    case "failure":
      return { tone: "bad", label: "Failed" };
    case "partial":
      return { tone: "warn", label: "Partially completed" };
    case "cancelled":
      return { tone: "warn", label: "Canceled" };
  }
  if (b.overdue) return { tone: "warn", label: "Overdue" };
  if (b.last_run?.result === "success") return { tone: "ok", label: "OK" };
  if (!b.last_run) return { tone: "idle", label: "Never run" };
  return { tone: "idle", label: "Unknown" };
}

export const RUN_STATE: Record<Run["result"], State> = {
  running: { tone: "running", label: "Running" },
  success: { tone: "ok", label: "OK" },
  partial: { tone: "warn", label: "Partially completed" },
  failure: { tone: "bad", label: "Failed" },
  cancelled: { tone: "warn", label: "Canceled" },
  unknown: { tone: "idle", label: "Unknown" },
};

export const ITEM_STATE: Record<RunItem["result"], State> = {
  pending: { tone: "idle", label: "Waiting" },
  running: { tone: "running", label: "Copying" },
  success: { tone: "ok", label: "OK" },
  partial: { tone: "warn", label: "Partially completed" },
  failure: { tone: "bad", label: "Failed" },
  skipped: { tone: "idle", label: "Skipped" },
  cancelled: { tone: "warn", label: "Canceled" },
};

export const STEP_STATE: Record<RunStep["result"], State> = {
  pending: { tone: "idle", label: "Waiting" },
  running: { tone: "running", label: "Running" },
  success: { tone: "ok", label: "Completed" },
  partial: { tone: "warn", label: "Partially completed" },
  failure: { tone: "bad", label: "Failed" },
  skipped: { tone: "idle", label: "Skipped" },
  cancelled: { tone: "warn", label: "Canceled" },
};

export const CHECK_STATE: Record<DestinationCheck["result"], State> = {
  running: { tone: "running", label: "Checking" },
  success: { tone: "ok", label: "OK" },
  failure: { tone: "bad", label: "Failed" },
  cancelled: { tone: "warn", label: "Canceled" },
  unknown: { tone: "idle", label: "Unknown" },
};

export const RESTORE_STATE: Record<RestoreOperation["result"], State> = {
  running: { tone: "running", label: "Restoring" },
  success: { tone: "ok", label: "Completed" },
  partial: { tone: "warn", label: "Partially completed" },
  failure: { tone: "bad", label: "Failed" },
  cancelled: { tone: "warn", label: "Canceled" },
};

export const RESTORE_ITEM_STATE: Record<RestoreStackItem["result"], State> = {
  pending: { tone: "idle", label: "Waiting" },
  running: { tone: "running", label: "Restoring" },
  success: { tone: "ok", label: "Completed" },
  failure: { tone: "bad", label: "Failed" },
  cancelled: { tone: "warn", label: "Canceled" },
};

export const RESTORE_PHASE_LABEL: Record<RestoreStackItem["phase"], string> = {
  "": "–",
  preparing: "Preparing",
  restoring_data: "Restoring Data",
  installing: "Installing",
  starting: "Starting",
  running_hook: "Post-Restore Hook",
  done: "Done",
};

/** A run or a preview is in flight: the backup can be stopped, and nothing else started. */
export const busy = (b: Backup) => b.running || b.previewing;

/** A preview compares S3 destinations only. */
export const canPreview = (b: Backup) => b.destinations.some((d) => d.kind === "s3");

// ---- the strip of days ----

/** How a day went: its latest run. "run" is a run in flight, "none" a day without one. */
export type DayTone = "ok" | "warn" | "bad" | "run" | "none";

export interface DayMark {
  /** The host's day, YYYY-MM-DD. */
  key: string;
  tone: DayTone;
  /** The day's newest run, the one a click opens; null on a day without one. */
  run: Run | null;
  /** How many runs the day had; when more than one, label speaks for the latest. */
  runs: number;
  /** The day in words: "12 Nov: OK, 6 min 2 s, 212 MB", or "12 Nov: OK" when it had more runs. */
  label: string;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"] as const;

const RESULT_TONE: Record<Run["result"], DayTone> = {
  success: "ok",
  partial: "warn",
  failure: "bad",
  cancelled: "warn",
  unknown: "bad",
  running: "run",
};
const DAY_WORD: Record<DayTone, string> = { ok: "OK", warn: "Partially completed", bad: "Failed", run: "Running", none: "Did not run" };

/**
 * One mark per calendar day, oldest first and today last. A day takes its
 * latest run's result and opens that run, so a good run after a failed or
 * stopped one shows the day as good. Days are the host's, counted
 * on the calendar and not in 24-hour steps, so a clock change never drops or
 * doubles one.
 */
export function dayMarks(runs: Run[], now = new Date(), days = 14): DayMark[] {
  const byDay = new Map<string, Run[]>();
  for (const r of runs) {
    const k = dayKey(new Date(r.started_at));
    byDay.set(k, [...(byDay.get(k) ?? []), r]);
  }
  const out: DayMark[] = [];
  const today = hostParts(now);
  for (let i = days - 1; i >= 0; i--) {
    // A calendar date with no time of day: UTC fields carry it, whatever the zone.
    const d = new Date(Date.UTC(today.year, today.month - 1, today.day - i));
    const key = `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;
    const name = `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}`;
    const list = [...(byDay.get(key) ?? [])].sort((a, b) => a.started_at.localeCompare(b.started_at) || a.id - b.id);
    const newest = list.at(-1) ?? null;
    if (!newest) {
      out.push({ key, tone: "none", run: null, runs: 0, label: `${name}: ${DAY_WORD.none.toLowerCase()}` });
      continue;
    }
    const tone = RESULT_TONE[newest.result];
    // A stopped run marks the day like a partly failed one, and says what it was.
    let label = `${name}: ${newest.result === "cancelled" ? "Canceled" : DAY_WORD[tone]}`;
    if (list.length === 1 && newest.result !== "running") label += `, ${duration(newest.started_at, newest.finished_at)}, ${bytes(newest.bytes)}`;
    out.push({ key, tone, run: newest, runs: list.length, label });
  }
  return out;
}

export const TRIGGER: Record<Run["trigger"], string> = { cron: "Scheduled", manual: "Manual", imported: "Imported" };

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/** What a backup covers, in a few words. */
export function covers(sources: { kind: SourceInput["kind"] }[]): string {
  const stack = sources.filter((s) => s.kind === "stack").length;
  const path = sources.filter((s) => s.kind === "path").length;
  const parts = [
    sources.some((s) => s.kind === "server") ? "Server Settings" : "",
    stack ? plural(stack, "stack") : "",
    path ? (path === 1 ? "1 other directory" : `${path} other directories`) : "",
  ].filter(Boolean);
  return parts.join(", ") || "Nothing yet";
}

/** Where a destination is, as one address: endpoint/bucket/prefix or the repository. */
export function destinationWhere(d: Destination): string {
  if (d.s3) return [d.s3.endpoint.replace(/^https?:\/\//, "").replace(/\/+$/, ""), d.s3.bucket, d.s3.prefix].filter(Boolean).join("/");
  if (d.restic) return d.restic.repository;
  return "–";
}

export const KIND_LABEL: Record<Destination["kind"], string> = { s3: "S3 storage", restic: "restic repository" };

/** How far a copy has come, 0 to 100; null while the tool is still counting. */
export function percent(done: number, total: number): number | null {
  if (total <= 0) return null;
  return Math.min(100, Math.round((done / total) * 100));
}

/** A run's or a preview's items under the destination they belong to. */
export function byDestination<T extends { kind: RunItem["kind"]; destination: string }>(items: T[]): { name: string; destination: T | null; folders: T[] }[] {
  const groups: { name: string; destination: T | null; folders: T[] }[] = [];
  for (const it of items) {
    let g = groups.find((x) => x.name === it.destination);
    if (!g) groups.push((g = { name: it.destination, destination: null, folders: [] }));
    if (it.kind === "destination") g.destination = it;
    else g.folders.push(it);
  }
  return groups;
}

// ---- the backup form's draft ----

export interface SourceDraft {
  kind: SourceInput["kind"];
  stack: string;
  skipFolders: string[];
  path: string;
  /** Folder at an S3 destination (custom paths only). "" keeps the path the folder has on the host; "/" is the top. */
  remote: string;
  /** Compare by size only (S3 destinations). */
  sizeOnly: boolean;
  excludes: Exclude[];
}

/** The stacks a backup can include. */
export function selectableStacks(stacks: Coverage["stacks"]): string[] {
  return stacks.map((s) => s.stack);
}

/** Whether every one of these stacks is ticked; false for none to tick. */
export function allTicked(sources: SourceDraft[], stacks: string[]): boolean {
  const ticked = new Set(sources.filter((s) => s.kind === "stack").map((s) => s.stack));
  return stacks.length > 0 && stacks.every((st) => ticked.has(st));
}

/**
 * Ticks or unticks stacks. Sources that stay keep their object, and so their settings (skipped folders,
 * excludes, sizeOnly) and place in the list. An unticked stack's settings are parked, and come back when ticked again.
 */
export function tickStacks(sources: SourceDraft[], stacks: string[], on: boolean, parked: Map<string, SourceDraft>): SourceDraft[] {
  const wanted = new Set(stacks);
  if (!on) {
    return sources.filter((s) => {
      if (s.kind !== "stack" || !wanted.has(s.stack)) return true;
      parked.set(s.stack, s);
      return false;
    });
  }
  const have = new Set(sources.filter((s) => s.kind === "stack").map((s) => s.stack));
  const added = stacks
    .filter((st) => !have.has(st))
    .map((st) => parked.get(st) ?? newSource("stack", { stack: st }));
  return [...sources, ...added];
}

export interface BackupDraft {
  name: string;
  enabled: boolean;
  schedule: Schedule;
  bwlimit: string;
  transfers: number;
  healthcheck: string;
  sources: SourceDraft[];
  destinations: number[];
}

export const newSource = (kind: SourceInput["kind"], over: Partial<SourceDraft> = {}): SourceDraft => ({
  kind,
  stack: "",
  skipFolders: [],
  path: "",
  remote: "",
  sizeOnly: false,
  excludes: [],
  ...over,
});

/** The editable copy of a backup, or a blank one. */
export function draftOf(b: Backup | null): BackupDraft {
  if (!b) {
    return {
      name: "",
      enabled: true,
      schedule: { mode: "daily", time: "04:00", weekday: 1, cron: "" },
      bwlimit: "",
      transfers: 0,
      healthcheck: "",
      sources: [],
      destinations: [],
    };
  }
  return {
    name: b.name,
    enabled: b.enabled,
    schedule: parseSchedule(b.schedule),
    bwlimit: b.bwlimit,
    transfers: b.transfers,
    healthcheck: b.healthcheck_url,
    sources: b.sources.map((s) => ({
      kind: s.kind,
      stack: s.stack,
      skipFolders: [...s.skip_folders],
      path: s.path,
      remote: s.remote_path === null ? "" : s.remote_path || "/",
      sizeOnly: s.size_only,
      excludes: s.excludes.map((e) => ({ ...e })),
    })),
    destinations: b.destinations.map((d) => d.id),
  };
}

/** The request body a draft stands for. Blank skip patterns and blank folders are dropped. */
export function inputOf(d: BackupDraft): Schema<"BackupInput"> {
  return {
    name: d.name.trim(),
    enabled: d.enabled,
    schedule: toCron(d.schedule),
    bwlimit: d.bwlimit.trim(),
    transfers: Number(d.transfers) || 0,
    healthcheck_url: d.healthcheck.trim(),
    destination_ids: d.destinations,
    sources: d.sources
      .filter((s) => s.kind !== "path" || s.path.trim() !== "")
      .map((s) => {
        if (s.kind === "server") return { kind: "server", excludes: [], size_only: false };
        const excludes = s.excludes
          .map((e) => ({ pattern: e.pattern.trim(), reason: e.reason.trim() }))
          .filter((e) => e.pattern !== "");
        const out: SourceInput = { kind: s.kind, excludes, size_only: s.sizeOnly };
        if (s.kind === "stack") {
          out.stack = s.stack;
          if (s.skipFolders.length > 0) out.skip_folders = [...s.skipFolders];
        }
        if (s.kind === "path") {
          out.path = s.path.trim();
          if (s.remote.trim()) out.remote_path = s.remote.trim().replace(/^\/+|\/+$/g, "");
        }
        return out;
      }),
  };
}

/** Why a draft cannot be saved yet; "" when it can. */
export function draftProblem(d: BackupDraft): string {
  if (!d.name.trim()) return "Name is required.";
  if (d.schedule.mode === "custom" && d.schedule.cron.trim().split(/\s+/).length !== 5)
    return "A cron schedule has five parts, like 0 4 * * *.";
  const paths = d.sources.filter((s) => s.kind === "path" && s.path.trim());
  if (paths.some((s) => !s.path.trim().startsWith("/"))) return "Directory paths must start with /.";
  return "";
}

/** Running stacks that no backup includes and that are not ignored; none when the warning is off. */
export function uncovered(c: Coverage | undefined): { stack: string; folders: number }[] {
  if (c && !c.warn) return [];
  return (c?.stacks ?? [])
    .filter((s) => s.running && !s.ignored && s.covered_by.length === 0)
    .map((s) => ({ stack: s.stack, folders: s.folders.length }));
}

/** Stacks the operator chose to permanently ignore. */
export function ignoredStacks(c: Coverage | undefined): { stack: string }[] {
  return (c?.stacks ?? []).filter((s) => s.ignored).map((s) => ({ stack: s.stack }));
}

// ---- the destination form's draft ----

export interface DestinationDraft {
  name: string;
  kind: Destination["kind"];
  intent: DestinationIntent;
  endpoint: string;
  region: string;
  bucket: string;
  prefix: string;
  accessKeyId: string;
  secretAccessKey: string;
  /** The restic backend; the address field is read in its terms. */
  repoType: RepoType;
  /** The repository without its backend prefix or an implied https://; for B2 the bucket and folder. */
  address: string;
  /** B2 only: the bucket's S3 endpoint host, or its region alone. */
  b2Endpoint: string;
  password: string;
  /** null leaves the stored credentials as they are. A typed backend's rows carry its CREDENTIAL_NAMES. */
  env: { name: string; value: string }[] | null;
  deleteRemoved: boolean;
  keep: Keep;
}

// ---- a restic repository as a backend and an address ----

/**
 * The restic backends the form offers. Each has named credential fields; the
 * operator never types an environment variable's name. "other" is only a
 * stored repository none of them fits (one added through the API): it is
 * shown as written and keeps its stored credentials.
 */
export type RepoType = "s3" | "b2" | "rest" | "local" | "other";
export const REPO_TYPES: RepoType[] = ["s3", "b2", "rest", "local"];

/** The environment variables restic reads for each backend, in the order the form shows them. */
export const CREDENTIAL_NAMES: Record<RepoType, string[]> = {
  s3: ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"],
  // B2 goes through its S3-compatible API, as restic recommends for B2.
  b2: ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"],
  rest: ["RESTIC_REST_USERNAME", "RESTIC_REST_PASSWORD"],
  local: [],
  other: [],
};

/** Backends whose credentials must all be given; a REST server may run without them. */
const CREDENTIALS_REQUIRED: Record<RepoType, boolean> = { s3: true, b2: true, rest: false, local: false, other: false };

const SCHEME = /^https?:\/\//;

/** The form's view of a restic repository: a backend, an address and, for B2, the endpoint. */
export interface RepoParts {
  repoType: RepoType;
  address: string;
  b2Endpoint: string;
}

const B2_HOST = /^s3\.([a-z0-9-]+)\.backblazeb2\.com$/;

/** A B2 endpoint host from what was typed: the host, a URL, or the region alone (eu-central-003). */
export function b2Host(endpoint: string): string {
  const e = endpoint.trim().replace(SCHEME, "").replace(/\/+$/, "");
  if (!e) return "";
  return e.includes(".") ? e : `s3.${e}.backblazeb2.com`;
}

/** The restic repository string for a backend and an address: https:// and the backend prefix are implied. */
export function repositoryOf(p: RepoParts): string {
  let a = p.address.trim();
  if (!a) return "";
  switch (p.repoType) {
    case "s3":
    case "rest": {
      if (a.startsWith(`${p.repoType}:`)) a = a.slice(p.repoType.length + 1);
      return `${p.repoType}:${SCHEME.test(a) ? a : `https://${a}`}`;
    }
    case "b2": {
      const host = b2Host(p.b2Endpoint);
      return host ? `s3:https://${host}/${a.replace(/^\/+/, "")}` : "";
    }
    default:
      return a;
  }
}

/** Splits a stored repository string back into the form's backend and address. */
export function splitRepository(repo: string): RepoParts {
  const r = repo.trim();
  if (r.startsWith("s3:") || r.startsWith("rest:")) {
    const type = r.startsWith("s3:") ? "s3" : "rest";
    const rest = r.slice(type.length + 1);
    const address = rest.startsWith("https://") ? rest.slice(8) : rest;
    const slash = address.indexOf("/");
    if (type === "s3" && slash > 0 && rest.startsWith("https://") && B2_HOST.test(address.slice(0, slash))) {
      return { repoType: "b2", address: address.slice(slash + 1), b2Endpoint: address.slice(0, slash) };
    }
    return { repoType: type, address, b2Endpoint: "" };
  }
  if (r.startsWith("/")) return { repoType: "local", address: r, b2Endpoint: "" };
  // restic's native b2: backend among them: shown as written, not as Backblaze B2.
  return { repoType: "other", address: r, b2Endpoint: "" };
}

/** The credential rows for a backend, keeping the values already typed under the same names. */
export function credentialRows(type: RepoType, current: { name: string; value: string }[]): { name: string; value: string }[] {
  return CREDENTIAL_NAMES[type].map((name) => ({ name, value: current.find((e) => e.name.trim() === name)?.value ?? "" }));
}

/** The backend a repository and its credentials fit: a typed one only when every credential is one of its names. */
export function repoTypeFor(repo: string, envNames: string[]): RepoParts {
  const split = splitRepository(repo);
  const names = CREDENTIAL_NAMES[split.repoType];
  if (split.repoType !== "other" && envNames.every((n) => names.includes(n))) return split;
  return { repoType: "other", address: repo.trim(), b2Endpoint: "" };
}

/**
 * Moves a draft to another backend. The address is carried over in the new
 * backend's terms where it can be; stored credentials (env null) are replaced,
 * since they belong to the old backend.
 */
export function switchRepoType(d: DestinationDraft, type: RepoType): void {
  if (type === d.repoType) return;
  const full = draftRepository(d);
  if (type === "other") d.address = full;
  else {
    const split = splitRepository(full);
    if (split.repoType === type) Object.assign(d, split);
    else if (type === "s3" && d.repoType === "b2") d.address = full.replace(/^s3:https:\/\//, "");
    else if (type === "b2" && d.repoType === "s3") {
      // An S3 address typed before picking B2: host first, then bucket and folder.
      const slash = d.address.indexOf("/");
      if (slash > 0) Object.assign(d, { b2Endpoint: d.address.slice(0, slash).replace(SCHEME, ""), address: d.address.slice(slash + 1) });
    }
  }
  d.env = credentialRows(type, d.env ?? []);
  d.repoType = type;
}

/** The draft's restic repository string. */
export const draftRepository = (d: RepoParts) => repositoryOf(d);

export function destinationDraft(d: Destination | null, initialIntent: DestinationIntent = "new"): DestinationDraft {
  const repo = d?.restic ? repoTypeFor(d.restic.repository, d.restic.env_names) : { repoType: "s3" as RepoType, address: "", b2Endpoint: "" };
  return {
    name: d?.name ?? "",
    kind: d?.kind ?? "restic",
    intent: initialIntent,
    endpoint: d?.s3?.endpoint ?? "",
    region: d?.s3?.region ?? "",
    bucket: d?.s3?.bucket ?? "",
    prefix: d?.s3?.prefix ?? "",
    accessKeyId: d?.s3?.access_key_id ?? "",
    secretAccessKey: "",
    ...repo,
    password: "",
    env: d ? null : credentialRows(repo.repoType, []),
    deleteRemoved: d?.delete_removed ?? false,
    keep: d ? { ...d.keep } : { ...KEEP_PRESETS.standard.keep },
  };
}

function resticEnvMap(env: { name: string; value: string }[] | null): Record<string, string> | undefined {
  if (!env) return undefined;
  return Object.fromEntries(env.filter((e) => e.name.trim()).map((e) => [e.name.trim(), e.value]));
}

/** The request body a destination draft stands for. Secrets left blank on an edit are left out, so the stored ones stay. */
export function destinationInput(d: DestinationDraft, creating = true): DestinationInput {
  const out: DestinationInput = { name: d.name.trim(), kind: d.kind };
  if (d.kind === "s3") {
    out.delete_removed = d.deleteRemoved;
    out.s3 = {
      endpoint: d.endpoint.trim(),
      region: d.region.trim(),
      bucket: d.bucket.trim(),
      prefix: d.prefix.trim(),
      access_key_id: d.accessKeyId.trim(),
      ...(d.secretAccessKey ? { secret_access_key: d.secretAccessKey } : {}),
    };
  } else {
    out.keep = {
      daily: Number(d.keep.daily) || 0,
      weekly: Number(d.keep.weekly) || 0,
      monthly: Number(d.keep.monthly) || 0,
      yearly: Number(d.keep.yearly) || 0,
    };
    out.restic = { repository: draftRepository(d) };
    if (creating) {
      out.restic.intent = d.intent;
      if (d.password) out.restic.password = d.password;
    }
    const env = resticEnvMap(d.env);
    if (env) out.restic.env = env;
  }
  return out;
}

/** The request body to probe a restic destination before saving it. */
export function destinationProbeInput(d: DestinationDraft): DestinationProbeInput {
  const env = resticEnvMap(d.env);
  return {
    kind: "restic",
    restic: {
      intent: d.intent,
      repository: draftRepository(d),
      ...(d.intent === "existing" && d.password ? { password: d.password } : {}),
      ...(env ? { env } : {}),
    },
  };
}

/** A key for the fields a restic probe inspects; changes invalidate an earlier probe. */
export function probeKey(d: DestinationDraft): string {
  return JSON.stringify([d.intent, draftRepository(d), d.password, (d.env ?? []).map((e) => [e.name.trim(), e.value])]);
}

/** Parses a recovery kit text file into repository, password and backend credentials. */
export function parseRecoveryKit(text: string): { repository: string; password: string; env: { name: string; value: string }[] } {
  let repository = "";
  let password = "";
  const env: { name: string; value: string }[] = [];
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    const k = line.slice(0, eq).trim();
    const v = line.slice(eq + 1);
    if (k === "RESTIC_REPOSITORY") repository = v;
    else if (k === "RESTIC_PASSWORD") password = v;
    else env.push({ name: k, value: v });
  }
  return { repository, password, env };
}

/** Why the draft's credentials cannot be sent; "" when they can or stay as stored. */
function credentialProblem(d: DestinationDraft, creating: boolean): string {
  if (d.env === null) return "";
  if (CREDENTIALS_REQUIRED[d.repoType] && d.env.some((e) => !e.value)) {
    return "Both storage credentials are required.";
  }
  return "";
}

/** Why an existing restic repository cannot be probed yet; "" when it can. */
export function destinationProbeProblem(d: DestinationDraft): string {
  if (!draftRepository(d)) return "Repository is required.";
  const cred = credentialProblem(d, true);
  if (cred) return cred;
  if (d.intent === "existing" && !d.password) return "Repository password is required.";
  return "";
}

/** The characters a chosen repository password may use: a shell reads them as they are, so the recovery kit can be sourced. */
const NEW_PASSWORD_RE = /^[A-Za-z0-9._+=@%:,/-]+$/;

/** Why a password chosen for a new repository or a new key is refused, as the server checks it; "" when it is fine or empty. */
export function newPasswordProblem(pw: string): string {
  if (!pw) return "";
  if (pw.length < 12 || pw.length > 128) return "A password has 12 to 128 characters.";
  if (!NEW_PASSWORD_RE.test(pw)) return "A password uses letters, digits and - _ . + = @ % : , / only.";
  return "";
}

/** Why a destination draft cannot be saved yet; "" when it can. creating is false on an edit. */
export function destinationProblem(d: DestinationDraft, creating: boolean): string {
  if (!d.name.trim()) return "Name is required.";
  if (d.kind === "s3") {
    if (!d.endpoint.trim() || !d.bucket.trim() || !d.accessKeyId.trim()) return "Endpoint, bucket and access key id are required.";
    if (creating && !d.secretAccessKey) return "Secret access key is required.";
  } else {
    if (!draftRepository(d)) return "Repository is required.";
    const cred = credentialProblem(d, creating);
    if (cred) return cred;
    if (creating && d.intent === "existing" && !d.password) return "Repository password is required.";
    if (creating && d.intent === "new") {
      const pw = newPasswordProblem(d.password);
      if (pw) return pw;
    }
  }
  return "";
}

// ---- the backup settings ----

/** The time limits the settings offer, in hours; 0 is no limit. */
export const TIME_LIMITS = [24, 72, 168, 720, 0];

/** A time limit in words: "3 days", "No limit". */
export function timeLimitLabel(hours: number): string {
  if (hours === 0) return "No limit";
  if (hours % 24 === 0) return hours === 24 ? "1 day" : `${hours / 24} days`;
  return hours === 1 ? "1 hour" : `${hours} hours`;
}
