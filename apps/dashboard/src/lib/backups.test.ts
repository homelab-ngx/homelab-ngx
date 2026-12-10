import { describe, expect, it } from "vitest";
import { clock } from "./clock.svelte.ts";
import {
  backupState,
  byDestination,
  covers,
  dayMarks,
  describeKeep,
  destinationDraft,
  destinationInput,
  destinationProblem,
  draftOf,
  draftProblem,
  ignoredFolders,
  inputOf,
  KEEP_PRESETS,
  parseSchedule,
  percent,
  presetOf,
  scheduleInfo,
  toCron,
  timeLimitLabel,
  uncovered,
  type Backup,
  type Coverage,
  type Destination,
  type Run,
  type RunItem,
  allTicked,
  newSource,
  selectableFolders,
  tickFolders,
  type SourceDraft,
} from "./backups.ts";

const run = (result: Run["result"]): Run =>
  ({ id: 1, backup_id: 1, backup_name: "b", trigger: "cron", started_at: "", finished_at: "", result, error: "", files: 0, bytes: 0 }) as Run;

const backup = (over: Partial<Backup> = {}): Backup =>
  ({
    id: 1,
    name: "Homelab",
    enabled: true,
    schedule: "0 4 * * *",
    bwlimit: "",
    transfers: 0,
    healthcheck_url: "",
    sources: [],
    destinations: [],
    last_run: null,
    last_success: null,
    next_run: null,
    overdue: false,
    running: false,
    created_at: "",
    updated_at: "",
    ...over,
  }) as Backup;

describe("schedule", () => {
  it("reads daily, weekly, manual and custom cron", () => {
    expect(parseSchedule("30 4 * * *")).toMatchObject({ mode: "daily", time: "04:30" });
    expect(parseSchedule("0 23 * * 7")).toMatchObject({ mode: "weekly", time: "23:00", weekday: 0 });
    expect(parseSchedule("")).toMatchObject({ mode: "manual" });
    expect(parseSchedule("0 */6 * * *")).toMatchObject({ mode: "custom", cron: "0 */6 * * *" });
    expect(parseSchedule("0 4 1 * *").mode).toBe("custom");
    expect(parseSchedule("99 4 * * *").mode).toBe("custom");
  });

  it("writes the cron back unchanged", () => {
    for (const c of ["30 4 * * *", "5 0 * * 3", "", "0 */6 * * *"]) expect(toCron(parseSchedule(c))).toBe(c);
    expect(toCron({ mode: "weekly", time: "07:05", weekday: 1, cron: "" })).toBe("5 7 * * 1");
  });

  it("parses common cron shapes into structured schedule info", () => {
    expect(scheduleInfo("0 4 * * *")).toEqual({ kind: "daily", time: "04:00" });
    expect(scheduleInfo("0 4 * * 1")).toEqual({ kind: "weekly", weekday: 1, time: "04:00" });
    expect(scheduleInfo("")).toEqual({ kind: "manual" });
    expect(scheduleInfo("30 2 1 * *")).toEqual({ kind: "monthly", day: 1, time: "02:30" });
    expect(scheduleInfo("30 02 1 * *")).toEqual({ kind: "monthly", day: 1, time: "02:30" });
    expect(scheduleInfo("0 3 22 * *")).toEqual({ kind: "monthly", day: 22, time: "03:00" });
    expect(scheduleInfo("0 3 12 * *")).toEqual({ kind: "monthly", day: 12, time: "03:00" });
    expect(scheduleInfo("0 3 * * 1-5")).toEqual({ kind: "weekdays", time: "03:00" });
    expect(scheduleInfo("0 3 * * 6,0")).toEqual({ kind: "weekends", time: "03:00" });
    expect(scheduleInfo("0 3 * * 0,6")).toEqual({ kind: "weekends", time: "03:00" });
    expect(scheduleInfo("0 3 * * 5,1,3")).toEqual({ kind: "days", weekdays: [1, 3, 5], time: "03:00" });
    expect(scheduleInfo("0 3 * * 0-6")).toEqual({ kind: "daily", time: "03:00" });
    expect(scheduleInfo("0 * * * *")).toEqual({ kind: "hourly", minute: 0 });
    expect(scheduleInfo("15 * * * *")).toEqual({ kind: "hourly", minute: 15 });
    expect(scheduleInfo("0 */6 * * *")).toEqual({ kind: "every_hours", hours: 6 });
    expect(scheduleInfo("@hourly")).toEqual({ kind: "hourly", minute: 0 });
    expect(scheduleInfo("@daily")).toEqual({ kind: "daily", time: "00:00" });
    expect(scheduleInfo("@monthly")).toEqual({ kind: "monthly", day: 1, time: "00:00" });
    expect(scheduleInfo("0 3 1 1 *")).toEqual({ kind: "raw", cron: "0 3 1 1 *" });
    expect(scheduleInfo("0 3 1 * 1")).toEqual({ kind: "raw", cron: "0 3 1 * 1" });
    expect(scheduleInfo("*/5 * * * *")).toEqual({ kind: "raw", cron: "*/5 * * * *" });
    expect(scheduleInfo("0 3 * * 5-1")).toEqual({ kind: "raw", cron: "0 3 * * 5-1" });
  });
});

describe("keep", () => {
  it("names the preset its numbers are", () => {
    expect(presetOf(KEEP_PRESETS.short.keep)).toBe("short");
    expect(presetOf({ daily: 7, weekly: 4, monthly: 6, yearly: 0 })).toBe("standard");
    expect(presetOf({ daily: 7, weekly: 4, monthly: 6, yearly: 3 })).toBe("long");
    expect(presetOf({ daily: 1, weekly: 0, monthly: 0, yearly: 0 })).toBe("custom");
  });
  it("says it in words", () => {
    expect(describeKeep(KEEP_PRESETS.standard.keep)).toBe("7 daily, 4 weekly, 6 monthly");
    expect(describeKeep({ daily: 0, weekly: 0, monthly: 0, yearly: 0 })).toBe("Every snapshot");
  });
});

describe("backupState", () => {
  it("puts running first, then off, then the last result", () => {
    expect(backupState(backup({ running: true, enabled: false })).label).toBe("running");
    expect(backupState(backup({ enabled: false, last_run: run("failure") })).label).toBe("off");
    expect(backupState(backup({ last_run: run("failure"), overdue: true }))).toEqual({ tone: "bad", label: "failed" });
    expect(backupState(backup({ last_run: run("partial") })).label).toBe("partial");
    expect(backupState(backup({ last_run: run("success"), overdue: true })).label).toBe("overdue");
    expect(backupState(backup({ last_run: run("success") }))).toEqual({ tone: "ok", label: "ok" });
    expect(backupState(backup()).label).toBe("never run");
  });
});

describe("covers", () => {
  it("counts by kind", () => {
    expect(covers([{ kind: "core" }, { kind: "stack" }, { kind: "stack" }, { kind: "path" }])).toBe("Server settings, 2 stack folders, 1 other folder");
    expect(covers([])).toBe("Nothing yet");
  });
});

describe("progress and items", () => {
  it("has no percent while the total is unknown", () => {
    expect(percent(5, 0)).toBeNull();
    expect(percent(50, 200)).toBe(25);
    expect(percent(300, 200)).toBe(100);
  });
  it("groups a run's items under their destination", () => {
    const item = (kind: RunItem["kind"], destination: string, label = ""): RunItem => ({ kind, destination, label }) as RunItem;
    const g = byDestination([item("destination", "b2"), item("folder", "b2", "a"), item("folder", "disk", "a"), item("folder", "b2", "b")]);
    expect(g.map((x) => [x.name, !!x.destination, x.folders.length])).toEqual([
      ["b2", true, 2],
      ["disk", false, 1],
    ]);
  });
});

describe("backup draft", () => {
  it("round-trips a backup into its request", () => {
    const b = backup({
      schedule: "0 4 * * 1",
      destinations: [{ id: 3, name: "b2", kind: "s3", ready: true }],
      sources: [
        { kind: "core", stack: "", folder: "", path: "", remote_path: null, size_only: false, excludes: [], declared_excludes: [], label: "Core", host_path: "", problem: "" },
        { kind: "stack", stack: "immich", folder: "UPLOAD_DIR", path: "", remote_path: "", size_only: true, excludes: [{ pattern: "/thumbs/**", reason: "rebuilt" }], declared_excludes: [], label: "", host_path: "", problem: "" },
      ],
    });
    expect(inputOf(draftOf(b))).toEqual({
      name: "Homelab",
      enabled: true,
      schedule: "0 4 * * 1",
      bwlimit: "",
      transfers: 0,
      healthcheck_url: "",
      destination_ids: [3],
      sources: [
        { kind: "core", excludes: [], size_only: false },
        { kind: "stack", stack: "immich", folder: "UPLOAD_DIR", remote_path: "", size_only: true, excludes: [{ pattern: "/thumbs/**", reason: "rebuilt" }] },
      ],
    });
  });

  it("keeps the host's path for an empty folder at the destination, and reads / as its top", () => {
    const d = draftOf(null);
    const at = (remote: string) => inputOf({ ...d, sources: [{ kind: "path", stack: "", folder: "", path: "/pool/x", remote, sizeOnly: false, excludes: [] }] }).sources?.[0]?.remote_path;
    expect(at(" ")).toBeUndefined();
    expect(at("/")).toBe("");
    expect(at("/photos/")).toBe("photos");
    const stored = backup({ sources: [{ kind: "path", stack: "", folder: "", path: "/pool/x", remote_path: "", size_only: false, excludes: [], declared_excludes: [], label: "", host_path: "", problem: "" }] });
    expect(draftOf(stored).sources[0]!.remote).toBe("/");
  });

  it("drops blank folders and blank patterns, and defaults to daily", () => {
    const d = draftOf(null);
    expect(toCron(d.schedule)).toBe("0 4 * * *");
    d.name = " Photos ";
    d.sources.push({ kind: "path", stack: "", folder: "", path: " ", remote: "", sizeOnly: false, excludes: [] });
    d.sources.push({ kind: "path", stack: "", folder: "", path: "/pool/x", remote: "", sizeOnly: false, excludes: [{ pattern: " ", reason: "" }] });
    expect(inputOf(d).sources).toEqual([{ kind: "path", path: "/pool/x", excludes: [], size_only: false }]);
    expect(inputOf(d).name).toBe("Photos");
  });

  it("names what stops a save", () => {
    const d = draftOf(null);
    expect(draftProblem(d)).toMatch(/Name/);
    d.name = "x";
    expect(draftProblem(d)).toBe("");
    d.schedule = { mode: "custom", time: "", weekday: 0, cron: "daily" };
    expect(draftProblem(d)).toMatch(/five parts/);
  });
});

describe("uncovered and ignored", () => {
  it("excludes stopped stacks and ignored folders from uncovered and lists ignored folders", () => {
    const c: Coverage = {
      uncovered: 1,
      warn: true,
      stacks: [
        {
          stack: "immich",
          running: true,
          prepare: "",
          folders: [
            { key: "A", label: "Library", host_path: "/p", excludes: [], problem: "", covered_by: [], ignored: false },
            { key: "B", label: "Dumps", host_path: "/d", excludes: [], problem: "", covered_by: ["Homelab"], ignored: false },
            { key: "C", label: "Cache", host_path: "/c", excludes: [], problem: "", covered_by: [], ignored: true },
          ],
        },
        {
          stack: "stopped",
          running: false,
          prepare: "",
          folders: [{ key: "S", label: "State", host_path: "/s", excludes: [], problem: "", covered_by: [], ignored: false }],
        },
      ],
    };
    expect(uncovered(c)).toEqual([{ stack: "immich", key: "A", label: "Library" }]);
    expect(ignoredFolders(c)).toEqual([{ stack: "immich", key: "C", label: "Cache" }]);
    expect(uncovered(undefined)).toEqual([]);
    expect(ignoredFolders(undefined)).toEqual([]);
    // With the warning off in the backup settings, nothing is reported missing.
    expect(uncovered({ ...c, warn: false })).toEqual([]);
  });
});

describe("destination draft", () => {
  const stored = {
    id: 1,
    name: "b2",
    kind: "s3",
    s3: { endpoint: "https://s3.example.com", region: "", bucket: "bk", prefix: "", access_key_id: "AK" },
    delete_removed: true,
    keep: { daily: 0, weekly: 0, monthly: 0, yearly: 0 },
    password_confirmed: false,
    used_by: [],
    created_at: "",
    updated_at: "",
  } as Destination;

  it("leaves a blank secret out on an edit, so the stored one stays", () => {
    const d = destinationDraft(stored);
    expect(destinationProblem(d, false)).toBe("");
    expect(destinationInput(d).s3).toEqual({ endpoint: "https://s3.example.com", region: "", bucket: "bk", prefix: "", access_key_id: "AK" });
    expect(destinationInput(d).delete_removed).toBe(true);
    expect(destinationProblem(d, true)).toMatch(/Secret access key/);
  });

  it("sends a restic password only for an existing repository, and credentials only when edited", () => {
    const d = destinationDraft(null);
    Object.assign(d, { name: "disk", kind: "restic", repository: "/mnt/repo", password: "typed" });
    d.env = [{ name: "B2_ACCOUNT_KEY", value: "k" }, { name: " ", value: "x" }];
    expect(destinationInput(d).restic).toEqual({ repository: "/mnt/repo", env: { B2_ACCOUNT_KEY: "k" } });
    expect(destinationInput(d).keep).toEqual(KEEP_PRESETS.standard.keep);
    d.existing = true;
    expect(destinationInput(d).restic?.password).toBe("typed");
    d.env = null;
    expect(destinationInput(d).restic).not.toHaveProperty("env");
  });
});

describe("dayMarks", () => {
  const r = (id: number, started: Date, result: Run["result"], bytes = 0): Run => ({
    id,
    backup_id: 1,
    backup_name: "b",
    trigger: "cron",
    started_at: started.toISOString(),
    finished_at: result === "running" ? null : new Date(started.getTime() + 90_000).toISOString(),
    result,
    error: "",
    files: 0,
    bytes,
  });
  const now = new Date(2026, 10, 16, 12, 0);

  it("gives 14 days, oldest first, today last", () => {
    const m = dayMarks([], now);
    expect(m).toHaveLength(14);
    expect(m[0]!.key).toBe("2026-11-03");
    expect(m[13]!.key).toBe("2026-11-16");
    expect(m.every((d) => d.tone === "none" && d.run === null)).toBe(true);
    expect(m[13]!.label).toBe("16 Nov: did not run");
  });

  it("puts a run on the local day it started", () => {
    // 23:30 and 00:30 local are different days whatever the UTC date is.
    const m = dayMarks([r(1, new Date(2026, 10, 14, 23, 30), "success"), r(2, new Date(2026, 10, 15, 0, 30), "failure")], now);
    expect(m.find((d) => d.key === "2026-11-14")!.run!.id).toBe(1);
    expect(m.find((d) => d.key === "2026-11-15")!.run!.id).toBe(2);
  });

  it("takes the day's latest result and opens that run", () => {
    const day = (h: number) => new Date(2026, 10, 15, h);
    const m = dayMarks([r(3, day(20), "failure"), r(1, day(4), "success"), r(2, day(12), "partial")], now);
    const d = m.find((x) => x.key === "2026-11-15")!;
    expect(d.tone).toBe("bad");
    expect(d.run!.id).toBe(3);
    expect(d).toMatchObject({ label: "15 Nov: Failed", runs: 3 });
  });

  it("shows a day as good when its latest run succeeded", () => {
    const day = (h: number) => new Date(2026, 10, 16, h);
    for (const before of ["cancelled", "failure", "partial", "unknown"] as const) {
      const d = dayMarks([r(1, day(4), before), r(2, day(5), "success")], now)[13]!;
      expect(d).toMatchObject({ tone: "ok", label: "16 Nov: OK", runs: 2 });
      expect(d.run!.id).toBe(2);
    }
  });

  it("shows a day by its latest run when that one went worse", () => {
    const day = (h: number) => new Date(2026, 10, 16, h);
    const after = (res: Run["result"]) => dayMarks([r(1, day(4), "success"), r(2, day(5), res)], now)[13]!;
    expect(after("cancelled")).toMatchObject({ tone: "warn", label: "16 Nov: Stopped", runs: 2 });
    expect(after("partial")).toMatchObject({ tone: "warn", label: "16 Nov: Partly failed", runs: 2 });
    expect(after("failure")).toMatchObject({ tone: "bad", label: "16 Nov: Failed", runs: 2 });
  });

  it("describes a single run with how long it took and how much it sent", () => {
    const d = dayMarks([r(1, new Date(2026, 10, 16, 4), "success", 212_000_000)], now)[13]!;
    expect(d).toMatchObject({ tone: "ok", label: "16 Nov: OK, 1 min 30 s, 212 MB" });
  });

  it("counts unknown runs as failed, partial as partly failed, and a stopped run as neither", () => {
    const tone = (res: Run["result"]) => dayMarks([r(1, new Date(2026, 10, 16, 4), res)], now)[13]!.tone;
    expect([tone("cancelled"), tone("unknown"), tone("failure"), tone("partial")]).toEqual(["warn", "bad", "bad", "warn"]);
    const day = (h: number) => new Date(2026, 10, 16, h);
    expect(dayMarks([r(1, day(4), "cancelled")], now)[13]!.label).toMatch(/^16 Nov: Stopped/);
    expect(dayMarks([r(1, day(4), "cancelled"), r(2, day(5), "partial")], now)[13]).toMatchObject({ label: "16 Nov: Partly failed", runs: 2 });
    expect(dayMarks([r(1, day(4), "partial"), r(2, day(5), "cancelled")], now)[13]).toMatchObject({ label: "16 Nov: Stopped", runs: 2 });
  });

  it("shows a run in flight over whatever finished before it that day", () => {
    const day = (h: number) => new Date(2026, 10, 16, h);
    for (const before of ["success", "failure", "partial", "cancelled"] as const) {
      expect(dayMarks([r(1, day(4), before), r(2, day(11), "running")], now)[13]).toMatchObject({ tone: "run", label: "16 Nov: Running", runs: 2 });
    }
    expect(dayMarks([r(2, day(11), "running")], now)[13]!.label).toBe("16 Nov: Running");
  });

  it("keeps 14 distinct days across a clock change", () => {
    // Europe's clocks go back on 25 Oct 2026 and forward on 28 Mar 2027; the
    // count is on the calendar, so the time zone of the test run does not matter.
    for (const end of [new Date(2026, 9, 30, 0, 30), new Date(2027, 3, 2, 23, 30), new Date(2026, 10, 5, 12)]) {
      const keys = dayMarks([], end).map((d) => d.key);
      expect(new Set(keys).size).toBe(14);
      expect(keys[13]).toBe(`${end.getFullYear()}-${String(end.getMonth() + 1).padStart(2, "0")}-${String(end.getDate()).padStart(2, "0")}`);
    }
  });

  it("counts days on the host's calendar, not the browser's", () => {
    clock.zone = "Pacific/Auckland";
    try {
      // In Auckland (UTC+13) 10:00 UTC on 16 Nov is 23:00 that day, and 11:30 UTC is 00:30 on 17 Nov.
      const m = dayMarks([r(1, new Date("2026-11-16T10:00:00Z"), "success")], new Date("2026-11-16T11:30:00Z"));
      expect(m[13]!.key).toBe("2026-11-17");
      expect(m[12]).toMatchObject({ key: "2026-11-16", tone: "ok" });
      expect(m[12]!.label).toMatch(/^16 Nov: OK/);
    } finally {
      clock.zone = undefined;
    }
  });

  it("leaves out runs older than the window", () => {
    expect(dayMarks([r(1, new Date(2026, 9, 1, 4), "failure")], now).every((d) => d.tone === "none")).toBe(true);
  });
});

describe("ticking recommended folders", () => {
  const stacks: Coverage["stacks"] = [
    {
      stack: "media",
      running: true,
      prepare: "",
      folders: [
        { key: "/a", label: "A", host_path: "/x/a", excludes: [], problem: "", covered_by: [], ignored: false },
        { key: "/b", label: "B", host_path: "/x/b", excludes: [], problem: "", covered_by: [], ignored: false },
        { key: "GONE", label: "Gone", host_path: "", excludes: [], problem: "the variable has no value", covered_by: [], ignored: false },
      ],
    },
    { stack: "peer", running: true, prepare: "", folders: [{ key: "/p", label: "P", host_path: "/x/p", excludes: [], problem: "", covered_by: [], ignored: false }] },
  ];
  const keys = (list: SourceDraft[]) => list.map((s) => (s.kind === "stack" ? `${s.stack}:${s.folder}` : s.kind));

  it("leaves out a folder that cannot be found", () => {
    expect(selectableFolders(stacks)).toEqual([
      { stack: "media", key: "/a" },
      { stack: "media", key: "/b" },
      { stack: "peer", key: "/p" },
    ]);
  });

  it("selects all, keeping what was ticked and the other sources", () => {
    const core = newSource("core");
    const a = newSource("stack", { stack: "media", folder: "/a", sizeOnly: true });
    const path = newSource("path", { path: "/pool/docs" });
    const all = selectableFolders(stacks);
    const out = tickFolders([core, a, path], all, true, new Map());
    expect(keys(out)).toEqual(["core", "media:/a", "path", "media:/b", "peer:/p"]);
    expect(out[1]).toBe(a);
    expect(allTicked(out, all)).toBe(true);
    expect(allTicked([core, a], all)).toBe(false);
    expect(allTicked(out, [])).toBe(false);
  });

  it("deselects one stack and gives a folder its settings back when it is ticked again", () => {
    const parked = new Map<string, SourceDraft>();
    const a = newSource("stack", { stack: "media", folder: "/a", excludes: [{ pattern: "/tmp/**", reason: "scratch" }] });
    const p = newSource("stack", { stack: "peer", folder: "/p" });
    const core = newSource("core");
    const media = selectableFolders(stacks).filter((f) => f.stack === "media");
    const off = tickFolders([core, a, p], media, false, parked);
    expect(keys(off)).toEqual(["core", "peer:/p"]);
    const on = tickFolders(off, media, true, parked);
    expect(on.find((s) => s.folder === "/a")).toBe(a);
    expect(keys(on)).toEqual(["core", "peer:/p", "media:/a", "media:/b"]);
  });
});

describe("timeLimitLabel", () => {
  it("writes hours as days where it can", () => {
    expect([24, 72, 168, 720, 0, 1, 30].map(timeLimitLabel)).toEqual(["1 day", "3 days", "7 days", "30 days", "No limit", "1 hour", "30 hours"]);
  });
});
