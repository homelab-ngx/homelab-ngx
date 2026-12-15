/** The Storage page's logic: usable space, disk roles and health, folder use. */
import type { Schema, Stack } from "./api/client.ts";
import type { Tone } from "./components/Pill.svelte";
import type { TreeRow } from "./drafts.ts";

type Pool = Schema<"Pool">;
type Disk = Schema<"Disk">;
type Subvolume = Schema<"Subvolume">;
type Entry = Schema<"Entry">;
type FolderFigures = Schema<"FolderFigures">;
type FolderUsage = Schema<"FolderUsage">;

export interface Capacity {
  used: number;
  total: number;
  free: number;
  percent: number;
}

/**
 * Space as the operator can use it. bcachefs reports raw space summed over
 * every disk, and each file is stored data_replicas times.
 */
export function capacity(p: Pool): Capacity | null {
  const u = p.usage;
  if (!u || u.total_bytes <= 0) return null;
  const copies = Math.max(1, p.data_replicas || 1);
  return {
    used: u.used_bytes / copies,
    total: u.total_bytes / copies,
    free: u.available_bytes / copies,
    percent: (u.used_bytes / u.total_bytes) * 100,
  };
}

/** Space across all mounted pools with reported size. */
export interface PoolsSummary extends Capacity {
  count: number;
  maxPercent: number;
  singlePool: Pool | null;
}

export function poolsSummary(pools: Pool[]): PoolsSummary | null {
  const sized = pools.flatMap((pool) => {
    const cap = capacity(pool);
    return cap ? [{ pool, cap }] : [];
  });
  if (sized.length === 0) return null;
  if (sized.length === 1) {
    const { pool, cap } = sized[0]!;
    return { ...cap, count: 1, maxPercent: cap.percent, singlePool: pool };
  }
  const used = sized.reduce((n, x) => n + x.cap.used, 0);
  const total = sized.reduce((n, x) => n + x.cap.total, 0);
  const free = sized.reduce((n, x) => n + x.cap.free, 0);
  const maxPercent = Math.max(...sized.map((x) => x.cap.percent));
  return { used, total, free, percent: (used / total) * 100, count: sized.length, maxPercent, singlePool: null };
}

/** Tone for how full a pool is. */
export const fullness = (percent: number): Tone => (percent > 90 ? "bad" : percent > 75 ? "warn" : "ok");

export type Role = "fast" | "storage" | "";

const inTarget = (label: string, target: string) => !!target && (label === target || label.startsWith(`${target}.`));

/**
 * A disk's job in a tiered Pool: new writes and hot reads land on the fast
 * disks (foreground/promote target), and data settles on the storage disks
 * (background target). An untiered array has no roles.
 */
export function role(p: Pool, d: Disk): Role {
  const label = d.bcachefs_label;
  if (!label || !p.background_target) return "";
  if (inTarget(label, p.background_target)) return "storage";
  if (inTarget(label, p.foreground_target) || inTarget(label, p.promote_target)) return "fast";
  return "";
}

export interface DiskState {
  tone: Tone;
  /** One lowercase word for the Health column; two where one would mislead ("bad sectors"). */
  word: string;
}

export function diskState(d: Disk): DiskState {
  const h = d.health;
  if (!h) return { tone: "idle", word: "Unchecked" };
  if (!h.passed) return { tone: "bad", word: "Failing" };
  if (h.bad_sectors > 0) return { tone: "warn", word: "Bad sectors" };
  return { tone: "ok", word: "Healthy" };
}

/** Disk health in a pool: includes bcachefs member state alongside SMART health. */
export function poolDiskState(d: Disk): DiskState {
  if (d.state === "failed") return { tone: "bad", word: "Failed" };
  if (d.state === "ro") return { tone: "warn", word: "Read-only" };
  return diskState(d);
}

/** Disks in a pool that need attention (failing, failed, read-only, or bad sectors). */
export function flaggedDisks(disks: Disk[]): Disk[] {
  return disks.filter((d) => {
    const tone = poolDiskState(d).tone;
    return tone === "bad" || tone === "warn";
  });
}

export interface DisksSummary {
  tone: Tone;
  failing: number;
  worn: number;
  allChecked: boolean;
  total: number;
}

/** Health counts across all disks: failing, bad sectors, or all checked and healthy. */
export function disksSummary(disks: Disk[]): DisksSummary {
  const failing = disks.filter((d) => diskState(d).tone === "bad").length;
  const worn = disks.filter((d) => diskState(d).tone === "warn").length;
  const allChecked = disks.length > 0 && disks.every((d) => d.health);
  const tone: Tone = failing > 0 ? "bad" : worn > 0 ? "warn" : allChecked ? "ok" : "idle";
  return { tone, failing, worn, allChecked, total: disks.length };
}

/** The folders (subvolumes) on a mounted pool. */
export function foldersOf(p: Pool, subvolumes: Subvolume[]): Subvolume[] {
  if (p.state !== "mounted" || !p.mountdir) return [];
  return subvolumes.filter((s) => s.path.startsWith(`${p.mountdir}/`));
}

/** The stacks whose path variables point into a folder. */
export function usedBy(path: string, stacks: Stack[]): string[] {
  const inside = (v: string | undefined | null) => !!v && (v === path || v.startsWith(`${path}/`));
  return stacks
    .filter((s) => (s.variables ?? []).some((v) => v.kind === "path" && inside(v.value)))
    .map((s) => s.name)
    .sort();
}

export interface Segment {
  label: string;
  bytes: number;
  /** Share of the pool's usable size, 0–100. */
  percent: number;
  other?: boolean;
}

/**
 * The capacity bar split by folder: the biggest few by name, the rest as
 * "other". Folders not yet measured are left out. A folder's size counts
 * data its files share once, but data shared between two folders is in both,
 * and sizes are before compression: together they can exceed what the pool
 * reports as used, and the bar is then scaled down to the used share.
 */
/** A pool folder's name on its pool: /var/mnt/pool/media is "media". The pool is named once, above its folders. */
export function folderName(path: string, mountdir: string): string {
  return (mountdir && path.startsWith(`${mountdir}/`) && path.slice(mountdir.length + 1)) || path;
}

/** Subvolumes sorted by size descending, with alphabetical tie-break so rows match the capacity bar. */
export function sortFolders(folders: Subvolume[], mountdir: string): Subvolume[] {
  return [...folders].sort((a, b) => b.used_bytes - a.used_bytes || folderName(a.path, mountdir).localeCompare(folderName(b.path, mountdir)));
}

export function segments(folders: Subvolume[], total: number, mountdir: string, used = total, named = 3): Segment[] {
  if (total <= 0) return [];
  const measured = sortFolders(
    folders.filter((f) => f.used_bytes > 0),
    mountdir,
  );
  const name = (path: string) => folderName(path, mountdir);
  const seg = (label: string, bytes: number, other = false): Segment => ({
    label,
    bytes,
    percent: (bytes / total) * 100,
    ...(other ? { other } : {}),
  });
  const out = measured.slice(0, named).map((f) => seg(name(f.path), f.used_bytes));
  const rest = measured.slice(named).reduce((n, f) => n + f.used_bytes, 0);
  if (rest > 0) out.push(seg("other", rest, true));
  const cap = Math.min(100, (used / total) * 100);
  const sum = out.reduce((n, s) => n + s.percent, 0);
  if (sum > cap) for (const s of out) s.percent = (s.percent / sum) * cap;
  return out;
}

/** The oldest measurement among the folders, or null when none is measured. */
export function measuredAt(folders: Subvolume[]): string | null {
  const times = folders.map((f) => f.measured_at).filter((t): t is string => !!t);
  if (times.length === 0) return null;
  return times.reduce((min, t) => (t < min ? t : min));
}

/** The file browser's address for a host folder. */
export function browseHref(path: string): string {
  return `/storage/browse?path=${encodeURIComponent(path)}`;
}

/**
 * The editor's address for a host file. root is the folder its file list
 * starts at, when that is not the file's own folder.
 */
export function editHref(path: string, root?: string): string {
  const q = new URLSearchParams({ path });
  if (root && root !== parentOf(path)) q.set("root", root);
  return `/storage/edit?${q}`;
}

/**
 * The file an editor address opens and the folder its file list starts at:
 * ?root= when the file is below it, else the file's own folder.
 */
export function editTarget(url: { searchParams: { get(name: string): string | null } }): { path: string; root: string } {
  const path = url.searchParams.get("path") ?? "";
  const r = url.searchParams.get("root");
  return { path, root: r && relativeTo(r, path) !== null ? r : parentOf(path) };
}

/** The folder a host path is in. */
export function parentOf(path: string): string {
  const i = path.replace(/\/+$/, "").lastIndexOf("/");
  return i <= 0 ? "/" : path.slice(0, i);
}

/** A host path inside dir; name may hold further folders. */
export function joinPath(dir: string, name: string): string {
  return `${dir === "/" ? "" : dir.replace(/\/+$/, "")}/${name}`;
}

/** path relative to dir, or null when it is not below dir. */
export function relativeTo(dir: string, path: string): string | null {
  const prefix = dir === "/" ? "/" : `${dir.replace(/\/+$/, "")}/`;
  return path.startsWith(prefix) && path.length > prefix.length ? path.slice(prefix.length) : null;
}

/** The folders that lead to a relative path, outermost first: "a/b/c" gives "a" and "a/b". */
export function ancestors(rel: string): string[] {
  const parts = rel.split("/").slice(0, -1);
  return parts.map((_, i) => parts.slice(0, i + 1).join("/"));
}

/**
 * The host editor's file list: the folders read so far, under the one it
 * starts at ("" in listings), folders first and each by name. An expanded
 * folder that has been read shows what is in it. A symlink is listed as a
 * file; a device or socket is left out.
 */
export function hostTree(listings: Record<string, Entry[]>, expanded: ReadonlySet<string>): TreeRow[] {
  const rows: TreeRow[] = [];
  const walk = (dir: string, depth: number) => {
    const entries = (listings[dir] ?? []).filter((e) => e.type !== "other");
    const byName = (a: Entry, b: Entry) => a.name.localeCompare(b.name);
    const prefix = dir ? `${dir}/` : "";
    for (const e of entries.filter((e) => e.type === "dir").sort(byName)) {
      const path = prefix + e.name;
      rows.push({ kind: "folder", path, name: e.name, depth });
      if (expanded.has(path)) walk(path, depth + 1);
    }
    for (const e of entries.filter((e) => e.type !== "dir").sort(byName)) rows.push({ kind: "file", path: prefix + e.name, name: e.name, depth });
  };
  walk("", 0);
  return rows;
}

/** Why a new file cannot be at rel in the host editor's directory; "" when it can. The daemon checks the rest. */
export function hostPathProblem(rel: string, rows: TreeRow[]): string {
  if (!rel) return "Enter a file name.";
  if (rel.startsWith("/")) return "Enter a relative path without a leading /.";
  const parts = rel.split("/");
  if (parts.some((p) => p === "" || p === "." || p === "..")) return "Path cannot contain empty segments, ./, or ../.";
  if (rows.some((r) => r.path === rel)) return `${rel} already exists.`;
  return "";
}

export interface Crumb {
  label: string;
  path: string;
}

/** The folders from / down to path, one per breadcrumb. */
export function crumbs(path: string): Crumb[] {
  const out: Crumb[] = [{ label: "/", path: "/" }];
  for (const part of path.split("/").filter(Boolean)) {
    const parent = out[out.length - 1]!.path;
    out.push({ label: part, path: `${parent === "/" ? "" : parent}/${part}` });
  }
  return out;
}

export interface BrowseRow extends Entry {
  /** bcdu's figures, for a folder that has them. */
  usage?: FolderUsage;
  /** What the row weighs: a measured folder's total, a file's size. */
  bytes: number | null;
}

export type BrowseKey = "name" | "size" | "exclusive" | "shared" | "modified" | "owner";

export interface BrowseSort {
  key: BrowseKey;
  desc: boolean;
}

/** The order a folder opens in: the heaviest first. */
export const browseDefault: BrowseSort = { key: "size", desc: true };

/** The order a column starts in when it is first picked: sizes and dates from the top. */
export function browseSort(now: BrowseSort, key: BrowseKey): BrowseSort {
  if (now.key === key) return { key, desc: !now.desc };
  return { key, desc: key !== "name" && key !== "owner" };
}

const sortValue: Record<BrowseKey, (r: BrowseRow) => number | string | null> = {
  name: (r) => r.name,
  size: (r) => r.bytes,
  exclusive: (r) => r.usage?.exclusive ?? null,
  shared: (r) => r.usage?.shared ?? null,
  modified: (r) => r.modified_at,
  owner: (r) => `${r.owner}:${r.group}`,
};

/**
 * A folder's entries with bcdu's figures joined on. Folders always come
 * before files; within each, rows follow sort. A row with no value for the
 * sorted column goes last either way, and equal rows go by name.
 */
export function browseRows(entries: Entry[], figures?: FolderFigures | null, sort: BrowseSort = browseDefault): BrowseRow[] {
  const rows = entries.map((e): BrowseRow => {
    const usage = e.type === "dir" && figures?.available ? figures.folders[e.name] : undefined;
    return { ...e, ...(usage ? { usage } : {}), bytes: usage ? usage.total : e.type === "file" ? e.size : null };
  });
  const value = sortValue[sort.key];
  const folder = (r: BrowseRow) => (r.type === "dir" ? 0 : 1);
  return rows.sort((a, b) => {
    if (folder(a) !== folder(b)) return folder(a) - folder(b);
    const x = value(a);
    const y = value(b);
    if (x === null || y === null) return x === y ? a.name.localeCompare(b.name) : x === null ? 1 : -1;
    const order = typeof x === "string" ? x.localeCompare(y as string) : x - (y as number);
    return (sort.desc ? -order : order) || a.name.localeCompare(b.name);
  });
}

export type SystemDiskPartKind = "nix_store" | "stack_data" | "logs" | "caches" | "machines" | "updates" | "used" | "other";

export interface SystemDiskPart {
  kind: SystemDiskPartKind;
  bytes: number;
  percent: number;
  color: string;
}

/** The host's own disk on the Storage page: how full it is, and its measured categories. */
export interface SystemDisk {
  /** The store has a partition of its own; the figures are that partition's. */
  own: boolean;
  total: number;
  used: number;
  free: number;
  percent: number;
  parts: SystemDiskPart[];
}

export function systemDisk(s: Schema<"NixStore">): SystemDisk | null {
  if (s.total_bytes <= 0) return null;
  const total = s.total_bytes;
  const used = Math.max(0, total - s.free_bytes);
  const of = (n: number) => (n / total) * 100;
  const store = s.used_bytes < 0 ? null : Math.min(s.used_bytes, used);
  if (s.own_partition || store === null) {
    return {
      own: s.own_partition,
      total,
      used,
      free: s.free_bytes,
      percent: of(used),
      parts: [{ kind: s.own_partition ? "nix_store" : "used", bytes: used, percent: of(used), color: segmentColor(0) }],
    };
  }
  const candidates: { kind: SystemDiskPartKind; bytes: number }[] = [
    ...(store > 0 ? [{ kind: "nix_store" as const, bytes: store }] : []),
    ...(s.parts ?? [])
      .filter((p) => p.bytes > 0)
      .map((p) => ({ kind: p.kind as SystemDiskPartKind, bytes: p.bytes })),
  ].sort((a, b) => b.bytes - a.bytes || a.kind.localeCompare(b.kind));

  const top = candidates.slice(0, 3);
  const topSum = top.reduce((n, p) => n + p.bytes, 0);
  const parts: SystemDiskPart[] = top.map((p, i) => ({
    kind: p.kind,
    bytes: p.bytes,
    percent: of(p.bytes),
    color: segmentColor(i),
  }));
  const other = Math.max(0, used - topSum);
  if (other > 0) {
    parts.push({ kind: "other", bytes: other, percent: of(other), color: segmentColor(0, true) });
  }
  const cap = Math.min(100, of(used));
  const sum = parts.reduce((n, p) => n + p.percent, 0);
  if (sum > cap && sum > 0) {
    for (const p of parts) p.percent = (p.percent / sum) * cap;
  }
  return { own: s.own_partition, total, used, free: s.free_bytes, percent: of(used), parts };
}

/** A stack base built ahead for a channel's commit, as the system-disk card lists it. */
export interface PreparedBase {
  /** The full commit, the list's key. */
  id: string;
  channel: string;
  rev: string;
  state: string;
  tone: "ok" | "warn" | "bad" | "info" | "running";
}

const baseState: Record<Schema<"StackBase">["state"], [string, PreparedBase["tone"]]> = {
  queued: ["Queued", "info"],
  building: ["Building", "running"],
  ready: ["Ready", "ok"],
  failed: ["Failed", "bad"],
  low_disk: ["Low disk", "warn"],
};

export const preparedBases = (s: Schema<"NixStore">): PreparedBase[] =>
  s.bases.map((b) => ({ id: b.rev, channel: b.channel, rev: b.rev.slice(0, 7), state: baseState[b.state][0], tone: baseState[b.state][1] }));

type PoolOperation = Schema<"PoolOperation">;

/** A spare disk's kind, as the page says it. */
export const kindWord = (d: Disk): string => (d.kind === "ssd" ? "SSD" : "HDD");

/** The most copies a pool of n disks can keep: one per disk, three at most. */
export const maxCopies = (n: number): number => Math.max(1, Math.min(3, n));

/** Counts of SSD and HDD disks when both are present, else null. */
export function tiering(disks: Disk[]): { ssd: number; hdd: number } | null {
  const ssd = disks.filter((d) => d.kind === "ssd").length;
  const hdd = disks.length - ssd;
  return ssd > 0 && hdd > 0 ? { ssd, hdd } : null;
}

/** The picked disks that hold something: a pool erases them. */
export const withContents = (disks: Disk[]): Disk[] => disks.filter((d) => d.contents);

/** A removal that still runs. */
export const running = (op: PoolOperation | null | undefined): boolean => !!op && !op.finished_at;

/** What the page calls an array of a role. */
export const roleNoun = (r: ArrayRole): string => (r === "cache" ? "Cache" : "Pool");

/** Why a disk cannot leave its array, as the daemon would answer; empty when it can. */
export function removeBlocked(p: Pool, d: Disk): string {
  const copies = Math.max(1, p.data_replicas, p.metadata_replicas);
  const noun = roleNoun(p.role);
  if (p.disks.length - 1 < copies) {
    return copies === 1 ? `It is the ${noun}'s only disk.` : `The ${noun} keeps ${copies} copies and needs ${copies} disks.`;
  }
  const r = role(p, d);
  if (r && !p.disks.some((o) => o.path !== d.path && role(p, o) === r)) return `It is the ${noun}'s only ${r} disk.`;
  return "";
}

export interface Removal {
  disk: string;
  phase: PoolOperation["phase"];
  moved: number;
  total: number;
  percent: number;
}

/** How far the removal of a disk is. */
export function removal(op: PoolOperation): Removal {
  const disk = op.disk.replace("/dev/", "");
  const total = Math.max(op.total_bytes, 0);
  const moved = Math.min(total, Math.max(0, total - op.left_bytes));
  const percent = op.phase === "moving" ? (total > 0 ? Math.floor((moved / total) * 100) : 0) : 100;
  return { disk, phase: op.phase, moved, total, percent };
}

/** Where a typed path's suggestions come from: the folder it is in, and the start of the name being typed. */
export function pathParts(value: string): { parent: string; fragment: string } {
  const i = value.lastIndexOf("/");
  if (i < 0) return { parent: "/", fragment: value };
  return { parent: value.slice(0, i + 1), fragment: value.slice(i + 1) };
}

/** The folders in a listing whose names start with fragment, by name; a hidden one only when the fragment starts with ".". */
export function folderSuggestions(entries: Entry[], fragment: string, limit = 50): string[] {
  const f = fragment.toLowerCase();
  return entries
    .filter((e) => e.type === "dir" && e.name.toLowerCase().startsWith(f) && (f.startsWith(".") || !e.name.startsWith(".")))
    .map((e) => e.name)
    .sort((a, b) => a.localeCompare(b))
    .slice(0, limit);
}

/** A path without its trailing slash, which the daemon refuses; "/" stays. */
export const trimSlash = (p: string): string => (p.length > 1 ? p.replace(/\/+$/, "") || "/" : p);

/** A segment's colour on the capacity bar: the chart series in order, the rest muted. */
export const segmentColor = (i: number, other?: boolean) => (other ? "var(--muted)" : `var(--series-${i + 1})`);

/** A folder's swatch: its own segment's colour, the "other" colour when it is folded in, or null when it is not on the bar. */
export function swatchOf(segs: Segment[], name: string, measured: boolean): string | null {
  if (!measured) return null;
  const i = segs.findIndex((s) => s.label === name && !s.other);
  if (i >= 0) return segmentColor(i);
  const other = segs.findIndex((s) => s.other);
  return other >= 0 ? segmentColor(other, true) : null;
}

/** Each mounted pool with its folders, in the pools' order. */
export function folderGroups(pools: Pool[], subvolumes: Subvolume[]): { pool: Pool; folders: Subvolume[] }[] {
  return pools.filter((p) => p.state === "mounted" && p.mountdir).map((pool) => ({ pool, folders: foldersOf(pool, subvolumes) }));
}

export type StorageProfile = NonNullable<Subvolume["profile"]>;

export const profileLabel: Record<StorageProfile, string> = {
  hot: "Hot",
  cached: "Cached",
  cold: "Cold",
  custom: "Custom",
};

/** Whether the pool has separate fast and slow tiers for placement profiles. */
export function isTiered(p: Pool): boolean {
  const fast = p.foreground_target || p.promote_target;
  return !!fast && !!p.background_target && fast !== p.background_target;
}

/** Whether any subvolume placement profile or copy override can be edited on this pool. */
export function canEditSubvolumeProfile(p: Pool): boolean {
  return isTiered(p) || maxCopies(p.disks.length) > 1;
}

/** Count of SSD and HDD members in a pool. */
export function diskCounts(p: Pool): { ssd: number; hdd: number } {
  let ssd = 0;
  let hdd = 0;
  for (const d of p.disks) {
    if (d.kind === "ssd") ssd++;
    else hdd++;
  }
  return { ssd, hdd };
}

/** Copies kept for a subvolume, falling back to the pool default. */
export function effectiveCopies(p: Pool, f: Subvolume): number {
  return f.data_replicas || Math.max(1, p.data_replicas || 1);
}

/** Whether metadata reconcile stays pending because metadata_replicas on SSD exceeds SSD count. */
export function metadataReconcileBlocked(p: Pool): boolean {
  return (p.usage?.reconcile_metadata_bytes ?? 0) > 0 && p.metadata_target === "ssd" && p.metadata_replicas > diskCounts(p).ssd;
}

/** Why an array's disk and mount changes wait, or "": a disk is still leaving it. */
export function poolBlocked(p: Pool): string {
  if (!running(p.operation)) return "";
  const disk = p.operation?.disk.replace(/^\/dev\//, "") || "A disk";
  return `${disk} is leaving the ${roleNoun(p.role)}; disk changes wait until it is out.`;
}

export type ArrayRole = Pool["role"];
type Found = Schema<"Found">;

/** The most arrays of one role: the image ships /pool … /pool9 and /cache … /cache9. */
export const MAX_ARRAYS = 9;

/** Where the n-th array of a role mounts: /pool, /pool2 … /pool9. */
export const arrayPath = (r: ArrayRole, n: number): string => (n <= 1 ? `/${r}` : `/${r}${n}`);

/**
 * The lowest free mount path of a role, as the daemon picks it at create or
 * import; "" when all nine are taken.
 */
export function nextMountPath(pools: Pick<Pool, "mount_path" | "mountdir">[], r: ArrayRole): string {
  const taken = new Set(pools.flatMap((p) => [p.mount_path, p.mountdir]));
  for (let n = 1; n <= MAX_ARRAYS; n++) {
    const path = arrayPath(r, n);
    if (!taken.has(path)) return path;
  }
  return "";
}

/** The label an array at a mount path gets when none is given: Pool, Pool 2, Cache … */
export function defaultLabel(path: string): string {
  const m = /^\/(pool|cache)([2-9])?$/.exec(path);
  if (!m) return "Pool";
  const noun = roleNoun(m[1] as ArrayRole);
  return m[2] ? `${noun} ${m[2]}` : noun;
}

/** The copies an array of a role keeps on n disks unless changed: a Cache 1, a Pool 2, or 1 on one disk. */
export const defaultCopies = (r: ArrayRole, n: number): number => (r === "cache" || n < 2 ? 1 : 2);

/**
 * What the Create dialog warns of, as codes for the component to word. Neither
 * is refused:
 * - one_copy: a Pool with one copy loses all data if a disk fails;
 * - hdd_in_cache: a Cache meant for fast disks holds an HDD.
 */
export type CreateWarning = "one_copy" | "hdd_in_cache";

export function createWarnings(
  r: ArrayRole,
  disks: Pick<Disk, "kind">[],
  copies: number = defaultCopies(r, disks.length),
): CreateWarning[] {
  const out: CreateWarning[] = [];
  if (r === "pool" && disks.length > 0 && copies === 1) out.push("one_copy");
  if (r === "cache" && disks.some((d) => d.kind === "hdd")) out.push("hdd_in_cache");
  return out;
}

/** Why a found bcachefs cannot be imported, as a code; null when it can. */
export function importRefusal(f: Pick<Found, "encrypted" | "missing">): "encrypted" | "member_missing" | null {
  if (f.encrypted) return "encrypted";
  if (f.missing.length > 0) return "member_missing";
  return null;
}

const pathOrder = (a: Pool, b: Pool) => a.mount_path.localeCompare(b.mount_path, undefined, { numeric: true });

/** The arrays as the page groups them: Caches, then Pools, each by mount path. */
export function byRole(pools: Pool[]): { caches: Pool[]; pools: Pool[] } {
  return {
    caches: pools.filter((p) => p.role === "cache").sort(pathOrder),
    pools: pools.filter((p) => p.role !== "cache").sort(pathOrder),
  };
}

/** Where "Make folder" can put a stack's folder: the mounted Caches and Pools, by where they are mounted. */
export function arrayPlaces(pools: Pool[]): string[] {
  const { caches, pools: rest } = byRole(pools);
  return [...caches, ...rest].filter((p) => p.state === "mounted" && p.mountdir).map((p) => p.mountdir);
}

/** Guide for moving an existing stack's state directory by hand over SSH. */
export const MANUAL_MOVE_DOCS_URL = "https://homelab-ngx.com/docs/storage/#moving-a-stack";

/** Mounted, writable arrays eligible to hold the app-data folder: Caches first, then Pools. */
export function appDataCandidates(pools: Pool[]): Pool[] {
  const { caches, pools: rest } = byRole(pools);
  return [...caches, ...rest].filter((p) => p.state === "mounted" && !p.read_only && !!p.mount_path);
}

/** The array Set up preselects for app data: the daemon's suggestion when eligible, else the first candidate. */
export function suggestedAppDataPool(pools: Pool[], suggestedUUID?: string): Pool | null {
  const candidates = appDataCandidates(pools);
  if (suggestedUUID) {
    const match = candidates.find((p) => p.uuid === suggestedUUID);
    if (match) return match;
  }
  return candidates[0] ?? null;
}

// ---- the storage settings ----

/** How often the arrays' health may be checked, in hours. */
export const CHECK_INTERVALS = [1, 6, 12, 24];

/** How long an error problem may stay open after its last rise, in hours. */
export const ERROR_HOLDS = [24, 72, 168];

/** Hours in words, as days where they divide: "6 hours", "1 day", "3 days". */
export function hoursLabel(hours: number): string {
  if (hours % 24 === 0) return hours === 24 ? "1 day" : `${hours / 24} days`;
  return hours === 1 ? "1 hour" : `${hours} hours`;
}
