/**
 * Settings' index: its tiles, each a page of its own, and their
 * badges, which the daemon reports in one answer (GET /settings/status).
 */
import { ArrowLeftRight, Bell, BrickWall, CircleUser, Cloud, Globe, KeyRound, Lock, Mail, Network, RefreshCw, ScrollText, Settings, ShieldCheck, ShieldHalf, SlidersHorizontal, Sparkles, Waypoints } from "@lucide/svelte";
import { api, call, type Schema } from "./api/client.ts";
import { keys } from "#lib/api/sync.ts";

/** A tile's badge: a tone, a count, both, or neither. */
export type TileStatus = Schema<"TileStatus">;
export type TileState = NonNullable<TileStatus["state"]>;
export type SettingsGroupId = "network" | "system";

export const settingsStatusKey = keys.settingsStatus;
export const fetchSettingsStatus = () => call<Schema<"SettingsStatus">>(api.GET("/settings/status"));

type Icon = typeof SlidersHorizontal;

export interface Tile {
  /** The daemon's name for the tile in GET /settings/status. */
  key: string;
  /** Additional GET /settings/status tile keys folded into this page. */
  extraKeys?: string[];
  name: string;
  href: string;
  icon: Icon;
  /** The core host's own software, in core violet. */
  core?: boolean;
  /** The state in words, for the link's spoken name, where the default word does not fit. */
  words?: Partial<Record<TileState, string>>;
  /** What the count counts: one, and more than one. */
  noun?: [string, string];
}

export interface Section {
  id: SettingsGroupId;
  title: string;
  icon: Icon;
  tiles: Tile[];
}

const notApplied = { bad: "not applied" };
const tile = (key: string, name: string, icon: Icon, more: Partial<Tile> = {}): Tile => ({ key, name, icon, href: `/settings/${key}`, ...more });

export const SECTIONS: Section[] = [
  {
    id: "network",
    title: "Network",
    icon: Network,
    tiles: [
      tile("domain", "Domain", Globe, { words: { off: "not set", ...notApplied } }),
      tile("proxy-rules", "Proxy Rules", ArrowLeftRight),
      tile("lan", "LAN", Network, { words: { off: "not set" } }),
      tile("tailscale", "Tailscale", Waypoints, {
        words: { ok: "connected", warn: "needs attention", bad: "needs attention", info: "starting" },
        noun: ["device", "devices"],
      }),
      tile("wireguard", "WireGuard VPN", ShieldHalf, { words: { ok: "on" }, noun: ["device", "devices"] }),
      tile("tunnel", "Cloudflare Tunnel", Cloud, { words: { ok: "connected", warn: "needs attention", bad: "down", info: "starting" }, noun: ["proxy rule", "proxy rules"] }),
      tile("signin", "Sign-in", Lock, { words: { ok: "running", info: "starting", bad: "down", off: "off" }, noun: ["proxy rule", "proxy rules"] }),
      tile("firewall", "Firewall", BrickWall, { words: notApplied, noun: ["opening", "openings"] }),
      tile("ssh", "SSH", KeyRound, { words: { off: "no keys", ...notApplied }, noun: ["key", "keys"] }),
    ],
  },
  {
    id: "system",
    title: "System",
    icon: Settings,
    tiles: [
      tile("system", "General", SlidersHorizontal, { extraKeys: ["clock", "console"], words: { ...notApplied, warn: "not synced", info: "scheduled" } }),
      tile("updates", "Updates", RefreshCw, { core: true, words: { info: "update waiting", bad: "rolled back" } }),
      tile("logs", "Logs", ScrollText),
      tile("notifications", "Notifications", Bell, { words: { ok: "on", bad: "failing", off: "no channels" }, noun: ["channel", "channels"] }),
      tile("security", "Security Audit", ShieldCheck, { words: { ok: "good", info: "fair", warn: "weak", bad: "poor", off: "never run" } }),
      tile("mail", "Mail Relay", Mail, { words: { ok: "on", ...notApplied } }),
      tile("assistant", "Assistant", Sparkles, { words: { ok: "on" } }),
      tile("account", "Account", CircleUser),
    ],
  },
];

const STATE_PRIORITY: Record<TileState, number> = { bad: 4, warn: 3, info: 2, ok: 1, off: 0 };

/** Effective status for a tile, folding any extraKeys by worst state. */
export function tileStatus(t: Tile, status: Schema<"SettingsStatus"> | undefined): TileStatus | undefined {
  const tiles = status?.tiles;
  if (!tiles) return undefined;
  const primary = tiles[t.key];
  if (!t.extraKeys?.length) return primary;

  let bestState: TileState | undefined = primary?.state;
  for (const k of t.extraKeys) {
    const st = tiles[k]?.state;
    if (!st) continue;
    if (!bestState || STATE_PRIORITY[st] > STATE_PRIORITY[bestState]) bestState = st;
  }
  if (bestState === undefined && primary?.count === undefined) return undefined;
  return {
    ...(bestState !== undefined ? { state: bestState } : {}),
    ...(primary?.count !== undefined ? { count: primary.count } : {}),
  };
}

/** A tile state shown as a compact indicator dot in the sidebar. */
export function notableState(st: TileStatus | undefined): Exclude<TileState, "off"> | null {
  const s = st?.state;
  return s === "ok" || s === "warn" || s === "bad" || s === "info" ? s : null;
}

/** Aggregated status dot for a sidebar group header. */
export function groupAttentionTone(section: Section, status: Schema<"SettingsStatus"> | undefined): "bad" | "warn" | "info" | null {
  const tiles = status?.tiles;
  if (!tiles) return null;
  const states: TileState[] = [];
  for (const t of section.tiles) {
    for (const k of [t.key, ...(t.extraKeys ?? [])]) {
      const s = tiles[k]?.state;
      if (s) states.push(s);
    }
  }
  if (states.includes("bad")) return "bad";
  if (states.includes("warn")) return "warn";
  if (section.id === "system" && tiles.updates?.state === "info") return "info";
  return null;
}

/** Which sidebar settings group owns a path, or null outside grouped settings pages. */
export function settingsGroupFor(pathname: string): SettingsGroupId | null {
  for (const s of SECTIONS) {
    if (s.tiles.some((t) => pathname === t.href || pathname.startsWith(`${t.href}/`))) return s.id;
  }
  return null;
}

/** Quiet section prefix shown above a settings page heading. */
export function settingsSectionLabel(pathname: string): "Network" | "System" {
  return settingsGroupFor(pathname) === "network" ? "Network" : "System";
}

const WORDS: Record<TileState, string> = { ok: "ok", warn: "warning", bad: "failed", info: "pending", off: "off" };

/** The tile link's spoken name: its name, then the badge in words ("WireGuard VPN, on, 2 devices"). */
export function tileLabel(t: Tile, st: TileStatus | undefined): string {
  const parts = [t.name];
  if (st?.state) parts.push(t.words?.[st.state] ?? WORDS[st.state]);
  if (st?.count !== undefined) {
    const [one, many] = t.noun ?? ["item", "items"];
    parts.push(`${st.count} ${st.count === 1 ? one : many}`);
  }
  return parts.join(", ");
}

/** The tiles that were cards on the General and Network pages, by their old anchor. */
const MOVED = new Set(["domain", "lan", "tailscale", "wireguard", "tunnel", "firewall", "ssh"]);

/** Where an old /settings/general or /settings/network link goes: its anchor's own page, else General. */
export function movedTile(hash: string): string {
  const key = hash.replace(/^#/, "");
  if (key === "host" || key === "clock" || key === "console") return `/settings/system#${key}`;
  return MOVED.has(key) ? `/settings/${key}` : "/settings/system";
}

/** Header indicator tone: bad for any fault, warn for any warning, or info for a waiting update. */
export function settingsAttentionTone(status: Schema<"SettingsStatus"> | undefined): "bad" | "warn" | "info" | null {
  const tiles = status?.tiles;
  if (!tiles) return null;
  const states = Object.values(tiles).map((t) => t.state);
  if (states.includes("bad")) return "bad";
  if (states.includes("warn")) return "warn";
  if (tiles.updates?.state === "info") return "info";
  return null;
}
