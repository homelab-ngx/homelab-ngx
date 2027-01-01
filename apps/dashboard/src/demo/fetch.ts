/**
 * The demo's API: what the daemon would answer, from the host in host.ts.
 * `gets` has one entry for every GET the daemon's document describes, typed
 * from it, so the type check fails when the API changes and this did not.
 * The actions it acts out are typed from the document too: their paths and
 * what they answer, not yet what they are sent.
 * A change the demo does not act out answers the problem `not_in_demo`.
 */
import type { paths } from "#lib/api/schema.gen.ts";
import type { Schema } from "#lib/api/client.ts";
import { cancelDemoJob, closeDemoJobProblem, getDemoJob, listDemoJobs, markDemoJobRead, retryDemoJob } from "./jobs.ts";
import {
  addMarketplace,
  addPoolDisk,
  addStackLink,
  approve,
  checkStackEnabled,
  createPool,
  deletePool,
  DemoProblem,
  endRemoval,
  importFound,
  refreshMarketplace,
  removeMarketplace,
  removePoolDisk,
  removeStackLink,
  checkImage,
  downloadImage,
  installImage,
  updateCoreImage,
  iso,
  heal,
  newHost,
  power,
  powerMeter,
  memoryProfile,
  powerProfile,
  powerProfiles,
  powerStatus,
  previewBackup,
  cancelBackup,
  freezeThaw,
  restart,
  rollback,
  runBackup,
  searchMarketplace,
  setStackEgress,
  sourceTargets,
  stackOf,
  startStop,
  tick,
  update,
  updatePool,
  updateSubvolumeProfile,
  type Host,
} from "./host.ts";
import { history, summary } from "./metrics.ts";
import {
  clearNotificationLog,
  createNotificationChannel,
  deleteNotificationChannel,
  listNotificationChannels,
  listNotificationLog,
  markNotificationsRead,
  snapshotOf,
  updateNotificationChannel,
} from "./notifications.ts";

/** A stack's files as the demo shows them: its manifest and a short flake. */
function filesOf(s: Schema<"Stack">) {
  const m = s.approved?.manifest ?? s.fetched.manifest;
  const manifest = JSON.stringify(m, null, 2) + "\n";
  const flake = [
    "{",
    `  description = "${s.label || s.name}, a homelab-ngx stack";`,
    '  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.05";',
    "  outputs = { nixpkgs, ... }: {",
    "    nixosModules.default = ./module.nix;",
    "  };",
    "}",
    "",
  ].join("\n");
  const file = (path: string, content: string) => ({
    path,
    size: content.length,
    binary: false,
    content,
  });
  return {
    source: s.source,
    rev: s.approved?.rev ?? s.fetched.rev,
    files: [
      file("flake.nix", flake),
      file("homelab-stack.json", manifest),
      { path: "icon.png", size: 2048, binary: true, content: "" },
    ],
  };
}

type JsonOf<P extends keyof paths> = paths[P] extends {
  get: { responses: { 200: { content: { "application/json": infer R } } } };
}
  ? R
  : never;
type GetPath = {
  [P in keyof paths]: [JsonOf<P>] extends [never] ? never : P;
}[keyof paths];

type Method = "post" | "put" | "patch" | "delete";
type Good = 200 | 201 | 202 | 204;
/** What the daemon's document says an action answers: each good status, with its body when it has one. */
type Answer<P extends keyof paths, M extends Method> = paths[P] extends {
  [K in M]: { responses: infer R };
}
  ? {
      [S in keyof R & Good]: R[S] extends {
        content: { "application/json": infer B };
      }
        ? { status: S; body: B }
        : { status: S };
    }[keyof R & Good]
  : never;
/**
 * The actions of one method the demo acts out. A path must be one the
 * document has for that method, and its answer one the document allows:
 * an action renamed, removed or answering differently fails the type check.
 */
type Acts<M extends Method> = {
  [P in keyof paths as [Answer<P, M>] extends [never] ? never : P]?: (
    h: Host,
    c: Ctx,
  ) => Answer<P, M>;
};

interface Ctx {
  path: Record<string, string>;
  query: URLSearchParams;
  body: Record<string, unknown>;
}

const GB = 1e9;
const MIN = 60_000;
const DAY = 24 * 60 * MIN;

const missing = (what: string) =>
  new DemoProblem(404, "not_found", `There is no such ${what}.`);

const DEMO_SERVER_ID = "00000000-0000-4000-8000-000000000001";

function demoResticDest(h: Host, id: number): Schema<"Destination"> {
  const d = h.destinations.find((x) => x.id === id);
  if (!d) throw missing("destination");
  if (d.kind !== "restic") {
    throw new DemoProblem(400, "invalid_destination", "only a restic destination can be browsed");
  }
  return d;
}

function demoStackSnapshots(h: Host, stack: string): Schema<"BrowseSnapshot">[] {
  const base = stack.split("").reduce((acc, ch) => acc + ch.charCodeAt(0), 0);
  const idFor = (dayOffset: number) =>
    `${(base + dayOffset * 17).toString(16).padStart(8, "0")}${"a1b2c3d4".repeat(7)}`;
  return [0, 1, 2].map((d) => {
    const id = idFor(d);
    return {
      id,
      short_id: id.slice(0, 8),
      time: iso(h.now() - (d * DAY + 4 * 60 * MIN)),
      backup: "Nightly",
      size: (d === 0 ? 12 : 11) * GB,
      files: 4200 - d * 30,
    };
  });
}

function demoBrowseDestination(h: Host, id: number): Schema<"DestinationBrowse"> {
  const d = demoResticDest(h, id);
  const stacks = h.stacks.filter((s) => s.approved);
  return {
    destination_id: d.id,
    destination_name: d.name,
    servers: [
      {
        server_id: DEMO_SERVER_ID,
        server_name: "homelab",
        core_version: h.image.core.active,
        last_backup: iso(h.now() - 4 * 60 * MIN),
        stack_count: stacks.length,
        path_count: 1,
        server_snapshots: 2,
        total_snapshots: stacks.length * 3 + 3,
      },
    ],
  };
}

function demoBrowseServer(h: Host, id: number, serverId: string): Schema<"BrowseServerDetail"> {
  const d = demoResticDest(h, id);
  if (serverId !== DEMO_SERVER_ID) throw missing("server");
  const stacks: Schema<"BrowseStack">[] = h.stacks
    .filter((s) => s.approved)
    .map((s) => {
      const snaps = demoStackSnapshots(h, s.name);
      return {
        stack: s.name,
        label: s.label || s.name,
        commit: s.approved!.rev,
        core_version: h.image.core.active,
        nixpkgs: s.nixpkgs ?? "",
        nixpkgs_rev: s.nixpkgs_rev ?? "",
        last_backup: snaps[0]!.time,
        size: snaps[0]!.size,
        snapshot_count: snaps.length,
        latest_snapshot_id: snaps[0]!.id,
        newer_format: false,
      };
    });
  const serverSnaps: Schema<"BrowseSnapshot">[] = [0, 1].map((n) => {
    const sid = `5e40000${n}${"c0ffee12".repeat(7)}`;
    return {
      id: sid,
      short_id: sid.slice(0, 8),
      time: iso(h.now() - (n * DAY + 4 * 60 * MIN)),
      backup: "Nightly",
      size: 16384,
      files: 1,
    };
  });
  const pathSnapId = `7a700001${"deadbeef".repeat(7)}`;
  return {
    destination_id: d.id,
    destination_name: d.name,
    server_id: DEMO_SERVER_ID,
    server_name: "homelab",
    core_version: h.image.core.active,
    last_backup: iso(h.now() - 4 * 60 * MIN),
    stacks,
    server_snapshots: serverSnaps,
    paths: [
      {
        path: "/pool/documents",
        last_backup: iso(h.now() - 4 * 60 * MIN),
        size: 41 * GB,
        snapshot_count: 1,
        latest_snapshot_id: pathSnapId,
        snapshots: [
          {
            id: pathSnapId,
            short_id: pathSnapId.slice(0, 8),
            time: iso(h.now() - 4 * 60 * MIN),
            backup: "Nightly",
            size: 41 * GB,
            files: 840,
          },
        ],
      },
    ],
  };
}

function demoBrowseStack(h: Host, id: number, serverId: string, stackName: string): Schema<"BrowseStackDetail"> {
  const d = demoResticDest(h, id);
  if (serverId !== DEMO_SERVER_ID) throw missing("server");
  const st = h.stacks.find((s) => s.approved && s.name === stackName);
  if (!st) throw missing("stack");
  return {
    destination_id: d.id,
    destination_name: d.name,
    server_id: DEMO_SERVER_ID,
    server_name: "homelab",
    stack: st.name,
    label: st.label || st.name,
    snapshots: demoStackSnapshots(h, st.name),
  };
}

function demoBrowseSnapshot(h: Host, id: number, snapRef: string): Schema<"BrowseSnapshotDetail"> {
  const d = demoResticDest(h, id);
  const srv = demoBrowseServer(h, id, DEMO_SERVER_ID);
  const srvSnap = srv.server_snapshots.find((s) => s.id === snapRef || s.short_id === snapRef);
  if (srvSnap) {
    return {
      destination_id: d.id,
      destination_name: d.name,
      id: srvSnap.id,
      short_id: srvSnap.short_id,
      kind: "server",
      time: srvSnap.time,
      backup: srvSnap.backup,
      server_id: DEMO_SERVER_ID,
      server_name: "homelab",
      core_version: h.image.core.active,
      format: 1,
      newer_format: false,
      size: srvSnap.size,
      files: srvSnap.files,
      stack: "",
      label: "",
      source: "",
      commit: "",
      nixpkgs: "",
      nixpkgs_rev: "",
      min_version: "",
      skipped_folders: [],
      folders: [],
      sections: [
        { kind: "backups", count: h.backups.length },
        { kind: "notifications", count: 2 },
        { kind: "host_settings", count: 6 },
        { kind: "arrays", count: h.storage.pools.length },
        { kind: "ssh_keys", count: 1 },
      ],
      path: "",
    };
  }
  for (const st of h.stacks.filter((s) => s.approved)) {
    const snap = demoStackSnapshots(h, st.name).find((s) => s.id === snapRef || s.short_id === snapRef);
    if (!snap) continue;
    const folders: Schema<"BrowseSnapshotFolder">[] = (st.approved!.manifest.backup?.folders ?? []).map((f, idx) => {
      const key = f.variable ?? f.path ?? f.label;
      const hostPath = f.path ?? st.variables.find((v) => v.name === f.variable)?.value ?? `/cache/${st.name}`;
      return {
        key,
        label: f.label,
        kind: f.variable ? "path_variable" : "state",
        host_path: hostPath,
        variable: f.variable ?? "",
        container_path: f.path ?? "",
        snapshot_path: `/stack/${key}`,
        size: (idx + 1) * 4 * GB,
        files: (idx + 1) * 1200,
      };
    });
    return {
      destination_id: d.id,
      destination_name: d.name,
      id: snap.id,
      short_id: snap.short_id,
      kind: "stack",
      time: snap.time,
      backup: snap.backup,
      server_id: DEMO_SERVER_ID,
      server_name: "homelab",
      core_version: h.image.core.active,
      format: 1,
      newer_format: false,
      size: snap.size,
      files: snap.files,
      stack: st.name,
      label: st.label || st.name,
      source: st.source,
      commit: st.approved!.rev,
      nixpkgs: st.nixpkgs ?? "",
      nixpkgs_rev: st.nixpkgs_rev ?? "",
      min_version: "1.4",
      skipped_folders: [],
      folders,
      sections: [],
      path: "",
    };
  }
  throw missing("snapshot");
}

function runDetail(h: Host, id: number): Schema<"BackupRunDetail"> {
  const live = h.runs.find((r) => r.id === id);
  if (live) return live;
  for (const b of h.backups) {
    const r = b.recent_runs.find((x) => x.id === id);
    if (!r) continue;
    const targets = sourceTargets(b.sources);
    const snaps = targets.filter((t) => t.path.startsWith("/pool") || t.path.startsWith("/cache")).length;
    const live = targets.length - snaps;
    const stepResult =
      r.result === "failure" ? ("failure" as const) : r.result === "cancelled" ? ("cancelled" as const) : ("success" as const);
    const steps: Schema<"BackupRunStep">[] = [];
    if (snaps > 0) {
      steps.push({ kind: "snapshots", result: "success", count: snaps, live_count: 0, started_at: r.started_at, finished_at: r.started_at, error: "" });
    }
    steps.push({ kind: "copy", result: stepResult, count: targets.length, live_count: live, started_at: r.started_at, finished_at: r.finished_at, error: r.error });
    if (snaps > 0) {
      steps.push({ kind: "cleanup", result: "success", count: snaps, live_count: 0, started_at: r.finished_at, finished_at: r.finished_at, error: "" });
    }
    return {
      ...r,
      steps,
      progress: null,
      items: targets.map((t) => ({
        kind: "folder" as const,
        label: t.label,
        path: t.path,
        destination: b.destinations[0]?.name ?? "",
        bytes: targets.length ? Math.round(r.bytes / targets.length) : 0,
        files: targets.length ? Math.round(r.files / targets.length) : 0,
        error: r.error,
        note: "",
        result:
          r.result === "failure" ? ("failure" as const) : ("success" as const),
        started_at: r.started_at,
        finished_at: r.finished_at,
      })),
    };
  }
  throw missing("run");
}

function coverage(h: Host): Schema<"Coverage"> {
  const stacks = h.stacks
    .filter((s) => s.approved)
    .map((s) => {
      const coveredBy = h.backups
        .filter((b) => b.enabled && b.destinations.length > 0 && b.sources.some((x) => x.kind === "stack" && x.stack === s.name))
        .map((b) => b.name);
      return {
        stack: s.name,
        running: s.running,
        prepare: s.approved!.manifest.backup?.prepare ?? "",
        covered_by: coveredBy,
        ignored: h.ignoredStacks.has(s.name),
        folders: (s.approved!.manifest.backup?.folders ?? []).map((f) => {
          const key = f.variable ?? f.path ?? f.label;
          return {
            key,
            label: f.label,
            host_path:
              f.path ?? s.variables.find((v) => v.name === f.variable)?.value ?? "",
            covered_by: h.backups
              .filter(
                (b) =>
                  b.enabled &&
                  b.destinations.length > 0 &&
                  b.sources.some((x) => x.kind === "stack" && x.stack === s.name && !x.skip_folders.includes(key)),
              )
              .map((b) => b.name),
            excludes: [],
            problem: "",
          };
        }),
      };
    });
  return {
    stacks,
    warn: h.backupSettings.warn_uncovered,
    uncovered: stacks.filter((s) => s.running && !s.ignored && s.covered_by.length === 0).length,
  };
}

const TREE: Record<
  string,
  [name: string, type: "dir" | "file", size: number][]
> = {
  "/": [
    ["documents", "dir", 41 * GB],
    ["media", "dir", 3400 * GB],
    ["photos", "dir", 1100 * GB],
    ["scratch", "dir", 220 * GB],
  ],
  "/media": [
    ["films", "dir", 1900 * GB],
    ["music", "dir", 210 * GB],
    ["series", "dir", 1290 * GB],
  ],
  "/photos": [
    ["library", "dir", 980 * GB],
    ["thumbs", "dir", 90 * GB],
    ["upload", "dir", 30 * GB],
  ],
  "/documents": [
    ["archive", "dir", 38 * GB],
    ["consume", "dir", 0],
    ["export-2026.zip", "file", 3 * GB],
    ["paperless.conf", "file", 61],
  ],
  "/scratch": [["restore-test", "dir", 220 * GB]],
};

/** The demo pool's mount; the tree's keys are relative to it. */
const POOL = "/pool";

/** A folder's rows: in the pool from the tree, above it the one folder that leads there, as the daemon does. */
function rowsAt(path: string): (typeof TREE)[string] {
  const p = path.replace(/\/+$/, "") || "/";
  if (p === POOL || p.startsWith(`${POOL}/`))
    return TREE[p.slice(POOL.length) || "/"] ?? [];
  const above = p === "/" ? "/" : `${p}/`;
  if (POOL.startsWith(above))
    return [[POOL.slice(above.length).split("/")[0]!, "dir", 0]];
  return TREE[p] ?? [];
}

function listing(h: Host, path: string): Schema<"Listing"> {
  const rows = rowsAt(path);
  return {
    path: path || "/",
    root: "/pool",
    total: rows.length,
    truncated: false,
    entries: rows.map(([name, type, size], i) => ({
      name,
      type,
      size: type === "file" ? size : 0,
      disk_bytes: size,
      owner: "root",
      group: "users",
      mode: type === "dir" ? "drwxr-xr-x" : "-rw-r--r--",
      modified_at: iso(h.now() - (i + 1) * 3 * DAY),
    })),
  };
}

function logs(h: Host, unit: string, lines: number): Schema<"LogPage"> {
  const texts = [
    "Started.",
    "health check passed",
    "listening on :8080",
    "GET /api/health 200 1ms",
    "scheduled job finished in 412ms",
    "cache: 184 entries, 0 evicted",
    "connection from 10.88.0.1 closed",
  ];
  const n = Math.min(lines || 200, 200);
  const STEP = 15_000;
  const RECENT = 40;
  const now = Math.floor(h.now() / STEP) * STEP;
  // The last ten minutes line by line, then a line every twelve minutes, so
  // the pane reaches back past midnight. Newest first, as the daemon answers.
  return {
    more: false,
    entries: Array.from({ length: n }, (_, i) => {
      const t = i < RECENT ? now - i * STEP : now - RECENT * STEP - (i - RECENT + 1) * 48 * STEP;
      const k = t / STEP + unit.length;
      const odd = k % 23 === 0 ? 3 : k % 11 === 0 ? 4 : 6;
      return {
        cursor: `${unit}-${t}`,
        time: iso(t),
        priority: odd,
        message:
          odd === 3
            ? "request failed: upstream 10.88.0.1:8080 did not answer within 30s, giving up after 3 attempts"
            : odd === 4
              ? "slow request: GET /api/library 200 2140ms"
              : texts[k % texts.length]!,
      };
    }),
  };
}

function installer(): Schema<"InstallerState"> {
  const active =
    typeof location !== "undefined" &&
    new URLSearchParams(location.search).has("installer");
  const ok = { ok: true };
  return {
    active,
    step: "idle",
    claimed: true,
    mine: true,
    can_restart: false,
    shared_esp: false,
    log: [],
    min_bytes: 64 * GB,
    current: {
      mode: "dhcp",
      address: "192.0.2.40/24",
      gateway: "192.0.2.1",
      dns: ["192.0.2.1"],
    },
    machine: { boot_entries: true, memory: 32 * GB, secure_boot: false },
    disks: [
      {
        name: "nvme0n1",
        path: "/dev/nvme0n1",
        model: "Samsung SSD 980 500GB",
        bus: "nvme",
        size: 500 * GB,
        removable: false,
        in_use: false,
        table: "none",
        partitions: [],
        free: [{ start: 1024 ** 2, size: 500 * GB - 1024 ** 2 }],
        free_total: 500 * GB,
        erase: ok,
        beside: ok,
      },
      {
        name: "sda",
        path: "/dev/sda",
        model: "CT1000MX500SSD1",
        bus: "sata",
        size: 1000 * GB,
        removable: false,
        in_use: false,
        table: "gpt",
        partitions: [
          {
            number: 1,
            name: "sda1",
            path: "/dev/sda1",
            label: "EFI",
            fs: "vfat",
            type: "esp",
            holds: "esp",
            start: 1024 ** 2,
            size: 1 * GB,
          },
          {
            number: 2,
            name: "sda2",
            path: "/dev/sda2",
            label: "root",
            fs: "ext4",
            type: "linux",
            holds: "linux",
            start: 1 * GB + 1024 ** 2,
            size: 600 * GB,
          },
        ],
        free: [{ start: 601 * GB + 1024 ** 2, size: 399 * GB }],
        free_total: 399 * GB,
        erase: ok,
        beside: ok,
      },
    ],
  };
}

const gets: { [P in GetPath]: (h: Host, c: Ctx) => JsonOf<P> } = {
  "/auth": () => ({ password_set: true, signed_in: true }),
  "/routes": (h) =>
    h.routes.map((r) => {
      const s = h.stacks.find((x) => x.name === r.stack);
      return { ...r, serving: Boolean(s?.running) };
    }),
  "/backup-coverage": (h) => coverage(h),
  "/backup-settings": (h) => h.backupSettings,
  "/storage-settings": (h) => h.storageSettings,
  "/backup-destinations": (h) => h.destinations,
  "/backup-destinations/{id}/browse": (h, c) => demoBrowseDestination(h, Number(c.path.id)),
  "/backup-destinations/{id}/browse/servers/{server}": (h, c) =>
    demoBrowseServer(h, Number(c.path.id), c.path.server!),
  "/backup-destinations/{id}/browse/servers/{server}/stacks/{stack}": (h, c) =>
    demoBrowseStack(h, Number(c.path.id), c.path.server!, c.path.stack!),
  "/backup-destinations/{id}/browse/snapshots/{snapshot}": (h, c) =>
    demoBrowseSnapshot(h, Number(c.path.id), c.path.snapshot!),
  "/backup-restores": () => [],
  "/backup-restores/{id}": (h, c) => {
    const id = Number(c.path.id);
    if (id !== 1) throw missing("restore");
    const started = iso(h.now() - 10 * MIN);
    const finished = iso(h.now() - 8 * MIN);
    return {
      id: 1,
      destination_id: h.destinations[0]?.id ?? 1,
      destination_name: h.destinations[0]?.name ?? "Offsite",
      server_id: "demo-server",
      started_at: started,
      finished_at: finished,
      result: "success",
      error: "",
      stacks: [
        {
          stack: "paperless",
          snapshot_id: "demo1234567890",
          result: "success",
          phase: "done",
          started_at: started,
          finished_at: finished,
          error: "",
          folders: [],
          progress: null,
        },
      ],
    };
  },
  "/backup-runs/{run}": (h, c) => runDetail(h, Number(c.path.run)),
  "/backups": (h) => h.backups,
  "/backups/{id}": (h, c) => {
    const b = h.backups.find((x) => x.id === Number(c.path.id));
    if (!b) throw missing("backup");
    return b;
  },
  "/backups/{id}/logs": (h, c) => {
    const b = h.backups.find((x) => x.id === Number(c.path.id));
    if (!b) throw missing("backup");
    const r = b.recent_runs[0];
    return {
      logs: r
        ? `${r.started_at} ${b.name}: started (${r.trigger})\n${r.finished_at ?? ""} ${b.name}: ${r.result}${r.error ? `: ${r.error}` : ""}\n`
        : "",
    };
  },
  "/backups/{id}/preview": (h, c) => {
    const p = h.previews[Number(c.path.id)];
    if (!p)
      throw new DemoProblem(404, "no_preview", "This backup has no preview.");
    return p;
  },
  "/backups/{id}/runs": (h, c) =>
    h.backups.find((x) => x.id === Number(c.path.id))?.recent_runs ?? [],
  "/config": (h) => ({
    core_services: ["homelab-daemon.service", "caddy.service"],
    generation: 42,
    loaded_at: iso(h.now() - 6 * DAY),
    pools: h.storage.pools.map((p) => ({
      name: p.fs_label,
      label: p.label,
      role: p.role,
      mount_path: p.mount_path,
      uuid: p.uuid,
      mountpoint: p.mountdir,
      auto_mount: p.auto_mount,
      options: "",
    })),
  }),
  "/core-services": (h) =>
    ["homelab-daemon", "caddy", "cloudflared", "tailscaled"].map((name) => ({
      name,
      unit_name: `${name}.service`,
      description: name,
      type: "Native" as const,
      masked: false,
      skipped: false,
      active_state: "active",
      sub_state: "running",
      started_at: iso(h.now() - 6 * DAY),
    })),
  "/drafts": () => [],
  "/drafts/{name}": () => {
    throw missing("draft");
  },
  "/jobs": (h, c) =>
    listDemoJobs(h, {
      filter: c.query.get("filter") ?? undefined,
      state: c.query.get("state") ?? undefined,
      feature: c.query.get("feature") ?? undefined,
      before: c.query.get("before") ?? undefined,
      limit: c.query.get("limit") ?? undefined,
    }),
  "/jobs/{id}": (h, c) => {
    const id = Number(c.path.id);
    const job = getDemoJob(h, id);
    if (!job) throw missing("job");
    return job;
  },
  "/host-settings": (h) => ({
    managed: "image",
    applied: { at: iso(h.now() - 6 * DAY), errors: [] },
    host: {
      hostname: "homelab",
      timezone: "Europe/Stockholm",
      ssh_keys: [
        "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoKeyDemoKeyDemoKeyDemoKeyDemoKeyDemoKeyDemo demo@laptop",
      ],
    },
    domain: {
      dashboard_label: "homelab",
      domains: [
        {
          name: "home.example",
          dns_provider: "cloudflare",
          dns_credentials_set: true,
          acme_email: "admin@home.example",
        },
        {
          name: "example.net",
          dns_provider: "",
          dns_credentials_set: false,
        },
      ],
    },
    network: {
      lan: ["192.0.2.0/24"],
      ipv4: {
        mode: "dhcp",
        address: "192.0.2.10/24",
        gateway: "192.0.2.1",
        dns: ["192.0.2.1"],
      },
    },
    wired: [
      {
        name: "enp3s0",
        mac: "02:00:5e:00:53:10",
        addresses: ["192.0.2.10"],
        subnets: ["192.0.2.0/24"],
      },
    ],
    firewall: {
      openings: [
        {
          port: 22,
          proto: "tcp",
          from: ["192.0.2.0/24"],
          note: "SSH from the LAN",
        },
      ],
    },
    wireguard: {
      enabled: true,
      address: "10.99.0.1/24",
      endpoint: "vpn.home.example:51820",
      listen_port: 51820,
      public_key: "DemoDemoDemoDemoDemoDemoDemoDemoDemoDemoDem0=",
      peers: [
        {
          name: "phone",
          address: "10.99.0.2/32",
          public_key: "PhonePhonePhonePhonePhonePhonePhonePhonePho0=",
        },
        {
          name: "laptop",
          address: "10.99.0.3/32",
          public_key: "LaptopLaptopLaptopLaptopLaptopLaptopLaptopL0=",
        },
      ],
    },
    tunnel: {
      enabled: true,
      name: "homelab",
      zone: "example.net",
      credentials_set: true,
      dns_managed: true,
      tunnel_id: "00000000-demo-4000-8000-000000000000",
    },
    tailscale: {
      enabled: false,
      advertise_routes: [],
      exit_node: false,
      accept_dns: true,
      ssh: false,
      login_server: "",
    },
    ddns: {
      enabled: true,
      name: "vpn",
      status: {
        record: "vpn.home.example",
        ips: ["203.0.113.7"],
        at: iso(h.now() - 3 * MIN),
      },
    },
    smtp: {
      enabled: false,
      host: "",
      port: 587,
      tls: "starttls",
      username: "",
      password_set: false,
    },
    signin: {
      enabled: false,
      provider_route_id: 0,
      client_secret_set: false,
      gate_label: "",
      callback_urls: [],
    },
    time: { clock: "24h", ntp: [] },
    time_sync: { synced: true, server: "0.arch.pool.ntp.org", last_sync: iso(h.now() - 12 * MIN), can_sync: true },
    console: { keyboard: "se" },
  }),
  "/host-settings/keyboard-layouts": () => ({
    layouts: [
      { name: "gb", description: "English (UK)" },
      { name: "us", description: "English (US)" },
      { name: "fr", description: "French" },
      { name: "de", description: "German" },
      { name: "se", description: "Swedish" },
    ],
  }),
  "/host-settings/tailscale/status": () => ({
    state: "off",
    ips: [],
    tags: [],
    health: [],
    routes: [],
    exit_node: "off",
    online_peers: 0,
    total_peers: 0,
  }),
  "/host-settings/tailscale/peers": () => ({ peers: [] }),
  "/host-settings/tunnel/login": () => ({ state: "idle" }),
  "/host-settings/tunnel/status": (h) => ({
    state: "connected",
    connections: 4,
    want: 4,
    colos: ["ams", "fra"],
    connector_id: "00000000-demo-conn",
    version: "2026.10.0",
    started_at: iso(h.now() - 6 * DAY),
    zone: "example.net",
    recent_errors: [],
    routes: h.routes
      .filter((r) => r.publish)
      .map((r) => ({
        route_id: r.id,
        hostname: r.host,
        ...(r.tunnel_path ? { path: r.tunnel_path } : {}),
        public: r.public,
        dns: "added" as const,
        protection: (r.public ? "public" : "protected") as "public" | "protected",
        status_code: r.public ? 200 : 302,
        checked_at: iso(h.now() - 2 * MIN),
      })),
  }),
  "/host-settings/signin/status": () => ({
    state: "off",
    recent_errors: [],
  }),
  "/host-settings/wireguard/public-address": () => ({ ip: "203.0.113.7" }),
  "/installer": () => installer(),
  "/log-viewer-config": (h) => ({
    units: [
      { id: "homelab-daemon.service", label: "Daemon", group: "core" as const },
      { id: "caddy.service", label: "Caddy", group: "core" as const },
      ...h.services.map((s) => ({
        id: s.unit_name,
        label: `${s.stack}: ${s.name}`,
        group: "stack" as const,
      })),
    ],
  }),
  "/logs": (h, c) =>
    logs(h, c.query.get("unit") ?? "", Number(c.query.get("lines"))),
  "/marketplaces": (h) => h.marketplaces,
  "/marketplaces-search": (h, c) =>
    searchMarketplace(h, c.query.get("q") ?? ""),
  "/metrics/history": (h, c) => history(h, c.query.get("range") ?? "24h"),
  "/metrics/summary": (h, c) => summary(h, c.query.get("range") ?? "24h"),
  "/notification-channels": (h) => listNotificationChannels(h),
  "/notifications": (h) => snapshotOf(h),
  "/notifications/log": (h, c) =>
    listNotificationLog(
      h,
      Number(c.query.get("before") ?? 0),
      Number(c.query.get("limit") ?? 50),
    ),
  "/security/audits": () => [],
  "/security/audits/{id}": () => {
    throw missing("audit");
  },
  "/services": (h) => h.services,
  "/settings/assistant": () => ({
    provider: "none",
    model: "",
    audit_model: "",
    base_url: "",
    key_set: false,
  }),
  "/settings/assistant/limits": () => ({ limits: [] }),
  // What the daemon's reporters say about the demo host above.
  "/settings/status": (h, c) => {
    const s = gets["/host-settings"](h, c) as Schema<"HostSettings">;
    const counted = (state: Schema<"TileStatus">["state"], count: number) =>
      count ? { state, count } : { state };
    const tiles: Record<string, Schema<"TileStatus">> = {
      tailscale: { state: s.tailscale.enabled ? "ok" : "off" },
      wireguard: s.wireguard.enabled
        ? counted("ok", s.wireguard.peers.length)
        : { state: "off" },
      tunnel:
        s.tunnel.enabled && s.tunnel.credentials_set
          ? counted("ok", h.routes.filter((r) => r.publish).length)
          : { state: "off" },
      signin: { state: "off" },
      firewall: { count: s.firewall.openings.length },
      ssh: { count: s.host.ssh_keys?.length ?? 0 },
      notifications: { state: "ok", count: 2 },
      mail: { state: s.smtp.enabled && s.smtp.host ? "ok" : "off" },
      assistant: { state: "off" },
      security: { state: "off" },
    };
    if (
      h.image.fell_back_from ||
      h.image.core.fell_back_from ||
      h.image.boot_check
    )
      tiles.updates = { state: "bad" };
    else if (
      h.image.pending_reboot ||
      h.image.available.length ||
      h.image.core.available.length
    )
      tiles.updates = { state: "info" };
    if (h.power.scheduled) tiles.system = { state: "info" };
    return { tiles };
  },
  "/stack-updates": (h, c) =>
    h.updates
      .filter((u) => !c.query.get("stack") || u.stack === c.query.get("stack"))
      .slice(0, Number(c.query.get("limit")) || 50),
  "/stack-updates/{id}": (h, c) => {
    const u = h.updates.find((x) => x.id === Number(c.path.id));
    if (!u) throw missing("update");
    return u;
  },
  "/stacks": (h) => h.stacks,
  "/stacks-lock": (h) => ({
    version: 1,
    stacks: h.stacks.map((s, i) => ({
      name: s.name,
      label: s.label,
      manifest: s.approved!.manifest,
      nixpkgs: s.nixpkgs,
      nixpkgs_rev: s.nixpkgs_rev,
      rev: s.approved!.rev,
      source: s.source,
      url: s.approved!.url,
      subnet: `10.88.${i + 1}.0/24`,
      want_running: s.want_running,
    })),
  }),
  "/stacks-manifest-schema": () => ({}),
  "/stacks-settings": () => ({ quiet_updates: "off" }),
  "/stacks-nixpkgs": () => ({ channels: ["nixos-26.05", "nixos-unstable"] }),
  "/stacks-ssh-keys": () => ({
    host: {
      public_key:
        "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoHostDeployKeyDemoHostDeployKeyDemoHostKey homelab-ngx",
      fingerprint: "SHA256:DemoHostKeyFingerprint00000000000000000000000",
    },
    stacks: [],
  }),
  "/stacks-store": (h) => ({
    own_partition: false,
    collecting: false,
    total_bytes: 128 * GB,
    used_bytes: 28 * GB,
    free_bytes: 64 * GB,
    freed_bytes: 6 * GB,
    parts: [
      { kind: "stack_data", bytes: 18 * GB },
      { kind: "caches", bytes: 9 * GB },
      { kind: "logs", bytes: 3 * GB },
    ],
    collected_at: iso(h.now() - DAY),
    measured_at: iso(h.now() - 10 * MIN),
    bases: [{ channel: "nixos-unstable", rev: "c555305170f8bdcc9d420912c04cdf3d6d61d08c", state: "ready", at: iso(h.now() - 180 * MIN) }],
  }),
  "/stacks-ids": () => ({
    min: 2000,
    max: 2099,
    ids: [
      { name: "immich", id: 2000 },
      { name: "media", id: 2001 },
    ],
  }),
  "/stacks/{name}": (h, c) => stackOf(h, c.path.name!),
  "/stacks/{name}/files": (h, c) => filesOf(stackOf(h, c.path.name!)),
  "/storage": (h) => h.storage,
  "/storage/subvolume/delete-preview": (h, c) => {
    const path = c.query.get("path");
    const volume = h.storage.subvolumes.find((v) => v.path === path);
    if (!volume) throw new DemoProblem(404, "unknown_subvolume", "No such subvolume.");
    if (path === h.storage.app_data.path) throw new DemoProblem(409, "subvolume_blocked", "The app data directory is protected.");
    const stack = h.stacks.find((s) => s.variables?.some((v) => v.kind === "path" && v.value === path));
    if (stack) throw new DemoProblem(409, "subvolume_blocked", `Change the directory binding in stack ${stack.name} first.`);
    const size = Math.max(0, volume.used_bytes);
    return { identity: volume.id, non_empty: size > 0, files: size ? 1200 : 0, bytes: size, snapshots: path === "/pool/scratch" };
  },
  "/storage/browse": (h, c) => listing(h, c.query.get("path") ?? "/"),
  "/storage/file": (h, c) => {
    const path = c.query.get("path") ?? "";
    const content =
      "PAPERLESS_OCR_LANGUAGE=eng\nPAPERLESS_TIME_ZONE=Europe/Berlin\n";
    const text = path.endsWith(".conf") || path.endsWith(".txt");
    return {
      path,
      root: POOL,
      size: text ? content.length : 3 * GB,
      modified_at: iso(h.now() - 3 * DAY),
      version: "demo",
      binary: !text,
      content: text ? content : undefined,
    };
  },
  "/storage/browse/usage": (h, c) => ({
    available: true,
    measured_at: iso(h.now() - 60 * MIN),
    folders: Object.fromEntries(
      listing(h, c.query.get("path") ?? "/").entries.map((e) => [
        e.name,
        {
          total: e.disk_bytes,
          exclusive: Math.round(e.disk_bytes * 0.97),
          shared: Math.round(e.disk_bytes * 0.03),
        },
      ]),
    ),
  }),
  "/system-updates/changelog": (h) => ({ releases: h.changelog }),
  "/system-updates/deploys": (h) => h.deploys,
  "/system-updates/image": (h) => h.image,
  "/system/power": (h) => powerStatus(h),
  "/system/power-profile": (h) => powerProfile(h),
  "/system/memory-profile": (h) => memoryProfile(h),
  "/system/power-meter": (h) => powerMeter(h),
  "/metrics/power-profiles": (h, c) =>
    powerProfiles(
      h,
      c.query.get("range") ?? "7d",
      c.query.get("idle_only") === "true",
    ),
  "/version": (h) => ({
    version: h.image.core.active,
    commit: "demo",
    booted_at: Math.floor(h.now() / 1000) - 6 * 86400,
    server_id: "00000000-0000-4000-8000-000000000001",
    server_name: "homelab",
  }),
};

/** The changes the demo acts out. Everything else is `not_in_demo`. */
const posts: Acts<"post"> = {
  "/host-settings/time/sync": (h, c) => {
    const settings = gets["/host-settings"](h, c) as Schema<"HostSettings">;
    return {
      status: 200,
      body: {
        ...settings,
        time_sync: {
          ...settings.time_sync,
          synced: true,
          syncing: false,
          failed: false,
          can_sync: true,
          last_sync: iso(h.now()),
        },
      },
    };
  },
  "/jobs/{id}/cancel": (h, c) => {
    const id = Number(c.path.id);
    const job = getDemoJob(h, id);
    if (!job) throw missing("job");
    const canceled = cancelDemoJob(h, id);
    if (!canceled) throw new DemoProblem(409, "not_cancellable", "Job cannot be canceled in its current state.");
    return { status: 200, body: canceled };
  },
  "/jobs/{id}/close-problem": (h, c) => {
    const id = Number(c.path.id);
    if (!getDemoJob(h, id)) throw missing("job");
    const closed = closeDemoJobProblem(h, id);
    if (!closed) throw new DemoProblem(409, "problem_not_open", "This job has no open problem.");
    return { status: 200, body: closed };
  },
  "/jobs/{id}/read": (h, c) => {
    const id = Number(c.path.id);
    const updated = markDemoJobRead(h, id);
    if (!updated) throw missing("job");
    return { status: 200, body: updated };
  },
  "/jobs/{id}/retry": (h, c) => {
    const id = Number(c.path.id);
    const job = getDemoJob(h, id);
    if (!job) throw missing("job");
    const retried = retryDemoJob(h, id);
    if (!retried) throw new DemoProblem(409, "not_retryable", "Job cannot be retried.");
    return { status: 201, body: retried };
  },
  "/routes": (h, c) => {
    const label = String(c.body.label ?? "").trim().toLowerCase();
    const domain = String(c.body.domain ?? "").trim().toLowerCase();
    const stack = String(c.body.stack ?? "").trim();
    const port = Number(c.body.port ?? 0);
    const maxBody = String(c.body.max_body ?? "").trim();
    const publish = Boolean(c.body.publish);
    const isPublic = publish && Boolean(c.body.public);
    const tunnelPath = publish ? String(c.body.tunnel_path ?? "").trim() : "";
    const requireSignin = !publish && Boolean(c.body.require_signin);
    const signinBypass = requireSignin ? String(c.body.signin_bypass ?? "").trim() : "";
    if (!label || !domain || !stack || !port) {
      throw new DemoProblem(400, "invalid_route", "label, domain, stack and port are required");
    }
    if (h.routes.some((r) => r.label === label && r.domain === domain)) {
      throw new DemoProblem(409, "duplicate_route", `a route for ${label}.${domain} already exists`);
    }
    const s = h.stacks.find((x) => x.name === stack);
    const now = h.now();
    const created: Schema<"HostRoute"> = {
      id: h.nextRouteId++,
      label,
      domain,
      host: `${label}.${domain}`,
      stack,
      port,
      ...(maxBody ? { max_body: maxBody } : {}),
      suggestion: "none",
      serving: Boolean(s?.running),
      publish,
      public: isPublic,
      ...(tunnelPath ? { tunnel_path: tunnelPath } : {}),
      require_signin: requireSignin,
      ...(signinBypass ? { signin_bypass: signinBypass } : {}),
      created_at: now,
      updated_at: now,
    };
    h.routes.push(created);
    return { status: 201, body: created };
  },
  "/stacks/{name}/enabled/check": (h, c) => ({
    status: 200,
    body: checkStackEnabled(h, c.path.name!, c.body),
  }),
  "/stacks/{name}/approve": (h, c) => ({
    status: 200,
    body: approve(
      h,
      c.path.name!,
      String(c.body.rev ?? ""),
      Array.isArray(c.body.disabled) ? c.body.disabled.map(String) : undefined,
      Array.isArray(c.body.declined) ? c.body.declined.map(String) : undefined,
    ),
  }),
  "/stacks/{name}/update": (h, c) => ({
    status: 202,
    body: update(h, c.path.name!, c.body.force === true),
  }),
  "/stacks/{name}/fetch": (h, c) => ({
    status: 200,
    body: stackOf(h, c.path.name!),
  }),
  "/stacks/{name}/rollback": (h, c) => ({
    status: 202,
    body: rollback(h, c.path.name!, Number(c.body.generation)),
  }),
  "/stacks/{name}/start": (h, c) => ({
    status: 202,
    body: startStop(h, c.path.name!, true),
  }),
  "/stacks/{name}/stop": (h, c) => ({
    status: 202,
    body: startStop(h, c.path.name!, false),
  }),
  "/stacks/{name}/restart": (h, c) => ({
    status: 202,
    body: restart(h, c.path.name!),
  }),
  "/stacks/{name}/reset-app-data": (h, c) => {
    const s = stackOf(h, c.path.name!);
    const folders = s.reset_app_data?.folders ?? [];
    if (!folders.length) {
      throw new DemoProblem(409, "no_data_folders", `stack "${s.name}" declares no data folders; use Browse Stack Directories to manage its files`);
    }
    const cleared = folders.flatMap((f) => (f.path ? [f.path] : []));
    const snapshot = c.body.backup && s.reset_app_data?.backup_destination ? "abcdef1234567890" : "";
    return {
      status: 200,
      body: { cleared_paths: cleared, ...(snapshot ? { snapshot_id: snapshot } : {}) },
    };
  },
  "/stacks/{name}/freeze": (h, c) => ({
    status: 200,
    body: freezeThaw(h, c.path.name!, true),
  }),
  "/stacks/{name}/thaw": (h, c) => ({
    status: 200,
    body: freezeThaw(h, c.path.name!, false),
  }),
  "/stacks/{name}/links": (h, c) => ({
    status: 200,
    body: addStackLink(
      h,
      c.path.name!,
      String(c.body.target ?? ""),
      c.body.two_way === true,
    ),
  }),
  "/stacks/{name}/previous-copy/swap": (h, c) => {
    const s = stackOf(h, c.path.name!);
    if (!s.previous_copy) throw new DemoProblem(404, "no_previous_copy", `stack "${s.name}" has no previous copy`);
    s.previous_copy = { ...s.previous_copy, created_at: new Date().toISOString() };
    return { status: 200, body: s };
  },
  "/backup-destinations/{id}/restore-settings": (h, c) => {
    const id = Number(c.path.id);
    const snap = demoBrowseSnapshot(h, id, String(c.body.snapshot ?? ""));
    const picked = new Set((c.body.sections as string[] | undefined) ?? []);
    return {
      status: 200,
      body: {
        destination_id: id,
        snapshot_id: snap.id,
        server_id: snap.server_id,
        server_name: snap.server_name,
        core_version: snap.core_version,
        taken_at: snap.time,
        result: "restored",
        sections: snap.sections
          .filter((s) => picked.has(s.kind))
          .map((s) => ({
            kind: s.kind,
            result: "restored",
            error: "",
            count: s.count,
            kept: s.kind === "host_settings" ? ["network"] : [],
            arrays: [],
          })),
      },
    };
  },
  "/backups/{id}/run": (h, c) => ({
    status: 202,
    body: runBackup(h, Number(c.path.id)),
  }),
  "/backups/{id}/preview": (h, c) => (
    previewBackup(h, Number(c.path.id)),
    { status: 202 }
  ),
  "/backups/{id}/cancel": (h, c) => (
    cancelBackup(h, Number(c.path.id)),
    { status: 204 }
  ),
  "/backup-destinations/probe": (h, c) => {
    const restic = (c.body.restic ?? {}) as Record<string, unknown>;
    const intent = String(restic.intent ?? "");
    const now = iso(h.now());
    if (intent === "new") {
      return {
        status: 200,
        body: { ok: true, status: "ok", detail: "This location is empty and ready for a new repository.", summary: null },
      };
    }
    return {
      status: 200,
      body: {
        ok: true,
        status: "ok",
        detail: "",
        repo_version: 2,
        summary: {
          updated_at: now,
          servers: [
            {
              server_id: "00000000-0000-4000-8000-000000000001",
              server_name: "homelab",
              stacks: 3,
              last_backup: iso(h.now() - 8 * 60 * MIN),
              core_version: h.image.core.active,
            },
          ],
        },
      },
    };
  },
  "/backup-destinations/{id}/refresh": (h, c) => {
    const d = h.destinations.find((x) => x.id === Number(c.path.id));
    if (!d) throw missing("destination");
    if (d.kind !== "restic")
      throw new DemoProblem(400, "invalid_destination", "only a restic destination has a snapshot summary");
    const now = iso(h.now());
    d.summary = {
      updated_at: now,
      servers: d.summary?.servers ?? [],
    };
    return { status: 200, body: d };
  },
  "/backup-destinations/{id}/reveal-password": (h, c) => {
    const d = h.destinations.find((x) => x.id === Number(c.path.id));
    if (!d) throw missing("destination");
    if (String(c.body.confirm ?? "").trim() !== d.name)
      throw new DemoProblem(400, "confirm_mismatch", "confirmation does not match the destination's name");
    const password = "demo-restic-password-not-a-real-secret";
    const repo = d.restic?.repository ?? "";
    return {
      status: 200,
      body: {
        password,
        recovery_kit: `# homelab-ngx backup recovery kit: ${d.name}\n# Without this repository location, credentials and password, the backup cannot be read.\nRESTIC_REPOSITORY=${repo}\nRESTIC_PASSWORD=${password}\n`,
      },
    };
  },
  "/backup-destinations/{id}/change-password": (h, c) => {
    const d = h.destinations.find((x) => x.id === Number(c.path.id));
    if (!d) throw missing("destination");
    if (d.kind !== "restic") throw new DemoProblem(400, "invalid_destination", "only a restic destination has a password");
    if (String(c.body.confirm ?? "").trim() !== d.name)
      throw new DemoProblem(400, "confirm_mismatch", "confirmation does not match the destination's name");
    const chosen = String(c.body.password ?? "");
    const password = chosen || "demo-new-restic-password-not-a-real-secret";
    const repo = d.restic?.repository ?? "";
    return {
      status: 200,
      body: {
        destination: d,
        ...(chosen ? {} : { generated_password: password }),
        recovery_kit: `# homelab-ngx backup recovery kit: ${d.name}\n# Without this repository location, credentials and password, the backup cannot be read.\nRESTIC_REPOSITORY=${repo}\nRESTIC_PASSWORD=${password}\n`,
        key_id: "0d1e2m3o",
      },
    };
  },
  "/backup-destinations/{id}/check": (h, c) => {
    const d = h.destinations.find((x) => x.id === Number(c.path.id));
    if (!d) throw missing("destination");
    if (d.kind !== "restic")
      throw new DemoProblem(400, "invalid_destination", "only a restic destination can be checked");
    const now = iso(h.now());
    d.last_check = { started_at: now, finished_at: now, result: "success", error: "" };
    return { status: 202, body: { started_at: now, finished_at: null, result: "running", error: "" } };
  },
  "/backup-destinations/{id}/restore-plan": (h, c) => {
    const d = h.destinations.find((x) => x.id === Number(c.path.id));
    if (!d) throw missing("destination");
    if (d.kind !== "restic")
      throw new DemoProblem(400, "invalid_destination", "only a restic destination can be restored");
    const now = iso(h.now() - 8 * 60 * MIN);
    const reqStacks = (c.body.stacks as { stack?: string; snapshot_id?: string }[] | undefined) ?? [];
    if (reqStacks.length > 0 && reqStacks[0]?.snapshot_id) {
      const snap = demoBrowseSnapshot(h, d.id, reqStacks[0].snapshot_id);
      const st = h.stacks.find((x) => x.name === snap.stack);
      return {
        status: 200,
        body: {
          destination_id: d.id,
          destination_name: d.name,
          server_id: snap.server_id,
          app_data_path: "/var/lib/homelab/appdata/stacks",
          arrays: h.storage.pools.map((p) => p.mount_path),
          stacks: [
            {
              stack: snap.stack,
              snapshot_id: snap.id,
              short_id: snap.short_id,
              taken_at: snap.time,
              core_version: snap.core_version,
              commit: snap.commit,
              nixpkgs_rev: snap.nixpkgs_rev,
              installed: Boolean(st),
              state_dir: st?.app_data?.path ?? "",
              on_system: Boolean(st?.app_data?.on_system),
              has_previous_copy: Boolean(st?.previous_copy),
              autostart: Boolean(st?.autostart),
              running: Boolean(st?.running),
              installed_commit: st?.approved?.rev ?? "",
              newer_commit: false,
              error_code: st?.previous_copy ? "previous_copy_exists" : "",
              error: st?.previous_copy
                ? `stack "${snap.stack}" already has a previous copy; delete or swap it back before restoring again`
                : "",
              folders: snap.folders.map((f) => ({
                key: f.key,
                label: f.label,
                kind: f.kind,
                variable: f.variable,
                original_path: f.host_path,
                default_target: f.kind === "path_variable" ? f.host_path : `${st?.app_data?.path ?? ""}/root${f.container_path}`,
                size_bytes: f.size,
                missing_array: false,
              })),
            },
          ],
        },
      };
    }
    return {
      status: 200,
      body: {
        destination_id: d.id,
        destination_name: d.name,
        server_id: d.summary?.servers[0]?.server_id ?? "demo-server",
        app_data_path: "/var/lib/homelab/appdata/stacks",
        arrays: h.storage.pools.map((p) => p.mount_path),
        stacks: [
          {
            stack: "paperless",
            snapshot_id: "demo1234567890",
            short_id: "demo1234",
            taken_at: now,
            core_version: h.image.core.active,
            commit: "0123456789abcdef0123456789abcdef01234567",
            nixpkgs_rev: "fedcba9876543210fedcba9876543210fedcba98",
            installed: false,
            error_code: "",
            error: "",
            folders: [
              {
                key: "PAPERLESS_DATA",
                label: "Documents",
                kind: "path_variable",
                variable: "PAPERLESS_DATA",
                original_path: "/pool/paperless",
                default_target: "/pool/paperless",
                size_bytes: 256 * 1024 * 1024,
                missing_array: false,
              },
            ],
          },
        ],
      },
    };
  },
  "/backup-destinations/{id}/restore": () => {
    throw new DemoProblem(403, "not_in_demo", "Restoring stacks is turned off in the demo.");
  },
  "/backup-restores/{id}/cancel": () => {
    throw new DemoProblem(403, "not_in_demo", "Restoring stacks is turned off in the demo.");
  },
  "/backup-coverage/ignored": (h, c) => {
    const stack = String(c.body.stack ?? "").trim();
    if (!stack) throw new DemoProblem(400, "invalid_stack", "stack is required");
    h.ignoredStacks.add(stack);
    return { status: 204 };
  },
  "/system-updates/image/check": (h) => ({
    status: 200,
    body: checkImage(h),
  }),
  "/system-updates/image/download": (h, c) => ({
    status: 202,
    body: downloadImage(h, typeof c.body.version === "string" ? c.body.version : undefined),
  }),
  "/system-updates/image/core": (h) => ({
    status: 202,
    body: updateCoreImage(h),
  }),
  "/system-updates/image/release": (h, c) => ({
    status: 202,
    body: installImage(h, String(c.body.reboot ?? "")),
  }),
  "/system/power": (h, c) => ({
    status: 202,
    body: power(
      h,
      c.body.action === "poweroff" ? "poweroff" : "reboot",
      c.body.force === true,
      c.body.thaw === true,
    ),
  }),
  "/host-settings/wireguard/peers": (h, c) => {
    const settings = gets["/host-settings"](h, c) as Schema<"HostSettings">;
    const peer = {
      name: String(c.body.name ?? "device"),
      address: `10.99.0.${settings.wireguard.peers.length + 2}/32`,
      public_key: "DemoDeviceDemoDeviceDemoDeviceDemoDeviceDem0=",
    };
    settings.wireguard.peers.push(peer);
    const config = `[Interface]\nPrivateKey = DemoPrivateKeyDemoPrivateKeyDemoPrivateKey0=\nAddress = ${peer.address}\n\n[Peer]\nPublicKey = ${settings.wireguard.public_key}\nEndpoint = ${settings.wireguard.endpoint}\nAllowedIPs = 10.99.0.0/24\nPersistentKeepalive = 25\n`;
    return { status: 200, body: { settings, config } };
  },
  "/storage/pools": (h, c) => ({ status: 201, body: createPool(h, c.body) }),
  "/storage/import": (h, c) => ({ status: 201, body: importFound(h, c.body) }),
  "/storage/pools/{uuid}/disks": (h, c) => (
    addPoolDisk(h, c.path.uuid!, c.body),
    { status: 204 }
  ),
  "/system/power-meter/test": (h, c) => {
    const entity = String(c.body.entity ?? "");
    if (entity !== "sensor.server_plug_power")
      return {
        status: 200,
        body: {
          ok: false,
          code: "entity_not_found",
          error: `Home Assistant has no ${entity}`,
          watts: null,
        },
      };
    return {
      status: 200,
      body: {
        ok: true,
        name: "Server plug Power",
        watts: powerMeter(h).watts ?? 23.4,
      },
    };
  },
  "/notifications/read": (h, c) => ({
    status: 200,
    body: markNotificationsRead(h, Number(c.body.up_to ?? 0)),
  }),
  "/notification-channels": (h, c) => ({
    status: 201,
    body: createNotificationChannel(h, c.body),
  }),
  "/marketplaces": (h, c) => ({
    status: 201,
    body: addMarketplace(h, String(c.body.source ?? "")),
  }),
  "/marketplaces/{id}/refresh": (h, c) => ({
    status: 200,
    body: refreshMarketplace(h, Number(c.path.id)),
  }),
  "/notification-channels/{id}/test": (h, c) => {
    const id = Number(c.path.id);
    if (!listNotificationChannels(h).some((ch) => ch.id === id))
      throw missing("channel");
    return { status: 200, body: { ok: true } };
  },
};

/** The puts it acts out. */
const puts: Acts<"put"> = {
  "/routes/{id}": (h, c) => {
    const id = Number(c.path.id);
    const idx = h.routes.findIndex((r) => r.id === id);
    if (idx < 0) throw missing("route");
    const prev = h.routes[idx]!;
    const label = String(c.body.label ?? prev.label).trim().toLowerCase();
    const domain = String(c.body.domain ?? prev.domain).trim().toLowerCase();
    const port = Number(c.body.port ?? prev.port);
    const maxBody = String(c.body.max_body ?? "").trim();
    const publish = Boolean(c.body.publish);
    const isPublic = publish && Boolean(c.body.public);
    const tunnelPath = publish ? String(c.body.tunnel_path ?? "").trim() : "";
    const requireSignin = !publish && Boolean(c.body.require_signin);
    const signinBypass = requireSignin ? String(c.body.signin_bypass ?? "").trim() : "";
    if (h.routes.some((r) => r.id !== id && r.label === label && r.domain === domain)) {
      throw new DemoProblem(409, "duplicate_route", `a route for ${label}.${domain} already exists`);
    }
    const updated: Schema<"HostRoute"> = {
      ...prev,
      label,
      domain,
      host: `${label}.${domain}`,
      port,
      ...(maxBody ? { max_body: maxBody } : { max_body: undefined }),
      publish,
      public: isPublic,
      ...(tunnelPath ? { tunnel_path: tunnelPath } : { tunnel_path: undefined }),
      require_signin: requireSignin,
      ...(signinBypass ? { signin_bypass: signinBypass } : { signin_bypass: undefined }),
      updated_at: h.now(),
    };
    h.routes[idx] = updated;
    if (prev.suggestion === "suggested" && (prev.label !== label || prev.domain !== domain)) {
      const s = h.stacks.find((x) => x.name === prev.stack);
      if (s?.running) s.restart_needed = true;
    }
    return { status: 200, body: updated };
  },
  "/storage/appdata": (h, c) => {
    const uuid = String(c.body.pool_uuid ?? "").trim();
    const folder = String(c.body.folder ?? "").trim() || "appdata";
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(folder))
      throw new DemoProblem(400, "invalid_folder", "folder must be a plain name without slashes");
    const pool = h.storage.pools.find((p) => p.uuid === uuid);
    if (!pool) throw new DemoProblem(404, "unknown_pool", "no array with that UUID");
    if (pool.state !== "mounted") throw new DemoProblem(409, "pool_state", `${pool.label} is not mounted`);
    if (pool.read_only) throw new DemoProblem(409, "storage_readonly", `${pool.label} is read-only`);
    const nextPath = `${pool.mount_path}/${folder}`;
    const cur = h.storage.app_data;
    if (cur.path && cur.path !== nextPath && cur.stacks_on_app_data > 0)
      throw new DemoProblem(409, "appdata_in_use", `app-data folder is in use by ${cur.stacks_on_app_data} stack(s)`);
    h.storage.app_data = {
      path: nextPath,
      pool_uuid: pool.uuid,
      pool_label: pool.label,
      pool_role: pool.role,
      folder,
      mounted: true,
      read_only: false,
      stacks_on_app_data: cur.stacks_on_app_data,
      stacks_on_system: cur.stacks_on_system,
    };
    return { status: 200, body: h.storage.app_data };
  },
  "/stacks/{name}/egress": (h, c) => ({
    status: 200,
    body: setStackEgress(
      h,
      c.path.name!,
      Array.isArray(c.body.egress)
        ? (c.body.egress as Schema<"StackEgressIn">[])
        : [],
    ),
  }),
  "/notification-channels/{id}": (h, c) => {
    const ch = updateNotificationChannel(h, Number(c.path.id), c.body);
    if (!ch) throw missing("channel");
    return { status: 200, body: ch };
  },
  "/backup-settings": (h, c) => {
    const priority = String(c.body.priority);
    const hours = Number(c.body.time_limit_hours);
    if (priority !== "low" && priority !== "normal")
      throw new DemoProblem(400, "invalid_priority", "priority must be low or normal");
    if (!Number.isInteger(hours) || hours < 0 || hours > 720)
      throw new DemoProblem(400, "invalid_time_limit", "time_limit_hours must be 0 to 720");
    h.backupSettings = { priority, warn_uncovered: c.body.warn_uncovered === true, time_limit_hours: hours };
    return { status: 200, body: h.backupSettings };
  },
  "/storage-settings": (h, c) => {
    const every = Number(c.body.check_every_hours);
    const hold = Number(c.body.error_hold_hours);
    if (!Number.isInteger(every) || every < 1 || every > 24)
      throw new DemoProblem(400, "invalid_check_every", "check_every_hours must be 1 to 24");
    if (!Number.isInteger(hold) || hold < 1 || hold > 720)
      throw new DemoProblem(400, "invalid_error_hold", "error_hold_hours must be 1 to 720");
    h.storageSettings = { check_every_hours: every, error_hold_hours: hold };
    return { status: 200, body: h.storageSettings };
  },
  "/system/memory-profile": (h, c) => {
    const p = String(c.body.profile);
    if (p !== "off" && p !== "balanced" && p !== "generous")
      throw new DemoProblem(400, "invalid_setting", "profile: off, balanced or generous");
    h.memory = { profile: p };
    return { status: 200, body: memoryProfile(h) };
  },
  "/system/power-profile": (h, c) => {
    const p = String(c.body.profile);
    if (p !== "power-saver" && p !== "balanced" && p !== "performance")
      throw new DemoProblem(
        400,
        "invalid_setting",
        "profile: power-saver, balanced or performance",
      );
    const wired = Array.isArray(c.body.wired_sleep)
      ? [...new Set(c.body.wired_sleep.map(String))].sort()
      : h.profile.wired_sleep;
    h.profile = {
      profile: p,
      governor: String(c.body.governor ?? ""),
      wired_sleep: wired,
    };
    return { status: 200, body: powerProfile(h) };
  },
  "/system/power-meter": (h, c) => {
    const url = String(c.body.url ?? "").trim();
    const entity = String(c.body.entity ?? "").trim();
    const token = c.body.token === undefined ? undefined : String(c.body.token);
    const has =
      url === ""
        ? false
        : token === undefined
          ? h.meter.has_token
          : token !== "";
    if (url !== "" && !has)
      throw new DemoProblem(
        422,
        "token_required",
        "a long-lived access token from Home Assistant is needed",
      );
    h.meter = {
      url,
      entity,
      has_token: has,
      idle_only: c.body.idle_only === true,
    };
    return { status: 200, body: powerMeter(h) };
  },
};

/** The patches it acts out: renaming an array, and a subvolume's storage profile or copy count. */
const patches: Acts<"patch"> = {
  "/storage/pools/{uuid}": (h, c) => (
    updatePool(h, c.path.uuid!, c.body),
    { status: 204 }
  ),
  "/storage/subvolume": (h, c) => (
    updateSubvolumeProfile(h, c.body),
    { status: 204 }
  ),
};

/** The deletes it acts out: a pool, a pool's disk, a removal that is stopped, and links/channels. */
const deletes: Acts<"delete"> = {
  "/routes/{id}": (h, c) => {
    const id = Number(c.path.id);
    const idx = h.routes.findIndex((r) => r.id === id);
    if (idx < 0) throw missing("route");
    const [removed] = h.routes.splice(idx, 1);
    if (removed?.grant_key) {
      const s = h.stacks.find((x) => x.name === removed.stack);
      if (s && !s.declined_grants.includes(removed.grant_key)) {
        s.declined_grants = [...s.declined_grants, removed.grant_key];
      }
      if (removed.suggestion === "suggested" && s?.running) {
        s.restart_needed = true;
      }
    }
    return { status: 204 };
  },
  "/marketplaces/{id}": (h, c) => (
    removeMarketplace(h, Number(c.path.id)),
    { status: 204 }
  ),
  "/stacks/{name}/links/{target}": (h, c) => ({
    status: 200,
    body: removeStackLink(h, c.path.name!, c.path.target!),
  }),
  "/stacks/{name}/previous-copy": (h, c) => {
    const s = stackOf(h, c.path.name!);
    if (!s.previous_copy) throw new DemoProblem(404, "no_previous_copy", `stack "${s.name}" has no previous copy`);
    s.previous_copy = undefined;
    return { status: 200, body: s };
  },
  "/notification-channels/{id}": (h, c) => {
    if (!deleteNotificationChannel(h, Number(c.path.id)))
      throw missing("channel");
    return { status: 204 };
  },
  "/notifications/log": (h) => (
    clearNotificationLog(h),
    { status: 204 }
  ),
  "/backup-coverage/ignored": (h, c) => {
    const stack = (c.query.get("stack") ?? "").trim();
    if (!stack) throw new DemoProblem(400, "invalid_stack", "stack is required");
    h.ignoredStacks.delete(stack);
    return { status: 204 };
  },
  "/storage/pools/{uuid}": (h, c) => (
    deletePool(h, c.path.uuid!, c.query.get("confirm")),
    { status: 204 }
  ),
  "/storage/pools/{uuid}/disks": (h, c) => ({
    status: 202,
    body: removePoolDisk(h, c.path.uuid!, c.query.get("disk") ?? ""),
  }),
  "/storage/pools/{uuid}/operation": (h, c) => (
    endRemoval(h, c.path.uuid!),
    { status: 204 }
  ),
};

interface Route {
  re: RegExp;
  names: string[];
  run: (h: Host, c: Ctx) => { status: number; body?: unknown };
}

function compile(
  table: { [path: string]: ((h: Host, c: Ctx) => unknown) | undefined },
  wrap: (v: unknown) => { status: number; body?: unknown },
): Route[] {
  return Object.entries(table)
    .sort(
      ([a], [b]) =>
        (a.match(/{/g)?.length ?? 0) - (b.match(/{/g)?.length ?? 0) ||
        b.length - a.length,
    )
    .map(([pattern, fn]) => {
      const names: string[] = [];
      const re = new RegExp(
        "^" +
          pattern.replace(
            /{(\w+)}/g,
            (_, n: string) => (names.push(n), "([^/]+)"),
          ) +
          "$",
      );
      return { re, names, run: (h, c) => wrap(fn!(h, c)) };
    });
}

const getRoutes = compile(gets, (body) => ({ status: 200, body }));
const postRoutes = compile(
  posts,
  (v) => v as { status: number; body?: unknown },
);
const putRoutes = compile(puts, (v) => v as { status: number; body?: unknown });
const patchRoutes = compile(
  patches,
  (v) => v as { status: number; body?: unknown },
);
const deleteRoutes = compile(
  deletes,
  (v) => v as { status: number; body?: unknown },
);

const json = (status: number, body: unknown, type = "application/json") =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": type },
  });
const problem = (status: number, code: string, detail: string) =>
  json(
    status,
    { type: "about:blank", title: detail, status, code, detail },
    "application/problem+json",
  );

/** A fetch that answers from a demo host. */
export function demoFetchFor(h: Host) {
  return async (input: Request): Promise<Response> => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api/, "");
    const get = input.method === "GET";
    tick(h);
    // A host that reboots answers nothing, as a browser sees it.
    if (h.now() < h.downUntil) throw new TypeError("Failed to fetch");
    const routes = get
      ? getRoutes
      : input.method === "POST"
        ? postRoutes
        : input.method === "PUT"
          ? putRoutes
          : input.method === "PATCH"
            ? patchRoutes
            : input.method === "DELETE"
              ? deleteRoutes
              : [];
    for (const r of routes) {
      const m = r.re.exec(path);
      if (!m) continue;
      const ctx: Ctx = {
        path: Object.fromEntries(
          r.names.map((n, i) => [n, decodeURIComponent(m[i + 1]!)]),
        ),
        query: url.searchParams,
        body: {},
      };
      if (!get)
        ctx.body = (await input.json().catch(() => ({}))) as Record<
          string,
          unknown
        >;
      try {
        const out = r.run(h, ctx);
        // A copy: the page must not hold the host's own objects.
        return out.body === undefined
          ? new Response(null, { status: out.status })
          : json(out.status, out.body);
      } catch (e) {
        if (e instanceof DemoProblem)
          return problem(e.status, e.code, e.message);
        throw e;
      }
    }
    if (get) return problem(404, "not_found", "The demo has nothing here.");
    return problem(403, "not_in_demo", "Not in the demo. Nothing was changed.");
  };
}

/** The one host a visit to the demo runs on. */
export const host = newHost();
// scripts/screenshots.mjs sets this, for a host with nothing wrong.
try {
  if (typeof localStorage !== "undefined" && localStorage.getItem("demo-healthy")) heal(host);
} catch {
  // No storage: the demo as it is.
}
export const demoFetch = demoFetchFor(host);
