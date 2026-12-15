/** Readings for the Updates page: versions and updates. */
import type { Schema } from "#lib/api/client.ts";
import type { Tone } from "#lib/components/Pill.svelte";
import type { Bar, Row } from "#lib/steps.ts";

export type CoreDeploy = Schema<"CoreDeploy">;

type DeployStep = CoreDeploy["steps"][number];

/** The word for each step the daemon reports. A step it adds has no word here, and the build fails. */
export const deployStepWord: Record<DeployStep, string> = {
  fetch: "Fetch",
  build: "Build",
  prepare: "Prepare",
  verify: "Verify Signature",
  download: "Download",
  install: "Install",
  apply: "Apply Live Extension",
  restart: "Restart",
  health: "Health Check",
};

/** The steps of an install, for the page that waits for one it has not been told of yet. */
const installSteps: DeployStep[] = ["install", "apply", "restart", "health"];

/** An update's steps, in words. */
export const stepsOf = (d: CoreDeploy): readonly string[] => d.steps.map((id) => deployStepWord[id]);

/** What an operation is, for its card's title. */
export function deployTitle(d: CoreDeploy, short: (rev: string) => string): string {
  switch (d.kind) {
    case "build":
      return `Building from main${d.rev ? ` at ${short(d.rev)}` : ""}`;
    case "download":
      return d.version ? `Downloading ${d.version}` : "Checking for updates";
    case "core-update":
    case "image-update":
    case "install":
      return `Updating${d.version ? ` to ${d.version}` : ""}`;
  }
  return "Updating";
}

/** The step an update is on, or stopped on. All of them are done once it is healthy. */
export function deployStep(d: CoreDeploy): number {
  if (d.result === "healthy") return d.steps.length;
  return Math.max(0, d.step ? d.steps.indexOf(d.step) : 0);
}

/**
 * An operation's steps as rows with a bar each. `away`: the daemon does not
 * answer, which while an operation runs is its restart.
 */
export function deployRows(d: CoreDeploy | undefined, away = false): Row[] {
  const ids = d ? d.steps : installSteps;
  const names = ids.map((id) => deployStepWord[id]);
  // A daemon that does not answer mid-install is in its restart, whatever
  // step the last answer named.
  const restart = ids.indexOf("restart");
  const current = Math.max(d ? deployStep(d) : 0, away && restart >= 0 ? restart : 0);
  const failed = !!d && d.result !== "running" && d.result !== "healthy";
  return names.map((name, n) => {
    const row = (tone: Tone, word: string, bar: Bar): Row => ({ key: `step-${name}`, name, tone, word, bar });
    if (n < current) return row("ok", "Completed", "full");
    if (n === current && failed) return row("bad", "Failed", "bad");
    if (n === current) return away && n === restart ? row("running", "Restarting", "run") : row("running", "Running", "run");
    return row("idle", "Waiting", "empty");
  });
}

/** How long the last operation of this kind took that ended well, in seconds; undefined when none did. */
export function typicalSeconds(d: CoreDeploy, all: CoreDeploy[]): number | undefined {
  const prev = all.find((x) => x.id !== d.id && x.kind === d.kind && x.result === "healthy" && x.finished_at);
  if (!prev?.finished_at) return undefined;
  const s = (Date.parse(prev.finished_at) - Date.parse(prev.started_at)) / 1000;
  return s > 0 ? s : undefined;
}

/**
 * How far an operation is, 0 to 1. Each step has an equal share. With the
 * time the last one of its kind took, the bar moves with the clock inside
 * the step it is on, and never past it.
 */
export function deployShare(d: CoreDeploy, now: number, typical?: number): number {
  const n = stepsOf(d).length || 1;
  if (d.result === "healthy") return 1;
  const step = Math.min(deployStep(d), n - 1);
  const lo = step / n;
  const hi = (step + 1) / n;
  if (d.result !== "running") return lo;
  if (!typical) return (step + 0.5) / n;
  const t = (now - Date.parse(d.started_at)) / 1000 / typical;
  return Math.min(hi - 0.02, Math.max(lo + 0.02, t));
}

/** One line for why a failed update did not finish. */
export function deployError(d: CoreDeploy): string {
  switch (d.result) {
    case "rolled_back":
      return "The update failed to start. The previous version was restored";
    case "build_failed":
      return "The build failed. No host components changed";
    case "interrupted":
      return "The operation stopped before completion";
    default:
      return "Failed";
  }
}

export type ImageStatus = Schema<"ImageStatus">;

/** Orders two versions the way the daemon does: dot-separated numbers. */
export function compareVersions(a: string, b: string): number {
  const x = a.split(".").map(Number);
  const y = b.split(".").map(Number);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const d = (x[i] ?? 0) - (y[i] ?? 0);
    if (d !== 0) return d;
  }
  return 0;
}

/** The verified running Live Extension version (distinct from a version selected on disk awaiting restart). */
export function liveExtensionRunning(image: ImageStatus): string {
  return image.core.running || image.core.active || "";
}

/** The newer of the image and the core: what a release and a changelog entry are compared with. */
export function runningVersion(image: ImageStatus): string {
  const core = liveExtensionRunning(image);
  if (!core || !image.booted) return core || image.booted;
  return compareVersions(core, image.booted) > 0 ? core : image.booted;
}

/** The downloaded version an update would install; a new image needs a reboot. */
export function updateOf(image: ImageStatus): { version: string; reboot: boolean } | null {
  const os = image.available[0] ?? "";
  const pending = image.core.pending_reboot || image.core.pending_restart;
  const ext = image.core.available.find((v) => v !== pending) ?? "";
  if (os && ext) {
    return { version: compareVersions(ext, os) > 0 ? ext : os, reboot: true };
  }
  if (os) return { version: os, reboot: true };
  if (ext) return { version: ext, reboot: false };
  return null;
}

/** The version that is installed and starts at the next reboot. */
export const pendingVersion = (image: ImageStatus): string =>
  image.pending_reboot ? (image.installed.find((v) => v.state === "pending")?.version ?? "") : "";

/** A newer release exists on the server that has not been downloaded yet. */
export function availableRelease(image: ImageStatus): string {
  const latest = image.release.latest;
  const running = runningVersion(image);
  if (!latest || !running || updateOf(image) || image.pending_reboot) return "";
  return compareVersions(latest, running) > 0 ? latest : "";
}

/**
 * Whether the newest release, not downloaded yet, needs a reboot: its image
 * is newer than the booted one. Undefined when there is nothing to download
 * or the release's image is not known.
 */
export function releaseReboot(image: ImageStatus): boolean | undefined {
  const of = image.release.image;
  if (!of || !image.booted || !availableRelease(image)) return undefined;
  return compareVersions(of, image.booted) > 0;
}

export interface Headline {
  tone: "ok" | "info";
  /** The state, in the status mark's words. */
  state: string;
  /** The version it is about; empty when up to date. */
  version: string;
  /** For a downloaded update: whether installing it needs a reboot. */
  reboot?: boolean;
}

/** Available OS Image version (staged or in the latest release), if newer than booted. */
export function osImageAvailable(image: ImageStatus): string {
  if (image.available[0]) return image.available[0];
  if (image.release.image && image.booted && compareVersions(image.release.image, image.booted) > 0) return image.release.image;
  return "";
}

/** Available Live Extension version (staged or in the latest release), if newer than active. */
export function liveExtensionAvailable(image: ImageStatus): string {
  const pending = image.core.pending_reboot || image.core.pending_restart;
  const staged = image.core.available.find((v) => v !== pending);
  if (staged) return staged;
  const cur = liveExtensionRunning(image);
  if (image.release.latest && cur && compareVersions(image.release.latest, cur) > 0 && image.release.latest !== pending) {
    return image.release.latest;
  }
  return "";
}

/** What the page says first: waiting for a reboot, restart, update, or nothing to do. */
export function headline(image: ImageStatus): Headline {
  const pending = pendingVersion(image);
  if (image.pending_reboot) return { tone: "info", state: "Pending reboot", version: pending };
  if (image.core.pending_restart) return { tone: "info", state: "Pending restart", version: image.core.pending_restart };
  const update = updateOf(image);
  if (update) return { tone: "info", state: "Staged", version: update.version, reboot: update.reboot };
  const release = availableRelease(image);
  if (release) return { tone: "info", state: "Update available", version: release };
  return { tone: "ok", state: "Up to date", version: "" };
}

export type DeployNotice =
  | { code: "reboot_pending" }
  | { code: "already_ready"; version: string }
  | { code: "image_up_to_date" }
  | { code: "downloaded"; version?: string }
  | { code: "already_on_main"; rev?: string }
  | { code: "built"; version?: string }
  | { code: "core_up_to_date" }
  | { code: "core_updated"; version?: string }
  | { code: "installed"; version?: string }
  | { code: "done" };

/** Structured outcome for a completed healthy operation triggered in the current session. */
export function deployNotice(d: CoreDeploy, image?: ImageStatus): DeployNotice {
  switch (d.kind) {
    case "download":
      if (d.unchanged) {
        if (image?.pending_reboot) return { code: "reboot_pending" };
        const ready = image ? updateOf(image) : null;
        if (ready) return { code: "already_ready", version: ready.version };
        return { code: "image_up_to_date" };
      }
      return { code: "downloaded", ...(d.version ? { version: d.version } : {}) };
    case "build":
      if (d.unchanged) return { code: "already_on_main", ...(d.rev ? { rev: d.rev } : {}) };
      return { code: "built", ...(d.version ? { version: d.version } : {}) };
    case "core-update":
      if (d.unchanged) return { code: "core_up_to_date" };
      return { code: "core_updated", ...(d.version ? { version: d.version } : {}) };
    case "image-update":
    case "install":
      if (d.unchanged) return { code: "image_up_to_date" };
      return { code: "installed", ...(d.version ? { version: d.version } : {}) };
  }
  return { code: "done" };
}

/** An installed version's role label and mark tone. */
export const VERSION_ROLE: Record<string, { tone: "ok" | "idle" | "info" | "bad"; label: string }> = {
  booted: { tone: "ok", label: "Active" },
  good: { tone: "idle", label: "Fallback" },
  pending: { tone: "info", label: "Pending reboot" },
  bad: { tone: "bad", label: "Failed" },
};

/** Optional summary beside "Versions on This Host"; blank in the normal active + fallback state. */
export function installedSummary(image: ImageStatus): string {
  const pending = pendingVersion(image);
  if (pending) return `Pending reboot: ${pending}`;
  const failed = image.installed.filter((v) => v.state === "bad" && v.version !== image.fell_back_from).length;
  if (failed > 0) return `${failed} failed`;
  return "";
}

export type ComponentStatusKind =
  | "up_to_date"
  | "available"
  | "staged"
  | "pending_restart"
  | "pending_reboot"
  | "failed";

export type ComponentEffect = "" | "services_restart" | "host_reboot" | "rolled_back" | "fallback_active";

export interface ComponentRowState {
  active: string;
  kind: ComponentStatusKind;
  version: string;
  effect: ComponentEffect;
}

/** Independent status for Live Extension and OS Image so one failure never masks the other. */
export function componentStates(image: ImageStatus): {
  extension: ComponentRowState;
  osImage: ComponentRowState;
} {
  const extActive = liveExtensionRunning(image);
  const extPendingRestart = image.core.pending_restart || "";
  const extPendingReboot = image.core.pending_reboot || "";
  const extStaged = image.core.available.find((v) => v !== extPendingReboot && v !== extPendingRestart) ?? "";
  const extOffered =
    image.release.latest && extActive && compareVersions(image.release.latest, extActive) > 0
      ? image.release.latest
      : "";

  let extension: ComponentRowState;
  if (image.core.fell_back_from) {
    extension = { active: extActive, kind: "failed", version: image.core.fell_back_from, effect: "rolled_back" };
  } else if (extPendingRestart) {
    extension = { active: extActive, kind: "pending_restart", version: extPendingRestart, effect: "services_restart" };
  } else if (extPendingReboot) {
    extension = { active: extActive, kind: "pending_reboot", version: extPendingReboot, effect: "host_reboot" };
  } else if (extStaged) {
    extension = { active: extActive, kind: "staged", version: extStaged, effect: "services_restart" };
  } else if (extOffered) {
    extension = { active: extActive, kind: "available", version: extOffered, effect: "services_restart" };
  } else {
    extension = { active: extActive, kind: "up_to_date", version: "", effect: "" };
  }

  const osActive = image.booted || "";
  const osPending = pendingVersion(image);
  const osStaged = image.available[0] ?? "";
  const releaseOs = image.release.image || (availableRelease(image) ? image.release.latest : "");
  const osOffered = releaseOs && osActive && compareVersions(releaseOs, osActive) > 0 ? releaseOs : "";

  let osImage: ComponentRowState;
  if (image.fell_back_from) {
    osImage = { active: osActive, kind: "failed", version: image.fell_back_from, effect: "fallback_active" };
  } else if (osPending) {
    osImage = { active: osActive, kind: "pending_reboot", version: osPending, effect: "host_reboot" };
  } else if (osStaged) {
    osImage = { active: osActive, kind: "staged", version: osStaged, effect: "host_reboot" };
  } else if (osOffered) {
    osImage = { active: osActive, kind: "available", version: osOffered, effect: "host_reboot" };
  } else {
    osImage = { active: osActive, kind: "up_to_date", version: "", effect: "" };
  }

  return { extension, osImage };
}

export type HeroRunPhase = "downloading" | "staging" | "installing" | "restarting" | "rolling_back";

export type HeroState =
  | { mode: "running"; phase: HeroRunPhase; version: string }
  | { mode: "waiting"; version: string; reboot: boolean }
  | { mode: "failed_deploy"; kind: CoreDeploy["kind"]; result: CoreDeploy["result"]; version: string }
  | { mode: "pending_reboot"; version: string; osVersion: string; extVersion: string }
  | { mode: "pending_restart"; version: string }
  | { mode: "staged"; version: string; reboot: boolean }
  | { mode: "available"; version: string; reboot: boolean | undefined }
  | { mode: "check_failed"; version: string }
  | { mode: "current"; version: string };

/** Derives the primary Release Hero state from host status, live operations, and queued jobs. */
export function heroState(
  image: ImageStatus,
  activeDeploy: CoreDeploy | undefined,
  failedDeploy: CoreDeploy | undefined,
  hasQueuedUpdate: boolean,
  away = false,
): HeroState {
  const staged = updateOf(image);
  const offered = availableRelease(image);
  const running = runningVersion(image);
  const pendingOs = pendingVersion(image);
  const pendingExtReboot = image.core.pending_reboot || "";
  const pendingExtRestart = image.core.pending_restart || "";

  if (activeDeploy && activeDeploy.kind !== "build" && activeDeploy.result === "running") {
    let phase: HeroRunPhase;
    if (activeDeploy.rolling_back) {
      phase = "rolling_back";
    } else if (activeDeploy.kind === "download") {
      phase = activeDeploy.step === "prepare" ? "staging" : "downloading";
    } else if (away || activeDeploy.step === "restart") {
      phase = "restarting";
    } else {
      phase = "installing";
    }
    const version = activeDeploy.version || staged?.version || offered || pendingOs || running;
    return { mode: "running", phase, version };
  }

  if (hasQueuedUpdate) {
    const version = staged?.version || offered || running;
    return { mode: "waiting", version, reboot: staged?.reboot ?? false };
  }

  if (failedDeploy && failedDeploy.kind !== "build") {
    const version = failedDeploy.version || staged?.version || offered || running;
    return { mode: "failed_deploy", kind: failedDeploy.kind, result: failedDeploy.result, version };
  }

  if (image.pending_reboot) {
    const version =
      pendingExtReboot && pendingOs
        ? compareVersions(pendingExtReboot, pendingOs) > 0
          ? pendingExtReboot
          : pendingOs
        : pendingExtReboot || pendingOs || running;
    return { mode: "pending_reboot", version, osVersion: pendingOs, extVersion: pendingExtReboot };
  }

  if (pendingExtRestart) {
    return { mode: "pending_restart", version: pendingExtRestart };
  }

  if (staged) {
    return { mode: "staged", version: staged.version, reboot: staged.reboot };
  }

  if (offered) {
    return { mode: "available", version: offered, reboot: releaseReboot(image) };
  }

  if (image.release.error) {
    return { mode: "check_failed", version: running };
  }

  return { mode: "current", version: running };
}

/** Step status entries shown inline under the progress bar (completed steps + current active step). */
export function activeStepPills(d: CoreDeploy, away = false): { id: DeployStep; state: "done" | "running" }[] {
  const restartIdx = d.steps.indexOf("restart");
  const cur = Math.max(deployStep(d), away && restartIdx >= 0 ? restartIdx : 0);
  const out: { id: DeployStep; state: "done" | "running" }[] = [];
  for (let i = 0; i < d.steps.length; i++) {
    if (i < cur) out.push({ id: d.steps[i]!, state: "done" });
    else if (i === cur) out.push({ id: d.steps[i]!, state: "running" });
  }
  return out;
}
