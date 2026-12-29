import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import type { HostSettings } from "#lib/host.ts";
import ClockCard from "./ClockCard.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSettings(timeSync: Partial<HostSettings["time_sync"]> = {}, ntp: string[] = []): HostSettings {
  return {
    managed: "image",
    host: { hostname: "homelab", timezone: "UTC", ssh_keys: [] },
    domain: { dashboard_label: "", domains: [] },
    network: { lan: [], ipv4: { mode: "dhcp", dns: [] } },
    firewall: { openings: [] },
    wireguard: { enabled: false, listen_port: 51820, address: "", endpoint: "", peers: [] },
    tunnel: { enabled: false, credentials_set: false, dns_managed: false },
    tailscale: { enabled: false, advertise_routes: [], exit_node: false, accept_dns: true, ssh: false, login_server: "" },
    ddns: { enabled: false, name: "" },
    smtp: { enabled: false, host: "", port: 587, tls: "starttls", username: "", password_set: false },
    signin: { enabled: false, provider_route_id: 0, client_secret_set: false, gate_label: "", callback_urls: [] },
    time: { clock: "24h", ntp },
    console: { keyboard: "us" },
    wired: [],
    time_sync: { synced: true, server: "2.arch.pool.ntp.org", can_sync: true, ...timeSync },
    applied: { errors: [] },
  };
}

describe("ClockCard", () => {
  it("fills the NTP servers field from a well-known server choice", async () => {
    render(ClockCard, { props: { settings: makeSettings(), readOnly: false, onSaved: () => {} } });
    expect(screen.getByRole("button", { name: /Arch Pool/ }).getAttribute("aria-pressed")).toBe("false");
    await fireEvent.click(screen.getByRole("button", { name: "Cloudflare" }));
    expect((screen.getByLabelText("NTP Servers") as HTMLInputElement).value).toBe("time.cloudflare.com");
    expect(screen.getByRole("button", { name: "Cloudflare" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("syncs now and disables the action while syncing or unavailable", async () => {
    const syncing = makeSettings({ synced: false, syncing: true });
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: syncing,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();
    render(ClockCard, { props: { settings: makeSettings(), readOnly: false, onSaved } });
    await fireEvent.click(screen.getByRole("button", { name: "Sync Now" }));
    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/host-settings/time/sync"));
    expect(onSaved).toHaveBeenCalledWith(syncing);

    cleanup();
    render(ClockCard, { props: { settings: syncing, readOnly: false, onSaved } });
    expect((screen.getByRole("button", { name: /Syncing/ }) as HTMLButtonElement).disabled).toBe(true);

    cleanup();
    render(ClockCard, { props: { settings: makeSettings({ synced: false, failed: true }), readOnly: false, onSaved } });
    expect(screen.getByText("Sync failed")).toBeTruthy();

    cleanup();
    render(ClockCard, { props: { settings: makeSettings({ can_sync: false }), readOnly: false, onSaved } });
    expect((screen.getByRole("button", { name: "Sync Now" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Time sync is unavailable on this host.")).toBeTruthy();
  });
});
