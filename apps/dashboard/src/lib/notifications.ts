/** Notification channels: the pure logic behind the Channels section and its form. */
import type { Schema } from "./api/client.ts";
import type { Tone } from "./components/Pill.svelte";
import { keys } from "#lib/api/sync.ts";

export type Channel = Schema<"Channel">;
export type ChannelInput = Schema<"ChannelInput">;
export type ChannelKind = Channel["kind"];
export type ChannelFilter = Schema<"ChannelFilter">;
export type ChannelMinSeverity = NonNullable<ChannelFilter["min_severity"]>;
export type EventCategory = NonNullable<ChannelFilter["muted"]>[number];

export const EVENT_CATEGORIES: { id: EventCategory; label: string }[] = [
  { id: "updates", label: "Updates" },
  { id: "stacks", label: "Stacks" },
  { id: "backups", label: "Backups" },
  { id: "services", label: "Services" },
  { id: "security", label: "Security" },
];

const CATEGORY_LABELS: Record<EventCategory, string> = {
  updates: "Updates",
  stacks: "Stacks",
  backups: "Backups",
  services: "Services",
  security: "Security",
};

export const channelKeys = { list: keys.notifications.channels };

export const DEFAULT_NTFY = "https://ntfy.sh";

export const KIND_LABEL: Record<ChannelKind, string> = { ntfy: "ntfy", webhook: "Webhook" };

/** The form's editable copy of a channel. */
export interface ChannelDraft {
  kind: ChannelKind;
  name: string;
  server: string;
  topic: string;
  url: string;
  pin: string;
  token: string;
  clearToken: boolean;
  minSeverity: ChannelMinSeverity;
  muted: EventCategory[];
}

export function channelDraft(c: Channel | null): ChannelDraft {
  return {
    kind: c?.kind ?? "ntfy",
    name: c?.name ?? "",
    server: c?.server && c.server !== DEFAULT_NTFY ? c.server : "",
    topic: c?.topic ?? "",
    url: c?.url ?? "",
    pin: c?.cert_sha256 ?? "",
    token: "",
    clearToken: false,
    minSeverity: c?.filter?.min_severity ?? "all",
    muted: [...(c?.filter?.muted ?? [])],
  };
}

/** The request body for d; enabled stays as it is. */
export function channelInput(d: ChannelDraft): ChannelInput {
  const filter: ChannelFilter = {
    min_severity: d.minSeverity,
    muted: EVENT_CATEGORIES.map((c) => c.id).filter((id) => d.muted.includes(id)),
  };
  const base = {
    name: d.name.trim(),
    kind: d.kind,
    token: d.token.trim() || undefined,
    clear_token: d.clearToken || undefined,
    filter,
  };
  return d.kind === "ntfy"
    ? { ...base, server: d.server.trim() || undefined, topic: d.topic.trim() }
    : { ...base, url: d.url.trim(), cert_sha256: d.pin.trim() || undefined };
}

/** A channel's filter: whether it sends alerts only, and the labels of the kinds it mutes, in the form's order. */
export function channelFilter(c: Channel): { alertsOnly: boolean; muted: string[] } {
  const muted = c.filter?.muted ?? [];
  return {
    alertsOnly: c.filter?.min_severity === "alert",
    muted: EVENT_CATEGORIES.filter((cat) => muted.includes(cat.id)).map((cat) => CATEGORY_LABELS[cat.id]),
  };
}

const isHttp = (s: string) => /^https?:\/\/[^\s/]+/.test(s.trim());

/** Why the form cannot be saved yet, or "". */
export function channelProblem(d: ChannelDraft): string {
  if (!d.name.trim()) return "Enter a channel name.";
  if (d.kind === "ntfy") {
    if (d.server.trim() && !isHttp(d.server)) return "Enter an http:// or https:// server URL.";
    if (!/^[-_A-Za-z0-9]{1,64}$/.test(d.topic.trim())) return "Enter a topic using 1 to 64 letters, digits, hyphens, or underscores.";
    return "";
  }
  if (!isHttp(d.url)) return "Enter an http:// or https:// webhook URL.";
  if (d.pin.trim()) {
    if (!/^[0-9a-fA-F]{64}$/.test(d.pin.trim())) return "Enter a 64-character hexadecimal SHA-256 certificate pin.";
    if (!d.url.trim().startsWith("https://")) return "A certificate pin requires an https:// URL.";
  }
  return "";
}

/** Where a channel delivers: the ntfy topic (as server/topic off the default server), or the webhook's address. */
export function channelWhere(c: Channel): string {
  if (c.kind === "ntfy") return c.server && c.server !== DEFAULT_NTFY ? `${c.server.replace(/^https?:\/\//, "").replace(/\/$/, "")}/${c.topic ?? ""}` : `${c.topic ?? ""}`;
  return c.url ?? "";
}

/** A channel's row state: the last test, else whether it is disabled or failing. */
export function channelState(c: Channel, failing: boolean, test: Schema<"ChannelTest"> | "running" | undefined): { tone: Tone; label: string } {
  if (test === "running") return { tone: "running", label: "Testing" };
  if (test) return test.ok ? { tone: "ok", label: "Test sent" } : { tone: "bad", label: "Test failed" };
  if (!c.enabled) return { tone: "idle", label: "Disabled" };
  return failing ? { tone: "bad", label: "Failing" } : { tone: "ok", label: "Enabled" };
}

/** The snapshot: open problems and failing channels. The header's bell reads it on every page. */
export type Snapshot = Schema<"NotificationsSnapshot">;
export type Entry = Schema<"NotificationLogEntry">;

export const notificationKeys = { snapshot: keys.notifications.snapshot, log: keys.notifications.log };

/** The history's page size. */
export const LOG_PAGE = 50;

/** The channels that fail to deliver, longest failing first. */
export function failingOf(s: Snapshot | undefined) {
  return Object.entries(s?.failing_channels ?? {})
    .map(([name, f]) => ({ name, ...f }))
    .sort((a, b) => a.since.localeCompare(b.since));
}

/** The open problems, oldest first. */
export function openOf(s: Snapshot | undefined) {
  return Object.entries(s?.open ?? {})
    .map(([key, p]) => ({ key, ...p }))
    .sort((a, b) => a.opened_at.localeCompare(b.opened_at));
}

/** Open problems and failing channels, without unread info noise. */
export function problemCount(s: Snapshot | undefined): number {
  return Object.keys(s?.open ?? {}).length + Object.keys(s?.failing_channels ?? {}).length;
}

/** What the bell counts: open problems, failing channels, and unread history entries. */
export function attention(s: Snapshot | undefined): number {
  return problemCount(s) + (s?.unread ?? 0);
}

export type SeverityLevel = "info" | "warning" | "error" | "critical";

const ERROR_CODES = new Set([
  "daemon_recovered",
  "stack_not_started",
  "stack_install_failed",
  "stack_update_failed",
  "stack_build_failed",
  "stack_update_rolled_back",
  "stack_rollback_failed",
  "disk_removal_failed",
  "host_reboot_failed",
  "host_poweroff_failed",
  "security_audit_failed",
  "image_build_failed",
  "core_update_rolled_back",
  "core_update_failed",
  "host_update_rolled_back",
  "host_update_failed",
  "host_update_not_started",
  "release_download_failed",
]);

/** Severity and tone for an open problem, using explicit level when present. */
export function openProblemSeverity(p: { code?: string | null; level?: string | null; fields?: Record<string, string> | null }): { tone: Tone; level: SeverityLevel } {
  switch (p.level) {
    case "critical":
      return { tone: "bad", level: "critical" };
    case "error":
      return { tone: "bad", level: "error" };
    case "warning":
      return { tone: "warn", level: "warning" };
    case "info":
      return { tone: "info", level: "info" };
  }
  if (p.code === "appdata_on_system") return { tone: "info", level: "info" };
  if (p.fields?.level === "warn") return { tone: "warn", level: "warning" };
  return { tone: "bad", level: "error" };
}

/** Tone for an open problem's status mark. */
export function openProblemTone(p: { code?: string | null; level?: string | null; fields?: Record<string, string> | null }): Tone {
  return openProblemSeverity(p).tone;
}

/** Whether a notification history entry has been read (via tray watermark or linked job). */
export function isEntryRead(e: Pick<Entry, "id" | "read_at">, seenUpTo: number): boolean {
  return Boolean(e.read_at) || e.id <= seenUpTo;
}

/** A history row's severity mark, level, and problem status from its kind, severity, level, and fields. */
export function entryUrgency(e: Entry): { tone: Tone; level: SeverityLevel; resolved: boolean; reminded: boolean } {
  if (e.kind === "resolved") return { tone: "info", level: "info", resolved: true, reminded: false };
  const reminded = e.kind === "reminded";
  switch (e.level) {
    case "critical":
      return { tone: "bad", level: "critical", resolved: false, reminded };
    case "error":
      return { tone: "bad", level: "error", resolved: false, reminded };
    case "warning":
      return { tone: "warn", level: "warning", resolved: false, reminded };
    case "info":
      return { tone: "info", level: "info", resolved: false, reminded };
  }
  if (e.severity === "info") return { tone: "info", level: "info", resolved: false, reminded };
  if (e.kind === "opened") {
    if (e.fields?.level === "warn") return { tone: "warn", level: "warning", resolved: false, reminded: false };
    return { tone: "bad", level: "error", resolved: false, reminded: false };
  }
  if (reminded) return { tone: "warn", level: "warning", resolved: false, reminded: true };
  if (e.code && ERROR_CODES.has(e.code)) return { tone: "bad", level: "error", resolved: false, reminded: false };
  return { tone: "warn", level: "warning", resolved: false, reminded: false };
}

export interface DeliveryIssue {
  channel: string;
  outcome: "failed" | "filtered";
}

export type DeliveryStatus =
  | { kind: "none" }
  | { kind: "all_filtered" }
  | { kind: "issues"; items: DeliveryIssue[]; hasError: boolean };

/** Structured external delivery issues for a log entry, hiding unconfigured or fully delivered cases. */
export function deliveryStatus(e: Entry): DeliveryStatus {
  if (e.deliveries.length === 0) return { kind: "none" };
  if (e.deliveries.every((d) => d.filtered)) return { kind: "all_filtered" };
  const items: DeliveryIssue[] = [];
  for (const d of e.deliveries) {
    if (d.filtered) items.push({ channel: d.channel, outcome: "filtered" });
    else if (!d.ok) items.push({ channel: d.channel, outcome: "failed" });
  }
  if (items.length === 0) return { kind: "none" };
  return { kind: "issues", items, hasError: items.some((i) => i.outcome === "failed") };
}

/** The body's first line, without a title it repeats. */
export function detail(e: Pick<Entry, "title" | "body">): string {
  const first = e.body.split("\n", 1)[0]?.trim() ?? "";
  if (first === e.title) return "";
  const prefix = `${e.title} · `;
  return first.startsWith(prefix) ? first.slice(prefix.length) : first;
}

const AUDIT_HREF: Record<string, string> = {
  disk: "/storage",
  smart: "/storage",
  bcachefs: "/storage",
  arrays: "/storage",
  daemon: "/settings/logs?unit=homelab-daemon",
  caddy: "/settings/logs?unit=caddy",
  "systemd-units": "/settings/logs",
  "cloudflare-tunnel": "/settings/tunnel",
  "db-snapshot": "/backups",
};

/** Where a notification row points in the dashboard by its problem key, or null when no page fits. */
export function notificationHref(key: string | null | undefined): string | null {
  const k = key?.trim() ?? "";
  if (k) {
    if (k.startsWith("stack:")) return `/stacks/${encodeURIComponent(k.slice("stack:".length))}`;
    if (k.startsWith("stack-install:")) return `/stacks/${encodeURIComponent(k.slice("stack-install:".length))}`;
    if (k.startsWith("stack-update:")) return `/stacks/${encodeURIComponent(k.slice("stack-update:".length))}`;
    if (k.startsWith("stack-rollback:")) return `/stacks/${encodeURIComponent(k.slice("stack-rollback:".length))}`;
    if (k.startsWith("stack-state-missing:")) return `/stacks/${encodeURIComponent(k.slice("stack-state-missing:".length))}`;
    if (k.startsWith("stack-path-on-partition:")) return `/stacks/${encodeURIComponent(k.slice("stack-path-on-partition:".length))}`;
    if (k.startsWith("backup:") || k.startsWith("backup-stopped:")) return `/backups/${encodeURIComponent(k.slice(k.indexOf(":") + 1))}`;
    if (k.startsWith("backup-stale:")) return `/backups/${encodeURIComponent(k.slice("backup-stale:".length))}`;
    if (k.startsWith("backup-coverage:")) return "/backups";
    if (k.startsWith("backup-dest-check:")) return "/backups#destinations";
    if (k === "appdata-on-system" || k.startsWith("storage-") || k.startsWith("snapshot-left:")) return "/storage";
    if (k.startsWith("disk:") || k.startsWith("disk-remove:")) return "/storage";
    if (k.startsWith("image-release:") || k.startsWith("image-boot:") || k.startsWith("core-deploy:") || k.startsWith("host-rebuild:")) return "/settings/updates";
    if (k === "host:power") return "/settings/system";
    if (k.startsWith("churn:") || k.startsWith("unit:")) {
      const unit = k.slice(k.indexOf(":") + 1).replace(/\.service$/, "");
      return unit ? `/settings/logs?unit=${encodeURIComponent(unit)}` : "/settings/logs";
    }
    if (k === "daemon-crash") return "/settings/logs?unit=homelab-daemon";
    if (k.startsWith("audit:")) return AUDIT_HREF[k.slice("audit:".length)] ?? null;
    if (k.startsWith("security:")) return "/settings/security";
  }
  return null;
}

/** Where a log entry or an open problem points in the dashboard: the path the daemon sent when specific, else its job, else by its key. */
export function entryHref(e: { path?: string | null; key?: string | null; job_id?: number | null }): string | null {
  const p = e.path?.trim();
  if (p && p.startsWith("/") && p !== "/") return p;
  if (e.job_id && e.job_id > 0) return `/jobs?job=${e.job_id}`;
  return notificationHref(e.key);
}

/** Whether a notification link targets a core-host settings surface (styled in Core Violet). */
export function isCoreHref(href: string | null): boolean {
  if (!href) return false;
  return href === "/settings/updates" || href.startsWith("/settings/updates?") || href === "/settings/system" || href.startsWith("/settings/system?");
}

/**
 * Whether a history row has hidden detail worth expanding: delivery errors, a multi-line body,
 * or a single-line body long enough to truncate in the row's subtitle.
 */
export function isEntryExpandable(e: Pick<Entry, "title" | "body" | "deliveries">, statusText = ""): boolean {
  if (e.deliveries.some((d) => !d.ok && !d.filtered && d.error)) return true;
  const body = e.body.trim();
  if (!body || body === e.title.trim()) return false;
  if (body.includes("\n")) return true;
  const more = detail({ title: e.title, body } as Entry);
  if (!more) return false;
  // Subtitle: timestamp (~15 chars) + " · " + optional statusText + " · " + more.
  const subtitleChars = 18 + (statusText ? statusText.length + 3 : 0) + more.length;
  return subtitleChars > 54;
}
