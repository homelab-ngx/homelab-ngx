/**
 * What the stacks pages derive from a stack and its services: its state and
 * its source in both directions (what the operator types, what the daemon
 * stores).
 */
import type { ServiceInfo, Stack, StackManifest, Schema } from "./api/client";
import type { Tone } from "./components/Pill.svelte";
import { shortRev } from "./format.ts";

/** True for version 1.x manifests (e.g. "1.0") and legacy integer manifests at or above minLegacy. */
export function manifestSupports(version: string | undefined, minLegacy: number): boolean {
  if (!version) return false;
  if (version.includes(".")) return true;
  const n = Number(version);
  return Number.isInteger(n) && n >= minLegacy;
}

export type Health = Stack["health"];
export type StackState = Health["state"];

export function servicesOf(all: ServiceInfo[] | undefined, stack: string): ServiceInfo[] {
  return (all ?? []).filter((s) => s.stack === stack).sort((a, b) => a.name.localeCompare(b.name));
}

/** The https links of a stack's approved (non-declined) routes. */
export function routeLinks(m: StackManifest | undefined, declined?: readonly string[]): string[] {
  const skip = declined?.length ? new Set(declined) : null;
  return (m?.routes ?? []).filter((r) => !skip?.has(`route:${r.host}`)).map((r) => `https://${r.host}`);
}

/**
 * The draft a stack was installed from, when its source is a repo the
 * daemon keeps for a stack written in the dashboard
 * (git+file://<state>/drafts/<name>); else null.
 */
export function draftOf(source: string): string | null {
  return source.match(/^git\+file:\/\/\/[^?]*\/homelab-daemon\/drafts\/([a-z][a-z0-9-]{0,31})(\?|$)/)?.[1] ?? null;
}

export interface SourceParts {
  repo: string;
  branch: string;
  local: boolean;
}

/** A stored source in words: github:o/r/dev → github.com/o/r, dev. */
export function describeSource(source: string): SourceParts {
  if (source.startsWith("github:")) {
    const [owner, repo, ...ref] = source.slice(7).split("/");
    return { repo: `github.com/${owner}/${repo}`, branch: ref.join("/") || "default branch", local: false };
  }
  const u = source.replace(/^git\+/, "");
  const [base, query = ""] = u.split("?");
  const ref = new URLSearchParams(query).get("ref") ?? "";
  if (base!.startsWith("file://")) return { repo: base!.slice(7), branch: ref || "checked-out branch", local: true };
  return { repo: base!, branch: ref || "default branch", local: false };
}

/** Web addresses for a stored source's repo and branch: GitHub's pages, or an https remote as is; null where there is none. */
export function sourceHref(source: string): { repo: string | null; branch: string | null } {
  if (source.startsWith("github:")) {
    const [owner, repo, ...ref] = source.slice(7).split("/");
    const base = `https://github.com/${owner}/${repo}`;
    return { repo: base, branch: ref.length ? `${base}/tree/${ref.join("/")}` : null };
  }
  const https = source.match(/^(?:git\+)?(https:\/\/[^?]+)/);
  return { repo: https ? https[1]! : null, branch: null };
}

/**
 * The source the daemon accepts for a git URL and branch. GitHub URLs, in
 * https or scp form, become github:owner/repo[/branch]; others git+https or
 * git+ssh with ?ref=. Null for something that is not a git URL.
 */
export function gitSource(url: string, branch: string): string | null {
  const u = url.trim().replace(/\/+$/, "");
  const b = branch.trim();
  const gh = u.match(/^(?:https:\/\/github\.com\/|git@github\.com:)([\w.-]+)\/([\w.-]+?)(?:\.git)?$/);
  if (gh) return `github:${gh[1]}/${gh[2]}${b ? `/${b}` : ""}`;
  const ref = b ? `?ref=${b}` : "";
  if (/^https:\/\/[\w.-]+\/[\w./~-]+$/.test(u)) return `git+${u}${ref}`;
  const scp = u.match(/^([\w.-]+)@([\w.-]+):([\w./~-]+)$/);
  if (scp) return `git+ssh://${scp[1]}@${scp[2]}/${scp[3]}${ref}`;
  if (/^ssh:\/\/[\w.@:/~-]+$/.test(u)) return `git+${u}${ref}`;
  return null;
}

/** The source for a local git checkout. Null for a relative path. */
export function folderSource(path: string): string | null {
  const p = path.trim().replace(/\/+$/, "");
  return p.startsWith("/") ? `git+file://${p}` : null;
}

type StackStep = NonNullable<Schema<"StackOperation">["step"]>;

/** The word for each step the daemon reports. A step it adds has no word here, and the build fails. */
export const stepWord: Record<StackStep, string> = {
  fetch: "Fetch",
  build: "Build",
  switch: "Switch",
  start: "Start",
  health: "Health check",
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

/** The tone of a stack's state mark. */
export const stateTone: Record<StackState, Tone> = {
  running: "ok",
  frozen: "info",
  degraded: "warn",
  stopped: "idle",
  starting: "info",
  "not-installed": "idle",
};

/** A stack's state in one word. */
export const stateLabel: Record<StackState, string> = {
  running: "Running",
  frozen: "Frozen",
  degraded: "Degraded",
  stopped: "Stopped",
  starting: "Starting",
  "not-installed": "Not installed",
};

/** The tone of a service's state mark; a disabled or skipped service is idle. */
export function unitTone(u: ServiceInfo): Tone {
  if (u.masked || u.skipped) return "idle";
  if (u.active_state === "active") return "ok";
  if (u.active_state === "failed") return "bad";
  if (u.active_state === "activating" || u.active_state === "reloading") return "info";
  return "idle";
}

/** A service's state in one word: disabled, skipped, or its systemd state. */
export const unitWord = (u: ServiceInfo) => (u.masked ? "disabled" : u.skipped ? "skipped" : u.active_state);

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
  return shownManifest(s)?.icon ? iconHref(s) : undefined;
}

/** The address of a service's icon, when the stack's manifest names one for it. */
export function unitIcon(s: Stack, u: ServiceInfo): string | undefined {
  const e = shownManifest(s)?.services?.find(
    (m) => hostUnitName(s.name, m.unit) === u.unit_name || (m.units ?? []).some((x) => hostUnitName(s.name, x) === u.unit_name),
  );
  return e?.icon ? iconHref(s, e.unit) : undefined;
}

/** The address of a manifest service's icon, when it names one. */
export function serviceIcon(s: Stack, svc: Pick<Schema<"StackManifestService">, "unit" | "icon">): string | undefined {
  return svc.icon ? iconHref(s, svc.unit) : undefined;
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
 * How a nixpkgs an input of a stack brings is named: its NixOS release when
 * the daemon found it to be a commit of one, else its day. The number a
 * commit carries does not say: unstable carries the next release's.
 */
export function pinnedNixpkgs(p: { release?: string; modified: string; rev?: string }): string {
  const at = Date.parse(p.modified);
  const which = p.release ? ` ${p.release}` : Number.isNaN(at) || at <= 0 ? "" : ` of ${new Date(at).toISOString().slice(0, 10)}`;
  return `nixpkgs${which}${p.rev ? ` (${shortRev(p.rev)})` : ""}`;
}

/** The update waiting is only a newer nixpkgs: the stack already runs the approved commit. */
export function nixpkgsOnly(s: Stack): boolean {
  const g = s.generations?.find((x) => x.id === s.generation);
  return !!g && !!s.nixpkgs_rev && g.rev === s.approved?.rev && g.nixpkgs_rev !== s.nixpkgs_rev;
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

/** Short chip label for a stack's pending update on cards and headers; null when none waits. */
export function updateChipLabel(s: UpdateReasonInput): string | null {
  if (s.generation <= 0 || s.update_state === "up_to_date") return null;
  if (s.update_state === "needs_approval") return "needs approval";
  const reasons = updateReasons(s);
  const hasDef = reasons.includes("definition");
  const hasPkg = reasons.includes("packages");
  const hasApp = reasons.includes("app");
  const hasDeps = reasons.includes("dependencies");
  const hasOwn = reasons.includes("owners");
  if (hasDef && hasApp) return "definition + app";
  if (hasDef && hasPkg) return "definition + packages";
  if (hasDef) return "definition update";
  if (hasApp) return "app update";
  if (hasPkg) return "package update";
  if (hasOwn) return "rebuild needed";
  if (hasDeps) return "dependencies";
  return "update ready";
}

/** The NixOS release or channel a stack follows for packages ("NixOS 26.11", "NixOS Unstable", or "NixOS"). */
export function packageChannelLabel(s: Pick<Stack, "nixpkgs" | "approved" | "fetched">): string {
  const spec = s.nixpkgs || s.approved?.manifest?.nixpkgs || s.fetched?.manifest?.nixpkgs || "";
  if (!spec || isNixpkgsCommit(spec)) return "NixOS";
  return `NixOS ${nixpkgsLabel(spec)}`;
}

export interface UpdateBanner {
  heading: string;
  details: string[];
  action: "review" | "update" | "rebuild";
}

/** Heading, revision summary lines and action button for the stack page's update banner. */
export function updateBanner(s: Stack): UpdateBanner {
  const reasons = updateReasons(s);
  const needsApproval = s.update_state === "needs_approval";
  const hasDef = reasons.includes("definition") || needsApproval;
  const hasApp = reasons.includes("app");
  const hasDeps = reasons.includes("dependencies");
  const hasPkg = reasons.includes("packages") || hasApp || hasDeps;
  const hasOwn = reasons.includes("owners");

  let heading = "Update ready";
  if (hasDef && hasApp) heading = "Stack definition + app update";
  else if (hasDef && hasPkg) heading = "Stack definition + package update";
  else if (hasDef) heading = "Stack definition update";
  else if (hasApp) heading = "App update";
  else if (hasDeps) heading = "Dependency update";
  else if (hasPkg) heading = "Package update";
  else if (hasOwn) heading = "Rebuild needed";

  const details: string[] = [];
  if (hasDef) {
    const from = runningRev(s) ?? s.approved?.rev;
    const to = needsApproval ? s.fetched.rev : (s.approved?.rev ?? s.fetched.rev);
    const commits = `${s.commits.length || "new"} commit${s.commits.length === 1 ? "" : "s"}`;
    const hasNewGrants = (s.new_grants?.length ?? 0) > 0;
    const hasNewServices = (s.new_services?.length ?? 0) > 0;
    const access = needsApproval
      ? hasNewGrants && hasNewServices
        ? "new services and access"
        : hasNewServices
          ? "adds new services"
          : "asks for new access"
      : (s.grant_changes ?? []).some((c) => c.change === "removed")
        ? "less access"
        : "no new access";
    const line = `${shortRev(from)} → ${shortRev(to)} · ${commits} · ${access}`;
    details.push(hasPkg || hasOwn ? `definition ${line}` : line);
  }
  for (const a of s.app_updates ?? []) details.push(`${a.package} ${a.from} → ${a.to}`);
  if (hasPkg) {
    details.push(`${packageChannelLabel(s)} · ${shortRev(runningNixpkgs(s))} → ${shortRev(s.nixpkgs_rev)}`);
  }
  if (hasDeps && !hasApp) details.push("No named app changes version");
  if (hasOwn) {
    details.push("Folder owners changed");
  }

  const action: UpdateBanner["action"] = needsApproval ? "review" : hasOwn && !hasDef && !hasPkg ? "rebuild" : "update";
  return { heading, details, action };
}
