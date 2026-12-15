import { describe, expect, it } from "vitest";
import type { Schema, Stack } from "./api/client.ts";
import type { Backup, Destination } from "./backups.ts";
import type { HostSettings } from "./host.ts";
import { offersRestore, setupChecklist } from "./overview.ts";

const stack = (name: string, update_state: Stack["update_state"], generation = 1): Stack =>
  ({ name, generation, update_state } as unknown as Stack);

const emptyHost = (overrides: Partial<HostSettings> = {}): HostSettings =>
  ({
    domain: { dashboard_label: "homelab", domains: [] },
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
        host: emptyHost({
          domain: {
            dashboard_label: "homelab",
            domains: [{ name: "home.example", dns_provider: "cloudflare", dns_credentials_set: true }],
          },
        }),
        stacks: [stack("media", "up_to_date")],
        backups: [{ id: 1, name: "daily" } as unknown as Backup],
      }),
    ).toEqual([]);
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
