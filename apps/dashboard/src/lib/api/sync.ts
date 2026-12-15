/**
 * How the dashboard keeps what it shows in step with the host: the name of
 * every cached answer, how often each is read again, and what an action or a
 * finished operation makes stale. Pages name what they want and say what
 * changed; when to read again is decided here, so two pages cannot disagree.
 */
import type { QueryClient, QueryKey } from "@tanstack/svelte-query";
import { api, call, type Schema, type ServiceInfo, type Stack } from "./client";

// ---- names ----

/** Every cached answer's key. A key is spelled out here and nowhere else. */
export const keys = {
  all: ["daemon"] as const,

  stacks: ["daemon", "stacks"] as const,
  routes: ["daemon", "routes"] as const,
  stackSettings: ["daemon", "stacks-settings"] as const,
  stack: (name: string) => ["daemon", "stacks", name] as const,
  sshKeys: ["daemon", "stacks", "ssh-keys"] as const,
  stacksLock: ["daemon", "stacks-lock"] as const,
  manifestSchema: ["daemon", "stacks", "manifest-schema"] as const,
  /** An installed stack's files at one commit; a new commit is a new key. */
  stackFiles: (name: string, rev: string) => ["daemon", "stacks", name, "files", rev] as const,
  services: ["daemon", "services"] as const,
  coreServices: ["daemon", "core-services"] as const,
  allUpdates: ["daemon", "stack-updates"] as const,
  updates: (stack: string) => ["daemon", "stack-updates", stack] as const,
  update: (id: number) => ["daemon", "stack-update", id] as const,
  channels: ["daemon", "nixpkgs-channels"] as const,
  nixStore: ["daemon", "nix-store"] as const,
  drafts: ["daemon", "drafts"] as const,
  draft: (name: string) => ["daemon", "drafts", name] as const,
  marketplaces: ["daemon", "marketplaces"] as const,
  marketplaceSearchAll: ["daemon", "marketplaces-search"] as const,
  marketplaceSearch: (q: string) => ["daemon", "marketplaces-search", q] as const,
  assistant: ["daemon", "settings", "assistant"] as const,
  assistantLimits: ["daemon", "settings", "assistant", "limits"] as const,
  settingsStatus: ["daemon", "settings", "status"] as const,

  storage: ["daemon", "storage"] as const,
  storageSettings: ["daemon", "storage-settings"] as const,
  browse: (path: string) => ["daemon", "storage", "browse", path] as const,
  browseUsage: (path: string) => ["daemon", "storage", "browse-usage", path] as const,
  file: (path: string) => ["daemon", "storage", "file", path] as const,

  logs: (unit: string, search: string, level: string) => ["daemon", "logs", unit, search, level] as const,
  logViewerConfig: ["daemon", "log-viewer-config"] as const,
  metricsHistory: (range: string) => ["daemon", "metrics-history", range] as const,
  metricsSummary: (range: string) => ["daemon", "metrics", "summary", range] as const,
  powerProfiles: ["daemon", "metrics", "power-profiles"] as const,
  powerProfilesFor: (range: string, idleOnly: boolean) => ["daemon", "metrics", "power-profiles", range, idleOnly] as const,

  power: ["daemon", "system", "power"] as const,
  powerFollow: ["daemon", "system", "power", "follow"] as const,
  powerMeter: ["daemon", "system", "power-meter"] as const,
  powerProfile: ["daemon", "system", "power-profile"] as const,
  memoryProfile: ["daemon", "system", "memory-profile"] as const,

  systemUpdates: ["daemon", "system-updates"] as const,
  image: ["daemon", "system-updates", "image"] as const,
  imageAfter: (from: string) => ["daemon", "system-updates", "image", "after", from] as const,
  deploys: ["daemon", "system-updates", "deploys"] as const,
  changelog: ["daemon", "system-updates", "changelog"] as const,
  version: ["daemon", "version"] as const,
  installer: ["daemon", "installer"] as const,

  host: {
    settings: ["daemon", "host-settings"] as const,
    tailscale: ["daemon", "host-settings", "tailscale"] as const,
    tailscalePeers: ["daemon", "host-settings", "tailscale", "peers"] as const,
    tunnelLogin: ["daemon", "host-settings", "tunnel-login"] as const,
    tunnelStatus: ["daemon", "host-settings", "tunnel-status"] as const,
    signinStatus: ["daemon", "host-settings", "signin-status"] as const,
    keyboardLayouts: ["daemon", "host-settings", "keyboard-layouts"] as const,
  },
  backups: {
    all: ["daemon", "backups"] as const,
    list: ["daemon", "backups", "list"] as const,
    coverage: ["daemon", "backups", "coverage"] as const,
    settings: ["daemon", "backups", "settings"] as const,
    destinations: ["daemon", "backups", "destinations"] as const,
    runs: (id: number) => ["daemon", "backups", "runs", id] as const,
    run: (id: number) => ["daemon", "backups", "run", id] as const,
    logs: (id: number) => ["daemon", "backups", "logs", id] as const,
    preview: (id: number) => ["daemon", "backups", "preview", id] as const,
    browse: (id: number) => ["daemon", "backups", "browse", id] as const,
    browseServer: (id: number, server: string) => ["daemon", "backups", "browse", id, "server", server] as const,
    browseStack: (id: number, server: string, stack: string) => ["daemon", "backups", "browse", id, "stack", server, stack] as const,
    browseSnapshot: (id: number, snapshot: string) => ["daemon", "backups", "browse", id, "snapshot", snapshot] as const,
    restores: ["daemon", "backups", "restores"] as const,
    restore: (id: number) => ["daemon", "backups", "restore", id] as const,
  },
  notifications: {
    snapshot: ["daemon", "notifications"] as const,
    log: ["daemon", "notifications", "log"] as const,
    channels: ["daemon", "notifications", "channels"] as const,
  },
  security: {
    audits: ["daemon", "security", "audits"] as const,
    audit: (id: number) => ["daemon", "security", "audits", id] as const,
  },
  jobs: {
    all: ["daemon", "jobs"] as const,
    snapshot: ["daemon", "jobs", "snapshot"] as const,
    list: (filter: string) => ["daemon", "jobs", "list", filter] as const,
    detail: (id: number) => ["daemon", "jobs", "detail", id] as const,
  },
};

// ---- how often ----

/**
 * The speeds an answer is read again at. `live` while something runs,
 * `normal` otherwise, `slow` for what rarely changes. `countdown` is the
 * power page's alone: it counts seconds to a reboot.
 */
export const poll = { live: 2_000, normal: 15_000, slow: 60_000, countdown: 1_000 } as const;

type Observed<T> = { state: { data?: T } };

/** Reads at `live` while the answer says something is running, else at `idle` (false: not again). */
export const pollWhile =
  <T>(running: (data: T) => boolean, idle: number | false = poll.normal) =>
  (q: Observed<T>): number | false =>
    q.state.data !== undefined && running(q.state.data) ? poll.live : idle;

/** A stack has an operation that has not finished. */
export const busy = (s: Stack) => !!s.operation && !s.operation.finished_at;

const isStack = (d: unknown): d is Stack => typeof d === "object" && d !== null && "name" in d && "generation" in d;

/** The stacks the cache holds, from the list and from each stack's own answer. */
function cachedStacks(client: QueryClient): Stack[] {
  const out: Stack[] = [];
  for (const [, data] of client.getQueriesData({ queryKey: keys.stacks })) {
    if (Array.isArray(data)) out.push(...data.filter(isStack));
    else if (isStack(data)) out.push(data);
  }
  return out;
}

// ---- the answers several pages share ----

export const fetchStacks = () => call<Stack[]>(api.GET("/stacks"));
export const fetchStack = (name: string) => call<Stack>(api.GET("/stacks/{name}", { params: { path: { name } } }));
export const fetchServices = () => call<ServiceInfo[]>(api.GET("/services"));
export const fetchRoutes = () => call<Schema<"HostRoute">[]>(api.GET("/routes"));

/** Every host route. */
export const routesQuery = () => ({
  queryKey: keys.routes,
  queryFn: fetchRoutes,
  refetchInterval: poll.normal,
});

/** Every stack. */
export const stacksQuery = () => ({
  queryKey: keys.stacks,
  queryFn: fetchStacks,
  refetchInterval: pollWhile((all: Stack[]) => all.some(busy)),
});

/** One stack. */
export const stackQuery = (name: string) => ({
  queryKey: keys.stack(name),
  queryFn: () => fetchStack(name),
  refetchInterval: pollWhile(busy),
});

/**
 * Every stack's services. A stack's state is its container's and its
 * services' together, so the services are read as often as the stacks:
 * fast while any stack is changing.
 */
export const servicesQuery = (client: QueryClient) => ({
  queryKey: keys.services,
  queryFn: fetchServices,
  refetchInterval: () => (cachedStacks(client).some(busy) ? poll.live : poll.normal),
});

// ---- what a change makes stale ----

type Stale = QueryKey | { key: QueryKey; exact: true };

/**
 * What each kind of change makes stale. A page says what changed; the
 * answers to read again are listed here once.
 */
const stale = {
  stacks: [keys.stacks, keys.routes, keys.services, keys.allUpdates, keys.backups.coverage, keys.settingsStatus, keys.marketplaceSearchAll],
  routes: [keys.routes, keys.host.tunnelStatus, keys.host.signinStatus, { key: keys.host.settings, exact: true }, keys.stacks, keys.settingsStatus],
  services: [keys.services, keys.stacks],
  drafts: [keys.drafts],
  marketplaces: [keys.marketplaces, keys.marketplaceSearchAll],
  assistant: [keys.assistantLimits],
  storage: [keys.storage],
  storageSettings: [keys.storageSettings],
  backups: [keys.backups.all],
  backupSettings: [keys.backups.settings, keys.backups.coverage],
  notifications: [keys.notifications.snapshot],
  jobs: [keys.jobs.all],
  security: [keys.security.audits],
  power: [keys.power, keys.settingsStatus],
  settings: [keys.settingsStatus],
  powerProfile: [keys.powerProfiles],
  systemUpdates: [keys.systemUpdates, keys.version, keys.settingsStatus],
  installer: [keys.installer],
  hostSettings: [{ key: keys.host.settings, exact: true }, keys.host.signinStatus, keys.routes, keys.settingsStatus],
  tailscale: [keys.host.tailscale, { key: keys.host.settings, exact: true }, keys.settingsStatus],
  tunnel: [{ key: keys.host.settings, exact: true }, keys.host.tunnelStatus, keys.settingsStatus],
  tunnelStatus: [keys.host.tunnelStatus, keys.settingsStatus],
  signin: [{ key: keys.host.settings, exact: true }, keys.host.signinStatus, keys.routes, keys.settingsStatus],
} satisfies Record<string, Stale[]>;

export type Change = keyof typeof stale;

/**
 * Something on the host changed: the answers it makes stale are read
 * again. With no kind named, every answer is, which is slow but never wrong.
 */
export function markStale(client: QueryClient, ...what: Change[]): Promise<void> {
  if (what.length === 0) return client.invalidateQueries({ queryKey: keys.all });
  const seen = new Set<string>();
  const jobs: Promise<void>[] = [];
  for (const kind of what) {
    for (const entry of stale[kind] as Stale[]) {
      const exact = !Array.isArray(entry);
      const queryKey = exact ? (entry as { key: QueryKey }).key : (entry as QueryKey);
      const id = JSON.stringify([queryKey, exact]);
      if (seen.has(id)) continue;
      seen.add(id);
      jobs.push(client.invalidateQueries({ queryKey, exact }));
    }
  }
  return Promise.all(jobs).then(() => undefined);
}

/** One answer is stale and nothing else: a file saved, a status asked for again. */
export function reread(client: QueryClient, queryKey: QueryKey): Promise<void> {
  return client.invalidateQueries({ queryKey });
}

// ---- an operation ended ----

/**
 * A long operation an answer reports. `read` gives what the answer says is
 * running, and `only` when it speaks for one of them alone; null when the
 * answer says nothing about operations.
 */
type Ends = { under: QueryKey; read: (data: unknown) => { running: string[]; only?: string } | null; then: Change[] };

const ends: Ends[] = [
  {
    // A stack's update, start, stop or rollback.
    under: keys.stacks,
    read: (data) => {
      if (Array.isArray(data)) return { running: data.filter(isStack).filter(busy).map((s) => s.name) };
      if (isStack(data)) return { running: busy(data) ? [data.name] : [], only: data.name };
      return null;
    },
    then: ["stacks"],
  },
  {
    // A core or image update: the newest deploy is the one that runs.
    under: keys.deploys,
    read: (data) => {
      if (!Array.isArray(data)) return null;
      const latest = data[0] as { id?: number; result?: string } | undefined;
      return { running: latest?.result === "running" ? [String(latest.id ?? "")] : [] };
    },
    then: ["systemUpdates", "power"],
  },
  {
    // A backup restore operation: refresh stacks and backups when it ends.
    under: keys.backups.restores,
    read: (data) => {
      if (!Array.isArray(data)) return null;
      const running = data
        .filter((op): op is { id: number; result: string } =>
          !!op && typeof op === "object" && (op as { result?: string }).result === "running",
        )
        .map((op) => String(op.id));
      return { running };
    },
    then: ["stacks", "backups"],
  },
];

const under = (key: QueryKey, prefix: QueryKey) => prefix.every((part, i) => key[i] === part);

/**
 * Watches the answers for operations ending. The moment one that was
 * running is no longer, what it makes stale is read again, on whichever page
 * is open. Returns the function that stops watching.
 */
export function watchEnds(client: QueryClient): () => void {
  const watched = ends.map((rule) => ({ rule, was: new Set<string>() }));
  return client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated" || event.action.type !== "success") return;
    for (const { rule, was } of watched) {
      if (!under(event.query.queryKey, rule.under)) continue;
      const said = rule.read(event.query.state.data);
      if (!said) continue;
      const now = new Set(said.running);
      let ended = false;
      for (const id of was) {
        // One stack's answer says nothing about the others.
        if (now.has(id) || (said.only !== undefined && id !== said.only)) continue;
        was.delete(id);
        ended = true;
      }
      for (const id of now) was.add(id);
      if (ended) void markStale(client, ...rule.then);
    }
  });
}
