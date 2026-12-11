import { describe, expect, it } from "vitest";
import type { Schema, ServiceInfo, Stack } from "./api/client.ts";
import type { Backup, Destination } from "./backups.ts";
import type { HostSettings } from "./host.ts";
import { attentionItems, offersRestore, setupChecklist } from "./overview.ts";

const svc = (unit_name: string, active_state: string, extra: Partial<ServiceInfo> = {}): ServiceInfo =>
  ({ name: unit_name, unit_name, active_state, sub_state: "", type: "Native", description: "", masked: false, skipped: false, started_at: null, ...extra }) as ServiceInfo;

const stack = (name: string, update_state: Stack["update_state"], generation = 1): Stack =>
  ({ name, generation, update_state } as unknown as Stack);

const disk = (name: string, state: string, health?: { passed: boolean; bad_sectors: number }): Schema<"Disk"> =>
  ({
    name,
    path: `/dev/${name}`,
    state,
    ...(health ? { health: { passed: health.passed, bad_sectors: health.bad_sectors, temperature_c: 30, power_on_hours: 10, checked_at: "" } } : {}),
  }) as Schema<"Disk">;

describe("attentionItems", () => {
  it("stays empty when everything is healthy", () => {
    expect(
      attentionItems({
        services: [svc("media-plex.service", "active", { stack: "media" }), svc("media-old.service", "failed", { stack: "media", masked: true })],
        coreServices: [svc("homelab-daemon.service", "active")],
        notifications: { open: {}, failing_channels: {}, history: [], latest_id: 0, read_up_to: 0, unread: 0 },
        stacks: [stack("media", "up_to_date")],
        settingsStatus: { tiles: { domain: { state: "ok" } } },
        storage: { pools: [{ label: "Tank", disks: [disk("sda", "rw", { passed: true, bad_sectors: 0 })] } as Schema<"Pool">], unassigned: [] } as unknown as Schema<"StorageStatus">,
        coverage: {
          stacks: [
            {
              stack: "media",
              running: true,
              prepare: "",
              covered_by: ["daily"],
              ignored: false,
              folders: [
                { key: "d", label: "Data", host_path: "/pool/data", covered_by: ["daily"], excludes: [], problem: "" },
                { key: "c", label: "Cache", host_path: "/pool/cache", covered_by: [], excludes: [], problem: "" },
              ],
            },
            {
              stack: "stopped",
              running: false,
              prepare: "",
              covered_by: [],
              ignored: false,
              folders: [{ key: "s", label: "State", host_path: "/pool/s", covered_by: [], excludes: [], problem: "" }],
            },
          ],
          uncovered: 0,
          warn: true,
        },
      }),
    ).toEqual([]);
  });

  it("collects every category, links each to its resolution page, and orders worst first", () => {
    const items = attentionItems({
      services: [svc("media-plex.service", "failed", { stack: "media" })],
      coreServices: [svc("caddy.service", "failed")],
      notifications: {
        open: { "disk:sdb:smart": { count: 1, opened_at: "2026-01-01T00:00:00Z", title: "Disk" } },
        failing_channels: { ntfy: { error: "502", since: "2026-01-01T00:00:00Z" } },
        history: [],
        latest_id: 0,
        read_up_to: 0,
        unread: 0,
      },
      stacks: [stack("media", "commits_available"), stack("home", "needs_approval")],
      settingsStatus: { tiles: { updates: { state: "info" } } },
      storage: {
        pools: [{ label: "Tank", disks: [disk("sdb", "rw", { passed: true, bad_sectors: 4 })] } as Schema<"Pool">],
        unassigned: [disk("sdc", "", { passed: false, bad_sectors: 0 })],
      } as unknown as Schema<"StorageStatus">,
      coverage: { stacks: [{ stack: "home", running: true, prepare: "", covered_by: [], ignored: false, folders: [{ key: "cfg", label: "Config", host_path: "/pool/cfg", covered_by: [], excludes: [], problem: "" }] }], uncovered: 1, warn: true },
    });

    expect(items).toEqual([
      { id: "failed-services", tone: "bad", count: 1, href: "/stacks/media" },
      { id: "failed-host-services", tone: "bad", count: 1, href: "/settings/logs?unit=caddy" },
      { id: "failing-channels", tone: "bad", count: 1, href: "/settings/notifications" },
      { id: "open-problems", tone: "bad", count: 1, action: "notifications" },
      { id: "degraded-disks", tone: "bad", count: 2, href: "/storage" },
      { id: "stack-updates", tone: "warn", count: 2, href: "/stacks" },
      { id: "uncovered-backups", tone: "warn", count: 1, href: "/backups" },
      { id: "core-update", tone: "info", href: "/settings/updates" },
    ]);
  });

  it("reports a fallback core update as bad", () => {
    expect(attentionItems({ settingsStatus: { tiles: { updates: { state: "bad" } } } })).toEqual([
      { id: "core-update-failed", tone: "bad", href: "/settings/updates" },
    ]);
  });
});

const emptyHost = (overrides: Partial<HostSettings> = {}): HostSettings =>
  ({
    domain: { domain: "", dashboard_label: "homelab", dns_provider: "", dns_credentials_set: false, acme_email: "" },
    wireguard: { enabled: false, peers: [] },
    tunnel: { enabled: false, credentials_set: false, dns_managed: false, routes: [] },
    tailscale: { enabled: false },
    ...overrides,
  }) as unknown as HostSettings;

const emptyStorage = (pools = 0): Schema<"StorageStatus"> =>
  ({ pools: Array.from({ length: pools }, (_, i) => ({ name: `p${i}` })), unassigned: [] }) as unknown as Schema<"StorageStatus">;

describe("setupChecklist", () => {
  it("stays empty while any required query is still loading", () => {
    expect(setupChecklist({ storage: emptyStorage(0), host: emptyHost(), stacks: [] })).toEqual([]);
  });

  it("shows four incomplete steps on a fresh host", () => {
    const steps = setupChecklist({
      storage: emptyStorage(0),
      host: emptyHost(),
      stacks: [],
      backups: [],
    });
    expect(steps).toEqual([
      { id: "storage", href: "/storage", done: false },
      { id: "remote", href: "/settings/domain", done: false },
      { id: "stack", href: "/stacks/add", done: false },
      { id: "backup", href: "/backups", done: false },
    ]);
  });

  it("tracks partial completion including VPN alternatives", () => {
    const steps = setupChecklist({
      storage: emptyStorage(1),
      host: emptyHost({ tailscale: { enabled: true } as HostSettings["tailscale"] }),
      stacks: [stack("media", "up_to_date")],
      backups: [],
    });
    expect(steps.map((s) => `${s.id}:${s.done}`)).toEqual(["storage:true", "remote:true", "stack:true", "backup:false"]);
  });

  it("returns empty once all four setup steps are complete", () => {
    expect(
      setupChecklist({
        storage: emptyStorage(1),
        host: emptyHost({ domain: { domain: "home.example", dashboard_label: "homelab", dns_provider: "cloudflare", dns_credentials_set: true, acme_email: "" } }),
        stacks: [stack("media", "up_to_date")],
        backups: [{ id: 1, name: "daily" } as unknown as Backup],
      }),
    ).toEqual([]);
  });

  it("surfaces appdata-on-system when app_data.path is unset and clears it once set", () => {
    const unset = attentionItems({
      storage: { pools: [], found: [], subvolumes: [], unassigned: [], partitions: [], app_data: { stacks_on_app_data: 0, stacks_on_system: 2 } },
    });
    expect(unset.some((i) => i.id === "appdata-on-system" && i.tone === "warn" && i.href === "/storage")).toBe(true);
    const set = attentionItems({
      storage: {
        pools: [],
        found: [],
        subvolumes: [],
        unassigned: [],
        partitions: [],
        app_data: { path: "/cache/appdata", stacks_on_app_data: 1, stacks_on_system: 0 },
      },
    });
    expect(set.some((i) => i.id === "appdata-on-system")).toBe(false);
  });

  it("shows the first start making the install's Cache, then the failure as app data on the system disk", () => {
    const base = { pools: [], found: [], subvolumes: [], unassigned: [], partitions: [] };
    const running = attentionItems({ storage: { ...base, app_data: { stacks_on_app_data: 0, stacks_on_system: 0, setup: "running" } } });
    expect(running.map((i) => i.id)).toContain("appdata-setup");
    expect(running.map((i) => i.id)).not.toContain("appdata-on-system");
    const failed = attentionItems({ storage: { ...base, app_data: { stacks_on_app_data: 0, stacks_on_system: 0, setup: "failed", setup_error: "no partition" } } });
    expect(failed.map((i) => i.id)).toEqual(["appdata-on-system"]);
  });
});

describe("offersRestore", () => {
  const dest = { id: 1, name: "offsite", kind: "restic" } as unknown as Destination;
  it("offers a restore on a server with no stacks and no destinations", () => {
    expect(offersRestore({ stacks: [], destinations: [] })).toBe(true);
  });
  it("waits until both lists load", () => {
    expect(offersRestore({ stacks: [] })).toBe(false);
    expect(offersRestore({ destinations: [] })).toBe(false);
  });
  it("stops once a stack or a destination exists", () => {
    expect(offersRestore({ stacks: [stack("media", "up_to_date")], destinations: [] })).toBe(false);
    expect(offersRestore({ stacks: [], destinations: [dest] })).toBe(false);
  });
});
