import { describe, expect, it } from "vitest";
import { clock } from "./clock.svelte.ts";
import {
  backupState,
  byDestination,
  covers,
  dayMarks,
  describeKeep,
  describeKeepShort,
  credentialRows,
  destinationDraft,
  destinationInput,
  destinationProbeInput,
  destinationProbeProblem,
  destinationProblem,
  newPasswordProblem,
  draftOf,
  draftProblem,
  ignoredStacks,
  inputOf,
  KEEP_PRESETS,
  parseRecoveryKit,
  repositoryOf,
  repoTypeFor,
  splitRepository,
  switchRepoType,
  parseSchedule,
  percent,
  presetOf,
  probeKey,
  scheduleInfo,
  toCron,
  timeLimitLabel,
  uncovered,
  type Backup,
  type Coverage,
  type Destination,
  type RepoType,
  type Run,
  type RunItem,
  allTicked,
  newSource,
  selectableStacks,
  tickStacks,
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
  it("says it in words and in a short line", () => {
    expect(describeKeep(KEEP_PRESETS.standard.keep)).toBe("7 daily, 4 weekly, 6 monthly");
    expect(describeKeep({ daily: 0, weekly: 0, monthly: 0, yearly: 0 })).toBe("Every snapshot");
    expect(describeKeepShort(KEEP_PRESETS.standard.keep)).toBe("7d, 4w, 6m");
    expect(describeKeepShort({ daily: 0, weekly: 0, monthly: 0, yearly: 0 })).toBe("Every snapshot");
  });
});

describe("backupState", () => {
  it("puts running first, then disabled, then the last result", () => {
    expect(backupState(backup({ running: true, enabled: false })).label).toBe("Running");
    expect(backupState(backup({ enabled: false, last_run: run("failure") })).label).toBe("Disabled");
    expect(backupState(backup({ last_run: run("failure"), overdue: true }))).toEqual({ tone: "bad", label: "Failed" });
    expect(backupState(backup({ last_run: run("partial") })).label).toBe("Partially completed");
    expect(backupState(backup({ last_run: run("success"), overdue: true })).label).toBe("Overdue");
    expect(backupState(backup({ last_run: run("success") }))).toEqual({ tone: "ok", label: "OK" });
    expect(backupState(backup()).label).toBe("Never run");
  });
});

describe("covers", () => {
  it("counts by kind", () => {
    expect(covers([{ kind: "server" }, { kind: "stack" }, { kind: "stack" }, { kind: "path" }])).toBe("Server Settings, 2 stacks, 1 other directory");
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
        { kind: "server", stack: "", skip_folders: [], path: "", remote_path: null, size_only: false, excludes: [], folders: [], label: "Server", host_path: "", problem: "" },
        { kind: "stack", stack: "immich", skip_folders: ["UPLOAD_DIR"], path: "", remote_path: null, size_only: true, excludes: [{ pattern: "/thumbs/**", reason: "rebuilt" }], folders: [], label: "immich", host_path: "", problem: "" },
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
        { kind: "server", excludes: [], size_only: false },
        { kind: "stack", stack: "immich", skip_folders: ["UPLOAD_DIR"], size_only: true, excludes: [{ pattern: "/thumbs/**", reason: "rebuilt" }] },
      ],
    });
  });

  it("keeps the host's path for an empty folder at the destination, and reads / as its top", () => {
    const d = draftOf(null);
    const at = (remote: string) => inputOf({ ...d, sources: [{ kind: "path", stack: "", skipFolders: [], path: "/pool/x", remote, sizeOnly: false, excludes: [] }] }).sources?.[0]?.remote_path;
    expect(at(" ")).toBeUndefined();
    expect(at("/")).toBe("");
    expect(at("/photos/")).toBe("photos");
    const stored = backup({ sources: [{ kind: "path", stack: "", skip_folders: [], path: "/pool/x", remote_path: "", size_only: false, excludes: [], folders: [], label: "", host_path: "", problem: "" }] });
    expect(draftOf(stored).sources[0]!.remote).toBe("/");
  });

  it("drops blank folders and blank patterns, and defaults to daily", () => {
    const d = draftOf(null);
    expect(toCron(d.schedule)).toBe("0 4 * * *");
    d.name = " Photos ";
    d.sources.push({ kind: "path", stack: "", skipFolders: [], path: " ", remote: "", sizeOnly: false, excludes: [] });
    d.sources.push({ kind: "path", stack: "", skipFolders: [], path: "/pool/x", remote: "", sizeOnly: false, excludes: [{ pattern: " ", reason: "" }] });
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
  it("excludes stopped stacks, covered stacks and ignored stacks from uncovered and lists ignored stacks", () => {
    const c: Coverage = {
      uncovered: 1,
      warn: true,
      stacks: [
        {
          stack: "immich",
          running: true,
          prepare: "",
          covered_by: ["Homelab"],
          ignored: false,
          folders: [
            { key: "A", label: "Library", host_path: "/p", excludes: [], problem: "", covered_by: [] },
            { key: "B", label: "Dumps", host_path: "/d", excludes: [], problem: "", covered_by: ["Homelab"] },
          ],
        },
        {
          stack: "notes",
          running: true,
          prepare: "",
          covered_by: [],
          ignored: false,
          folders: [{ key: "/data", label: "Data", host_path: "/n", excludes: [], problem: "", covered_by: [] }],
        },
        {
          stack: "scratch",
          running: true,
          prepare: "",
          covered_by: [],
          ignored: true,
          folders: [],
        },
        {
          stack: "stopped",
          running: false,
          prepare: "",
          covered_by: [],
          ignored: false,
          folders: [{ key: "S", label: "State", host_path: "/s", excludes: [], problem: "", covered_by: [] }],
        },
      ],
    };
    expect(uncovered(c)).toEqual([{ stack: "notes", folders: 1 }]);
    expect(ignoredStacks(c)).toEqual([{ stack: "scratch" }]);
    expect(uncovered(undefined)).toEqual([]);
    expect(ignoredStacks(undefined)).toEqual([]);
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
    last_check: null,
    summary: null,
    created_at: "",
    updated_at: "",
  } as Destination;

  it("leaves a blank secret out on an edit, so the stored one stays", () => {
    const d = destinationDraft(stored);
    expect(destinationProblem(d, false)).toBe("");
    expect(destinationInput(d, false).s3).toEqual({ endpoint: "https://s3.example.com", region: "", bucket: "bk", prefix: "", access_key_id: "AK" });
    expect(destinationInput(d, false).delete_removed).toBe(true);
    expect(destinationProblem(d, true)).toMatch(/Secret access key/);
  });

  it("sends restic intent on create, a chosen or existing password, and omits both on edit", () => {
    const d = destinationDraft(null);
    Object.assign(d, { name: "disk", kind: "restic", repoType: "other", address: "/mnt/repo", password: "" });
    d.env = [{ name: "B2_ACCOUNT_KEY", value: "k" }, { name: " ", value: "x" }];
    expect(destinationInput(d, true).restic).toEqual({ intent: "new", repository: "/mnt/repo", env: { B2_ACCOUNT_KEY: "k" } });
    d.password = "typed";
    expect(destinationProblem(d, true)).toMatch(/12 to 128/);
    d.password = "chosen-password-1";
    expect(destinationProblem(d, true)).toBe("");
    expect(destinationInput(d, true).restic).toEqual({ intent: "new", repository: "/mnt/repo", password: "chosen-password-1", env: { B2_ACCOUNT_KEY: "k" } });
    d.password = "typed";
    expect(destinationInput(d, true).keep).toEqual(KEEP_PRESETS.standard.keep);
    d.intent = "existing";
    expect(destinationInput(d, true).restic).toEqual({ intent: "existing", repository: "/mnt/repo", password: "typed", env: { B2_ACCOUNT_KEY: "k" } });
    expect(destinationProbeInput(d)).toEqual({
      kind: "restic",
      restic: { intent: "existing", repository: "/mnt/repo", password: "typed", env: { B2_ACCOUNT_KEY: "k" } },
    });
    expect(destinationInput(d, false).restic).toEqual({ repository: "/mnt/repo", env: { B2_ACCOUNT_KEY: "k" } });
    d.env = null;
    expect(destinationInput(d, false).restic).not.toHaveProperty("env");
  });

  it("parses a recovery kit and validates probe inputs", () => {
    const kit = [
      "# homelab-ngx backup recovery kit: Offsite",
      "# Without this repository location, credentials and password, the backup cannot be read.",
      "RESTIC_REPOSITORY=b2:bucket:repo",
      "RESTIC_PASSWORD=pw=with=equals",
      "B2_ACCOUNT_ID=id1",
      "B2_ACCOUNT_KEY=key1",
    ].join("\n");
    expect(parseRecoveryKit(kit)).toEqual({
      repository: "b2:bucket:repo",
      password: "pw=with=equals",
      env: [
        { name: "B2_ACCOUNT_ID", value: "id1" },
        { name: "B2_ACCOUNT_KEY", value: "key1" },
      ],
    });
    const d = destinationDraft(null, "existing");
    expect(destinationProbeProblem(d)).toMatch(/Repository/);
    Object.assign(d, { repoType: "local", address: "/mnt/repo", env: [] });
    expect(destinationProbeProblem(d)).toMatch(/password/i);
    d.password = "pw";
    expect(destinationProbeProblem(d)).toBe("");
    const k1 = probeKey(d);
    d.password = "pw2";
    expect(probeKey(d)).not.toBe(k1);
  });
});

describe("restic repository types", () => {
  const parts = (repoType: RepoType, address: string, b2Endpoint = "") => ({ repoType, address, b2Endpoint });

  it("implies the backend prefix and https://", () => {
    expect(repositoryOf(parts("s3", "s3.example.com/bucket/homelab"))).toBe("s3:https://s3.example.com/bucket/homelab");
    expect(repositoryOf(parts("s3", "http://minio.lan:9000/b"))).toBe("s3:http://minio.lan:9000/b");
    expect(repositoryOf(parts("s3", "s3:https://s3.example.com/b"))).toBe("s3:https://s3.example.com/b");
    expect(repositoryOf(parts("rest", "backup.example.com:8000/homelab"))).toBe("rest:https://backup.example.com:8000/homelab");
    expect(repositoryOf(parts("local", " /mnt/usb "))).toBe("/mnt/usb");
    expect(repositoryOf(parts("other", "sftp:u@h:/srv/restic"))).toBe("sftp:u@h:/srv/restic");
    expect(repositoryOf(parts("s3", "  "))).toBe("");
  });

  it("writes B2 as its S3 endpoint, from the host, a URL or the region alone", () => {
    const want = "s3:https://s3.eu-central-003.backblazeb2.com/bucket/homelab";
    expect(repositoryOf(parts("b2", "bucket/homelab", "s3.eu-central-003.backblazeb2.com"))).toBe(want);
    expect(repositoryOf(parts("b2", "/bucket/homelab", "https://s3.eu-central-003.backblazeb2.com/"))).toBe(want);
    expect(repositoryOf(parts("b2", "bucket/homelab", "eu-central-003"))).toBe(want);
    expect(repositoryOf(parts("b2", "bucket/homelab", ""))).toBe("");
  });

  it("splits a stored repository back into what was typed", () => {
    for (const repo of ["s3:https://s3.example.com/b/p", "s3:http://minio.lan/b", "s3:https://s3.us-west-004.backblazeb2.com/b/p", "rest:https://h:8000/r", "/mnt/usb", "sftp:u@h:/r"]) {
      expect(repositoryOf(splitRepository(repo))).toBe(repo);
    }
    expect(splitRepository("s3:https://s3.us-west-004.backblazeb2.com/bucket/homelab")).toEqual(parts("b2", "bucket/homelab", "s3.us-west-004.backblazeb2.com"));
    // restic's native b2: backend is not what the form writes; it is shown as written.
    expect(repoTypeFor("b2:bucket:x", ["B2_ACCOUNT_ID", "B2_ACCOUNT_KEY"])).toEqual(parts("other", "b2:bucket:x"));
    expect(repoTypeFor("s3:https://s3.example.com/b", ["B2_ACCOUNT_ID"])).toEqual(parts("other", "s3:https://s3.example.com/b"));
  });

  // Regression: the B2 key id went into the credential's name field and the
  // daemon refused it as a variable name. The B2 form puts it in a named field.
  it("sends a B2 key id as the S3 access key id", () => {
    const d = destinationDraft(null);
    Object.assign(d, { name: "Backblaze", repoType: "b2", address: "bucket/homelab", b2Endpoint: "eu-central-003" });
    d.env = credentialRows("b2", []);
    expect(destinationProblem(d, true)).toMatch(/credentials are required/);
    d.env = credentialRows("b2", [
      { name: "AWS_ACCESS_KEY_ID", value: "003af0096097f7a0000000013" },
      { name: "AWS_SECRET_ACCESS_KEY", value: "application-key" },
    ]);
    expect(destinationProblem(d, true)).toBe("");
    expect(destinationInput(d, true).restic).toEqual({
      intent: "new",
      repository: "s3:https://s3.eu-central-003.backblazeb2.com/bucket/homelab",
      env: { AWS_ACCESS_KEY_ID: "003af0096097f7a0000000013", AWS_SECRET_ACCESS_KEY: "application-key" },
    });
  });

  it("needs the B2 endpoint", () => {
    const d = destinationDraft(null);
    Object.assign(d, { name: "x", repoType: "b2", address: "bucket/homelab", env: credentialRows("b2", [{ name: "AWS_ACCESS_KEY_ID", value: "a" }, { name: "AWS_SECRET_ACCESS_KEY", value: "b" }]) });
    expect(destinationProblem(d, true)).toMatch(/Repository/);
  });

  it("carries the address and the keys between S3 and B2", () => {
    const d = destinationDraft(null);
    Object.assign(d, { repoType: "s3", address: "s3.eu-central-003.backblazeb2.com/bucket/homelab", env: [{ name: "AWS_ACCESS_KEY_ID", value: "id" }, { name: "AWS_SECRET_ACCESS_KEY", value: "k" }] });
    switchRepoType(d, "b2");
    expect([d.b2Endpoint, d.address]).toEqual(["s3.eu-central-003.backblazeb2.com", "bucket/homelab"]);
    expect(d.env).toEqual([{ name: "AWS_ACCESS_KEY_ID", value: "id" }, { name: "AWS_SECRET_ACCESS_KEY", value: "k" }]);
    switchRepoType(d, "s3");
    expect(d.address).toBe("s3.eu-central-003.backblazeb2.com/bucket/homelab");
    switchRepoType(d, "rest");
    expect(d.env).toEqual([{ name: "RESTIC_REST_USERNAME", value: "" }, { name: "RESTIC_REST_PASSWORD", value: "" }]);
  });

  it("reads a stored destination's backend from its repository and keeps its credentials", () => {
    const d = destinationDraft({ name: "b2", kind: "restic", restic: { repository: "s3:https://s3.eu-central-003.backblazeb2.com/bucket/homelab", env_names: [] }, keep: { daily: 1, weekly: 0, monthly: 0, yearly: 0 } } as unknown as Destination);
    expect([d.repoType, d.b2Endpoint, d.address, d.env]).toEqual(["b2", "s3.eu-central-003.backblazeb2.com", "bucket/homelab", null]);
    expect(destinationInput(d, false).restic).toEqual({ repository: "s3:https://s3.eu-central-003.backblazeb2.com/bucket/homelab" });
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
    expect(after("cancelled")).toMatchObject({ tone: "warn", label: "16 Nov: Canceled", runs: 2 });
    expect(after("partial")).toMatchObject({ tone: "warn", label: "16 Nov: Partially completed", runs: 2 });
    expect(after("failure")).toMatchObject({ tone: "bad", label: "16 Nov: Failed", runs: 2 });
  });

  it("describes a single run with how long it took and how much it sent", () => {
    const d = dayMarks([r(1, new Date(2026, 10, 16, 4), "success", 212_000_000)], now)[13]!;
    expect(d).toMatchObject({ tone: "ok", label: "16 Nov: OK, 1 min 30 s, 212 MB" });
  });

  it("counts unknown runs as failed, partial as partially completed, and a canceled run as neither", () => {
    const tone = (res: Run["result"]) => dayMarks([r(1, new Date(2026, 10, 16, 4), res)], now)[13]!.tone;
    expect([tone("cancelled"), tone("unknown"), tone("failure"), tone("partial")]).toEqual(["warn", "bad", "bad", "warn"]);
    const day = (h: number) => new Date(2026, 10, 16, h);
    expect(dayMarks([r(1, day(4), "cancelled")], now)[13]!.label).toMatch(/^16 Nov: Canceled/);
    expect(dayMarks([r(1, day(4), "cancelled"), r(2, day(5), "partial")], now)[13]).toMatchObject({ label: "16 Nov: Partially completed", runs: 2 });
    expect(dayMarks([r(1, day(4), "partial"), r(2, day(5), "cancelled")], now)[13]).toMatchObject({ label: "16 Nov: Canceled", runs: 2 });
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

describe("ticking stacks", () => {
  const stacks: Coverage["stacks"] = [
    {
      stack: "media",
      running: true,
      prepare: "",
      covered_by: [],
      ignored: false,
      folders: [
        { key: "/a", label: "A", host_path: "/x/a", excludes: [], problem: "", covered_by: [] },
        { key: "/b", label: "B", host_path: "/x/b", excludes: [], problem: "", covered_by: [] },
      ],
    },
    { stack: "peer", running: true, prepare: "", covered_by: [], ignored: false, folders: [] },
  ];
  const keys = (list: SourceDraft[]) => list.map((s) => (s.kind === "stack" ? `stack:${s.stack}` : s.kind));

  it("lists every stack", () => {
    expect(selectableStacks(stacks)).toEqual(["media", "peer"]);
  });

  it("selects all, keeping what was ticked and the other sources", () => {
    const server = newSource("server");
    const m = newSource("stack", { stack: "media", skipFolders: ["/b"], sizeOnly: true });
    const path = newSource("path", { path: "/pool/docs" });
    const all = selectableStacks(stacks);
    const out = tickStacks([server, m, path], all, true, new Map());
    expect(keys(out)).toEqual(["server", "stack:media", "path", "stack:peer"]);
    expect(out[1]).toBe(m);
    expect(allTicked(out, all)).toBe(true);
    expect(allTicked([server, m], all)).toBe(false);
    expect(allTicked(out, [])).toBe(false);
  });

  it("deselects one stack and gives its settings and skipped folders back when ticked again", () => {
    const parked = new Map<string, SourceDraft>();
    const m = newSource("stack", { stack: "media", skipFolders: ["/b"], excludes: [{ pattern: "/tmp/**", reason: "scratch" }] });
    const p = newSource("stack", { stack: "peer" });
    const server = newSource("server");
    const off = tickStacks([server, m, p], ["media"], false, parked);
    expect(keys(off)).toEqual(["server", "stack:peer"]);
    const on = tickStacks(off, ["media"], true, parked);
    expect(on.find((s) => s.stack === "media")).toBe(m);
    expect(keys(on)).toEqual(["server", "stack:peer", "stack:media"]);
  });
});

describe("timeLimitLabel", () => {
  it("writes hours as days where it can", () => {
    expect([24, 72, 168, 720, 0, 1, 30].map(timeLimitLabel)).toEqual(["1 day", "3 days", "7 days", "30 days", "No limit", "1 hour", "30 hours"]);
  });
});

describe("newPasswordProblem", () => {
  it("takes an empty password (generated) and refuses what the server refuses", () => {
    expect(newPasswordProblem("")).toBe("");
    expect(newPasswordProblem("abc-DEF_123.+=@%:,/")).toBe("");
    expect(newPasswordProblem("short")).toMatch(/12 to 128/);
    expect(newPasswordProblem("x".repeat(129))).toMatch(/12 to 128/);
    expect(newPasswordProblem("correct horse battery")).toMatch(/letters, digits/);
    expect(newPasswordProblem("dollar$ign-password")).toMatch(/letters, digits/);
  });
});
