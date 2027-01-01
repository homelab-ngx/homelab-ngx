/**
 * The demo's host: one made-up home server, held in memory. Every page of
 * the demo reads it through the fake API (fetch.ts), and four flows change
 * it: approving a stack's grants, updating and rolling back a stack, running
 * a backup, and installing an image update. A reload starts it again.
 *
 * Nothing here is a real host's: the domain is home.example and the
 * addresses are from the documentation ranges.
 */
import type { Schema } from "#lib/api/client.ts";
import {
  seedNotifications,
  type DemoNotificationsState,
} from "./notifications.ts";
import { seedJobs, type DemoJobsState } from "./jobs.ts";

type Stack = Schema<"Stack">;
type Manifest = Schema<"StackManifest">;
type Backup = Schema<"Backup">;
type BackupRun = Schema<"BackupRun">;
type Disk = Schema<"Disk">;

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;
// The dashboard counts in powers of ten, as disk makers do.
const GB = 1e9;
const TB = 1e12;

/** A step that takes time: it is applied by the first read after `at`. */
interface Pending {
  at: number;
  apply: () => void;
}

export interface DemoLinkRecord {
  from: string;
  to: string;
  two_way: boolean;
  updated_at: string;
}

export interface DemoMarketplaceService {
  unit: string;
  label?: string;
  description?: string;
  upstream?: string;
  icon?: string;
}

export interface DemoMarketplaceStack {
  source: string;
  /** The source's parts, as the daemon would send them: written here, not read from the source. */
  source_parts: Schema<"Parts">;
  /** The id of the marketplace that lists it. */
  marketplace: number;
  name: string;
  description?: string;
  icon?: string;
  version: string;
  /** The marketplace features it: it comes first in search. */
  featured?: boolean;
  /** Why it cannot be added. A stack with no listing (any problem but fetch_failed) has no name and no services. */
  problem?: Schema<"MarketplaceSearchApp">["problem"];
  problem_detail?: string;
  /** How many stacks on the host have its repo. */
  installed: number;
  services: DemoMarketplaceService[];
}

export interface Host {
  now: () => number;
  stacks: Stack[];
  routes: Schema<"HostRoute">[];
  nextRouteId: number;
  marketplaces: Schema<"Marketplace">[];
  marketplaceStacks: DemoMarketplaceStack[];
  linkRecords: DemoLinkRecord[];
  services: Schema<"ServiceInfo">[];
  updates: Schema<"StackUpdate">[];
  backups: Backup[];
  ignoredStacks: Set<string>;
  backupSettings: Schema<"BackupSettings">;
  storageSettings: Schema<"StorageSettings">;
  destinations: Schema<"Destination">[];
  runs: Schema<"BackupRunDetail">[];
  /** Each backup's newest preview, by backup id. */
  previews: Record<number, Schema<"BackupPreview">>;
  image: Schema<"ImageStatus">;
  changelog: Schema<"ReleaseNote">[];
  deploys: Schema<"CoreDeploy">[];
  storage: Schema<"StorageStatus">;
  power: Schema<"PowerStatus">;
  profile: Schema<"PowerProfileSettings">;
  memory: Schema<"MemoryProfileSettings">;
  meter: {
    url: string;
    entity: string;
    has_token: boolean;
    idle_only: boolean;
  };
  notifications: DemoNotificationsState;
  jobs: DemoJobsState;
  /** Until when the host is down (ms): every request fails, as when it reboots. */
  downUntil: number;
  pending: Pending[];
}

const rev = (seed: string) =>
  Array.from({ length: 40 }, (_, i) =>
    ((seed.charCodeAt(i % seed.length) * (i + 7)) % 16).toString(16),
  ).join("");

interface DemoGrants {
  routes?: { host: string; port: number; max_body?: string; reason?: string }[];
  ports?: { port: number; to?: number; proto?: "tcp" | "udp"; from: string[]; reason?: string }[];
  egress?: { to: string; port: number; proto?: "tcp" | "udp"; reason?: string }[];
  discovery?: { port?: number; protocol?: string; reason?: string }[];
  announce?: { name?: string; type: string; port?: number; txt?: string[]; reason?: string }[];
  gpu?: boolean;
  containers?: boolean;
  api?: string[];
}

const demoGrantData = new WeakMap<Manifest, DemoGrants>();

function manifest(name: string, input: Partial<Manifest & DemoGrants>): Manifest {
  const { routes, ports, egress, discovery, announce, gpu, containers, api, ...rest } = input;
  const clean: Manifest = {
    name,
    version: "1.0",
    nixpkgs: "nixos-26.05",
    health: { units: [name] },
    ...rest,
  };
  demoGrantData.set(clean, { routes, ports, egress, discovery, announce, gpu, containers, api });
  return clean;
}

interface StackSeed {
  name: string;
  label: string;
  units: string[];
  cpu: number;
  memory: number;
  generation: number;
  manifest: Partial<Manifest & DemoGrants>;
  variables?: Schema<"StackVariable">[];
}

const pathVar = (
  name: string,
  value: string,
  description: string,
): Schema<"StackVariable"> => ({
  name,
  kind: "path",
  description,
  declared: true,
  required: true,
  secret: false,
  in_env: true,
  set: true,
  source: "stored",
  value,
  mount: `/data/${name.toLowerCase()}`,
});

const secretVar = (
  name: string,
  description: string,
): Schema<"StackVariable"> => ({
  name,
  kind: "secret",
  description,
  declared: true,
  required: true,
  secret: true,
  in_env: false,
  set: true,
  source: "stored",
});

const SEEDS: StackSeed[] = [
  {
    name: "photos",
    label: "Photos",
    units: ["immich", "postgres", "redis"],
    cpu: 3.1,
    memory: 2.4 * GB,
    generation: 14,
    manifest: {
      icon: "immich",
      services: [
        { unit: "immich.service", icon: "immich" },
        { unit: "postgres.service", icon: "postgresql" },
        { unit: "redis.service", icon: "redis" },
      ],
      routes: [{ host: "photos", port: 2283, max_body: "50G" }],
      gpu: true,
      backup: {
        prepare: "immich-dump",
        folders: [
          { label: "Library", variable: "LIBRARY" },
          { label: "Database dump", path: "/var/backup" },
        ],
      },
      health: {
        units: ["immich"],
        http: { path: "/api/server/ping", port: 2283 },
      },
    },
    variables: [
      pathVar(
        "LIBRARY",
        "/pool/photos",
        "Where the photo library is kept.",
      ),
      secretVar("DB_PASSWORD", "The database's password."),
    ],
  },
  {
    name: "media",
    label: "Media",
    units: ["jellyfin"],
    cpu: 6.4,
    memory: 1.1 * GB,
    generation: 9,
    manifest: {
      icon: "jellyfin",
      services: [{ unit: "jellyfin.service", icon: "jellyfin" }],
      routes: [{ host: "media", port: 8096 }],
      gpu: true,
      health: { units: ["jellyfin"], http: { path: "/health", port: 8096 } },
    },
    variables: [
      pathVar("MEDIA", "/pool/media", "Films, series and music."),
    ],
  },
  {
    name: "documents",
    label: "Documents",
    units: ["paperless", "postgres", "redis"],
    cpu: 0.8,
    memory: 900 * 1024 ** 2,
    generation: 6,
    manifest: {
      icon: "paperless-ngx",
      services: [
        { unit: "paperless.service", icon: "paperless-ngx" },
        { unit: "postgres.service", icon: "postgresql" },
        { unit: "redis.service", icon: "redis" },
      ],
      routes: [{ host: "documents", port: 8000 }],
      backup: { folders: [{ label: "Documents", variable: "DOCUMENTS" }] },
    },
    variables: [
      pathVar(
        "DOCUMENTS",
        "/pool/documents",
        "Scanned and archived documents.",
      ),
      secretVar("SECRET_KEY", "Signs sessions."),
    ],
  },
  {
    name: "home",
    label: "Home",
    units: ["home-assistant", "mosquitto"],
    cpu: 1.9,
    memory: 700 * 1024 ** 2,
    generation: 21,
    manifest: {
      icon: "home-assistant",
      services: [
        { unit: "home-assistant.service", icon: "home-assistant" },
        { unit: "mosquitto.service", icon: "mosquitto" },
      ],
      routes: [{ host: "home", port: 8123 }],
      ports: [{ port: 1883, proto: "tcp", to: 1883, from: ["$IOT"] }],
      egress: [
        { to: "$HUB", port: 80, proto: "tcp" },
        { to: "$REMOTE", port: 8443, proto: "tcp" },
      ],
      api: ["read"],
      backup: { folders: [{ label: "Configuration", path: "/var/lib/hass" }] },
    },
    variables: [
      {
        name: "IOT",
        kind: "address",
        description: "The devices that may reach MQTT.",
        declared: true,
        required: true,
        secret: false,
        in_env: false,
        set: true,
        source: "stored",
        value: "vpn,192.0.2.0/26",
        networks: { lan: ["192.0.2.0/24"], vpn: ["10.99.0.0/24"], tailnet: [] },
      },
      {
        name: "HUB",
        kind: "address",
        single: true,
        description: "The Zigbee hub the bridge connects to.",
        declared: true,
        required: true,
        secret: false,
        in_env: false,
        set: true,
        source: "stored",
        value: "192.0.2.40",
      },
      {
        name: "REMOTE",
        kind: "address",
        description: "Off-site relay over Tailscale.",
        declared: true,
        required: false,
        secret: false,
        in_env: false,
        set: true,
        source: "stored",
        value: "tailnet",
        networks: { lan: ["192.0.2.0/24"], vpn: ["10.99.0.0/24"], tailnet: [] },
      },
    ],
  },
  {
    name: "downloads",
    label: "Downloads",
    units: ["sonarr", "radarr", "prowlarr", "qbittorrent"],
    cpu: 2.2,
    memory: 1.3 * GB,
    generation: 11,
    manifest: {
      icon: "sonarr",
      services: [
        { unit: "sonarr.service", icon: "sonarr" },
        { unit: "radarr.service", icon: "radarr" },
        { unit: "prowlarr.service", icon: "prowlarr" },
        { unit: "qbittorrent.service", icon: "qbittorrent" },
      ],
      routes: [
        { host: "series", port: 8989 },
        { host: "films", port: 7878 },
      ],
      egress: [{ to: "0.0.0.0/0", port: 443, proto: "tcp" }],
    },
    variables: [
      pathVar("MEDIA", "/pool/media", "Where finished downloads go."),
    ],
  },
  {
    name: "git",
    label: "Git",
    units: ["forgejo"],
    cpu: 0.4,
    memory: 310 * 1024 ** 2,
    generation: 4,
    manifest: {
      icon: "forgejo",
      services: [{ unit: "forgejo.service", icon: "forgejo" }],
      routes: [{ host: "git", port: 3000 }],
      ports: [{ port: 2222, proto: "tcp", to: 22, from: ["192.0.2.0/24"] }],
      backup: {
        folders: [{ label: "Repositories", path: "/var/lib/forgejo" }],
      },
    },
  },
];

const share = (k: number, n: number) =>
  n === 1 ? 1 : k === 0 ? 0.64 : 0.36 / (n - 1);

export const iso = (t: number) => new Date(t).toISOString();

const DEMO_DISCOVERY_GROUPS: Record<string, { group: string; mode: string }> = {
  ssdp: { group: "239.255.255.250:1900", mode: "searches, announcements" },
  wsd: { group: "239.255.255.250:3702", mode: "searches, announcements" },
  gdm: { group: "239.0.0.250:32414", mode: "searches" },
};

function demoAddrValue(s: string): string {
  return s.startsWith("$") ? s.slice(1) : s;
}

function demoGrants(m: Manifest): Schema<"StackGrant">[] {
  const g = demoGrantData.get(m) ?? {};
  const out: Schema<"StackGrant">[] = [];
  for (const r of g.routes ?? []) {
    const fields: Schema<"StackGrantField">[] = [];
    if (r.port) fields.push({ name: "port", value: String(r.port) });
    if (r.max_body) fields.push({ name: "max_body", value: r.max_body });
    out.push({ key: `route:${r.host}`, kind: "route", subject: r.host, fields, ...(r.reason ? { reason: r.reason } : {}) });
  }
  for (const v of m.variables ?? []) {
    if (v.kind !== "path") continue;
    const fields: Schema<"StackGrantField">[] = [
      { name: "mount", value: v.mount ?? "" },
      { name: "mode", value: v.read_only ? "read-only" : "read-write" },
    ];
    if (v.default !== undefined) fields.push({ name: "default", value: v.default });
    out.push({ key: `storage:${v.name}`, kind: "storage", subject: v.name, fields, may_fail: true, requires_restart: true });
  }
  if (g.gpu) {
    out.push({ key: "gpu", kind: "gpu", subject: "/dev/dri", fields: [], may_fail: true, requires_restart: true });
  }
  for (const e of g.egress ?? []) {
    const proto = e.proto ?? "tcp";
    const portSpec = `${e.port}/${proto}`;
    out.push({
      key: `egress:${e.to}:${portSpec}`,
      kind: "egress",
      subject: demoAddrValue(e.to),
      fields: [{ name: "port", value: portSpec }],
      ...(e.reason ? { reason: e.reason } : {}),
    });
  }
  for (const p of g.ports ?? []) {
    const proto = p.proto ?? "tcp";
    const subject = `${p.port}/${proto}`;
    out.push({
      key: `port:${subject}`,
      kind: "port",
      subject,
      fields: [
        { name: "from", value: (p.from ?? []).map(demoAddrValue).join(", ") },
        { name: "stack_port", value: String(p.to ?? p.port) },
      ],
      ...(p.reason ? { reason: p.reason } : {}),
    });
  }
  for (const d of g.discovery ?? []) {
    if (d.protocol) {
      const info = DEMO_DISCOVERY_GROUPS[d.protocol];
      const fields: Schema<"StackGrantField">[] = info
        ? [
            { name: "group", value: info.group },
            { name: "mode", value: info.mode },
          ]
        : [];
      out.push({ key: `discovery:${d.protocol}`, kind: "discovery", subject: d.protocol, fields, ...(d.reason ? { reason: d.reason } : {}) });
    } else if (d.port) {
      out.push({
        key: `discovery:${d.port}`,
        kind: "discovery",
        subject: `${d.port}/udp`,
        fields: [{ name: "mode", value: "broadcast" }],
        ...(d.reason ? { reason: d.reason } : {}),
      });
    }
  }
  for (const a of g.announce ?? []) {
    const key = a.name ? `announce:${a.type}:${a.name}` : `announce:${a.type}`;
    const name = a.name?.startsWith("$") ? a.name.slice(1) : (a.name ?? "");
    const fields: Schema<"StackGrantField">[] = [{ name: "name", value: name }];
    if (a.port) fields.push({ name: "port", value: String(a.port) });
    if (a.txt?.length) fields.push({ name: "txt", value: a.txt.join(", ") });
    out.push({ key, kind: "announce", subject: a.type, fields, ...(a.reason ? { reason: a.reason } : {}) });
  }
  if (g.containers) {
    out.push({
      key: "containers",
      kind: "containers",
      subject: "podman",
      fields: [{ name: "syscalls", value: "bpf, add_key, keyctl" }],
      may_fail: true,
      requires_restart: true,
    });
  }
  for (const scope of g.api ?? []) {
    out.push({ key: `api:${scope}`, kind: "api", subject: scope, fields: [], requires_restart: true });
  }
  return out;
}

/**
 * When a seeded stack's container started: a minute apart after the host's
 * boot six days ago (/version's booted_at), Media again after its update 19 h ago.
 */
const stackStart = (i: number, now: number): number =>
  i === 1 ? now - 19 * HOUR : now - 6 * DAY + (i + 1) * MIN;

function seedStack(s: StackSeed, i: number, now: number): Stack {
  const m = manifest(s.name, s.manifest);
  const at = now - (i + 2) * 3 * DAY;
  const approved = {
    at: iso(at),
    grants: demoGrants(m),
    manifest: m,
    rev: rev(s.name),
    url: `https://git.home.example/stacks/${s.name}`,
  };
  const resetFolders = (s.manifest.backup?.folders ?? []).map((f, idx) => {
    const key = f.variable ?? f.path ?? `folder-${idx}`;
    let path = "";
    if (f.path) path = `/cache/appdata/${s.name}/root${f.path}`;
    else if (f.variable) path = s.variables?.find((v) => v.name === f.variable)?.value ?? "";
    return { key, label: f.label, ...(path ? { path } : {}) };
  });
  return {
    name: s.name,
    label: s.label,
    app_data: {
      state: "ready",
      path: `/cache/appdata/${s.name}`,
      array: "App data",
      mount_path: "/cache",
    },
    reset_app_data: { folders: resetFolders, backup_destination: "Offsite" },
    // Replaced in newHost by a value read from the stack and its services.
    health: { state: "stopped", active: 0, total: 0, failed: [] },
    address: `10.88.${i + 1}.2`,
    source: `git+https://git.home.example/stacks/${s.name}`,
    source_parts: {
      name: `git.home.example/stacks/${s.name}`,
      owner: "git.home.example",
      web_url: `https://git.home.example/stacks/${s.name}`,
      local: false,
    },
    source_dirty: false,
    created_at: iso(now - (120 - i * 11) * DAY),
    approved,
    fetched: approved,
    commits: [],
    generation: s.generation,
    generations: [0, 1, 2]
      .filter((k) => s.generation - k > 0)
      .map((k) => ({
        id: s.generation - k,
        built_at: iso(at - k * 9 * DAY),
        failed: false,
        rev: k === 0 ? approved.rev : rev(s.name + k),
        nixpkgs_rev: rev("nixpkgs" + k),
        // The media stack packages one app from a flake with a nixpkgs of its own.
        own_nixpkgs:
          s.name === "media"
            ? [
                {
                  input: "deemix",
                  rev: rev("deemix-nixpkgs"),
                  modified: iso(at - 160 * DAY),
                },
              ]
            : [],
      })),
    disabled_services: [],
    new_grants: [],
    grant_changes: [],
    new_services: [],
    declined_grants: [],
    nixpkgs: "nixos-26.05",
    nixpkgs_rev: rev("nixpkgs0"),
    restart_needed: false,
    idle_grants: [],
    running: true,
    started_at: iso(stackStart(i, now)),
    want_running: true,
    autostart: true,
    frozen: false,
    update_reasons: [],
    app_updates: [],
    app_versions: [],
    quiet_updates: "default",
    update_state: "up_to_date",
    usage: { cpu_percent: s.cpu, memory_bytes: Math.round(s.memory) },
    folders: [],
    added_egress: [],
    links: [],
    network: {
      address: `10.88.${i + 1}.2`,
      gateway: `10.88.${i + 1}.1`,
      nodes: [],
      reachable_from: [],
      other_stacks: 0,
    },
    variables: s.variables ?? [],
    variables_ready: true,
  };
}

function disk(
  name: string,
  model: string,
  size: number,
  label: string,
  health: Partial<Schema<"DiskHealth">>,
  now: number,
  used?: number,
): Disk {
  return {
    name,
    path: `/dev/${name}`,
    model,
    serial: `DEMO${name.toUpperCase()}0${size % 97}`,
    size,
    type: "disk",
    fstype: "bcachefs",
    label: "tank",
    bcachefs_label: label,
    friendly_name: model,
    mountpoint: "",
    data_target: label.split(".")[0] ?? "",
    metadata_target: "ssd",
    kind: label.startsWith("ssd") || label.startsWith("nvme") ? "ssd" : "hdd",
    contents: "",
    state: "rw",
    ...(used !== undefined
      ? {
          usage: {
            size_bytes: size,
            used_bytes: used,
            used_percent: Math.round((used / size) * 100),
          },
        }
      : {}),
    health: {
      bad_sectors: 0,
      checked_at: iso(now - 20 * MIN),
      passed: true,
      power_on_hours: 11200,
      temperature_c: 34,
      ...health,
    },
  };
}

function run(
  id: number,
  b: { id: number; name: string },
  startedAgo: number,
  took: number,
  bytes: number,
  now: number,
  result: BackupRun["result"] = "success",
): BackupRun {
  return {
    id,
    backup_id: b.id,
    backup_name: b.name,
    bytes,
    files: Math.round(bytes / (3.2 * 1024 ** 2)),
    error:
      result === "failure"
        ? "the destination did not answer: dial tcp: i/o timeout"
        : "",
    started_at: iso(now - startedAgo),
    finished_at: iso(now - startedAgo + took),
    result,
    trigger: "cron",
  };
}

function seedBackups(now: number): {
  backups: Backup[];
  destinations: Schema<"Destination">[];
} {
  const keep = { daily: 7, weekly: 4, monthly: 12, yearly: 2 };
  const destinations: Schema<"Destination">[] = [
    {
      id: 1,
      name: "Offsite",
      kind: "restic",
      keep,
      delete_removed: false,
      password_confirmed: true,
      restic: {
        repository: "s3:s3.eu-central-003.example/home-backup",
        env_names: ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"],
      },
      used_by: [],
      last_check: {
        started_at: iso(now - 2 * DAY),
        finished_at: iso(now - 2 * DAY + 4 * MIN),
        result: "success",
        error: "",
      },
      summary: {
        updated_at: iso(now - 8 * HOUR),
        servers: [
          {
            server_id: "00000000-0000-4000-8000-000000000001",
            server_name: "homelab",
            stacks: 3,
            last_backup: iso(now - 8 * HOUR),
            core_version: "0.7.10",
          },
        ],
      },
      created_at: iso(now - 110 * DAY),
      updated_at: iso(now - 30 * DAY),
    },
    {
      id: 2,
      name: "NAS in the cellar",
      kind: "s3",
      keep,
      delete_removed: true,
      password_confirmed: true,
      s3: {
        endpoint: "https://s3.cellar.example",
        region: "local",
        bucket: "homelab-mirror",
        prefix: "backups",
        access_key_id: "CELLARKEY",
      },
      used_by: [],
      last_check: null,
      summary: null,
      created_at: iso(now - 90 * DAY),
      updated_at: iso(now - 90 * DAY),
    },
  ];
  const ref = (id: number) => {
    const d = destinations.find((x) => x.id === id)!;
    return { id: d.id, kind: d.kind, name: d.name, ready: true };
  };
  const stackSource = (
    stack: string,
    folders: { key: string; label: string; host_path: string; skipped?: boolean }[],
  ): Schema<"Source"> => ({
    kind: "stack",
    stack,
    skip_folders: folders.filter((f) => f.skipped).map((f) => f.key),
    label: stack,
    host_path: "",
    path: "",
    problem: "",
    remote_path: null,
    size_only: false,
    excludes: [],
    folders: folders.map((f) => ({
      key: f.key,
      label: f.label,
      host_path: f.host_path,
      skipped: !!f.skipped,
      excludes: [],
      problem: "",
    })),
  });
  const pathSource = (path: string): Schema<"Source"> => ({
    kind: "path",
    stack: "",
    skip_folders: [],
    label: path,
    host_path: path,
    path,
    problem: "",
    remote_path: null,
    size_only: false,
    excludes: [],
    folders: [],
  });
  const make = (
    id: number,
    name: string,
    schedule: string,
    dests: number[],
    sources: Schema<"Source">[],
    bytes: number,
    lastAgo: number,
    failed = false,
    period = DAY,
  ): Backup => {
    const recent = [0, 1, 2, 3, 4].map((k) =>
      run(
        id * 100 - k,
        { id, name },
        lastAgo + k * period,
        (6 + k) * MIN,
        bytes,
        now,
        failed && k === 0 ? "failure" : "success",
      ),
    );
    return {
      id,
      name,
      schedule,
      enabled: true,
      bwlimit: "",
      healthcheck_url: "",
      transfers: 4,
      destinations: dests.map(ref),
      sources,
      running: false,
      previewing: false,
      has_preview: false,
      overdue: false,
      last_run: recent[0] ?? null,
      last_success: failed ? recent[1]!.finished_at : recent[0]!.finished_at,
      next_run: iso(now - lastAgo + period),
      recent_runs: recent,
      created_at: iso(now - 100 * DAY),
      updated_at: iso(now - 12 * DAY),
    };
  };
  const server: Schema<"Source"> = {
    kind: "server",
    stack: "",
    skip_folders: [],
    label: "Server",
    host_path: "",
    path: "",
    problem: "",
    remote_path: null,
    size_only: false,
    excludes: [],
    folders: [],
  };
  const backups: Backup[] = [
    make(
      1,
      "Photos",
      "0 2 * * *",
      [1, 2],
      [
        stackSource("photos", [
          { key: "LIBRARY", label: "Library", host_path: "/pool/photos" },
          { key: "/var/backup", label: "Database dump", host_path: "/var/backup" },
        ]),
      ],
      2.4 * GB,
      9 * HOUR,
    ),
    make(
      2,
      "Documents and git",
      "30 2 * * *",
      [1],
      [
        stackSource("documents", [
          { key: "DOCUMENTS", label: "Documents", host_path: "/pool/documents" },
        ]),
        stackSource("git", [
          { key: "/var/lib/forgejo", label: "Repositories", host_path: "/var/lib/forgejo" },
        ]),
      ],
      310 * 1024 ** 2,
      8.5 * HOUR,
    ),
    make(3, "Server", "0 3 * * *", [1], [server], 48 * 1024 ** 2, 8 * HOUR),
    make(
      4,
      "Media, weekly",
      "0 4 * * 0",
      [2],
      [pathSource("/pool/media")],
      38 * GB,
      3 * DAY,
      true,
      7 * DAY,
    ),
  ];
  for (const d of destinations) {
    d.used_by = backups
      .filter((b) => b.destinations.some((bd) => bd.id === d.id))
      .map((b) => b.name);
  }
  return { destinations, backups };
}

/** A fresh host. `now` is the clock, so a test can move time. */
export function newHost(now: () => number = Date.now): Host {
  const t = now();
  const stacks = SEEDS.map((s, i) => seedStack(s, i, t));

  // Media has two commits waiting: an update to install.
  const media = stacks.find((s) => s.name === "media")!;
  media.update_state = "commits_available";
  media.update_reasons = ["definition"];
  media.commits = [
    {
      rev: rev("media-next"),
      at: iso(t - 5 * HOUR),
      subject: "jellyfin 10.11.4",
    },
    {
      rev: rev("media-mid"),
      at: iso(t - 2 * DAY),
      subject: "hardware decoding: use the render node the host passes in",
    },
  ];
  media.fetched = {
    ...media.approved!,
    rev: media.commits[0]!.rev,
    at: media.commits[0]!.at,
  };
  media.approved = media.fetched;

  // Home's newest commit asks for one more port: a grant to approve.
  const home = stacks.find((s) => s.name === "home")!;
  const homeGrants = demoGrantData.get(home.approved!.manifest) ?? {};
  const asked = manifest("home", {
    ...home.approved!.manifest,
    ...homeGrants,
    ports: [
      ...(homeGrants.ports ?? []),
      { port: 5353, proto: "udp", to: 5353, from: ["$IOT"] },
    ],
  });
  home.update_state = "needs_approval";
  home.update_reasons = ["definition"];
  home.commits = [
    {
      rev: rev("home-next"),
      at: iso(t - 26 * HOUR),
      subject: "mDNS for device discovery",
    },
  ];
  home.fetched = {
    ...home.approved!,
    rev: home.commits[0]!.rev,
    at: home.commits[0]!.at,
    grants: demoGrants(asked),
    manifest: asked,
  };
  home.new_grants = [
    {
      key: "port:5353/udp",
      kind: "port",
      subject: "5353/udp",
      fields: [
        { name: "from", value: "IOT" },
        { name: "stack_port", value: "5353" },
      ],
    },
  ];
  home.grant_changes = [
    {
      change: "added",
      key: "port:5353/udp",
      kind: "port",
      subject: "5353/udp",
      fields: [
        { name: "from", value: "IOT" },
        { name: "stack_port", value: "5353" },
      ],
      needs_approval: true,
    },
  ];

  // The operator disabled one of Downloads' services.
  const disabled = (stack: string, u: string) =>
    stack === "downloads" && u === "prowlarr";
  const services = SEEDS.flatMap((s, i) =>
    s.units.map((u, k) => ({
      name: u,
      unit_name: u.startsWith(`${s.name}-`) ? `${u}.service` : `${s.name}-${u}.service`,
      description: `${s.label}: ${u}`,
      stack: s.name,
      type: "Native" as const,
      masked: disabled(s.name, u),
      skipped: false,
      active_state: disabled(s.name, u) ? "inactive" : "active",
      sub_state: disabled(s.name, u) ? "dead" : "running",
      started_at: disabled(s.name, u)
        ? null
        : iso(stackStart(i, t) + 20_000 + k * 4000),
      // The first unit is the service itself; the rest are its helpers.
      ...(disabled(s.name, u)
        ? {}
        : {
            usage: {
              cpu_percent: +(s.cpu * share(k, s.units.length)).toFixed(1),
              memory_bytes: Math.round(s.memory * share(k, s.units.length)),
            },
          }),
    })),
  );

  const updates = stacks.flatMap((s, i) =>
    s.generations.map((g, k) => ({
      id: 1000 - i * 10 - k,
      stack: s.name,
      kind: (g.id === 1 ? "install" : "update") as "install" | "update",
      result: "healthy" as const,
      reason: "",
      rev: g.rev,
      from_generation: g.id - 1,
      to_generation: g.id,
      started_at: iso(Date.parse(g.built_at) - 3 * MIN),
      finished_at: g.built_at,
      changes:
        k === 0
          ? [
              {
                kind: "upgrade" as const,
                name: s.name,
                from: "1.4.2",
                to: "1.5.0",
              },
            ]
          : [],
    })),
  );

  const { backups, destinations } = seedBackups(t);

  const disks = [
    disk(
      "sda",
      "WDC WD120EFBX",
      12 * TB,
      "hdd.a",
      { power_on_hours: 18400, temperature_c: 36 },
      t,
      3.8 * TB,
    ),
    disk(
      "sdb",
      "ST8000VN004",
      8 * TB,
      "hdd.b",
      { power_on_hours: 31700, temperature_c: 39, bad_sectors: 8 },
      t,
      2.5 * TB,
    ),
    disk(
      "nvme1n1",
      "Samsung SSD 990 PRO 1TB",
      1 * TB,
      "ssd.a",
      { power_on_hours: 6100, temperature_c: 44 },
      t,
      920 * GB,
    ),
  ];
  // Raw figures: with two copies of each file, half of this is usable.
  const used = 9.6 * TB;
  const total = 21 * TB;
  // A Cache of two fast disks, mirrored, for databases and app data.
  const fast = [
    disk(
      "nvme2n1",
      "WD Black SN850X 2TB",
      2 * TB,
      "nvme.a",
      { power_on_hours: 4200, temperature_c: 47 },
      t,
      550 * GB,
    ),
    disk(
      "nvme3n1",
      "WD Black SN850X 2TB",
      2 * TB,
      "nvme.b",
      { power_on_hours: 4200, temperature_c: 46 },
      t,
      550 * GB,
    ),
  ];
  const fastUsed = 1.1 * TB;
  // A bcachefs from another host, plugged in: no array records it, so it can be imported.
  const sde: Disk = {
    ...disk("sde", "WD Elements 4TB", 4 * TB, "hdd.hdd1", { power_on_hours: 2300, temperature_c: 30 }, t),
    label: "backup",
    state: "",
    data_target: "",
    metadata_target: "",
    contents: 'bcachefs "backup"',
  };

  const h: Host = {
    now,
    stacks,
    services,
    updates,
    backups,
    destinations,
    runs: [],
    previews: {},
    image: {
      booted: "0.2.5",
      default: "0.2.5",
      source: "release",
      pending_reboot: false,
      available: [],
      installed: [
        { version: "0.2.5", state: "booted" },
        { version: "0.2.2", state: "good" },
      ],
      core: { active: "0.2.5", available: [], installed: ["0.2.5", "0.2.2"] },
      release: {
        latest: "0.2.6",
        image: "0.2.6",
        url: "https://dl.homelab-ngx.com",
        checked_at: iso(t - 7 * HOUR),
      },
    },
    changelog: [
      {
        version: "0.2.6",
        date: "2026-11-26",
        changes: [
          {
            area: "host",
            text: "add outbound SMTP relay and SMART disk health checks",
          },
          {
            area: "stacks",
            text: "fetch private repositories with a host SSH deploy key",
          },
          {
            area: "dashboard",
            text: "show short changelogs after an upgrade and under Updates",
          },
        ],
        url: "https://github.com/homelab-ngx/homelab-ngx/releases/tag/v0.2.6",
      },
      {
        version: "0.2.5",
        date: "2026-11-24",
        changes: [
          {
            area: "backups",
            text: "preview a backup run without copying data",
          },
          {
            area: "daemon",
            text: "stop running backups cleanly before unmounting pools",
          },
          { area: "image", text: "verify root verity errors during boot" },
        ],
        url: "https://github.com/homelab-ngx/homelab-ngx/releases/tag/v0.2.5",
      },
      {
        version: "0.2.2",
        date: "2026-11-19",
        changes: [
          {
            area: "dashboard",
            text: "follow an update and reboot step by step on the power screen",
          },
          {
            area: "host",
            text: "configure clock format, NTP servers, and console keyboard",
          },
          {
            area: "storage",
            text: "open and edit files from the storage browser",
          },
        ],
        more: 4,
        url: "https://github.com/homelab-ngx/homelab-ngx/releases/tag/v0.2.2",
      },
    ],
    deploys: [
      {
        id: 12,
        kind: "install",
        version: "0.2.5",
        rev: "",
        phase: "Health Check",
        steps: ["install", "apply", "restart", "health"],
        step: "health",
        reason: "",
        result: "healthy",
        log: "",
        failed_units: [],
        started_at: iso(t - 6 * DAY),
        finished_at: iso(t - 6 * DAY + 2 * MIN),
      },
      {
        id: 11,
        kind: "download",
        version: "0.2.5",
        rev: "",
        phase: "Prepare",
        steps: ["verify", "download", "prepare"],
        step: "prepare",
        reason: "",
        result: "healthy",
        log: "",
        failed_units: [],
        started_at: iso(t - 6 * DAY - HOUR),
        finished_at: iso(t - 6 * DAY - HOUR + 4 * MIN),
      },
    ],
    storage: {
      app_data: {
        path: "/cache/appdata",
        pool_uuid: "a3e9b7d4-1c2f-4e6a-8b5d-7f0c9e1a2b34",
        pool_label: "App data",
        pool_role: "cache",
        folder: "appdata",
        mounted: true,
        stacks_on_app_data: stacks.length,
        stacks_on_system: 0,
      },
      pools: [
        {
          role: "pool",
          label: "Tank",
          fs_label: "tank",
          uuid: "5f0c1a52-7d3e-4b8a-9c61-2e4d8a7b1c90",
          state: "mounted",
          mountdir: "/pool",
          mount_path: "/pool",
          compression: "",
          auto_mount: true,
          data_replicas: 2,
          metadata_replicas: 2,
          foreground_target: "ssd",
          promote_target: "ssd",
          background_target: "hdd",
          metadata_target: "ssd",
          disks,
          usage: {
            total_bytes: total,
            used_bytes: used,
            available_bytes: total - used,
            used_percent: (used / total) * 100,
            cached_bytes: 840 * GB,
            reconcile_metadata_bytes: 4.8 * GB,
          },
        },
        {
          role: "cache",
          label: "App data",
          fs_label: "apps",
          uuid: "a3e9b7d4-1c2f-4e6a-8b5d-7f0c9e1a2b34",
          state: "mounted",
          mountdir: "/cache",
          mount_path: "/cache",
          compression: "lz4",
          auto_mount: true,
          data_replicas: 2,
          metadata_replicas: 2,
          foreground_target: "",
          promote_target: "",
          background_target: "",
          metadata_target: "",
          disks: fast,
          usage: {
            total_bytes: 4 * TB,
            used_bytes: fastUsed,
            available_bytes: 4 * TB - fastUsed,
            used_percent: (fastUsed / (4 * TB)) * 100,
          },
        },
      ],
      subvolumes: [
        {
          id: "256",
          path: "/pool/photos",
          used_bytes: 1.1 * TB,
          measured_at: iso(t - HOUR),
          profile: "cached",
        },
        {
          id: "257",
          path: "/pool/media",
          used_bytes: 3.4 * TB,
          measured_at: iso(t - HOUR),
          profile: "cold",
        },
        {
          id: "258",
          path: "/pool/documents",
          used_bytes: 41 * GB,
          measured_at: iso(t - HOUR),
          profile: "hot",
        },
        {
          id: "259",
          path: "/pool/scratch",
          used_bytes: 220 * GB,
          measured_at: iso(t - HOUR),
          profile: "cached",
          data_replicas: 1,
        },
        {
          id: "256",
          path: "/cache/databases",
          used_bytes: 310 * GB,
          measured_at: iso(t - HOUR),
        },
        {
          id: "257",
          path: "/cache/appdata",
          used_bytes: 180 * GB,
          measured_at: iso(t - HOUR),
        },
      ],
      found: [
        {
          uuid: "c41b8e02-55d7-4a3e-9f10-6b2d7c8e9a51",
          fs_label: "backup",
          disks: [sde],
          missing: [],
          encrypted: false,
          data_replicas: 1,
          compression: "zstd",
          tiered: false,
          size: sde.size,
          state: "unmounted",
          mountdir: "",
        },
      ],
      unassigned: [
        {
          ...disk(
            "sdc",
            "ST8000VN004",
            8 * TB,
            "",
            { power_on_hours: 120, temperature_c: 31 },
            t,
          ),
          fstype: "",
          label: "",
          state: "",
          data_target: "",
          metadata_target: "",
        },
        {
          ...disk(
            "sdd",
            "Crucial MX500 500GB",
            500 * GB,
            "",
            { power_on_hours: 9800, temperature_c: 33 },
            t,
          ),
          kind: "ssd",
          fstype: "",
          label: "",
          state: "",
          data_target: "",
          metadata_target: "",
          has_children: true,
          contents: "2 partitions",
        },
        sde,
      ],
      partitions: [
        {
          uuid: "5b1d2c0e-7a44-4d0b-9c1f-2f8e6a3b9d10",
          path: "/dev/sdf1",
          disk: "Samsung SSD 870 EVO 1TB",
          fstype: "ext4",
          label: "scratch",
          size: 1000 * GB,
          state: "mounted",
          mountdir: "/var/mnt/scratch",
          mount_name: "scratch",
          auto_mount: true,
          read_only: false,
          usage: { total: 984 * GB, free: 610 * GB },
        },
        {
          uuid: "64A1-9C3E",
          path: "/dev/sdg1",
          disk: "WD Elements 2TB",
          fstype: "exfat",
          label: "Holiday 2025",
          size: 2000 * GB,
          state: "unmounted",
          mountdir: "",
          mount_name: "holiday-2025",
          auto_mount: false,
          read_only: false,
        },
      ],
    },
    power: idlePower("demo-boot-1"),
    profile: { profile: "balanced", governor: "", wired_sleep: [] },
    memory: { profile: "balanced" },
    meter: {
      url: "http://homeassistant.local:8123",
      entity: "sensor.server_plug_power",
      has_token: true,
      idle_only: false,
    },
    notifications: seedNotifications(t),
    jobs: seedJobs(t),
    marketplaces: [
      {
        id: 1,
        source: "github:homelab-ngx/marketplace",
        name: "homelab-ngx/marketplace",
        stacks: 23,
        skipped: 0,
        fetched_at: iso(t - 2 * HOUR),
        state: "fetched",
      },
      {
        id: 2,
        source: "github:kim/homelab-marketplace",
        name: "kim/homelab-marketplace",
        stacks: 4,
        skipped: 1,
        fetched_at: iso(t - 3 * DAY),
        state: "failed",
        error: "invalid_index",
        error_at: iso(t - 1 * HOUR),
      },
    ],
    marketplaceStacks: [
      {
        source: "github:homelab-ngx/stack-actual",
        source_parts: { name: "homelab-ngx/stack-actual", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-actual", local: false },
        marketplace: 1,
        installed: 0,
        name: "actual",
        description: "Actual Budget, a local-first personal finance app.",
        icon: "actual-budget",
        version: "1.1",
        services: [
          {
            unit: "actual.service",
            label: "Actual Budget",
            description: "A local-first personal finance app.",
            upstream: "https://actualbudget.org",
            icon: "actual-budget",
          },
        ],
      },
      {
        source: "github:homelab-ngx/stack-arr",
        source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
        marketplace: 1,
        installed: 1,
        name: "arr",
        description: "The arr apps for TV, films and music, with Usenet and indexers.",
        icon: "sonarr",
        version: "1.1",
        featured: true,
        services: [
          {
            unit: "sonarr.service",
            label: "Sonarr",
            description: "Smart PVR for Usenet and torrent users.",
            upstream: "https://sonarr.tv",
            icon: "sonarr",
          },
          {
            unit: "radarr.service",
            label: "Radarr",
            description: "Movie organizer and manager for Usenet and torrent users.",
            upstream: "https://radarr.video",
            icon: "radarr",
          },
          {
            unit: "lidarr.service",
            label: "Lidarr",
            description: "Music collection manager for Usenet and tracker users.",
            upstream: "https://lidarr.audio",
            icon: "lidarr",
          },
          {
            unit: "prowlarr.service",
            label: "Prowlarr",
            description: "Indexer manager and proxy for Usenet and trackers.",
            upstream: "https://prowlarr.com",
            icon: "prowlarr",
          },
          {
            unit: "postgresql.service",
            label: "PostgreSQL",
            upstream: "https://www.postgresql.org",
            icon: "postgresql",
          },
          {
            unit: "seerr.service",
            label: "Seerr",
            description: "Media request and discovery manager.",
            upstream: "https://docs.seerr.dev",
            icon: "jellyseerr",
          },
          {
            unit: "maintainerr.service",
            label: "Maintainerr",
            description: "Media library cleanup and rule engine.",
            upstream: "https://maintainerr.info",
            icon: "maintainerr",
          },
          {
            unit: "bazarr.service",
            label: "Bazarr",
            description: "Companion application to manage and download subtitles.",
            upstream: "https://www.bazarr.media",
            icon: "bazarr",
          },
          {
            unit: "sabnzbd.service",
            label: "SABnzbd",
            description: "Automated Usenet download tool.",
            upstream: "https://sabnzbd.org",
            icon: "sabnzbd",
          },
        ],
      },
      {
        source: "github:homelab-ngx/stack-audiobookshelf",
        source_parts: { name: "homelab-ngx/stack-audiobookshelf", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-audiobookshelf", local: false },
        marketplace: 1,
        installed: 0,
        name: "audiobookshelf",
        description: "Audiobookshelf, the audiobook and podcast server.",
        icon: "audiobookshelf",
        version: "1.1",
        services: [
          {
            unit: "audiobookshelf.service",
            label: "Audiobookshelf",
            description: "Self-hosted audiobook and podcast server.",
            upstream: "https://www.audiobookshelf.org",
            icon: "audiobookshelf",
          },
        ],
      },
      {
        source: "github:homelab-ngx/stack-immich",
        source_parts: { name: "homelab-ngx/stack-immich", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-immich", local: false },
        marketplace: 1,
        installed: 1,
        name: "immich",
        description: "Immich, the self-hosted photo and video library.",
        icon: "immich",
        version: "1.1",
        featured: true,
        services: [
          {
            unit: "immich-server.service",
            label: "Immich",
            description: "High performance self-hosted photo and video management solution.",
            upstream: "https://immich.app",
            icon: "immich",
          },
          {
            unit: "immich-machine-learning.service",
            label: "Immich machine learning",
            upstream: "https://immich.app",
            icon: "immich",
          },
          {
            unit: "postgresql.service",
            label: "PostgreSQL",
            upstream: "https://www.postgresql.org",
            icon: "postgresql",
          },
        ],
      },
      {
        source: "github:kim/stack-rtorrent",
        source_parts: { name: "kim/stack-rtorrent", owner: "kim", web_url: "https://github.com/kim/stack-rtorrent", local: false },
        marketplace: 2,
        installed: 0,
        name: "",
        version: "",
        problem: "manifest_too_new",
        problem_detail: "manifest version 2.0 needs a newer host (this host reads up to 1.1)",
        services: [],
      },
      {
        source: "github:homelab-ngx/stack-torrent",
        source_parts: { name: "homelab-ngx/stack-torrent", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-torrent", local: false },
        marketplace: 1,
        installed: 0,
        name: "torrent",
        description: "qBittorrent, Transmission and Deluge behind one WireGuard tunnel.",
        icon: "qbittorrent",
        version: "1.1",
        services: [
          {
            unit: "qbittorrent.service",
            label: "qBittorrent",
            description: "qBittorrent torrent client.",
            upstream: "https://www.qbittorrent.org",
            icon: "qbittorrent",
          },
          {
            unit: "transmission.service",
            label: "Transmission",
            description: "A fast, easy and free torrent client.",
            upstream: "https://transmissionbt.com",
            icon: "transmission",
          },
          {
            unit: "deluge.service",
            label: "Deluge",
            description: "Lightweight, full-featured torrent client.",
            upstream: "https://deluge-torrent.org",
            icon: "deluge",
          },
          {
            unit: "vpn.service",
            label: "WireGuard VPN",
            upstream: "https://www.wireguard.com",
            icon: "wireguard",
          },
          {
            unit: "qui.service",
            label: "Qui",
            description: "Fast web interface for managing downloads.",
            upstream: "https://github.com/autobrr/qui",
            icon: "qbittorrent",
          },
        ],
      },
    ],
    ignoredStacks: new Set<string>(["media"]),
    backupSettings: { priority: "low", warn_uncovered: true, time_limit_hours: 72 },
    storageSettings: { check_every_hours: 6, error_hold_hours: 24 },
    downUntil: 0,
    pending: [],
    linkRecords: [],
    routes: [],
    nextRouteId: 1,
  };
  withHealth(h);
  for (const s of h.stacks) {
    const declined = new Set(s.declined_grants ?? []);
    for (const g of s.approved?.grants ?? []) {
      if (g.kind !== "route" || declined.has(g.key)) continue;
      const host = g.subject.toLowerCase();
      const label = host.split(".")[0] ?? host;
      const port = Number(g.fields.find((f) => f.name === "port")?.value ?? "80");
      const maxBody = g.fields.find((f) => f.name === "max_body")?.value ?? "";
      h.routes.push({
        id: h.nextRouteId++,
        label,
        domain: "home.example",
        host: `${label}.home.example`,
        stack: s.name,
        port,
        ...(maxBody ? { max_body: maxBody } : {}),
        grant_key: g.key,
        suggestion: "suggested",
        serving: Boolean(s.running),
        publish: false,
        public: false,
        require_signin: false,
        created_at: t,
        updated_at: t,
      });
    }
  }
  const photosStack = h.stacks.find((s) => s.name === "immich");
  h.routes.push({
    id: h.nextRouteId++,
    label: "photos",
    domain: "example.net",
    host: "photos.example.net",
    stack: "immich",
    port: 2283,
    max_body: "50GB",
    suggestion: "none",
    serving: Boolean(photosStack?.running),
    publish: true,
    public: false,
    require_signin: false,
    created_at: t,
    updated_at: t,
  });
  // Seed initial stack links and outbound access so the demo shows one-way, two-way and outbound rules.
  addStackLink(h, "home", "media", true);
  addStackLink(h, "downloads", "home", false);
  addStackLink(h, "downloads", "media", false);
  setStackEgress(h, "home", [
    { to: "host", port: 25, proto: "tcp" },
    { to: "192.0.2.50", port: 8000, port_end: 8100, proto: "udp" },
  ]);
  return h;
}

const REBOOT_SECONDS = 25;

function marketplaceWords(text: string): string[] {
  return text
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "")
    .toLowerCase()
    .split(/[^a-z0-9]+/)
    .filter(Boolean)
    .map((w) => (w.length >= 4 && w.endsWith("s") ? w.slice(0, -1) : w));
}

function hasPrefix(token: string, words: string[]): boolean {
  return words.some((w) => w.startsWith(token));
}

export function addMarketplace(h: Host, source: string): Schema<"Marketplace"> {
  const src = source.trim();
  if (!src) throw new DemoProblem(400, "invalid_source", "source is required");
  if (h.marketplaces.some((m) => m.source.toLowerCase() === src.toLowerCase())) {
    throw new DemoProblem(409, "marketplace_exists", `marketplace "${src}" is already added`);
  }
  const id = h.marketplaces.reduce((max, m) => Math.max(max, m.id), 0) + 1;
  const created: Schema<"Marketplace"> = {
    id,
    source: src,
    // The daemon names it from the source's parts; the demo keeps the text.
    name: src,
    stacks: 0,
    skipped: 0,
    fetched_at: iso(h.now()),
    state: "fetched",
  };
  h.marketplaces.push(created);
  return created;
}

export function refreshMarketplace(h: Host, id: number): Schema<"Marketplace"> {
  const m = h.marketplaces.find((x) => x.id === id);
  if (!m) throw new DemoProblem(404, "unknown_marketplace", `no marketplace with id ${id}`);
  m.fetched_at = iso(h.now());
  m.state = "fetched";
  delete m.error;
  delete m.error_at;
  return m;
}

export function removeMarketplace(h: Host, id: number): void {
  const idx = h.marketplaces.findIndex((x) => x.id === id);
  if (idx === -1) throw new DemoProblem(404, "unknown_marketplace", `no marketplace with id ${id}`);
  const removed = h.marketplaces[idx]!;
  h.marketplaces.splice(idx, 1);
  h.marketplaceStacks = h.marketplaceStacks.filter((s) => s.marketplace !== removed.id);
}

export function searchMarketplace(
  h: Host,
  q: string,
): Schema<"MarketplaceSearchApp">[] {
  if (new TextEncoder().encode(q).length > 100) {
    throw new DemoProblem(400, "invalid_query", "query is longer than 100 bytes");
  }
  const empty = q.trim() === "";
  const tokens = empty ? [] : [...new Set(marketplaceWords(q))];
  if (!empty && tokens.length === 0) return [];

  const hits: { score: number; lower: string; app: Schema<"MarketplaceSearchApp"> }[] = [];
  for (const st of h.marketplaceStacks) {
    const apps = st.services.filter((s) => Boolean(s.description?.trim()));
    // A stack whose manifest could not be read is one row named after its repo, as on the daemon.
    const listed = st.name !== "";
    const stackNameWords = empty ? [] : marketplaceWords(listed ? st.name : st.source_parts.name);
    const stackDescWords = empty || apps.length > 1 ? [] : marketplaceWords(st.description ?? "");
    const rows: DemoMarketplaceService[] = !listed
      ? [{ unit: "", label: st.source_parts.name }]
      : apps.length === 0
        ? [{ unit: "", label: st.name, description: st.description ?? "", ...(st.icon ? { icon: st.icon } : {}) }]
        : apps;

    for (const svc of rows) {
      const label = svc.label || svc.unit.replace(/\.service$/, "");
      let score = 0;
      if (!empty) {
        const labelWords = marketplaceWords(label);
        const unitWords = marketplaceWords(svc.unit.replace(/\.service$/, ""));
        const descWords = marketplaceWords(svc.description ?? "");
        let ok = true;
        for (const tok of tokens) {
          let best = 0;
          if (hasPrefix(tok, labelWords)) best = 4;
          else if (hasPrefix(tok, unitWords)) best = 3;
          else if (hasPrefix(tok, stackNameWords)) best = 2;
          else if (hasPrefix(tok, descWords) || hasPrefix(tok, stackDescWords)) best = 1;
          if (best === 0) {
            ok = false;
            break;
          }
          score += best;
        }
        if (!ok) continue;
      }
      hits.push({
        score,
        lower: label.toLowerCase(),
        app: {
          unit: svc.unit,
          label,
          description: svc.description ?? "",
          ...(svc.upstream ? { upstream: svc.upstream } : {}),
          ...(svc.icon ? { icon: svc.icon } : {}),
          source: st.source,
          source_parts: st.source_parts,
          stack: listed ? st.name : "",
          stack_apps: listed ? apps.length : 0,
          version: listed ? st.version : "",
          featured: Boolean(st.featured),
          ...(st.problem ? { problem: st.problem, problem_detail: st.problem_detail ?? "" } : {}),
          installed: st.installed,
        },
      });
    }
  }
  hits.sort(
    (a, b) =>
      Number(b.app.featured) - Number(a.app.featured) ||
      b.score - a.score ||
      a.lower.localeCompare(b.lower) ||
      a.app.label.localeCompare(b.app.label) ||
      a.app.stack.localeCompare(b.app.stack) ||
      a.app.source.localeCompare(b.app.source) ||
      a.app.unit.localeCompare(b.app.unit),
  );
  return hits.map((x) => x.app);
}

const idlePower = (boot: string): Schema<"PowerStatus"> => ({
  phase: "idle",
  steps: [],
  busy: [],
  affected_jobs: [],
  frozen: [],
  boot_id: boot,
  expected_seconds: REBOOT_SECONDS,
});

/** The power status as the daemon reports it: the frozen stacks are read now. */
export function powerStatus(h: Host): Schema<"PowerStatus"> {
  return {
    ...h.power,
    affected_jobs: [],
    frozen:
      h.power.phase === "idle"
        ? h.stacks.filter((s) => s.frozen).map((s) => s.name)
        : [],
  };
}

/**
 * A reboot or poweroff as the daemon runs it: the running stacks stop, then
 * the pools and partitions unmount, then the host is gone. A reboot comes
 * back from a new boot; a poweroff stays off until the page is reloaded.
 */
export function power(
  h: Host,
  action: "reboot" | "poweroff",
  force: boolean,
  thaw = false,
) {
  if (h.power.phase !== "idle")
    throw new DemoProblem(
      409,
      "shutting_down",
      "The host is already shutting down.",
    );
  const working = h.stacks
    .filter(busy)
    .map(
      (s) => `stack ${s.name}: ${s.operation!.kind} (${s.operation!.phase})`,
    );
  if (working.length > 0 && !force)
    throw new DemoProblem(
      409,
      "busy",
      `${working.join(", ")} would be interrupted; force to ${action} anyway`,
    );
  const frozen = h.stacks.filter((s) => s.frozen).map((s) => s.name);
  if (frozen.length > 0 && !force && !thaw)
    throw new DemoProblem(
      409,
      "stacks_frozen",
      `frozen stacks lose what they hold: ${frozen.join(", ")}; thaw them first, or force to ${action} without thawing`,
    );
  for (const s of h.stacks) s.frozen = false;
  const mounts = [
    ...h.storage.pools.map((p) => p.mountdir),
    ...h.storage.partitions
      .filter((p) => p.state === "mounted")
      .map((p) => p.mountdir),
  ];
  h.power = {
    ...h.power,
    action,
    phase: "stopping_stacks",
    started_at: iso(h.now()),
    steps: h.stacks
      .filter((s) => s.running)
      .map((s) => ({ kind: "stack", name: s.name, state: "working" })),
  };
  const set = (kind: "stack" | "mount", state: "working" | "done") => {
    for (const st of h.power.steps) if (st.kind === kind) st.state = state;
  };
  // The stacks stop one after another; the last is slow, so the page shows
  // what it waits for and when it is killed.
  const stacks = h.power.steps.filter((st) => st.kind === "stack");
  stacks
    .slice(0, -1)
    .forEach((st, n) => later(h, 500 * (n + 1), () => (st.state = "done")));
  const slow = stacks.at(-1);
  if (slow) {
    for (let k = 0; k < 4; k++)
      later(
        h,
        2000 + k * 1000,
        () =>
          (slow.waiting_on = {
            unit: `${slow.name}.service`,
            description: "",
            kill_in: 4 - k,
            stopping_for: 5 + k,
          }),
      );
  }
  const stopped = slow ? 6000 : 1000;
  later(h, stopped, () => {
    if (slow) slow.waiting_on = undefined;
    set("stack", "done");
    h.power.phase = "unmounting";
    h.power.steps.push(
      ...mounts.map((m) => ({
        kind: "mount" as const,
        name: m,
        state: "working" as const,
      })),
    );
  });
  later(h, stopped + 2000, () => {
    set("mount", "done");
    h.power.phase = "going_down";
  });
  // The daemon keeps the host up until a page has read that it is ready.
  later(h, stopped + 4000, () => {
    if (action === "poweroff") {
      h.downUntil = Infinity;
      return;
    }
    h.downUntil = h.now() + REBOOT_SECONDS * 1000 - 2000;
    reboot(h);
    h.power = idlePower(`demo-boot-${Math.round(h.now())}`);
  });
  return h.power;
}

/** Applies every step whose time has come. The fake API calls it before each request. */
export function tick(h: Host) {
  const t = h.now();
  const due = h.pending.filter((p) => p.at <= t).sort((a, b) => a.at - b.at);
  h.pending = h.pending.filter((p) => p.at > t);
  for (const p of due) p.apply();
}

const later = (h: Host, ms: number, apply: () => void) =>
  h.pending.push({ at: h.now() + ms, apply });

export class DemoProblem extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    detail: string,
  ) {
    super(detail);
  }
}

export function stackOf(h: Host, name: string): Stack {
  const s = h.stacks.find((x) => x.name === name);
  if (!s)
    throw new DemoProblem(
      404,
      "unknown_stack",
      `no stack named "${name}" is installed`,
    );
  return s;
}

const busy = (s: Stack) => !!s.operation && !s.operation.finished_at;

/**
 * A stack's health as the daemon answers it, worked out from the stack and
 * its services each time it is read, so it is never behind either.
 */
function healthOf(h: Host, s: Stack): Stack["health"] {
  const units = h.services.filter((u) => u.stack === s.name && !u.masked && !u.skipped);
  const active = units.filter((u) => u.active_state === "active").length;
  const failed = units
    .filter((u) => u.active_state === "failed")
    .map((u) => u.name);
  const state =
    s.generation === 0
      ? "not-installed"
      : !s.running
        ? s.want_running
          ? "starting"
          : "stopped"
        : s.frozen
          ? "frozen"
          : failed.length > 0 || active < units.length
            ? "degraded"
            : "running";
  return { state, active, total: units.length, failed };
}

/** Gives each stack its health as a value read when asked for. */
export function withHealth(h: Host) {
  for (const s of h.stacks)
    Object.defineProperty(s, "health", {
      enumerable: true,
      configurable: true,
      get: () => healthOf(h, s),
    });
}

const DEMO_LAN = ["192.0.2.0/24"];
const DEMO_VPN = "10.99.0.0/24";

function resolveDemoRef(
  s: Stack,
  ref: string,
): {
  cidrs: string[];
  idleKind?: Schema<"StackNetworkNode">["kind"];
  idleReason?: string;
  idleCode?: Schema<"StackIdleGrant">["reason_code"];
  idleVariable?: string;
} {
  if (ref === "lan") return { cidrs: [...DEMO_LAN] };
  if (!ref.startsWith("$")) return { cidrs: [ref] };
  const name = ref.slice(1);
  const v = s.variables.find((x) => x.name === name && x.kind === "address");
  if (!v || !v.value)
    return {
      cidrs: [],
      idleKind: "custom",
      idleReason: `${name} has no value`,
      idleCode: "variable_unset",
      idleVariable: name,
    };
  const parts = v.value
    .split(",")
    .map((p) => p.trim())
    .filter(Boolean);
  const cidrs: string[] = [];
  let idleKind: Schema<"StackNetworkNode">["kind"] | undefined;
  let idleReason: string | undefined;
  let idleCode: Schema<"StackIdleGrant">["reason_code"] | undefined;
  let idleVariable: string | undefined;
  for (const p of parts) {
    if (p === "lan") cidrs.push(...DEMO_LAN);
    else if (p === "vpn") cidrs.push(DEMO_VPN);
    else if (p === "tailnet") {
      idleKind = "tailnet";
      idleReason = `${name} is tailnet, and Tailscale is off`;
      idleCode = "no_tailnet";
      idleVariable = name;
    } else {
      cidrs.push(p);
    }
  }
  return { cidrs, idleKind, idleReason, idleCode, idleVariable };
}

function classifyDemoCidr(cidr: string): "lan" | "vpn" | "custom" {
  if (cidr.startsWith("192.0.2.")) return "lan";
  if (cidr.startsWith("10.99.0.")) return "vpn";
  return "custom";
}

/** Recomputes `links`, `idle_grants` and `network` for every demo stack, matching the daemon. */
export function refreshNetworks(h: Host) {
  const byName = new Map(h.stacks.map((s) => [s.name, s]));

  for (const s of h.stacks) {
    const gw = s.network.gateway || s.address.replace(/\.2$/, ".1");
    const m = s.approved?.manifest ?? s.fetched.manifest;
    const g = demoGrantData.get(m) ?? {};
    const linksView: Schema<"StackLink">[] = [];
    const outMap = new Map<string, Schema<"StackLink">>();
    const reachableFrom: Schema<"StackLinkPeer">[] = [];

    for (const rec of h.linkRecords) {
      let peerName = "";
      let direction: Schema<"StackLink">["direction"] = "outbound";
      if (rec.from === s.name) {
        peerName = rec.to;
        direction = rec.two_way ? "two_way" : "outbound";
      } else if (rec.to === s.name) {
        peerName = rec.from;
        direction = rec.two_way ? "two_way" : "inbound";
      } else {
        continue;
      }
      const peer = byName.get(peerName);
      if (!peer) continue;
      const idle = !peer.running || peer.frozen;
      const idle_reason_code: Schema<"StackLink">["idle_reason_code"] = !peer.running
        ? "stack_stopped"
        : peer.frozen
          ? "stack_frozen"
          : undefined;
      const link: Schema<"StackLink"> = {
        target: peerName,
        direction,
        address: peer.address,
        running: peer.running,
        frozen: peer.frozen,
        idle,
        ...(idle_reason_code ? { idle_reason_code } : {}),
        updated_at: rec.updated_at,
      };
      linksView.push(link);
      if (direction === "outbound" || direction === "two_way") {
        outMap.set(peerName, link);
      }
      if (direction === "inbound" || direction === "two_way") {
        reachableFrom.push({
          stack: peerName,
          address: peer.address,
          running: peer.running,
          frozen: peer.frozen,
        });
      }
    }
    linksView.sort((a, b) => a.target.localeCompare(b.target));
    reachableFrom.sort((a, b) => a.stack.localeCompare(b.stack));
    s.links = linksView;
    const outLinks = [...outMap.values()];

    const nodes: Schema<"StackNetworkNode">[] = [
      {
        kind: "internet",
        id: "internet",
        label: "Internet",
        active: true,
        outbound: [{ protocol: "all", source: "builtin" }],
        inbound: [],
      },
      {
        kind: "reverse_proxy",
        id: "reverse_proxy",
        label: "Reverse proxy",
        active: true,
        outbound: [
          {
            protocol: "tcp",
            port: 443,
            addresses: [gw],
            source: "builtin",
          },
        ],
        inbound: (g.routes ?? []).map((rt) => ({
          protocol: "https" as const,
          port: 443,
          target_port: rt.port,
          hostname: rt.host,
          source: "manifest" as const,
        })),
      },
    ];

    const hostOut: Schema<"StackNetworkPath">[] = [];
    if (g.api?.length) {
      hostOut.push({
        protocol: "tcp",
        port: 7781,
        addresses: [gw],
        scopes: [...g.api],
        source: "manifest",
      });
    }
    for (const e of g.egress ?? []) {
      if (e.to === "host") {
        hostOut.push({
          protocol: e.proto ?? "tcp",
          port: e.port,
          addresses: [gw],
          source: "manifest",
        });
      }
    }
    nodes.push({
      kind: "host",
      id: "host",
      label: "Host",
      active: true,
      addresses: [gw],
      outbound: hostOut,
      inbound: [],
    });

    const lan: Schema<"StackNetworkNode"> = {
      kind: "lan",
      id: "lan",
      label: "LAN",
      active: true,
      addresses: [...DEMO_LAN],
      outbound: [],
      inbound: [],
    };
    const vpn: Schema<"StackNetworkNode"> = {
      kind: "vpn",
      id: "vpn",
      label: "VPN",
      active: true,
      addresses: [DEMO_VPN],
      outbound: [],
      inbound: [],
    };
    const tailnet: Schema<"StackNetworkNode"> = {
      kind: "tailnet",
      id: "tailnet",
      label: "Tailnet",
      active: false,
      outbound: [],
      inbound: [],
    };
    const custom: Schema<"StackNetworkNode"> = {
      kind: "custom",
      id: "custom",
      label: "Other addresses",
      active: true,
      outbound: [],
      inbound: [],
    };
    const nodeFor = (k: string) =>
      k === "lan"
        ? lan
        : k === "vpn"
          ? vpn
          : k === "tailnet"
            ? tailnet
            : custom;
    const idleGrants: Stack["idle_grants"] = [];

    for (const e of g.egress ?? []) {
      if (e.to === "host") continue;
      const proto = e.proto ?? "tcp";
      const res = resolveDemoRef(s, e.to);
      if (res.cidrs.length === 0) {
        nodeFor(res.idleKind ?? "custom").outbound.push({
          protocol: proto,
          port: e.port,
          target: demoAddrValue(e.to),
          source: "manifest",
          idle: true,
          idle_reason_code: res.idleCode ?? "variable_unset",
          ...(res.idleVariable ? { idle_variable: res.idleVariable } : {}),
        });
        idleGrants.push({
          key: `egress:${e.to}:${e.port}/${proto}`,
          kind: "egress",
          subject: demoAddrValue(e.to),
          fields: [{ name: "port", value: `${e.port}/${proto}` }],
          reason_code: res.idleCode ?? "variable_unset",
          ...(res.idleVariable ? { variable: res.idleVariable } : {}),
        });
      } else {
        const grouped: Record<string, string[]> = {};
        for (const c of res.cidrs)
          (grouped[classifyDemoCidr(c)] ??= []).push(c);
        for (const [k, cidrs] of Object.entries(grouped)) {
          nodeFor(k).outbound.push({
            protocol: proto,
            port: e.port,
            addresses: cidrs,
            source: "manifest",
          });
        }
      }
    }

    for (const p of g.ports ?? []) {
      const proto = p.proto ?? "tcp";
      const to = p.to ?? p.port;
      const cidrs: string[] = [];
      let idleKind: Schema<"StackNetworkNode">["kind"] | undefined;
      let idleCode: Schema<"StackIdleGrant">["reason_code"] | undefined;
      let idleVariable: string | undefined;
      for (const f of p.from ?? []) {
        const res = resolveDemoRef(s, f);
        cidrs.push(...res.cidrs);
        if (!idleKind && res.idleKind) {
          idleKind = res.idleKind;
          idleCode = res.idleCode;
          idleVariable = res.idleVariable;
        }
      }
      if (cidrs.length === 0) {
        nodeFor(idleKind ?? "custom").inbound.push({
          protocol: proto,
          port: p.port,
          target_port: to,
          source: "manifest",
          idle: true,
          idle_reason_code: idleCode ?? "variable_unset",
          ...(idleVariable ? { idle_variable: idleVariable } : {}),
        });
        idleGrants.push({
          key: `port:${p.port}/${proto}`,
          kind: "port",
          subject: `${p.port}/${proto}`,
          fields: [
            { name: "from", value: (p.from ?? []).map(demoAddrValue).join(", ") },
            { name: "stack_port", value: String(to) },
          ],
          reason_code: idleCode ?? "variable_unset",
          ...(idleVariable ? { variable: idleVariable } : {}),
        });
      } else {
        const grouped: Record<string, string[]> = {};
        for (const c of cidrs) (grouped[classifyDemoCidr(c)] ??= []).push(c);
        for (const [k, list] of Object.entries(grouped)) {
          nodeFor(k).inbound.push({
            protocol: proto,
            port: p.port,
            target_port: to,
            addresses: list,
            source: "manifest",
          });
        }
      }
    }

    for (const e of s.added_egress ?? []) {
      const proto = e.proto ?? "tcp";
      const portSpec =
        e.port_end && e.port_end > e.port
          ? `${e.port}-${e.port_end}/${proto}`
          : `${e.port}/${proto}`;
      if (e.to === "host") {
        e.addresses = gw ? [gw] : undefined;
        e.idle = false;
        e.idle_reason_code = undefined;
        hostOut.push({
          protocol: proto,
          port: e.port,
          ...(e.port_end && e.port_end > e.port
            ? { port_end: e.port_end }
            : {}),
          addresses: gw ? [gw] : undefined,
          source: "added",
        });
      } else if (e.to === "lan") {
        e.addresses = [...DEMO_LAN];
        e.idle = false;
        e.idle_reason_code = undefined;
        lan.outbound.push({
          protocol: proto,
          port: e.port,
          ...(e.port_end && e.port_end > e.port
            ? { port_end: e.port_end }
            : {}),
          addresses: [...DEMO_LAN],
          source: "added",
        });
      } else if (e.to === "vpn") {
        e.addresses = [DEMO_VPN];
        e.idle = false;
        e.idle_reason_code = undefined;
        vpn.outbound.push({
          protocol: proto,
          port: e.port,
          ...(e.port_end && e.port_end > e.port
            ? { port_end: e.port_end }
            : {}),
          addresses: [DEMO_VPN],
          source: "added",
        });
      } else if (e.to === "tailnet") {
        e.addresses = undefined;
        e.idle = true;
        e.idle_reason_code = "no_tailnet";
        tailnet.outbound.push({
          protocol: proto,
          port: e.port,
          ...(e.port_end && e.port_end > e.port
            ? { port_end: e.port_end }
            : {}),
          target: "tailnet",
          source: "added",
          idle: true,
          idle_reason_code: "no_tailnet",
        });
        idleGrants.push({
          kind: "egress",
          subject: "tailnet",
          fields: [{ name: "port", value: portSpec }],
          reason_code: "no_tailnet",
        });
      } else {
        const cidr = e.to.includes("/") ? e.to : `${e.to}/32`;
        e.addresses = [cidr];
        e.idle = false;
        e.idle_reason_code = undefined;
        nodeFor(classifyDemoCidr(cidr)).outbound.push({
          protocol: proto,
          port: e.port,
          ...(e.port_end && e.port_end > e.port
            ? { port_end: e.port_end }
            : {}),
          addresses: [cidr],
          target: e.to,
          source: "added",
        });
      }
    }

    nodes.push(lan, vpn);
    if (tailnet.outbound.length > 0 || tailnet.inbound.length > 0)
      nodes.push(tailnet);
    if (custom.outbound.length > 0 || custom.inbound.length > 0)
      nodes.push(custom);

    const linkedNames = new Set<string>([
      ...outLinks.map((l) => l.target),
      ...reachableFrom.map((r) => r.stack),
    ]);
    for (const peerName of [...linkedNames].sort()) {
      const peer = byName.get(peerName)!;
      const out = outLinks.find((l) => l.target === peerName);
      const inn = reachableFrom.find((r) => r.stack === peerName);
      const sn: Schema<"StackNetworkNode"> = {
        kind: "stack",
        id: `stack:${peerName}`,
        label: peer.label || peer.name,
        stack: peerName,
        active: peer.running && !peer.frozen,
        addresses: peer.address ? [peer.address] : undefined,
        outbound: [],
        inbound: [],
      };
      if (out) {
        sn.outbound.push({
          protocol: "all",
          addresses: peer.address ? [peer.address] : undefined,
          source: "added",
          idle: out.idle,
          ...(out.idle_reason_code ? { idle_reason_code: out.idle_reason_code } : {}),
        });
      }
      if (inn) {
        const idle = !peer.running || peer.frozen;
        const idle_reason_code: Schema<"StackNetworkPath">["idle_reason_code"] = !peer.running
          ? "stack_stopped"
          : peer.frozen
            ? "stack_frozen"
            : undefined;
        sn.inbound.push({
          protocol: "all",
          addresses: peer.address ? [peer.address] : undefined,
          source: "added",
          idle,
          ...(idle_reason_code ? { idle_reason_code } : {}),
        });
      }
      nodes.push(sn);
    }

    const otherStacks = h.stacks.filter(
      (p) => p.name !== s.name && !linkedNames.has(p.name),
    ).length;
    if (otherStacks > 0) {
      nodes.push({
        kind: "other_stacks",
        id: "other_stacks",
        label:
          otherStacks === 1 ? "1 other stack" : `${otherStacks} other stacks`,
        active: true,
        outbound: [],
        inbound: [],
      });
    }

    s.idle_grants = idleGrants;
    s.network = {
      address: s.address,
      gateway: gw,
      nodes,
      reachable_from: reachableFrom,
      other_stacks: otherStacks,
    };
  }
}

/** Adds or upgrades a one-way/two-way link in the demo and updates every stack's network view. */
export function addStackLink(
  h: Host,
  name: string,
  rawTarget: string,
  twoWay: boolean,
): Stack {
  const s = stackOf(h, name);
  const target = rawTarget.trim();
  if (target === name)
    throw new DemoProblem(
      422,
      "self_link",
      `stack "${name}" cannot link to itself`,
    );
  if (!h.stacks.some((x) => x.name === target))
    throw new DemoProblem(
      422,
      "unknown_target",
      `no stack named "${target}" is installed`,
    );
  const now = iso(h.now());
  const existing = h.linkRecords.find(
    (r) =>
      (r.from === name && r.to === target) ||
      (r.from === target && r.to === name),
  );
  if (existing) {
    if (
      twoWay ||
      (!existing.two_way && existing.from === target && existing.to === name)
    ) {
      existing.two_way = true;
      if (existing.from > existing.to)
        [existing.from, existing.to] = [existing.to, existing.from];
      existing.updated_at = now;
    }
  } else {
    const [from, to] =
      twoWay && name > target ? [target, name] : [name, target];
    h.linkRecords.push({ from, to, two_way: twoWay, updated_at: now });
  }
  refreshNetworks(h);
  return s;
}

/** Removes a link between two stacks from either side in the demo. */
export function removeStackLink(
  h: Host,
  name: string,
  rawTarget: string,
): Stack {
  const s = stackOf(h, name);
  const target = rawTarget.trim();
  const idx = h.linkRecords.findIndex(
    (r) =>
      (r.from === name && r.to === target) ||
      (r.from === target && r.to === name),
  );
  if (idx === -1)
    throw new DemoProblem(
      404,
      "link_not_found",
      `${name} is not linked to ${target}`,
    );
  h.linkRecords.splice(idx, 1);
  refreshNetworks(h);
  return s;
}

const IPV4_RE = /^(\d{1,3}\.){3}\d{1,3}(\/(\d{1,2}))?$/;

function parseDemoEgressTo(raw: string): string {
  const v = raw.trim().toLowerCase();
  if (v === "lan" || v === "vpn" || v === "tailnet" || v === "host") return v;
  const m = IPV4_RE.exec(v);
  if (!m)
    throw new DemoProblem(
      422,
      "invalid_egress",
      `"${raw}" must be lan, vpn, tailnet, host, an IPv4 address or a CIDR`,
    );
  const parts = v.split("/")[0]!.split(".").map(Number);
  if (parts.some((n) => n > 255))
    throw new DemoProblem(
      422,
      "invalid_egress",
      `"${raw}" is not a valid IPv4 address`,
    );
  if (m[3] !== undefined) {
    const bits = Number(m[3]);
    if (bits === 0)
      throw new DemoProblem(
        422,
        "invalid_egress",
        `"${raw}" covers every address`,
      );
    if (bits > 32)
      throw new DemoProblem(
        422,
        "invalid_egress",
        `"${raw}" is not a valid IPv4 CIDR`,
      );
  }
  return v;
}

/** Replaces a stack's added egress entries in the demo and updates its network view. */
export function setStackEgress(
  h: Host,
  name: string,
  rawEntries: Schema<"StackEgressIn">[],
): Stack {
  const s = stackOf(h, name);
  if (rawEntries.length > 64)
    throw new DemoProblem(
      422,
      "too_many_egress",
      "a stack takes at most 64 added egress entries",
    );
  const now = iso(h.now());
  const seen = new Set<string>();
  const next: Schema<"StackEgress">[] = [];
  for (const e of rawEntries) {
    const to = parseDemoEgressTo(String(e.to ?? ""));
    const port = Number(e.port);
    const portEnd = e.port_end ? Number(e.port_end) : 0;
    const proto = (e.proto || "tcp") as "tcp" | "udp";
    if (!Number.isInteger(port) || port < 1 || port > 65535)
      throw new DemoProblem(
        422,
        "invalid_egress",
        "port must be between 1 and 65535",
      );
    if (
      portEnd !== 0 &&
      (!Number.isInteger(portEnd) || portEnd < port || portEnd > 65535)
    ) {
      throw new DemoProblem(
        422,
        "invalid_egress",
        "port range end must be between start and 65535",
      );
    }
    if (proto !== "tcp" && proto !== "udp")
      throw new DemoProblem(
        422,
        "invalid_egress",
        `protocol "${proto}" must be tcp or udp`,
      );
    const normEnd = portEnd === port ? 0 : portEnd;
    const key = `${to}|${port}|${normEnd}|${proto}`;
    if (seen.has(key)) continue;
    seen.add(key);
    const prev = s.added_egress.find(
      (x) =>
        x.to === to &&
        x.port === port &&
        (x.port_end ?? 0) === normEnd &&
        x.proto === proto,
    );
    next.push({
      to,
      port,
      ...(normEnd ? { port_end: normEnd } : {}),
      proto,
      updated_at: prev?.updated_at ?? now,
    });
  }
  next.sort(
    (a, b) =>
      a.to.localeCompare(b.to) ||
      a.port - b.port ||
      (a.port_end ?? 0) - (b.port_end ?? 0) ||
      a.proto.localeCompare(b.proto),
  );
  s.added_egress = next;
  refreshNetworks(h);
  return s;
}

/** Ends a stack's operation. It stays on the stack as its last one, as the daemon keeps it. */
function finish(h: Host, s: Stack, phase: string) {
  s.operation = { ...s.operation!, phase, finished_at: iso(h.now()) };
}

function setRunning(h: Host, s: Stack, running: boolean) {
  s.running = running;
  s.started_at = running ? iso(h.now()) : undefined;
  for (const u of h.services.filter((x) => x.stack === s.name && !x.masked)) {
    u.active_state = running ? "active" : "inactive";
    u.sub_state = running ? "running" : "dead";
    u.started_at = running ? iso(h.now()) : null;
  }
}

/** Canned service verdicts for the six seeded demo stacks (no dependency rule in TypeScript). */
const CANNED_SERVICES: Record<string, Schema<"StackServiceVerdict">[]> = {
  photos: [
    { unit: "immich.service", icon: "immich", on: true, locked: false },
    { unit: "postgres.service", icon: "postgresql", on: true, locked: false },
    { unit: "redis.service", icon: "redis", on: true, locked: false },
  ],
  media: [{ unit: "jellyfin.service", icon: "jellyfin", on: true, locked: true, lock_reason: "last_service" }],
  documents: [
    { unit: "paperless.service", icon: "paperless-ngx", on: true, locked: false },
    { unit: "postgres.service", icon: "postgresql", on: true, locked: false },
    { unit: "redis.service", icon: "redis", on: true, locked: false },
  ],
  home: [
    { unit: "home-assistant.service", icon: "home-assistant", on: true, locked: false },
    { unit: "mosquitto.service", icon: "mosquitto", on: true, locked: false },
  ],
  downloads: [
    { unit: "sonarr.service", icon: "sonarr", on: true, locked: false },
    { unit: "radarr.service", icon: "radarr", on: true, locked: false },
    { unit: "prowlarr.service", icon: "prowlarr", on: false, locked: false },
    { unit: "qbittorrent.service", icon: "qbittorrent", on: true, locked: false },
  ],
  git: [{ unit: "forgejo.service", icon: "forgejo", on: true, locked: true, lock_reason: "last_service" }],
};

/**
 * The enabled-state check without its rules: the seeded stacks' canned service
 * verdicts (else the checked manifest's services as they are stored), every
 * grant, and with rev what the fetched commit adds or changes. A toggle answers
 * not_in_demo.
 */
export function checkStackEnabled(
  h: Host,
  name: string,
  body: Record<string, unknown>,
): Schema<"StackEnabledCheck"> {
  if (body.toggle !== undefined) {
    throw new DemoProblem(
      403,
      "not_in_demo",
      "Not in the demo. Nothing was changed.",
    );
  }
  const s = stackOf(h, name);
  const revArg = typeof body.rev === "string" ? body.rev : "";
  const strings = (v: unknown) => (Array.isArray(v) ? v.map(String) : undefined);
  const reviewing = revArg !== "" && revArg === s.fetched.rev;
  const target = reviewing ? s.fetched : (s.approved ?? s.fetched);
  const firstApproval = reviewing && !s.approved;
  const storedDisabled = new Set(strings(body.disabled) ?? s.disabled_services ?? []);
  const newUnits = new Set((s.new_services ?? []).map((v) => v.unit));
  const services: Schema<"StackServiceVerdict">[] = (
    CANNED_SERVICES[name] ??
    (target.manifest.services ?? []).map((v) => ({
      unit: v.unit,
      ...(v.label ? { label: v.label } : {}),
      ...(v.icon ? { icon: v.icon } : {}),
      ...(v.needs ? { needs: v.needs } : {}),
      ...(v.units ? { units: v.units } : {}),
      on: !storedDisabled.has(v.unit),
      locked: Boolean(v.required),
      ...(v.required ? { lock_reason: "required" as const } : {}),
    }))
  ).map((v) => (reviewing && (firstApproval || newUnits.has(v.unit)) ? { ...v, added: true } : { ...v }));

  const declinedSet = new Set(strings(body.declined) ?? s.declined_grants ?? []);
  const changes = new Map((s.grant_changes ?? []).map((c) => [c.key, c]));
  const grants: Schema<"StackGrantVerdict">[] = (target.grants ?? []).map((g) => {
    const c = reviewing && !firstApproval ? changes.get(g.key) : undefined;
    return {
      key: g.key,
      kind: g.kind,
      subject: g.subject,
      fields: c?.fields ?? g.fields ?? [],
      ...(g.reason ? { reason: g.reason } : {}),
      on: !declinedSet.has(g.key),
      ...(g.may_fail ? { may_fail: true } : {}),
      ...(g.requires_restart ? { needs_restart: true } : {}),
      ...(firstApproval ? { change: "added" as const, needs_approval: true } : {}),
      ...(c ? { change: c.change, ...(c.needs_approval ? { needs_approval: true } : {}) } : {}),
    };
  });
  if (reviewing && !firstApproval) {
    for (const c of changes.values()) {
      if (c.change !== "removed") continue;
      grants.push({
        key: c.key,
        kind: c.kind,
        subject: c.subject,
        fields: c.fields ?? [],
        ...(c.reason ? { reason: c.reason } : {}),
        on: false,
        change: "removed",
      });
    }
  }
  const grantKeys = new Set(grants.map((g) => g.key));
  return {
    disabled: services.filter((v) => !v.on).map((v) => v.unit),
    declined: [...declinedSet].filter((k) => grantKeys.has(k)),
    switched: [],
    services,
    grants,
    variables_ready: s.variables_ready,
    missing_variables: [],
    restart_needed: s.restart_needed,
  };
}

/** Flow 1: the fetched commit's grants and services are approved. */
export function approve(
  h: Host,
  name: string,
  at: string,
  disabled?: string[],
  declined?: string[],
): Stack {
  const s = stackOf(h, name);
  if (at !== s.fetched.rev)
    throw new DemoProblem(
      409,
      "stale_rev",
      "The stack has a newer commit. Review it again.",
    );
  if (disabled !== undefined) s.disabled_services = [...disabled];
  if (declined !== undefined) s.declined_grants = [...declined];
  // The first approval installs the stack, and it starts at boot from then on.
  if (!s.approved) s.autostart = true;
  s.approved = s.fetched;
  s.new_grants = [];
  s.grant_changes = [];
  s.new_services = [];
  const upToDate = s.generations.some((g) => g.rev === s.fetched.rev);
  s.update_state = upToDate ? "up_to_date" : "commits_available";
  s.update_reasons = upToDate ? [] : ["definition"];
  return s;
}

type Step = NonNullable<Schema<"StackOperation">["step"]>;
type DeployStep = Schema<"CoreDeploy">["steps"][number];
/** The daemon's words for an update's steps: its phase while it is on one. */
const deployWords: Record<DeployStep, string> = {
  fetch: "Fetch",
  build: "Build",
  prepare: "Prepare",
  verify: "Verify Signature",
  download: "Download",
  install: "Install for next reboot",
  apply: "Apply Core",
  restart: "Restart",
  health: "Health Check",
};

function build(
  h: Host,
  s: Stack,
  kind: "update" | "rollback",
  to: { id: number; rev: string },
  done: () => void,
) {
  if (busy(s))
    throw new DemoProblem(
      409,
      "busy",
      `stack "${s.name}" is busy with a ${s.operation!.kind} (${s.operation!.phase})`,
    );
  const id = Math.max(0, ...h.updates.map((u) => u.id)) + 1;
  const from = s.generation;
  // As the daemon plans them: a stopped stack is built and nothing more.
  const steps: Step[] =
    kind === "rollback"
      ? s.running
        ? ["switch", "health"]
        : ["switch"]
      : s.running
        ? ["fetch", "build", "switch", "health"]
        : ["fetch", "build"];
  const last = steps.at(-1)!;
  s.operation = {
    kind,
    phase:
      kind === "update"
        ? `building ${to.rev.slice(0, 12)}`
        : `switching to generation ${to.id}`,
    started_at: iso(h.now()),
    steps,
    step: kind === "update" ? "build" : "switch",
    nix:
      kind === "update"
        ? { client: "iets", cpu_limit: 4, fallbacks: [] }
        : undefined,
  };
  h.updates.unshift({
    id,
    stack: s.name,
    kind,
    result: "running",
    reason: "",
    rev: to.rev,
    from_generation: from,
    to_generation: to.id,
    started_at: iso(h.now()),
    changes: [],
  });
  later(
    h,
    kind === "update" ? 3000 : 1000,
    () =>
      (s.operation = {
        ...s.operation!,
        phase:
          last === "health"
            ? `waiting for generation ${to.id} to be healthy`
            : s.operation!.phase,
        step: last,
      }),
  );
  later(h, kind === "update" ? 6000 : 3000, () => {
    done();
    finish(
      h,
      s,
      last === "health"
        ? `running generation ${to.id} (${to.rev.slice(0, 12)})`
        : kind === "update"
          ? `built generation ${to.id} (${to.rev.slice(0, 12)}); the stack is not running`
          : `back on generation ${to.id}; the stack is not running`,
    );
    const u = h.updates.find((x) => x.id === id)!;
    u.result = "healthy";
    u.finished_at = iso(h.now());
    if (kind === "update")
      u.changes = [
        {
          kind: "upgrade",
          name: s.name,
          from: "the version before",
          to: s.commits[0]?.subject ?? "the approved commit",
        },
      ];
  });
}

/** Flow 2: the approved commit is built and switched to; forced, also when it already runs. */
export function update(h: Host, name: string, force = false): Stack {
  const s = stackOf(h, name);
  const current = s.generations.find(
    (g) => g.id === s.generation && g.rev === s.approved?.rev,
  );
  if (force && current) {
    build(h, s, "update", current, () => (current.built_at = iso(h.now())));
    return s;
  }
  if (!s.approved || current) {
    throw new DemoProblem(
      409,
      "up_to_date",
      `stack "${s.name}" already runs the approved commit ${s.approved?.rev ?? ""}`,
    );
  }
  const next = {
    id: Math.max(...s.generations.map((g) => g.id)) + 1,
    rev: s.approved.rev,
  };
  build(h, s, "update", next, () => {
    s.generations.unshift({
      id: next.id,
      rev: next.rev,
      built_at: iso(h.now()),
      failed: false,
      nixpkgs_rev: s.nixpkgs_rev,
      own_nixpkgs: s.generations[0]?.own_nixpkgs ?? [],
    });
    s.generation = next.id;
    s.commits = [];
    s.update_state = s.new_grants.length ? "needs_approval" : "up_to_date";
    s.update_reasons = s.new_grants.length ? ["definition"] : [];
  });
  return s;
}

/** Flow 2, back: an earlier generation is switched to. */
export function rollback(h: Host, name: string, generation: number): Stack {
  const s = stackOf(h, name);
  const g = s.generations.find((x) => x.id === generation);
  if (!g || g.id === s.generation)
    throw new DemoProblem(
      422,
      "no_such_generation",
      `${s.label} has no other version ${generation}.`,
    );
  build(h, s, "rollback", g, () => (s.generation = g.id));
  return s;
}

/** Freeze or thaw a running stack. */
export function freezeThaw(h: Host, name: string, frozen: boolean): Stack {
  const s = stackOf(h, name);
  if (!s.running)
    throw new DemoProblem(
      409,
      "stack_not_running",
      `stack "${name}" is not running`,
    );
  if (busy(s)) throw new DemoProblem(409, "busy", `stack "${name}" is busy`);
  s.frozen = frozen;
  return s;
}

/** A start or a stop: an operation the page follows, as the daemon answers 202. */
export function startStop(h: Host, name: string, running: boolean): Stack {
  const s = stackOf(h, name);
  if (running && s.frozen)
    throw new DemoProblem(
      409,
      "stack_frozen",
      `stack "${name}" is frozen; thaw it first`,
    );
  if (busy(s))
    throw new DemoProblem(
      409,
      "busy",
      `stack "${name}" is busy with a ${s.operation!.kind} (${s.operation!.phase})`,
    );
  s.frozen = false;
  s.want_running = running;
  if (running) {
    s.operation = {
      kind: "start",
      phase: "starting the container",
      started_at: iso(h.now()),
      steps: ["start", "health"],
      step: "start",
    };
    later(h, 500, () => {
      setRunning(h, s, true);
      s.operation = {
        ...s.operation!,
        phase: "waiting for it to be healthy",
        step: "health",
      };
    });
    later(h, 1500, () => finish(h, s, `running generation ${s.generation}`));
  } else {
    s.operation = {
      kind: "stop",
      phase: "stopping the container",
      started_at: iso(h.now()),
    };
    later(h, 500, () => {
      setRunning(h, s, false);
      finish(h, s, "stopped");
    });
  }
  return s;
}

export function restart(h: Host, name: string): Stack {
  const s = stackOf(h, name);
  if (s.frozen)
    throw new DemoProblem(
      409,
      "stack_frozen",
      `stack "${name}" is frozen; thaw it first`,
    );
  if (busy(s)) throw new DemoProblem(409, "busy", `stack "${name}" is busy`);
  s.operation = {
    kind: "restart",
    phase: "stopping the container",
    started_at: iso(h.now()),
  };
  later(h, 500, () => {
    setRunning(h, s, true);
    s.want_running = true;
    s.operation = {
      ...s.operation!,
      phase: "waiting for it to be healthy",
      steps: ["start", "health"],
      step: "health",
    };
  });
  later(h, 1500, () => {
    finish(h, s, `running generation ${s.generation}`);
    s.restart_needed = false;
  });
  return s;
}

/** Expand a backup's sources to the folders the runner actually copies. */
export function sourceTargets(
  sources: Schema<"Source">[],
): { label: string; path: string }[] {
  const out: { label: string; path: string }[] = [];
  for (const s of sources) {
    if (s.kind === "stack") {
      const skipped = new Set(s.skip_folders);
      for (const f of s.folders) {
        if (skipped.has(f.key)) continue;
        out.push({ label: `${s.label} — ${f.label}`, path: f.host_path });
      }
    } else if (s.kind === "server") {
      out.push({ label: "Server", path: "" });
    } else {
      out.push({ label: s.label, path: s.host_path });
    }
  }
  return out;
}

/** Flow 3: a backup runs, and its run is in the history. */
export function runBackup(h: Host, id: number): { run_id: number } {
  const b = h.backups.find((x) => x.id === id);
  if (!b)
    throw new DemoProblem(404, "backup_not_found", "There is no such backup.");
  if (b.running || b.previewing)
    throw new DemoProblem(
      409,
      "backup_running",
      `${b.name} is already running.`,
    );
  const runId =
    Math.max(...h.backups.flatMap((x) => x.recent_runs.map((r) => r.id)), 0) +
    1;
  const size = b.recent_runs[0]?.bytes ?? 100 * 1024 ** 2;
  const r: BackupRun = {
    id: runId,
    backup_id: b.id,
    backup_name: b.name,
    bytes: 0,
    files: 0,
    error: "",
    started_at: iso(h.now()),
    finished_at: null,
    result: "running",
    trigger: "manual",
  };
  const targets = sourceTargets(b.sources);
  const snaps = targets.filter((t) => t.path.startsWith("/pool") || t.path.startsWith("/cache")).length;
  const live = targets.length - snaps;
  const detail: Schema<"BackupRunDetail"> = {
    ...r,
    steps: [
      ...(snaps > 0
        ? [{ kind: "snapshots" as const, result: "success" as const, count: snaps, live_count: 0, started_at: r.started_at, finished_at: r.started_at, error: "" }]
        : []),
      { kind: "copy" as const, result: "running" as const, count: targets.length, live_count: live, started_at: r.started_at, finished_at: null, error: "" },
      ...(snaps > 0
        ? [{ kind: "cleanup" as const, result: "pending" as const, count: snaps, live_count: 0, started_at: null, finished_at: null, error: "" }]
        : []),
    ],
    progress: {
      bytes_done: 0,
      bytes_total: size,
      files_done: 0,
      files_total: Math.round(size / (3.2 * 1024 ** 2)),
      destination: b.destinations[0]?.name ?? "",
      folder: targets[0]?.label ?? "",
      speed: 0,
    },
    items: targets.map((t) => ({
      kind: "folder" as const,
      label: t.label,
      path: t.path,
      destination: b.destinations[0]?.name ?? "",
      bytes: 0,
      files: 0,
      error: "",
      note: "",
      result: "pending" as const,
      started_at: null,
      finished_at: null,
    })),
  };
  b.running = true;
  b.last_run = r;
  b.recent_runs.unshift(r);
  h.runs.unshift(detail);
  later(h, 4000, () => {
    if (r.result !== "running") return;
    detail.progress = {
      ...(detail.progress as Schema<"BackupProgress">),
      bytes_done: Math.round(size * 0.6),
      speed: 42 * 1024 ** 2,
    };
    detail.bytes = r.bytes = Math.round(size * 0.6);
  });
  delete h.previews[id];
  b.has_preview = false;
  later(h, 8000, () => {
    if (r.result !== "running") return; // stopped meanwhile
    const end = iso(h.now());
    Object.assign(r, {
      bytes: size,
      files: Math.round(size / (3.2 * 1024 ** 2)),
      finished_at: end,
      result: "success",
    });
    Object.assign(detail, r, { progress: null });
    detail.steps = detail.steps.map((s) => ({
      ...s,
      result: "success" as const,
      started_at: s.started_at ?? end,
      finished_at: s.finished_at ?? end,
    }));
    detail.items = detail.items.map((i) => ({
      ...i,
      result: "success" as const,
      bytes: detail.items.length ? Math.round(size / detail.items.length) : 0,
      finished_at: end,
      started_at: r.started_at,
    }));
    b.running = false;
    b.last_success = end;
  });
  return { run_id: runId };
}

/** A preview: what the next run would do, made up from the backup's sources. */
export function previewBackup(h: Host, id: number): void {
  const b = h.backups.find((x) => x.id === id);
  if (!b)
    throw new DemoProblem(404, "backup_not_found", "There is no such backup.");
  if (b.running || b.previewing)
    throw new DemoProblem(
      409,
      "already_running",
      `${b.name} is already running.`,
    );
  const dest = b.destinations.find((d) => d.kind !== "restic");
  if (!dest)
    throw new DemoProblem(
      409,
      "nothing_to_preview",
      `${b.name} copies to restic only.`,
    );
  const targets = sourceTargets(b.sources).filter((t) => t.path !== "");
  const item = (
    t: { label: string; path: string },
    done: boolean,
  ): Schema<"BackupPreviewItem"> => ({
    kind: "folder",
    destination: dest.name,
    label: t.label,
    path: t.path,
    error: "",
    note: "",
    errors: 0,
    deletes: false,
    result: done ? "success" : "pending",
    new: done ? 12 : 0,
    new_bytes: done ? 48 * 1024 ** 2 : 0,
    changed: done ? 3 : 0,
    changed_bytes: done ? 2 * 1024 ** 2 : 0,
    unchanged: done ? 1840 : 0,
    extra: done ? 2 : 0,
    new_sample: done ? ["2026/11/IMG_2041.jpg", "2026/11/IMG_2042.jpg"] : [],
    changed_sample: done ? ["index.db"] : [],
    extra_sample: done ? ["old/export.zip"] : [],
  });
  const p: Schema<"BackupPreview"> = {
    backup_id: id,
    started_at: iso(h.now()),
    finished_at: null,
    result: "running",
    error: "",
    items: targets.map((t) => item(t, false)),
    progress: {
      destination: dest.name,
      folder: targets[0]?.label ?? "",
      files_done: 0,
      files_total: 0,
      bytes_done: 0,
      bytes_total: 0,
      speed: 0,
    },
  };
  h.previews[id] = p;
  b.previewing = b.has_preview = true;
  later(h, 4000, () => {
    if (h.previews[id] !== p || p.result !== "running") return;
    Object.assign(p, {
      result: "success",
      finished_at: iso(h.now()),
      progress: null,
      items: targets.map((t) => item(t, true)),
    });
    b.previewing = false;
  });
}

/** Stops the backup's run or preview in flight. */
export function cancelBackup(h: Host, id: number): void {
  const b = h.backups.find((x) => x.id === id);
  if (!b)
    throw new DemoProblem(404, "backup_not_found", "There is no such backup.");
  const end = iso(h.now());
  const p = h.previews[id];
  if (b.previewing && p) {
    Object.assign(p, {
      result: "cancelled",
      error: "the preview was stopped",
      finished_at: end,
      progress: null,
    });
    b.previewing = false;
    return;
  }
  const r = b.last_run;
  const detail = h.runs.find((x) => x.id === r?.id);
  if (!b.running || !r || !detail)
    throw new DemoProblem(409, "not_running", `${b.name} is not running.`);
  Object.assign(r, {
    result: "cancelled",
    error: "the run was stopped",
    finished_at: end,
  });
  Object.assign(detail, r, { progress: null });
  detail.items = detail.items.map((i) => ({
    ...i,
    result: "cancelled" as const,
    finished_at: end,
  }));
  b.running = false;
}

function deploy(
  h: Host,
  kind: Schema<"CoreDeploy">["kind"],
  version: string,
  steps: DeployStep[],
  done: () => void,
): Schema<"CoreDeploy"> {
  if (h.deploys[0]?.result === "running")
    throw new DemoProblem(
      409,
      "deploy_running",
      "An update is already running.",
    );
  const d: Schema<"CoreDeploy"> = {
    id: (h.deploys[0]?.id ?? 0) + 1,
    kind,
    version,
    rev: "",
    phase: deployWords[steps[0]!],
    steps,
    step: steps[0]!,
    reason: "",
    result: "running",
    log: "",
    failed_units: [],
    started_at: iso(h.now()),
    finished_at: null,
  };
  h.deploys.unshift(d);
  steps
    .slice(1)
    .forEach((step, i) =>
      later(h, (i + 1) * 1500, () =>
        Object.assign(d, { step, phase: deployWords[step] }),
      ),
    );
  later(h, steps.length * 1500, () => {
    done();
    d.result = "healthy";
    d.finished_at = iso(h.now());
  });
  return d;
}

/** Check for a newer release without downloading or staging anything. */
export function checkImage(h: Host): Schema<"ImageStatus"> {
  h.image.release.checked_at = iso(h.now());
  delete h.image.release.error;
  return h.image;
}

/** Flow 4, first half: a release is downloaded and prepared. */
export function downloadImage(h: Host, version?: string): Schema<"CoreDeploy"> {
  const v = version || h.image.release.latest;
  const have =
    h.image.installed.some((x) => x.version === v) ||
    h.image.available.includes(v);
  if (!version) h.image.release.checked_at = iso(h.now());
  if (have) {
    if (h.deploys[0]?.result === "running")
      throw new DemoProblem(
        409,
        "deploy_running",
        "An update is already running.",
      );
    const now = iso(h.now());
    const d: Schema<"CoreDeploy"> = {
      id: (h.deploys[0]?.id ?? 0) + 1,
      kind: "download",
      version: v,
      rev: "",
      phase: `Up to date: the newest release is ${v}`,
      unchanged: true,
      steps: ["verify", "download", "prepare"],
      reason: "",
      result: "healthy",
      log: "",
      failed_units: [],
      started_at: now,
      finished_at: now,
    };
    h.deploys.unshift(d);
    return d;
  }
  return deploy(h, "download", v, ["verify", "download", "prepare"], () => {
    if (!version) h.image.release.checked_at = iso(h.now());
    const imgVer = h.image.release.image && h.image.release.image !== v ? h.image.release.image : v;
    if (imgVer !== h.image.booted) h.image.available = [imgVer];
    h.image.core.available = [v];
  });
}

/** Live Extension-only install without rebooting the host. */
export function updateCoreImage(h: Host): Schema<"CoreDeploy"> {
  const v = h.image.core.available[0];
  if (!v)
    throw new DemoProblem(
      409,
      "nothing_staged",
      "No downloaded Live Extension is waiting.",
    );
  const d = deploy(h, "core-update", v, ["apply", "restart", "health"], () => {
    h.image.core = {
      ...h.image.core,
      active: v,
      running: v,
      available: [],
      installed: [v, ...h.image.core.installed.filter((x) => x !== v)],
    };
  });
  const restart = h.now() + 1500;
  later(h, 1500, () => (h.downUntil = Math.max(h.downUntil, restart + 2500)));
  return d;
}

/**
 * Flow 4, second half: the staged version goes into the free slot and waits
 * for a reboot, or with reboot "now" the host reboots into it.
 */
export function installImage(h: Host, reboot = ""): Schema<"CoreDeploy"> {
  const v = h.image.available[0];
  if (!v)
    throw new DemoProblem(
      409,
      "nothing_staged",
      "No downloaded version is waiting.",
    );
  // With a reboot now, the core waits for the new image's boot: no restart first.
  const d = deploy(
    h,
    "install",
    v,
    reboot === "now" ? ["install"] : ["install", "apply", "restart", "health"],
    () => {
      h.image.available = [];
      h.image.core = {
        ...h.image.core,
        active: v,
        available: [],
        installed: [v, ...h.image.core.installed],
      };
      h.image.installed = [
        { version: v, state: "pending", tries_left: 3 },
        ...h.image.installed.filter((x) => x.state === "booted"),
      ];
      h.image.default = v;
      h.image.pending_reboot = true;
      if (reboot !== "now") return;
      d.phase = `Installed ${v}; rebooting`;
      later(h, 500, () => power(h, "reboot", true, true));
    },
  );
  // Otherwise the new core restarts the daemon: for a moment nothing answers.
  if (reboot !== "now") {
    const restart = h.now() + 1500;
    later(h, 1500, () => (h.downUntil = Math.max(h.downUntil, restart + 2500)));
  }
  return d;
}

/** The demo's host restarts at once: the pending version is the booted one. */
export function reboot(h: Host) {
  const next = h.image.installed.find((x) => x.state === "pending");
  if (!next) return;
  h.image.installed = h.image.installed.map((x) =>
    x === next
      ? { version: x.version, state: "booted" }
      : { version: x.version, state: "good" },
  );
  h.image.booted = next.version;
  h.image.pending_reboot = false;
}

// ---- pools: made, grown, shrunk and deleted, as the daemon answers ----

type Pool = Schema<"Pool">;

function poolOf(h: Host, uuid: string): Pool {
  const p = h.storage.pools.find((x) => x.uuid === uuid);
  if (!p) throw new DemoProblem(404, "unknown_pool", "There is no such pool.");
  if (p.operation && !p.operation.finished_at)
    throw new DemoProblem(
      409,
      "busy",
      "A disk is being removed from the pool.",
    );
  return p;
}

/** Takes a spare disk out of the list, erased; a disk with contents needs the pool's name. */
function takeSpare(
  h: Host,
  path: string,
  label: string,
  confirm: unknown,
): Disk {
  const d = h.storage.unassigned.find((x) => x.path === path);
  if (!d)
    throw new DemoProblem(
      409,
      "disk_not_eligible",
      `${path} cannot go into an array.`,
    );
  if (d.contents && confirm !== label)
    throw new DemoProblem(
      422,
      "confirm",
      `${path} holds ${d.contents}; send the label, ${label}, as confirm to erase it.`,
    );
  d.bcachefs_label = "";
  return d;
}

/** Labels the disks of a pool the way the daemon does, and sets its targets. */
function tier(p: Pool) {
  const count: Record<string, number> = {};
  const both = p.role === "pool" && new Set(p.disks.map((d) => d.kind)).size === 2;
  for (const d of p.disks) {
    if (!d.bcachefs_label) {
      count[d.kind] =
        (count[d.kind] ??
          p.disks.filter((o) => o.kind === d.kind && o.bcachefs_label).length) +
        1;
      d.bcachefs_label = `${d.kind}.${d.kind}${count[d.kind]}`;
    }
    Object.assign(d, {
      fstype: "bcachefs",
      label: p.fs_label,
      state: "rw",
      contents: "",
      has_children: false,
      data_target: both ? (d.kind === "ssd" ? "foreground" : "background") : "",
      metadata_target: both && d.kind === "ssd" ? "foreground" : "",
    });
  }
  const ssd = both ? "ssd" : "";
  Object.assign(p, {
    foreground_target: ssd,
    promote_target: ssd,
    metadata_target: ssd,
    background_target: both ? "hdd" : "",
  });
}

const rawSize = (p: Pool) => p.disks.reduce((n, d) => n + d.size, 0);

/** The lowest free mount path of a role, as the daemon picks it; a tenth is refused. */
function nextMountPath(h: Host, role: Pool["role"]): string {
  const taken = new Set(h.storage.pools.flatMap((p) => [p.mount_path, p.mountdir]));
  for (let n = 1; n <= 9; n++) {
    const path = n === 1 ? `/${role}` : `/${role}${n}`;
    if (!taken.has(path)) return path;
  }
  throw new DemoProblem(409, "no_mount_point", `Every ${role} mount point is taken.`);
}

/** The label an array gets without one: Pool, Pool 2, Cache … */
function defaultLabel(path: string): string {
  const m = /^\/(pool|cache)(\d)?$/.exec(path);
  const noun = m?.[1] === "cache" ? "Cache" : "Pool";
  return m?.[2] ? `${noun} ${m[2]}` : noun;
}

function arrayRole(v: unknown): Pool["role"] {
  if (v !== "pool" && v !== "cache") throw new DemoProblem(400, "invalid_role", "The role is pool or cache.");
  return v;
}

export function createPool(h: Host, body: Record<string, unknown>): Pool {
  const role = arrayRole(body.role);
  const paths = (body.disks as string[] | undefined) ?? [];
  const copies = Number(body.copies || (role === "cache" || paths.length < 2 ? 1 : 2));
  if (paths.length === 0 || copies > paths.length)
    throw new DemoProblem(
      409,
      "too_few_disks",
      `${copies} copies need ${copies} disks.`,
    );
  const path = nextMountPath(h, role);
  const label = String(body.label ?? "").trim() || defaultLabel(path);
  const disks = paths.map((x) => takeSpare(h, x, label, body.confirm));
  h.storage.unassigned = h.storage.unassigned.filter(
    (d) => !paths.includes(d.path),
  );
  h.storage.found = h.storage.found.filter((f) => !f.disks.some((d) => paths.includes(d.path)));
  const p: Pool = {
    role,
    label,
    fs_label: label,
    uuid: `0d5e7a10-demo-4000-8000-${String(h.now()).padStart(12, "0").slice(-12)}`,
    state: "mounted",
    mountdir: path,
    mount_path: path,
    compression: role === "cache" ? "lz4" : "",
    auto_mount: true,
    data_replicas: copies,
    metadata_replicas: copies,
    foreground_target: "",
    promote_target: "",
    background_target: "",
    metadata_target: "",
    disks,
    usage: {
      total_bytes: 0,
      used_bytes: 0,
      available_bytes: 0,
      used_percent: 0,
    },
  };
  tier(p);
  p.usage = {
    total_bytes: rawSize(p),
    used_bytes: 0,
    available_bytes: rawSize(p),
    used_percent: 0,
  };
  h.storage.pools.push(p);
  return p;
}

/** Imports a found bcachefs with its settings and data as a Cache or a Pool. */
export function importFound(h: Host, body: Record<string, unknown>): Pool {
  const f = h.storage.found.find((x) => x.uuid === body.uuid);
  if (!f) throw new DemoProblem(404, "unknown_pool", "No bcachefs with that UUID was found.");
  const role = arrayRole(body.role);
  if (f.encrypted) throw new DemoProblem(409, "encrypted", "The file system is encrypted, which is not supported yet.");
  if (f.missing.length > 0) throw new DemoProblem(409, "member_missing", `${f.missing[0]} is missing.`);
  const path = nextMountPath(h, role);
  const label = String(body.label ?? "").trim() || defaultLabel(path);
  const paths = f.disks.map((d) => d.path);
  const disks = h.storage.unassigned.filter((d) => paths.includes(d.path)).map((d) => ({ ...d, state: "rw", contents: "", fstype: "bcachefs" }));
  h.storage.unassigned = h.storage.unassigned.filter((d) => !paths.includes(d.path));
  h.storage.found = h.storage.found.filter((x) => x !== f);
  const raw = disks.reduce((n, d) => n + d.size, 0);
  const used = raw * 0.4;
  const p: Pool = {
    role,
    label,
    fs_label: f.fs_label,
    uuid: f.uuid,
    state: "mounted",
    mountdir: path,
    mount_path: path,
    compression: f.compression,
    auto_mount: true,
    data_replicas: f.data_replicas,
    metadata_replicas: f.data_replicas,
    foreground_target: "",
    promote_target: "",
    background_target: "",
    metadata_target: "",
    disks,
    usage: { total_bytes: raw, used_bytes: used, available_bytes: raw - used, used_percent: 40 },
  };
  h.storage.pools.push(p);
  return p;
}

/** Renames an array, or changes whether it mounts at boot. */
export function updatePool(h: Host, uuid: string, body: Record<string, unknown>) {
  const p = poolOf(h, uuid);
  if (typeof body.auto_mount === "boolean") p.auto_mount = body.auto_mount;
  if (typeof body.label === "string") {
    const label = body.label.trim();
    if (label.length > 160) throw new DemoProblem(400, "invalid_label", "A label has at most 160 characters.");
    p.label = label || defaultLabel(p.mount_path);
  }
}

export function addPoolDisk(
  h: Host,
  uuid: string,
  body: Record<string, unknown>,
) {
  const p = poolOf(h, uuid);
  const d = takeSpare(h, String(body.disk ?? ""), p.label, body.confirm);
  h.storage.unassigned = h.storage.unassigned.filter((x) => x.path !== d.path);
  d.bcachefs_label = "";
  p.disks.push(d);
  tier(p);
  if (p.usage) {
    p.usage.total_bytes += d.size;
    p.usage.available_bytes += d.size;
    p.usage.used_percent = (p.usage.used_bytes / p.usage.total_bytes) * 100;
  }
}

/** A removal takes twelve seconds here: a quarter of the disk's data moves every three. */
export function removePoolDisk(h: Host, uuid: string, path: string): Pool {
  const p = poolOf(h, uuid);
  const d = p.disks.find((x) => x.path === path);
  if (!d)
    throw new DemoProblem(404, "unknown_disk", "The pool has no such disk.");
  const copies = Math.max(p.data_replicas, p.metadata_replicas, 1);
  if (p.disks.length - 1 < copies)
    throw new DemoProblem(
      409,
      "too_few_disks",
      `The pool keeps ${copies} copies and would have ${p.disks.length - 1} disks.`,
    );
  if (!p.disks.some((o) => o !== d && o.kind === d.kind) && p.background_target)
    throw new DemoProblem(
      409,
      "last_of_role",
      `It is the pool's only ${d.kind} disk.`,
    );
  const total = Math.round(
    ((p.usage?.used_bytes ?? 0) * d.size) / Math.max(rawSize(p), 1),
  );
  const op: Schema<"PoolOperation"> = {
    kind: "remove",
    disk: path,
    phase: "moving",
    started_at: iso(h.now()),
    total_bytes: total,
    left_bytes: total,
  };
  p.operation = op;
  d.state = "evacuating";
  for (let i = 1; i <= 3; i++) {
    later(h, i * 3000, () => {
      if (p.operation === op) op.left_bytes = Math.round(total * (1 - i / 4));
    });
  }
  later(h, 12_000, () => {
    if (p.operation !== op) return;
    Object.assign(op, {
      phase: "done",
      left_bytes: 0,
      finished_at: iso(h.now()),
    });
    p.disks = p.disks.filter((x) => x !== d);
    if (p.usage) {
      p.usage.total_bytes -= d.size;
      p.usage.available_bytes = p.usage.total_bytes - p.usage.used_bytes;
      p.usage.used_percent =
        (p.usage.used_bytes / Math.max(p.usage.total_bytes, 1)) * 100;
    }
    h.storage.unassigned.push({
      ...d,
      fstype: "",
      label: "",
      bcachefs_label: "",
      state: "",
      contents: "",
      data_target: "",
      metadata_target: "",
    });
  });
  return p;
}

/** Stops a removal, or clears one that ended. */
export function endRemoval(h: Host, uuid: string) {
  const p = h.storage.pools.find((x) => x.uuid === uuid);
  if (!p?.operation)
    throw new DemoProblem(404, "unknown_pool", "No removal runs on that pool.");
  const d = p.disks.find((x) => x.path === p.operation!.disk);
  if (d) d.state = "rw";
  p.operation = undefined;
}

export function deletePool(h: Host, uuid: string, confirm: string | null) {
  const p = poolOf(h, uuid);
  if (confirm !== p.label)
    throw new DemoProblem(
      422,
      "confirm",
      `Send the array's label, ${p.label}; every disk in it is erased.`,
    );
  const users = h.stacks.filter((s) =>
    (s.variables ?? []).some(
      (v) => v.kind === "path" && `${v.value}/`.startsWith(`${p.mountdir}/`),
    ),
  );
  if (users.length > 0)
    throw new DemoProblem(
      409,
      "pool_in_use",
      `The pool is in use by ${users.map((s) => `the stack ${s.name}`).join(", ")}.`,
    );
  h.storage.pools = h.storage.pools.filter((x) => x !== p);
  h.storage.subvolumes = h.storage.subvolumes.filter(
    (s) => !s.path.startsWith(`${p.mountdir}/`),
  );
  h.storage.unassigned.push(
    ...p.disks.map((d) => ({
      ...d,
      fstype: "",
      label: "",
      bcachefs_label: "",
      state: "",
      contents: "",
      data_target: "",
      metadata_target: "",
    })),
  );
}

export function updateSubvolumeProfile(h: Host, body: Record<string, unknown>) {
  const path = String(body.path ?? "");
  const profile = body.profile === undefined ? undefined : String(body.profile);
  const copies = body.copies === undefined ? undefined : Number(body.copies);
  if (profile === undefined && copies === undefined)
    throw new DemoProblem(
      400,
      "invalid_profile",
      "choose a placement profile or copy count",
    );
  if (
    profile !== undefined &&
    profile !== "hot" &&
    profile !== "cached" &&
    profile !== "cold"
  ) {
    throw new DemoProblem(400, "invalid_profile", `invalid profile ${profile}`);
  }
  if (
    copies !== undefined &&
    (!Number.isInteger(copies) || copies < 0 || copies > 3)
  ) {
    throw new DemoProblem(400, "invalid_profile", "copies must be 0..3");
  }
  const pool = h.storage.pools.find(
    (p) =>
      p.state === "mounted" && p.mountdir && path.startsWith(`${p.mountdir}/`),
  );
  const sv = pool && h.storage.subvolumes.find((s) => s.path === path);
  if (!pool || !sv)
    throw new DemoProblem(
      404,
      "unknown_subvolume",
      `no such subvolume: ${path}`,
    );
  if (profile !== undefined) {
    const fast = pool.foreground_target || pool.promote_target;
    if (!fast || !pool.background_target || fast === pool.background_target) {
      throw new DemoProblem(
        409,
        "pool_not_tiered",
        "this pool does not have separate SSD and HDD tiers",
      );
    }
    sv.profile = profile;
  }
  if (copies !== undefined) {
    if (copies > pool.disks.length)
      throw new DemoProblem(
        409,
        "too_few_disks",
        `the pool has ${pool.disks.length} disks`,
      );
    const poolCopies = Math.max(1, pool.data_replicas || 1);
    if (copies === 0 || copies === poolCopies) delete sv.data_replicas;
    else sv.data_replicas = copies;
  }
}

/** The memory profile on the demo's 32 GiB host: zram holds 2 GiB of cold stack memory. */
export function memoryProfile(h: Host): Schema<"MemoryProfileStatus"> {
  const p = h.memory.profile;
  const on = p !== "off";
  const gen = p === "generous";
  const G = 1 << 30;
  const t = (
    name: Schema<"MemoryTunable">["name"],
    value: string,
    state: Schema<"MemoryTunable">["state"] = value ? "set" : "boot",
    detail = "",
  ): Schema<"MemoryTunable"> => ({ name, value, state, detail });
  return {
    profile: p,
    read_only: false,
    spare: { total: 32 * G, working_set: 9.4 * G, source: "history", floor: 8 * G, spare: 14.6 * G },
    available: 21.3 * G,
    zram: on
      ? { active: true, algorithm: "zstd", disk_size: 8 * G, mem_limit: 8 * G, stored: 2.1 * G, compressed: 0.72 * G, mem_used: 0.75 * G }
      : { active: false, algorithm: "lzo-rle", disk_size: 0, mem_limit: 0, stored: 0, compressed: 0, mem_used: 0 },
    swap: on ? { total: 8 * G, used: 2.1 * G } : { total: 0, used: 0 },
    pressure: "none",
    tunables: [
      t("zram", on ? "8G" : ""),
      t("swappiness", on ? (gen ? "150" : "100") : ""),
      t("page_cluster", on ? "0" : ""),
      t("vfs_cache_pressure", on ? "50" : ""),
      t("dirty_bytes", on ? "128M/512M" : ""),
      t("zswap", on ? "N" : ""),
      t("btree_seeks", gen ? "8" : ""),
      t("stacks_low", on ? "10.4G" : ""),
      t("backup_limit", on ? "2.0G/4.0G" : ""),
      t("nix_limit", on ? "13.3G/16.6G" : ""),
      t("eval_limit", on ? "1.2G/1.5G" : ""),
      t("core_min", on ? "64M" : ""),
      t("oomd", on ? "active" : ""),
      t("journal_sync", on ? (gen ? "30m" : "15m") : ""),
      t("preload", gen ? "1.4G" : ""),
      t("build_scratch", gen ? "7.3G" : ""),
      t("stack_scratch", on ? (gen ? "7.3G" : "3.6G") : ""),
    ],
  };
}

/** The power profile on the demo's Ryzen: amd-pstate-epp, no package states, a Realtek NIC and a UPS on USB. */
export function powerProfile(h: Host): Schema<"PowerProfileStatus"> {
  const { profile, governor, wired_sleep } = h.profile;
  const saver = profile === "power-saver";
  // Two wired cards: the realtek drops packets while its link sleeps.
  const wired: Schema<"PowerWiredCard">[] = [
    {
      device: "0000:05:00.0",
      id: "10ec:8125",
      driver: "r8169",
      iface: "enp5s0",
      sleep: false,
      l1: "off",
      rx_missed: 0,
    },
    {
      device: "0000:06:00.0",
      id: "8086:125c",
      driver: "igc",
      iface: "enp6s0",
      sleep: false,
      l1: "off",
      rx_missed: 0,
    },
  ].map((c) => {
    const sleep = wired_sleep.includes(c.driver);
    const on = sleep && saver;
    return {
      ...c,
      sleep,
      l1: on ? "on" : "off",
      rx_missed: on && c.driver === "r8169" ? 1842 : 0,
    };
  });
  const perf = profile === "performance";
  const gov = governor || (perf ? "performance" : "powersave");
  const t = (
    name: Schema<"PowerTunable">["name"],
    files: number,
    value: string,
    detail = "",
  ): Schema<"PowerTunable"> => ({
    name,
    files,
    value,
    detail,
    refused: 0,
    state: value ? "set" : "boot",
  });
  const blockers: Schema<"PowerBlocker">[] = [];
  for (const c of wired) {
    if (c.l1 === "off")
      blockers.push({
        kind: c.sleep ? "aspm" : "aspm_wired",
        device: c.device,
        id: c.id,
        driver: c.driver,
        name: "",
        fix: "power-saver",
      });
  }
  if (!saver) {
    blockers.push({
      kind: "usb_autosuspend",
      device: "1-4",
      id: "051d:0002",
      driver: "usbhid",
      name: "Back-UPS ES 700",
      fix: "power-saver",
    });
  }
  if (perf)
    blockers.push({
      kind: "runtime_pm",
      device: "0000:05:00.0",
      id: "10ec:8125",
      driver: "r8169",
      name: "",
      fix: "balanced",
    });
  const deep = saver ? 0.86 : perf ? 0.55 : 0.78;
  return {
    profile,
    governor,
    read_only: false,
    driver: "amd-pstate-epp",
    governors: ["performance", "powersave"],
    tunables: [
      t("governor", 16, gov),
      t(
        "epp",
        16,
        gov === "powersave"
          ? {
              "power-saver": "power",
              balanced: "balance_performance",
              performance: "performance",
            }[profile]
          : "",
        gov === "powersave" ? "" : `set by the ${gov} governor`,
      ),
      t("aspm_policy", 1, saver ? "powersupersave" : perf ? "performance" : ""),
      t("aspm_links", 6, saver ? "1" : ""),
      {
        ...t("aspm_wired", 3 * wired.filter((c) => !c.sleep).length, "0"),
        ...(wired.every((c) => c.sleep)
          ? { state: "unsupported" as const }
          : {}),
      },
      t("pci_runtime_pm", 24, perf ? "" : "auto"),
      t("usb_autosuspend", 5, saver ? "auto" : ""),
      t("sata_alpm", 6, perf ? "max_performance" : "med_power_with_dipm"),
      t("nmi_watchdog", 1, perf ? "" : "0"),
      t("dirty_writeback", 1, saver ? "1500" : ""),
    ],
    idle: {
      window_seconds: 60,
      active: +(1 - deep - 0.06).toFixed(3),
      cpu_states: [
        { name: "POLL", latency_us: 0, share: 0.001 },
        { name: "C1", latency_us: 1, share: 0.05 },
        { name: "C2", latency_us: 350, share: +(deep + 0.009).toFixed(3) },
      ],
      package_states: [],
      deepest: "",
      watts: saver ? 6.8 : perf ? 14.2 : 8.9,
    },
    blockers,
    wired,
    wired_sleep,
  };
}

/** The demo's smart plug in Home Assistant, reading what the profile draws. */
export function powerMeter(h: Host): Schema<"PowerMeter"> {
  const on = h.meter.url !== "" && h.meter.has_token;
  const watts = { "power-saver": 19.6, balanced: 23.4, performance: 31.2 }[
    h.profile.profile
  ];
  return {
    ...h.meter,
    state: on ? "connected" : "off",
    detail: "",
    name: on ? "Server plug Power" : "",
    watts: on ? watts : null,
    at: on ? Math.floor(h.now() / 1000) - 4 : 0,
  };
}

/** A week of balanced with a day of power saver, as the comparison reads it. */
export function powerProfiles(
  h: Host,
  range: string,
  idleOnly: boolean,
): Schema<"MetricsPowerProfiles"> {
  const days = range === "30d" ? 30 : range === "7d" ? 7 : 1;
  const wall = h.meter.url !== "" && h.meter.has_token;
  const row = (profile: string, minutes: number, w: number, cpu: number) => ({
    profile,
    minutes,
    wall_minutes: wall ? minutes : 0,
    wall: wall ? w : null,
    cpu,
  });
  const saver = Math.min(days, 1) * 1440;
  const k = idleOnly ? 0.8 : 1;
  return {
    range: range as Schema<"MetricsPowerProfiles">["range"],
    idle_only: idleOnly,
    profiles: [
      row(
        "balanced",
        Math.round((days * 1440 - saver) * k),
        idleOnly ? 22.1 : 24.3,
        idleOnly ? 7.9 : 9.4,
      ),
      row(
        "power-saver",
        Math.round(saver * k),
        idleOnly ? 18.4 : 19.9,
        idleOnly ? 6.1 : 6.9,
      ),
    ].filter((r) => r.minutes > 0),
  };
}

/**
 * Clears what is wrong on the demo host: bad sectors, the failed backup and
 * the open problems. The README's screenshots are taken this way
 * (scripts/screenshots.mjs); the public demo keeps them, to show how a
 * problem looks.
 */
export function heal(h: Host): void {
  const walk = (v: unknown): void => {
    if (Array.isArray(v)) return v.forEach(walk);
    if (!v || typeof v !== "object") return;
    const o = v as Record<string, unknown>;
    const health = o.health as { bad_sectors?: number } | undefined;
    if (health && typeof health.bad_sectors === "number") health.bad_sectors = 0;
    Object.values(o).forEach(walk);
  };
  walk(h.storage);
  for (const b of h.backups) {
    for (const r of b.recent_runs ?? []) {
      r.result = "success";
      r.error = "";
    }
    if (b.last_run) b.last_success = b.last_run.finished_at;
  }
  const keys = new Set(Object.keys(h.notifications.open));
  h.notifications.open = {};
  h.notifications.entries = h.notifications.entries.filter((e) => !e.key || !keys.has(e.key));
}
