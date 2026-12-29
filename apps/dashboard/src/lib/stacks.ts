/**
 * What the stacks pages derive from a stack and its services. A stack's
 * source is the daemon's to read: it sends its parts with it.
 */
import { DEMO, demoIcon, type ServiceInfo, type Stack, type StackManifest, type Schema } from "./api/client";
import type { Tone } from "./components/Pill.svelte";
import { uptimeDuration } from "./format.ts";

export type Health = Stack["health"];
export type StackState = Health["state"];

export function servicesOf(all: ServiceInfo[] | undefined, stack: string): ServiceInfo[] {
  return (all ?? []).filter((s) => s.stack === stack).sort((a, b) => a.name.localeCompare(b.name));
}

/** The https links of a stack's approved (non-declined) routes. */
export function routeLinks(rev: Pick<Schema<"StackRevision">, "grants"> | undefined, declined?: readonly string[]): string[] {
  const skip = declined?.length ? new Set(declined) : null;
  return (rev?.grants ?? []).filter((g) => g.kind === "route" && !skip?.has(g.key)).map((g) => `https://${g.subject}`);
}

type StackStep = NonNullable<Schema<"StackOperation">["step"]>;

/** The word for each step the daemon reports. A step it adds has no word here, and the build fails. */
export const stepWord: Record<StackStep, string> = {
  fetch: "Fetch",
  build: "Build",
  switch: "Switch",
  start: "Start",
  health: "Health Check",
};

type OperationKind = Schema<"StackOperation">["kind"];

/** The word for an operation's busy pill. */
export const operationWord: Record<OperationKind, string> = {
  start: "Starting",
  stop: "Stopping",
  restart: "Restarting",
  update: "Updating",
  rollback: "Rolling Back",
  restore: "Restoring",
  previous_copy: "Previous Copy",
  reset_app_data: "Resetting App Data",
};

/**
 * An operation's steps in words, and which one it is on: the index of the
 * step running or failed, or their count once it has ended well.
 */
export function operationSteps(op: Schema<"StackOperation">): { steps: string[]; current: number } {
  const ids = op.steps ?? [];
  const done = !!op.finished_at && !op.error;
  return { steps: ids.map((id) => stepWord[id]), current: done ? ids.length : Math.max(0, op.step ? ids.indexOf(op.step) : 0) };
}

/** A service's name without its stack prefix: players-plex → plex. */
export function shortName(stack: string, unit: string): string {
  const n = unit.replace(/\.service$/, "");
  return n.startsWith(stack + "-") ? n.slice(stack.length + 1) : n;
}

/** The log viewer's id for a service unit: players-plex.service → players-plex. */
export const logId = (unit: string) => unit.replace(/\.service$/, "");

/** The log viewer's id for a stack's own log: its container, and what the daemon did with it. */
export const stackLogId = (stack: string) => `${stack}.stack`;

/** What the log viewer lists for a stack: its own log first, then its services. */
export function logUnits(stack: string, services: ServiceInfo[]): { id: string; label: string }[] {
  return [{ id: stackLogId(stack), label: "Stack" }, ...services.map((u) => ({ id: logId(u.name), label: shortName(stack, u.name) }))];
}

/** What people see a stack called: its label, else its name. */
export const stackTitle = (s: Pick<Stack, "name" | "label">) => s.label || s.name;

/** The stack's slug when it differs from its label (case-insensitive). */
export function stackSlug(s: Pick<Stack, "name" | "label">): string {
  const label = s.label?.trim();
  return label && label.toLowerCase() !== s.name.toLowerCase() ? s.name : "";
}

/** The tone of a stack's state mark. */
export const stateTone: Record<StackState, Tone> = {
  running: "ok",
  frozen: "info",
  degraded: "warn",
  stopped: "idle",
  starting: "running",
  waiting: "warn",
  "not-installed": "idle",
};

/** A stack's state in one word. */
export const stateLabel: Record<StackState, string> = {
  running: "Running",
  frozen: "Frozen",
  degraded: "Degraded",
  stopped: "Stopped",
  starting: "Starting",
  waiting: "Waiting",
  "not-installed": "Not installed",
};

/**
 * Added and never approved: the Add a Stack wizard was left before Approve
 * and Install. It cannot start until its setup is continued.
 */
export const setupUnfinished = (s: Pick<Stack, "approved" | "generation">) => !s.approved && s.generation === 0;

/** True when a stack's app-data directory is unavailable, read-only, or missing. */
export const storageBlocked = (s: Pick<Stack, "app_data">): boolean =>
  Boolean(s.app_data && s.app_data.state !== "ready");

/** The words and tone of a stack's state mark. */
export function stackMark(s: Pick<Stack, "approved" | "generation" | "health"> & Partial<Pick<Stack, "running" | "app_data">>): { tone: Tone; label: string } {
  if (!s.running && s.app_data) {
    if (s.app_data.state === "waiting") return { tone: "warn", label: "Waiting" };
    if (s.app_data.state === "read_only") return { tone: "bad", label: "Read-only" };
    if (s.app_data.state === "missing") return { tone: "bad", label: "State missing" };
  }
  if (setupUnfinished(s)) return { tone: "warn", label: "Setup not finished" };
  return { tone: stateTone[s.health.state], label: stateLabel[s.health.state] };
}

/** The tone of a service's state mark; a disabled or skipped service is idle. */
export function unitTone(u: ServiceInfo): Tone {
  if (u.masked || u.skipped) return "idle";
  if (u.active_state === "active") return "ok";
  if (u.active_state === "failed") return "bad";
  if (u.active_state === "activating" || u.active_state === "reloading") return "running";
  return "idle";
}

const UNIT_STATE_WORD: Record<string, string> = {
  active: "Running",
  inactive: "Stopped",
  activating: "Starting",
  deactivating: "Stopping",
  reloading: "Reloading",
  failed: "Failed",
};

/** A service's state in one word: disabled, skipped, or its runtime state. */
export function unitWord(u: ServiceInfo): string {
  if (u.masked) return "Disabled";
  if (u.skipped) return "Skipped";
  return UNIT_STATE_WORD[u.active_state] ?? (u.active_state ? u.active_state[0]!.toUpperCase() + u.active_state.slice(1) : "");
}

/** The manifest a stack is shown with: the approved one, else the fetched one. */
const shownManifest = (s: Stack): StackManifest | undefined => s.approved?.manifest ?? s.fetched?.manifest;

/**
 * The host's name for a unit a manifest names inside a stack (the daemon's
 * hostUnitName): plex.service in players → players-plex.service; a unit
 * that already starts with the stack's name keeps it.
 */
export const hostUnitName = (stack: string, unit: string) => (unit.startsWith(stack + "-") ? unit : `${stack}-${unit}`);

/** The address of a stack's icon, when its manifest names one. */
/**
 * The daemon's icon address. The commit is in it so that a browser, which
 * keeps an icon for a day, asks again once an update may have changed it.
 */
function iconHref(s: Stack, unit?: string): string {
  const q = new URLSearchParams();
  if (unit) q.set("unit", unit);
  const rev = s.approved?.rev ?? s.fetched?.rev;
  if (rev) q.set("rev", rev.slice(0, 12));
  return `/api/stacks/${encodeURIComponent(s.name)}/icon?${q}`;
}

export function stackIcon(s: Stack): string | undefined {
  const icon = shownManifest(s)?.icon;
  if (!icon) return undefined;
  return DEMO ? demoIcon(icon) : iconHref(s);
}

/** The address of a service's icon, when the stack's manifest names one for it. */
export function unitIcon(s: Stack, u: ServiceInfo): string | undefined {
  const e = shownManifest(s)?.services?.find(
    (m) => hostUnitName(s.name, m.unit) === u.unit_name || (m.units ?? []).some((x) => hostUnitName(s.name, x) === u.unit_name),
  );
  if (!e?.icon) return undefined;
  return DEMO ? demoIcon(e.icon) : iconHref(s, e.unit);
}

/** The address of a manifest service's icon, when it names one. */
export function serviceIcon(s: Stack, svc: Pick<Schema<"StackManifestService">, "unit" | "icon">): string | undefined {
  if (!svc.icon) return undefined;
  return DEMO ? demoIcon(svc.icon) : iconHref(s, svc.unit);
}

/**
 * A stack's title by name, for places that only hold the name (metrics,
 * backups, storage). A name with no stack loaded is shown as it is.
 */
export function stackTitles(stacks: Pick<Stack, "name" | "label">[] | undefined): (name: string) => string {
  const labels = new Map((stacks ?? []).filter((s) => s.label).map((s) => [s.name, s.label]));
  return (name) => labels.get(name) ?? name;
}

/** A name the daemon accepts for a stack: also its container's and its units' prefix. */
export const validStackName = (name: string) => /^[a-z][a-z0-9-]{0,31}$/.test(name);

/** The longest label the daemon accepts. */
export const MAX_STACK_LABEL = 40;

/** A nixpkgs channel or commit in words: nixos-unstable → Unstable, nixos-26.11 → 26.11. */
export function nixpkgsLabel(spec: string): string {
  if (spec === "nixos-unstable") return "Unstable";
  const release = spec.match(/^nixos-(\d\d\.\d\d)$/);
  if (release) return release[1]!;
  return /^[0-9a-f]{40}$/.test(spec) ? `Commit ${spec.slice(0, 7)}` : spec;
}

/** A full NixOS/nixpkgs commit, which the daemon accepts as a choice. */
export const isNixpkgsCommit = (s: string) => /^[0-9a-f]{40}$/.test(s);

/** The stack commit the running generation was built from, if any. */
export function runningRev(s: Pick<Stack, "generation" | "generations">): string | undefined {
  return s.generations?.find((g) => g.id === s.generation)?.rev;
}

/** The nixpkgs commit the stack's running generation was built with, if any. */
export function runningNixpkgs(s: Pick<Stack, "generation" | "generations">): string | undefined {
  return s.generations?.find((g) => g.id === s.generation)?.nixpkgs_rev;
}

/**
 * Which nixpkgs an input of a stack brings: its NixOS release when the
 * daemon found it to be a commit of one, else its day (YYYY-MM-DD), else "".
 * The number a commit carries does not say: unstable carries the next
 * release's.
 */
export function pinnedNixpkgs(p: { release?: string; modified: string }): string {
  if (p.release) return p.release;
  const at = Date.parse(p.modified);
  return Number.isNaN(at) || at <= 0 ? "" : new Date(at).toISOString().slice(0, 10);
}

export type StackUpdateReason = Stack["update_reasons"][number];

type UpdateReasonInput = Pick<Stack, "update_state" | "generation"> &
  Partial<Pick<Stack, "update_reasons" | "generations" | "approved" | "fetched" | "nixpkgs_rev">>;

/** Why an update is waiting: uses the daemon's update_reasons when present, else derives from the running generation. */
export function updateReasons(s: UpdateReasonInput): StackUpdateReason[] {
  if (s.generation <= 0 || s.update_state === "up_to_date") return [];
  if (s.update_reasons && s.update_reasons.length > 0) return s.update_reasons;
  const reasons: StackUpdateReason[] = [];
  const gen = s.generations?.find((g) => g.id === s.generation);
  if (s.update_state === "needs_approval" || (gen && s.approved && gen.rev !== s.approved.rev)) {
    reasons.push("definition");
  }
  if (gen && s.nixpkgs_rev && gen.nixpkgs_rev !== s.nixpkgs_rev) {
    reasons.push("packages");
  }
  return reasons;
}

export type UpdateChipKind = UpdateBannerKind | "needs_approval";

/** The kind of update a stack has waiting, for its chip on cards and headers; null when none waits. */
export function updateChipKind(s: UpdateReasonInput): UpdateChipKind | null {
  if (s.generation <= 0 || s.update_state === "up_to_date") return null;
  if (s.update_state === "needs_approval") return "needs_approval";
  const reasons = updateReasons(s);
  const hasDef = reasons.includes("definition");
  const hasPkg = reasons.includes("packages");
  const hasApp = reasons.includes("app");
  const hasDeps = reasons.includes("dependencies");
  const hasOwn = reasons.includes("owners");
  if (hasDef && hasApp) return "definition_app";
  if (hasDef && hasPkg) return "definition_packages";
  if (hasDef) return "definition";
  if (hasApp) return "app";
  if (hasPkg) return "packages";
  if (hasOwn) return "owners";
  if (hasDeps) return "dependencies";
  return "ready";
}

/** The NixOS release or channel a stack follows for packages ("NixOS 26.11", "NixOS Unstable", or "NixOS"). */
export function packageChannelLabel(s: Pick<Stack, "nixpkgs" | "approved" | "fetched">): string {
  const spec = s.nixpkgs || s.approved?.manifest?.nixpkgs || s.fetched?.manifest?.nixpkgs || "";
  if (!spec || isNixpkgsCommit(spec)) return "NixOS";
  return `NixOS ${nixpkgsLabel(spec)}`;
}

/** The nixpkgs channel or commit a stack follows (empty when it declares none). */
export function stackNixpkgsFollowing(s: Pick<Stack, "nixpkgs" | "approved" | "fetched">): string {
  const spec = s.nixpkgs || s.approved?.manifest?.nixpkgs || s.fetched?.manifest?.nixpkgs || "";
  if (!spec) return "";
  return isNixpkgsCommit(spec) ? nixpkgsLabel(spec) : packageChannelLabel(s);
}

/** Time up since a start stamp, in whole minutes at the finest ("4 d 3 h", "12 min", "under 1 min"); "" without one. */
export function upSince(startedAt: string | null | undefined, now = Date.now()): string {
  const at = startedAt ? Date.parse(startedAt) : NaN;
  if (Number.isNaN(at)) return "";
  return now - at < 60_000 ? "under 1 min" : uptimeDuration(startedAt, now);
}

/**
 * How long a running stack's container has been up, from its started_at;
 * "" when it is stopped, frozen or the time is unknown.
 */
export function stackUptime(s: Pick<Stack, "running" | "frozen" | "started_at">, now = Date.now()): string {
  return s.running && !s.frozen ? upSince(s.started_at, now) : "";
}

/** How long a service has been active; "" when it is not. */
export function unitUptime(u: Pick<ServiceInfo, "active_state" | "started_at">, now = Date.now()): string {
  return u.active_state === "active" ? upSince(u.started_at, now) : "";
}

/** The running app version for a service unit when known, else "". */
export function serviceVersion(s: Stack, u: ServiceInfo): string {
  const manifest = shownManifest(s);
  const svc = manifest?.services?.find(
    (m) => hostUnitName(s.name, m.unit) === u.unit_name || (m.units ?? []).some((x) => hostUnitName(s.name, x) === u.unit_name),
  );
  const apps = s.app_versions ?? [];
  if (svc) {
    const byUnit = apps.find((a) => a.unit === svc.unit);
    if (byUnit?.version) return byUnit.version;
    if (svc.package) {
      const gen = s.generations?.find((g) => g.id === s.generation);
      const fromGen = gen?.app_versions?.[svc.package];
      if (fromGen) return fromGen;
    }
  }
  const byHostUnit = apps.find((a) => (a.unit ? hostUnitName(s.name, a.unit) === u.unit_name : false));
  if (byHostUnit?.version) return byHostUnit.version;

  const base = shortName(s.name, u.name).toLowerCase();
  const stripped = base.replace(/^(podman|docker)-/, "");
  const byName = apps.find((a) => {
    const n = a.name.toLowerCase();
    return n === base || n === stripped;
  });
  return byName?.version ?? "";
}

/** Total disk bytes measured across a stack's services, or undefined when none is measured. */
export function stackDiskBytes(units: readonly ServiceInfo[]): number | undefined {
  let total = 0;
  let any = false;
  for (const u of units) {
    if (u.disk_bytes !== undefined) {
      total += u.disk_bytes;
      any = true;
    }
  }
  return any ? total : undefined;
}

/** True when a stack is stopped (and not busy, storage-blocked, or waiting for initial setup). */
export function isStoppedStack(s: Pick<Stack, "health" | "approved" | "generation" | "operation"> & Partial<Pick<Stack, "app_data">>): boolean {
  return s.health.state === "stopped" && !setupUnfinished(s) && !storageBlocked(s) && !(s.operation && !s.operation.finished_at);
}

export type StackIdleReasonCode = Schema<"StackIdleGrant">["reason_code"];

/** True when an idle grant is caused by a missing host setting or invalid/unset stack variable. */
export function isActionableIdleReason(code?: StackIdleReasonCode): boolean {
  return code === "no_lan" || code === "variable_unset" || code === "variable_invalid";
}

export type UpdateBannerKind =
  | "definition_app"
  | "definition_packages"
  | "definition"
  | "app"
  | "dependencies"
  | "packages"
  | "owners"
  | "ready";

export type UpdateAccessChange = "new_services_and_access" | "new_services" | "new_access" | "less_access" | "unchanged";

export interface UpdateBanner {
  kind: UpdateBannerKind;
  action: "review" | "update" | "rebuild";
  definition?: {
    from: string;
    to: string;
    commits: number;
    access: UpdateAccessChange;
  };
  /** Keyed by package: two packages can share a name. */
  apps: { package: string; name: string; from: string; to: string }[];
  packages?: {
    channel: string;
    from: string;
    to: string;
    dependenciesOnly: boolean;
  };
  ownersChanged: boolean;
}

/**
 * The app a nixpkgs attribute belongs to: prowlarr for
 * config.services.prowlarr.package. It follows the same rule as the daemon's
 * AppName, which names apps in app_versions, notifications and the CLI.
 */
export function appName(pkg: string): string {
  const parts = pkg.split(".");
  if (parts.length > 2 && parts[0] === "config") {
    if (parts[1] === "services") return parts[2] ?? pkg;
    if (parts.at(-1) === "package") return parts.at(-2) ?? pkg;
  }
  return parts.at(-1) ?? pkg;
}

/** Structured update facts for the stack page's update banner. */
export function updateBanner(s: Stack): UpdateBanner {
  const reasons = updateReasons(s);
  const needsApproval = s.update_state === "needs_approval";
  const hasDef = reasons.includes("definition") || needsApproval;
  const hasApp = reasons.includes("app");
  const hasDeps = reasons.includes("dependencies");
  const hasPkg = reasons.includes("packages") || hasApp || hasDeps;
  const hasOwn = reasons.includes("owners");

  let kind: UpdateBannerKind = "ready";
  if (hasDef && hasApp) kind = "definition_app";
  else if (hasDef && hasPkg) kind = "definition_packages";
  else if (hasDef) kind = "definition";
  else if (hasApp) kind = "app";
  else if (hasDeps) kind = "dependencies";
  else if (hasPkg) kind = "packages";
  else if (hasOwn) kind = "owners";

  let definition: UpdateBanner["definition"];
  if (hasDef) {
    const from = runningRev(s) ?? s.approved?.rev ?? "";
    const to = needsApproval ? s.fetched.rev : (s.approved?.rev ?? s.fetched.rev);
    const hasNewGrants = (s.new_grants?.length ?? 0) > 0;
    const hasNewServices = (s.new_services?.length ?? 0) > 0;
    const access: UpdateAccessChange = needsApproval
      ? hasNewGrants && hasNewServices
        ? "new_services_and_access"
        : hasNewServices
          ? "new_services"
          : "new_access"
      : (s.grant_changes ?? []).some((c) => c.change === "removed")
        ? "less_access"
        : "unchanged";
    definition = { from, to, commits: s.commits.length, access };
  }

  const apps = (s.app_updates ?? []).map((a) => ({ package: a.package, name: appName(a.package), from: a.from, to: a.to }));
  const packages = hasPkg
    ? {
        channel: packageChannelLabel(s),
        from: runningNixpkgs(s) ?? "",
        to: s.nixpkgs_rev ?? "",
        dependenciesOnly: hasDeps && !hasApp,
      }
    : undefined;

  const action: UpdateBanner["action"] = needsApproval ? "review" : hasOwn && !hasDef && !hasPkg ? "rebuild" : "update";
  return { kind, action, definition, apps, packages, ownersChanged: hasOwn };
}
