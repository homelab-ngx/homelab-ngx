import { describe, expect, it } from "vitest";
import {
  type CoreDeploy,
  type ImageStatus,
  activeStepPills,
  compareVersions,
  componentStates,
  deployError,
  deployNotice,
  deployRows,
  deployShare,
  deployStep,
  headline,
  heroState,
  installedSummary,
  releaseReboot,
  runningVersion,
  stepsOf,
  typicalSeconds,
  updateOf,
} from "./core.ts";

const stepsFor: Record<string, CoreDeploy["steps"]> = {
  build: ["fetch", "build", "prepare"],
  download: ["verify", "download", "prepare"],
  "core-update": ["apply", "restart", "health"],
  "image-update": ["install"],
  install: ["install", "apply", "restart", "health"],
};

const d = (over: Partial<CoreDeploy>): CoreDeploy => ({
  id: 1,
  kind: "core-update",
  rev: "",
  phase: "Starting",
  steps: stepsFor[over.kind ?? "core-update"]!,
  result: "running",
  reason: "",
  failed_units: [],
  started_at: "2026-11-16T12:00:00Z",
  finished_at: null,
  log: "",
  ...over,
});

describe("deployStep", () => {
  it("follows the step the daemon names, whatever its phase says", () => {
    expect(deployStep(d({ phase: "Starting" }))).toBe(0);
    expect(deployStep(d({ step: "restart", phase: "reworded" }))).toBe(1);
    expect(deployStep(d({ step: "health" }))).toBe(2);
  });
  it("marks every step done once healthy", () => {
    expect(deployStep(d({ step: "health", result: "healthy" }))).toBe(3);
    expect(deployStep(d({ kind: "image-update", step: "install", result: "healthy" }))).toBe(1);
  });
  it("stops on the health check when it went back", () => {
    expect(deployStep(d({ step: "health", rolling_back: true }))).toBe(2);
    expect(deployStep(d({ step: "health", rolling_back: true, result: "rolled_back" }))).toBe(2);
  });
  it("stops on the build when that failed", () => {
    expect(deployStep(d({ kind: "build", step: "build", result: "build_failed" }))).toBe(1);
  });
});

describe("stepsOf, deployError and deployNotice", () => {
  it("gives distinct steps to each update operation", () => {
    expect(stepsOf(d({ kind: "download" }))).toEqual(["Verify Signature", "Download", "Prepare"]);
    expect(stepsOf(d({ kind: "build" }))).toEqual(["Fetch", "Build", "Prepare"]);
    expect(stepsOf(d({ kind: "image-update" }))).toEqual(["Install"]);
    expect(stepsOf(d({ kind: "core-update" }))).toEqual(["Apply Live Extension", "Restart", "Health Check"]);
    expect(stepsOf(d({ kind: "install" }))).toEqual(["Install", "Apply Live Extension", "Restart", "Health Check"]);
  });
  it("says nothing changed when the build failed", () => {
    expect(deployError(d({ result: "build_failed" }))).toMatch(/No host components changed/);
  });
  it("returns structured notices for healthy outcomes", () => {
    expect(deployNotice(d({ kind: "download", unchanged: true, result: "healthy" }))).toEqual({ code: "image_up_to_date" });
    expect(deployNotice(d({ kind: "download", unchanged: true, result: "healthy" }), img({ available: ["0.2.3"] }))).toEqual({
      code: "already_ready",
      version: "0.2.3",
    });
    expect(deployNotice(d({ kind: "download", version: "0.2.3", result: "healthy" }))).toEqual({
      code: "downloaded",
      version: "0.2.3",
    });
    expect(deployNotice(d({ kind: "build", unchanged: true, rev: "abcdef123456", result: "healthy" }))).toEqual({
      code: "already_on_main",
      rev: "abcdef123456",
    });
    expect(deployNotice(d({ kind: "build", version: "0.2.3", result: "healthy" }))).toEqual({
      code: "built",
      version: "0.2.3",
    });
    expect(deployNotice(d({ kind: "image-update", version: "0.2.3", result: "healthy" }))).toEqual({
      code: "installed",
      version: "0.2.3",
    });
  });
});

const img = (over: Partial<ImageStatus> = {}): ImageStatus => ({
  booted: "0.2.2",
  installed: [
    { version: "0.2.2", state: "booted" },
    { version: "0.1.0", state: "good" },
  ],
  available: [],
  pending_reboot: false,
  core: { active: "0.2.2", installed: ["0.2.2"], available: [] },
  source: "",
  release: { url: "", latest: "0.2.2", checked_at: null },
  ...over,
});

describe("versions on an image host", () => {
  it("orders versions as the daemon does", () => {
    const sorted = ["0.1.1", "0.1.0.202611190130", "0.0.202611181531", "0.1.0"].sort(compareVersions);
    expect(sorted).toEqual(["0.0.202611181531", "0.1.0", "0.1.0.202611190130", "0.1.1"]);
  });
  it("shows the newer of the image and the core as the running version", () => {
    expect(runningVersion(img({ booted: "0.0.202611182048", core: { active: "0.0.202611182129", installed: [], available: [] } }))).toBe("0.0.202611182129");
    expect(runningVersion(img({ core: { active: "", installed: [], available: [] } }))).toBe("0.2.2");
  });
  it("says before the download whether the newest release needs a reboot", () => {
    const rel = (latest: string, image?: string) => ({ url: "", latest, checked_at: null, ...(image ? { image } : {}) });
    // A core-only release reuses the booted image.
    expect(releaseReboot(img({ release: rel("0.2.3", "0.2.2") }))).toBe(false);
    expect(releaseReboot(img({ booted: "0.2.1", installed: [], release: rel("0.2.3", "0.2.1") }))).toBe(false);
    expect(releaseReboot(img({ release: rel("0.2.3", "0.2.3") }))).toBe(true);
    // Unknown image, nothing to download, or already downloaded: nothing to say.
    expect(releaseReboot(img({ release: rel("0.2.3") }))).toBeUndefined();
    expect(releaseReboot(img({ release: rel("0.2.2", "0.2.2") }))).toBeUndefined();
    expect(releaseReboot(img({ available: ["0.2.3"], release: rel("0.2.3", "0.2.3") }))).toBeUndefined();
  });
  it("takes the newest download as the update; a new image needs a reboot", () => {
    expect(updateOf(img())).toBeNull();
    expect(updateOf(img({ available: ["0.2.3", "0.2.1"] }))).toEqual({ version: "0.2.3", reboot: true });
    expect(updateOf(img({ core: { active: "0.2.2", installed: [], available: ["0.2.3"] } }))).toEqual({ version: "0.2.3", reboot: false });
  });
  it("says first what waits: a reboot, an update, an available release, or nothing", () => {
    expect(headline(img())).toEqual({ tone: "ok", state: "Up to date", version: "" });
    expect(headline(img({ release: { url: "", latest: "0.2.3", checked_at: null } }))).toEqual({
      tone: "info",
      state: "Update available",
      version: "0.2.3",
    });
    expect(headline(img({ available: ["0.2.3"] }))).toEqual({ tone: "info", state: "Staged", version: "0.2.3", reboot: true });
    expect(headline(img({ core: { active: "0.2.2", installed: [], available: ["0.2.3"] } })).reboot).toBe(false);
    const waiting = img({ pending_reboot: true, available: ["0.2.4"], installed: [{ version: "0.2.3", state: "pending" }, { version: "0.2.2", state: "booted" }] });
    expect(headline(waiting)).toEqual({ tone: "info", state: "Pending reboot", version: "0.2.3" });
  });
  it("omits the installed summary in the normal two-slot state", () => {
    expect(installedSummary(img())).toBe("");
    expect(
      installedSummary(
        img({
          pending_reboot: true,
          installed: [
            { version: "0.2.3", state: "pending" },
            { version: "0.2.2", state: "booted" },
          ],
        }),
      ),
    ).toBe("Pending reboot: 0.2.3");
  });
});

describe("an operation's bars", () => {
  const start = "2026-11-23T10:00:00Z";
  const t0 = Date.parse(start);
  const build = (over: Partial<CoreDeploy> = {}) => d({ id: 9, kind: "build", step: "build", phase: "Build", result: "running", started_at: start, finished_at: null, ...over });

  it("gives each step a row with its own bar", () => {
    expect(deployRows(build()).map((r) => `${r.name}:${r.bar}`)).toEqual(["Fetch:full", "Build:run", "Prepare:empty"]);
    expect(deployRows(build({ result: "build_failed" })).map((r) => r.word)).toEqual(["Completed", "Failed", "Waiting"]);
  });

  it("moves with the clock inside its step, using the last build's time", () => {
    const last = build({ id: 8, result: "healthy", started_at: "2026-11-22T10:00:00Z", finished_at: "2026-11-22T10:10:00Z" });
    expect(typicalSeconds(build(), [build(), last])).toBe(600);
    // Five minutes into a ten-minute build, on its second step of three.
    expect(deployShare(build(), t0 + 300_000, 600)).toBeCloseTo(0.5);
    // Past the build's time, it stays inside the step it is on.
    expect(deployShare(build(), t0 + 3_600_000, 600)).toBeCloseTo(2 / 3 - 0.02);
    expect(deployShare(build(), t0, 600)).toBeCloseTo(1 / 3 + 0.02);
    expect(deployShare(build(), t0)).toBeCloseTo(0.5);
    expect(deployShare(build({ result: "healthy" }), t0)).toBe(1);
  });
});

describe("componentStates and heroState", () => {
  it("reports Live Extension and OS Image independently when one fails", () => {
    const extFailed = componentStates(
      img({
        booted: "0.7.12",
        core: { active: "0.7.18", running: "0.7.18", fell_back_from: "0.7.19", installed: ["0.7.19", "0.7.18"], available: [] },
        release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: null },
      }),
    );
    expect(extFailed.extension).toEqual({ active: "0.7.18", kind: "failed", version: "0.7.19", effect: "rolled_back" });
    expect(extFailed.osImage).toEqual({ active: "0.7.12", kind: "up_to_date", version: "", effect: "" });

    const osFailed = componentStates(
      img({
        booted: "0.7.12",
        fell_back_from: "0.7.19",
        installed: [
          { version: "0.7.19", state: "bad" },
          { version: "0.7.12", state: "booted" },
        ],
        core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18"], available: [] },
        release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: null },
      }),
    );
    expect(osFailed.osImage).toEqual({ active: "0.7.12", kind: "failed", version: "0.7.19", effect: "fallback_active" });
    expect(osFailed.extension).toEqual({ active: "0.7.18", kind: "up_to_date", version: "", effect: "" });
  });

  it("prioritizes running, queued, failed, pending, staged, available, check_failed, and current states", () => {
    const offered = img({ release: { url: "", latest: "0.2.3", image: "0.2.3", checked_at: null } });
    expect(heroState(offered, d({ kind: "download", version: "0.2.3", step: "download" }), undefined, false)).toEqual({
      mode: "running",
      phase: "downloading",
      version: "0.2.3",
    });
    expect(heroState(offered, d({ kind: "download", version: "0.2.3", step: "prepare" }), undefined, false)).toEqual({
      mode: "running",
      phase: "staging",
      version: "0.2.3",
    });
    expect(heroState(offered, undefined, undefined, true)).toEqual({ mode: "waiting", version: "0.2.3", reboot: false });
    expect(heroState(offered, undefined, d({ kind: "download", version: "0.2.3", result: "failed" }), false)).toEqual({
      mode: "failed_deploy",
      kind: "download",
      result: "failed",
      version: "0.2.3",
    });
    expect(heroState(offered, undefined, undefined, false)).toEqual({ mode: "available", version: "0.2.3", reboot: true });
    expect(
      heroState(img({ release: { url: "", latest: "0.2.2", checked_at: null, error: "offline" } }), undefined, undefined, false),
    ).toEqual({ mode: "check_failed", version: "0.2.2" });
    expect(heroState(img(), undefined, undefined, false)).toEqual({ mode: "current", version: "0.2.2" });
  });

  it("shows completed and active step pills only", () => {
    expect(activeStepPills(d({ kind: "download", step: "download" }))).toEqual([
      { id: "verify", state: "done" },
      { id: "download", state: "running" },
    ]);
    expect(activeStepPills(d({ kind: "download", step: "prepare" }))).toEqual([
      { id: "verify", state: "done" },
      { id: "download", state: "done" },
      { id: "prepare", state: "running" },
    ]);
  });
});
