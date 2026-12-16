import { describe, expect, it, vi } from "vitest";
import { api } from "./api/client.ts";
import { deployRows, type CoreDeploy } from "./components/core/core.ts";
import { clock, fetchPower, holdup, phaseRows, powerHref, powerRows, powerView, stepState, timer, titleOf, underWay, type PhaseInput, type PowerInput, type PowerStatus } from "./power.ts";

const status = (p: Partial<PowerStatus> = {}): PowerStatus => ({
  phase: "stopping_stacks",
  action: "reboot",
  steps: [{ kind: "stack", name: "media", state: "working" }],
  busy: [],
  affected_jobs: [],
  frozen: [],
  boot_id: "boot-1",
  expected_seconds: 90,
  ...p,
});

const input = (p: Partial<PowerInput> = {}): PowerInput => ({
  action: "reboot",
  from: "boot-1",
  status: status(),
  reachable: true,
  checked: true,
  now: 100_000,
  expected: 90,
  ...p,
});

describe("powerView", () => {
  it("shows the steps while the daemon stops the host", () => {
    const v = powerView(input());
    expect([v.stage, v.steps.length, v.left]).toEqual(["stopping", 1, 120]);
  });

  it("counts down from when the host went away, 30 s past the last reboot", () => {
    const v = powerView(input({ reachable: false, downSince: 70_000 }));
    expect([v.stage, v.left, v.done]).toEqual(["down", 90, 1 / 4]);
    // The steps it last showed stay on the page.
    expect(v.steps).toHaveLength(1);
  });

  it("keeps checking past the countdown", () => {
    const v = powerView(input({ reachable: false, downSince: -20_000 }));
    expect([v.stage, v.left, v.done]).toEqual(["late", 0, 1]);
  });

  it("is back when the daemon answers from another boot", () => {
    expect(powerView(input({ status: status({ boot_id: "boot-2", phase: "idle" }) })).stage).toBe("back");
  });

  it("is ready once the daemon has handed the host over", () => {
    expect(powerView(input({ status: status({ phase: "going_down" }) })).stage).toBe("ready");
  });

  it("says why a shutdown failed", () => {
    const v = powerView(input({ status: status({ phase: "failed", error: "the reboot did not start" }) }));
    expect([v.stage, v.error]).toEqual(["failed", "the reboot did not start"]);
  });

  it("calls a poweroff done when the daemon is gone", () => {
    expect(powerView(input({ action: "poweroff", reachable: false })).stage).toBe("off");
  });

  it("starts the countdown on a page opened during the reboot", () => {
    const v = powerView(input({ status: undefined, reachable: false, downSince: undefined }));
    expect([v.stage, v.left]).toEqual(["down", 120]);
  });
});

describe("helpers", () => {
  it("sends pages to the power page only while a shutdown runs", () => {
    expect([underWay(status()), underWay(status({ phase: "failed" })), underWay(status({ phase: "idle", action: undefined }))]).toEqual([true, false, false]);
  });

  it("formats the countdown", () => {
    expect([clock(83), clock(9), clock(0), clock(-3)]).toEqual(["1:23", "0:09", "0:00", "0:00"]);
  });

  it("puts what the page needs in its address", () => {
    expect(powerHref("reboot", "boot-1", "/settings/updates")).toBe("/power?action=reboot&from=boot-1&back=%2Fsettings%2Fupdates");
  });

  it("names a step's state", () => {
    expect(stepState({ kind: "backup", name: "Nightly", state: "working" })).toEqual({ tone: "running", word: "stopping" });
    expect(stepState({ kind: "backup", name: "Nightly", state: "done" })).toEqual({ tone: "ok", word: "stopped" });
    expect(stepState({ kind: "backup", name: "Nightly", state: "failed" })).toEqual({ tone: "warn", word: "failed" });
    expect(stepState({ kind: "mount", name: "/var/mnt/tank", state: "failed" })).toEqual({ tone: "warn", word: "busy" });
    expect(stepState({ kind: "stack", name: "media", state: "done" })).toEqual({ tone: "ok", word: "stopped" });
  });

  it("does not guess at a step the host left unfinished", () => {
    const step = { kind: "mount", name: "/var/mnt/tank", state: "working" } as const;
    expect(stepState(step)).toEqual({ tone: "running", word: "unmounting" });
    expect(stepState(step, true)).toEqual({ tone: "idle", word: "not seen" });
    expect(stepState({ ...step, state: "done" }, true)).toEqual({ tone: "ok", word: "unmounted" });
  });
});

describe("holdup", () => {
  const plex = { kind: "stack" as const, name: "players", state: "working" as const, waiting_on: { unit: "plex.service", description: "Plex Media Server", kill_in: 58, stopping_for: 5 } };

  it("names the unit and counts down to its kill", () => {
    expect(holdup(plex)).toEqual({ unit: "plex.service", description: "Plex Media Server", killIn: 58 });
    expect(holdup({ ...plex, waiting_on: { unit: "homelab-stack-players.service", kill_in: 0, stopping_for: 90 } })).toEqual({
      unit: "homelab-stack-players.service",
      description: undefined,
      killIn: 0,
    });
  });

  it("says nothing once the stack stopped or the host is gone", () => {
    expect(holdup({ ...plex, state: "done" })).toBeUndefined();
    expect(holdup(plex, true)).toBeUndefined();
    expect(holdup({ ...plex, waiting_on: undefined })).toBeUndefined();
  });
});

describe("phaseRows", () => {
  const rows = (p: Partial<PhaseInput>) =>
    phaseRows({ action: "reboot", stage: "stopping", phase: "stopping_stacks", sawReady: false, steps: [], ...p }).map((r) => `${r.indent ? "  " : ""}${r.name}${r.version ? ` ${r.version}` : ""}:${r.word}`);
  const stacks = (...states: ("waiting" | "working" | "done" | "failed")[]) => states.map((state, n) => ({ kind: "stack" as const, name: `s${n}`, state }));

  it("lists every phase from the start", () => {
    expect(rows({ stage: "starting", phase: undefined })).toEqual(["Stop Stacks:starting", "Unmount Pools:waiting", "Reboot:waiting", "Back Online:waiting"]);
    expect(rows({ stage: "starting", phase: undefined, install: { past: false, reachable: true }, to: "0.5.0" })).toEqual([
      "Install:starting",
      "Stop Stacks:waiting",
      "Unmount Pools:waiting",
      "Reboot:waiting",
      "Back Online 0.5.0:waiting",
    ]);
  });

  it("counts the stacks stopped, and the pools once they unmount", () => {
    expect(rows({ steps: stacks("done", "working", "waiting") })[0]).toBe("Stop Stacks:1 of 3");
    const mounts = [{ kind: "mount" as const, name: "/var/mnt/tank", state: "working" as const }];
    expect(rows({ phase: "unmounting", steps: [...stacks("done", "done"), ...mounts] }).slice(0, 2)).toEqual(["Stop Stacks:done", "Unmount Pools:0 of 1"]);
  });

  it("gives a stack slow to stop a row of its own, with the kill countdown", () => {
    const slow = { kind: "stack" as const, name: "players", state: "working" as const, waiting_on: { unit: "plex.service", kill_in: 85, stopping_for: 5 } };
    const out = phaseRows({ action: "reboot", stage: "stopping", phase: "stopping_stacks", sawReady: false, steps: [...stacks("done", "working"), slow] });
    expect(out[1]).toMatchObject({ name: "players", indent: true, word: "stopping", wait: { unit: "plex.service", killIn: 85 } });
    expect(out).toHaveLength(5);
  });

  it("keeps a stack that was killed under its group", () => {
    expect(rows({ phase: "unmounting", steps: stacks("done", "failed") }).slice(0, 2)).toEqual(["Stop Stacks:1 killed", "  s1:killed"]);
  });

  it("follows the reboot to the host back", () => {
    expect(rows({ stage: "down", phase: "going_down", sawReady: true, steps: stacks("done") })).toEqual(["Stop Stacks:done", "Unmount Pools:done", "Reboot:rebooting", "Back Online:waiting"]);
    expect(rows({ stage: "late", phase: "going_down", sawReady: true }).at(-2)).toBe("Reboot:late");
    expect(rows({ stage: "back", phase: "going_down", sawReady: true, to: "0.5.0" }).slice(-2)).toEqual(["Reboot:done", "Back Online 0.5.0:back"]);
  });

  it("does not guess at a phase the host left unfinished", () => {
    expect(rows({ stage: "down", phase: "unmounting", steps: stacks("done") }).slice(0, 2)).toEqual(["Stop Stacks:done", "Unmount Pools:not seen"]);
  });

  it("ends a poweroff at off", () => {
    expect(rows({ action: "poweroff", stage: "off", phase: "going_down", sawReady: true }).at(-1)).toBe("Power Off:off");
  });

  it("marks what failed", () => {
    expect(rows({ stage: "failed", phase: "failed" })[1]).toBe("Unmount Pools:failed");
    expect(rows({ stage: "refused", phase: undefined })[0]).toBe("Stop Stacks:failed");
    expect(rows({ stage: "install_failed", install: { past: false, reachable: true } })[0]).toBe("Install:failed");
  });

  it("puts the install first, and keeps the rest waiting while it runs", () => {
    const d = install();
    expect(rows({ stage: "installing", phase: "idle", install: { deploy: d, past: false, reachable: true } }).slice(0, 2)).toEqual(["Install:installing", "Stop Stacks:waiting"]);
    expect(rows({ stage: "installing", phase: "idle", install: { deploy: install({ step: "health", phase: "reworded" }), past: false, reachable: true } })[0]).toBe("Install:checking");
    expect(rows({ stage: "installing", phase: "idle", install: { deploy: install({ step: "health", rolling_back: true, phase: "reworded" }), past: false, reachable: true } })[0]).toBe("Install:going back");
    expect(rows({ stage: "installing", phase: "idle", install: { deploy: d, past: false, reachable: false } })[0]).toBe("Install:restarting");
    expect(rows({ stage: "stopping", install: { past: true, reachable: true }, steps: stacks("working") }).slice(0, 2)).toEqual(["Install:done", "Stop Stacks:0 of 1"]);
  });

  it("shows backups before stacks only when backups are stopping", () => {
    const bk = [{ kind: "backup" as const, name: "Nightly", state: "working" as const }];
    expect(rows({ phase: "stopping_backups", steps: bk })).toEqual([
      "Stop Backups:0 of 1",
      "Stop Stacks:waiting",
      "Unmount Pools:waiting",
      "Reboot:waiting",
      "Back Online:waiting",
    ]);
    expect(rows({ phase: "stopping_stacks", steps: [{ kind: "backup", name: "Nightly", state: "failed" }, ...stacks("working")] }).slice(0, 3)).toEqual([
      "Stop Backups:1 failed",
      "  Nightly:failed",
      "Stop Stacks:0 of 1",
    ]);
  });
});

describe("titleOf", () => {
  it("says what the system is doing, and that it is away", () => {
    expect(titleOf("installing", "reboot", true)).toBe("Updating");
    expect(titleOf("stopping", "reboot", false)).toBe("Rebooting");
    expect(titleOf("down", "reboot", false)).toBe("Rebooting");
    expect(titleOf("late", "reboot", false)).toBe("Offline");
    expect(titleOf("back", "reboot", false)).toBe("Back Online");
    expect(titleOf("stopping", "poweroff", false)).toBe("Shutting Down");
  });
});

const install = (p: Partial<CoreDeploy> = {}): CoreDeploy => ({
  id: 7,
  kind: "install",
  version: "0.5.0",
  rev: "",
  phase: "Install for next reboot",
  steps: ["install", "apply", "restart", "health"],
  step: "install",
  reason: "",
  result: "running",
  log: "",
  failed_units: [],
  started_at: "2026-11-23T10:00:00Z",
  finished_at: null,
  ...p,
});

describe("the request and the install", () => {
  it("is starting until the daemon answers, and refused when it says no", () => {
    expect(powerView(input({ checked: false, status: undefined, reachable: false })).stage).toBe("starting");
    expect(powerView(input({ status: status({ phase: "idle" }) })).stage).toBe("starting");
    const v = powerView(input({ start: { pending: false, error: "An update is already running." } }));
    expect([v.stage, v.error]).toEqual(["refused", "An update is already running."]);
  });

  it("follows the install before the shutdown", () => {
    const idle = status({ phase: "idle", steps: [] });
    expect(powerView(input({ status: idle, install: { past: false } })).stage).toBe("starting");
    expect(powerView(input({ status: idle, install: { deploy: install(), past: false } })).stage).toBe("installing");
    // The install's restart is not the reboot: no countdown starts.
    expect(powerView(input({ status: idle, reachable: false, install: { deploy: install({ step: "restart", phase: "Restart" }), past: false } })).stage).toBe("installing");
    expect(powerView(input({ status: idle, install: { deploy: install({ result: "healthy" }), past: false } })).stage).toBe("starting");
  });

  it("stops at an install that went back", () => {
    const v = powerView(input({ install: { deploy: install({ result: "rolled_back", step: "health", rolling_back: true, phase: "Roll back" }), past: false } }));
    expect([v.stage, v.error]).toEqual(["install_failed", "The update failed to start. The previous version was restored"]);
  });

  it("names the install's steps, the restart included", () => {
    const words = (d: CoreDeploy | undefined, away: boolean) => deployRows(d, away).map((r) => `${r.name}:${r.word}`);
    expect(words(install({ step: "restart", phase: "Restart" }), true)).toEqual([
      "Install:Completed",
      "Apply Live Extension:Completed",
      "Restart:Restarting",
      "Health Check:Waiting",
    ]);
    expect(words(install({ step: "install" }), true)).toEqual([
      "Install:Completed",
      "Apply Live Extension:Completed",
      "Restart:Restarting",
      "Health Check:Waiting",
    ]);
    expect(words(install({ result: "healthy", phase: "Installed 0.5.0; rebooting" }), false)).toEqual([
      "Install:Completed",
      "Apply Live Extension:Completed",
      "Restart:Completed",
      "Health Check:Completed",
    ]);
    expect(words(install({ result: "rolled_back", step: "health", rolling_back: true, phase: "Roll back" }), false)).toEqual([
      "Install:Completed",
      "Apply Live Extension:Completed",
      "Restart:Completed",
      "Health Check:Failed",
    ]);
  });
});

describe("the overall bar", () => {
  const share = (p: Partial<PowerInput>) => powerView(input(p)).share;

  it("moves forward through every stage", () => {
    const shares = [
      share({ checked: false, status: undefined, reachable: false, install: { past: false } }),
      share({ install: { deploy: install({ step: "restart", phase: "Restart" }), past: false } }),
      share({ install: { deploy: install({ result: "healthy" }), past: true }, status: status({ phase: "stopping_backups", steps: [{ kind: "backup", name: "Nightly", state: "working" }] }) }),
      share({ install: { deploy: install({ result: "healthy" }), past: true }, status: status({ phase: "stopping_stacks", steps: [{ kind: "backup", name: "Nightly", state: "done" }, { kind: "stack", name: "media", state: "working" }] }) }),
      share({ install: { past: true }, status: status({ phase: "unmounting", steps: [{ kind: "backup", name: "Nightly", state: "done" }, { kind: "stack", name: "media", state: "done" }, { kind: "mount", name: "/var/mnt/tank", state: "working" }] }) }),
      share({ install: { past: true }, status: status({ phase: "going_down" }) }),
      share({ install: { past: true }, reachable: false, downSince: 70_000 }),
      share({ install: { past: true }, reachable: false, downSince: -100_000 }),
      share({ install: { past: true }, status: status({ boot_id: "boot-2", phase: "idle" }) }),
    ];
    for (let n = 1; n < shares.length; n++) expect(shares[n]).toBeGreaterThan(shares[n - 1]!);
    expect(shares.at(-1)).toBe(1);
  });

  it("gives the countdown most of the bar", () => {
    expect(share({ reachable: false, downSince: 70_000 })).toBeCloseTo(0.3 + 0.67 / 4);
  });
});

describe("the timer and the rows", () => {
  const at = { since: 40_000, now: 100_000, expected: 90 };
  it("counts up, then down while the host is away, then the time over", () => {
    expect(timer(powerView(input()), at)).toEqual({ value: "1:00", label: "elapsed" });
    const down = powerView(input({ reachable: false, downSince: 70_000 }));
    expect(timer(down, { ...at, downSince: 70_000 })).toEqual({ value: "1:30", label: "left" });
    const late = powerView(input({ reachable: false, downSince: -40_000 }));
    expect(timer(late, { ...at, downSince: -40_000 })).toEqual({ value: "+0:20", label: "over" });
  });

  it("offers to force stop a stack only once it has stopped for 15 s, while the host answers", () => {
    const step = { kind: "stack", name: "players", state: "working", waiting_on: { unit: "plex.service", kill_in: 70, stopping_for: 14 } } as const;
    expect(powerRows([step])[0]!.force).toBeUndefined();
    const slow = { ...step, waiting_on: { ...step.waiting_on, stopping_for: 15 } };
    expect(powerRows([slow])[0]!.force).toBe("players");
    expect(powerRows([slow], true)[0]!.force).toBeUndefined();
    expect(powerRows([{ ...slow, state: "failed" }])[0]!.force).toBeUndefined();
  });

  it("shows a stack's holdup on its row, and nothing once the host is gone", () => {
    const step = { kind: "stack" as const, name: "players", state: "working" as const, waiting_on: { unit: "plex.service", kill_in: 5, stopping_for: 85 } };
    expect(powerRows([step])[0]).toMatchObject({ bar: "run", word: "stopping", wait: { unit: "plex.service", killIn: 5 } });
    expect(powerRows([step], true)[0]).toMatchObject({ bar: "unknown", word: "not seen", wait: undefined });
  });
});

describe("reboot recovery edge cases", () => {
  it("treats a new boot_id as back even if the start POST errored mid-flight", () => {
    const v = powerView(
      input({
        status: status({ boot_id: "boot-2", phase: "idle" }),
        start: { pending: false, error: "The daemon could not be reached." },
      }),
    );
    expect(v.stage).toBe("back");
  });

  it("shows Power Off and Back Online rows when a powered-off host returns", () => {
    const out = phaseRows({
      action: "poweroff",
      stage: "back",
      phase: "going_down",
      sawReady: true,
      steps: [],
    }).map((r) => `${r.name}:${r.word}`);
    expect(out.slice(-2)).toEqual(["Power Off:off", "Back Online:back"]);
  });

  it("aborts a hung fetchPower probe after timeoutMs and uses no-store cache", async () => {
    vi.useFakeTimers();
    let seenCache: RequestCache | undefined;
    const spy = vi.spyOn(api, "GET").mockImplementation(((_path: string, opts?: { signal?: AbortSignal; cache?: RequestCache }) => {
      seenCache = opts?.cache;
      return new Promise((_resolve, reject) => {
        opts?.signal?.addEventListener("abort", () => reject(opts.signal?.reason ?? new Error("aborted")), { once: true });
      });
    }) as never);
    try {
      const p = fetchPower({ timeoutMs: 250 });
      const settled = expect(p).rejects.toThrow();
      await vi.advanceTimersByTimeAsync(250);
      await settled;
      expect(seenCache).toBe("no-store");
    } finally {
      spy.mockRestore();
      vi.useRealTimers();
    }
  });
});
