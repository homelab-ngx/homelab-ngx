import { describe, expect, it } from "vitest";
import {
  attention,
  channelDraft,
  channelFilter,
  channelInput,
  channelProblem,
  channelState,
  channelWhere,
  deliveryStatus,
  detail,
  entryHref,
  entryUrgency,
  failingOf,
  isCoreHref,
  isEntryExpandable,
  isEntryRead,
  notificationHref,
  openOf,
  openProblemSeverity,
  openProblemTone,
  problemCount,
  type Channel,
  type Entry,
  type Snapshot,
} from "./notifications.ts";

const ntfy: Channel = {
  id: 1,
  name: "Phone",
  kind: "ntfy",
  enabled: true,
  server: "https://ntfy.sh",
  topic: "homelab",
  has_token: false,
  filter: { min_severity: "all", muted: [] },
  created_at: "",
};
const hook: Channel = {
  id: 2,
  name: "Hub",
  kind: "webhook",
  enabled: false,
  url: "https://192.0.2.1:8788/homelab/notify",
  cert_sha256: "a".repeat(64),
  has_token: true,
  filter: { min_severity: "alert", muted: ["backups", "services"] },
  created_at: "",
};

describe("channel form", () => {
  it("keeps the default server out of the field, keeps the token empty, and loads filter defaults", () => {
    expect(channelDraft(ntfy)).toMatchObject({ server: "", topic: "homelab", token: "", minSeverity: "all", muted: [] });
    expect(channelDraft(hook)).toMatchObject({ kind: "webhook", pin: "a".repeat(64), minSeverity: "alert", muted: ["backups", "services"] });
    expect(channelDraft(null)).toMatchObject({ minSeverity: "all", muted: [] });
  });
  it("sends only the kind's fields, normalized filter, and no empty token", () => {
    expect(channelInput({ ...channelDraft(null), name: " Phone ", topic: "t" })).toEqual({
      name: "Phone",
      kind: "ntfy",
      topic: "t",
      token: undefined,
      clear_token: undefined,
      server: undefined,
      filter: { min_severity: "all", muted: [] },
    });
    expect(channelInput({ ...channelDraft(hook), muted: ["services", "updates"] })).toMatchObject({
      kind: "webhook",
      url: hook.url,
      cert_sha256: hook.cert_sha256,
      token: undefined,
      filter: { min_severity: "alert", muted: ["updates", "services"] },
    });
  });
  it("says why a draft cannot be saved", () => {
    expect(channelProblem({ ...channelDraft(null), name: "" })).toMatch(/name/);
    expect(channelProblem({ ...channelDraft(null), name: "x", topic: "has space" })).toMatch(/topic/);
    expect(channelProblem({ ...channelDraft(hook), url: "http://x", pin: "a".repeat(64) })).toMatch(/https/);
    expect(channelProblem({ ...channelDraft(hook), pin: "abc" })).toMatch(/64/);
    expect(channelProblem(channelDraft(hook))).toBe("");
  });
});

describe("channel rows", () => {
  it("names where a channel delivers and summarizes active filters", () => {
    expect(channelWhere(ntfy)).toBe("homelab");
    expect(channelWhere({ ...ntfy, server: "https://ntfy.example.com" })).toBe("ntfy.example.com/homelab");
    expect(channelWhere(hook)).toBe(hook.url);
    expect(channelFilter(ntfy)).toEqual({ alertsOnly: false, muted: [] });
    expect(channelFilter(hook)).toEqual({ alertsOnly: true, muted: ["Backups", "Services"] });
    expect(channelFilter({ ...ntfy, filter: { min_severity: "all", muted: ["updates"] } })).toEqual({ alertsOnly: false, muted: ["Updates"] });
  });
  it("puts a test result before the stored state", () => {
    expect(channelState(ntfy, false, undefined)).toEqual({ tone: "ok", label: "Enabled" });
    expect(channelState(ntfy, true, undefined).label).toBe("Failing");
    expect(channelState(hook, false, undefined).label).toBe("Disabled");
    expect(channelState(hook, false, { ok: false, error: "x" }).label).toBe("Test failed");
    expect(channelState(hook, false, { ok: true, error: "" }).label).toBe("Test sent");
    expect(channelState(hook, false, "running").label).toBe("Testing");
  });
});

describe("the tray", () => {
  const snap: Snapshot = {
    history: [],
    latest_id: 12,
    read_up_to: 10,
    unread: 2,
    open: {
      "backup:4": { count: 1, opened_at: "2026-11-23T10:00:00Z", title: "Backup failed" },
      "disk:sdb:smart": { count: 2, opened_at: "2026-11-22T10:00:00Z", title: "sdb failing" },
    },
    failing_channels: { Phone: { since: "2026-11-23T09:00:00Z", error: "timeout" } },
  };

  it("counts open problems, failing channels, and unread entries for the bell", () => {
    expect(problemCount(snap)).toBe(3);
    expect(attention(snap)).toBe(5);
    expect(attention({ ...snap, open: {}, failing_channels: {}, unread: 2 })).toBe(2);
    expect(problemCount(undefined)).toBe(0);
    expect(attention(undefined)).toBe(0);
  });
  it("lists the oldest problem first", () => {
    expect(openOf(snap).map((p) => p.key)).toEqual(["disk:sdb:smart", "backup:4"]);
    expect(failingOf(snap).map((f) => f.name)).toEqual(["Phone"]);
  });

  const entry = (over: Partial<Entry>): Entry => ({ id: 1, at: "", body: "", deliveries: [], key: null, kind: "sent", severity: "info", title: "T", ...over });
  it("derives severity mark, level, and resolution separately from kind, severity, and fields", () => {
    expect(entryUrgency(entry({ kind: "opened", severity: "alert" }))).toEqual({ tone: "bad", level: "error", resolved: false, reminded: false });
    expect(entryUrgency(entry({ kind: "opened", severity: "alert", fields: { level: "warn" } }))).toEqual({ tone: "warn", level: "warning", resolved: false, reminded: false });
    expect(entryUrgency(entry({ kind: "opened", severity: "info" }))).toEqual({ tone: "info", level: "info", resolved: false, reminded: false });
    expect(entryUrgency(entry({ kind: "reminded", severity: "alert" }))).toEqual({ tone: "warn", level: "warning", resolved: false, reminded: true });
    expect(entryUrgency(entry({ kind: "resolved", severity: "info" }))).toEqual({ tone: "info", level: "info", resolved: true, reminded: false });
    expect(entryUrgency(entry({ kind: "sent", severity: "alert", code: "core_update_failed" }))).toEqual({ tone: "bad", level: "error", resolved: false, reminded: false });
    expect(entryUrgency(entry({ kind: "sent", severity: "alert" }))).toEqual({ tone: "warn", level: "warning", resolved: false, reminded: false });
    expect(entryUrgency(entry({ kind: "sent", severity: "info" }))).toEqual({ tone: "info", level: "info", resolved: false, reminded: false });

    expect(openProblemTone({ code: "appdata_on_system" })).toBe("info");
    expect(openProblemTone({ code: "storage_full", fields: { level: "warn" } })).toBe("warn");
    expect(openProblemTone({ code: "backup_failed" })).toBe("bad");
    expect(openProblemSeverity({ code: "job_partial", level: "critical" })).toEqual({ tone: "bad", level: "critical" });
    expect(openProblemSeverity({ code: "job_partial", level: "warning" })).toEqual({ tone: "warn", level: "warning" });
    expect(entryUrgency(entry({ kind: "opened", severity: "alert", level: "critical" }))).toEqual({
      tone: "bad",
      level: "critical",
      resolved: false,
      reminded: false,
    });
    expect(isEntryRead({ id: 15, read_at: "2026-12-15T12:00:00Z" }, 10)).toBe(true);
    expect(isEntryRead({ id: 15 }, 10)).toBe(false);
    expect(isEntryRead({ id: 9 }, 10)).toBe(true);
    expect(entryHref({ path: "", key: "backup:4", job_id: 42 })).toBe("/jobs?job=42");
  });
  it("returns structured delivery status, hiding empty and fully delivered entries", () => {
    expect(deliveryStatus(entry({}))).toEqual({ kind: "none" });
    expect(
      deliveryStatus(
        entry({
          deliveries: [{ channel: "Phone", ok: true, error: "", at: "" }],
        }),
      ),
    ).toEqual({ kind: "none" });

    const allFiltered = entry({
      deliveries: [{ channel: "Phone", ok: false, filtered: true, error: "", at: "" }],
    });
    expect(deliveryStatus(allFiltered)).toEqual({ kind: "all_filtered" });

    const mixed = entry({
      deliveries: [
        { channel: "Phone", ok: false, error: "502", at: "" },
        { channel: "Hub", ok: false, filtered: true, error: "", at: "" },
        { channel: "Desk", ok: true, error: "", at: "" },
      ],
    });
    expect(deliveryStatus(mixed)).toEqual({
      kind: "issues",
      hasError: true,
      items: [
        { channel: "Phone", outcome: "failed" },
        { channel: "Hub", outcome: "filtered" },
      ],
    });

    const filteredOnly = entry({
      deliveries: [
        { channel: "Hub", ok: false, filtered: true, error: "", at: "" },
        { channel: "Desk", ok: true, error: "", at: "" },
      ],
    });
    expect(deliveryStatus(filteredOnly)).toEqual({
      kind: "issues",
      hasError: false,
      items: [{ channel: "Hub", outcome: "filtered" }],
    });

    expect(detail(entry({ title: "Disk", body: "Disk · 12 bad sectors\nmore" }))).toBe("12 bad sectors");
    expect(detail(entry({ title: "Disk", body: "Disk" }))).toBe("");
  });

  it("maps notification keys and stored paths to target pages, never titles", () => {
    expect(notificationHref("stack:media")).toBe("/stacks/media");
    expect(notificationHref("stack-install:home")).toBe("/stacks/home");
    expect(notificationHref("stack-update:home")).toBe("/stacks/home");
    expect(notificationHref("stack-rollback:home")).toBe("/stacks/home");
    expect(notificationHref("backup:4")).toBe("/backups/4");
    expect(notificationHref("backup-stopped:4")).toBe("/backups/4");
    expect(notificationHref("backup-stale:7")).toBe("/backups/7");
    expect(notificationHref("backup-coverage:home")).toBe("/backups");
    expect(notificationHref("backup-dest-check:3")).toBe("/backups#destinations");
    expect(notificationHref("disk:sdb:smart")).toBe("/storage");
    expect(notificationHref("disk-remove:sdc")).toBe("/storage");
    expect(notificationHref("image-release:0.4.3")).toBe("/settings/updates");
    expect(notificationHref("image-boot:check")).toBe("/settings/updates");
    expect(notificationHref("core-deploy:123")).toBe("/settings/updates");
    expect(notificationHref("host-rebuild:123")).toBe("/settings/updates");
    expect(notificationHref("host:power")).toBe("/settings/system");
    expect(notificationHref("churn:caddy.service")).toBe("/settings/logs?unit=caddy");
    expect(notificationHref("unit:homelab-health-audit.service")).toBe("/settings/logs?unit=homelab-health-audit");
    expect(notificationHref("daemon-crash")).toBe("/settings/logs?unit=homelab-daemon");
    expect(notificationHref("audit:smart")).toBe("/storage");
    expect(notificationHref("audit:cloudflare-tunnel")).toBe("/settings/tunnel");
    expect(notificationHref("audit:db-snapshot")).toBe("/backups");
    expect(notificationHref("security:audit:9")).toBe("/settings/security");
    expect(notificationHref(null)).toBeNull();

    expect(entryHref({ path: "/settings/system", key: null })).toBe("/settings/system");
    expect(entryHref({ path: "/", key: "stack:media" })).toBe("/stacks/media");
    expect(entryHref({ path: "/backups/4?run=9", key: "backup:4" })).toBe("/backups/4?run=9");
    expect(entryHref({ path: "", key: null })).toBeNull();

    expect(isCoreHref("/settings/updates")).toBe(true);
    expect(isCoreHref("/settings/system")).toBe(true);
    expect(isCoreHref("/settings/notifications")).toBe(false);
    expect(isCoreHref("/storage")).toBe(false);
    expect(isCoreHref(null)).toBe(false);

    expect(isEntryExpandable(entry({ title: "Updated to 0.2.5", body: "" }))).toBe(false);
    expect(isEntryExpandable(entry({ title: "Disk sdb", body: "ST8000VN004 · pool tank · 2 copies" }))).toBe(false);
    expect(isEntryExpandable(entry({ title: "Backup", body: "the destination did not answer: dial tcp: i/o timeout" }))).toBe(true);
    expect(isEntryExpandable(entry({ title: "Version 0.2.6 available", body: "0.2.5 → 0.2.6 · download in Updates" }), "Home Assistant filtered")).toBe(true);
    expect(isEntryExpandable(entry({ title: "Stack", body: "line 1\nline 2" }))).toBe(true);
    expect(
      isEntryExpandable(
        entry({
          title: "Short",
          body: "",
          deliveries: [{ channel: "ntfy", ok: false, error: "502", at: "" }],
        }),
      ),
    ).toBe(true);
  });
});
