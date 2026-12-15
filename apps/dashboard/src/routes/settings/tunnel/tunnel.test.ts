import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import { keys } from "#lib/api/sync.ts";
import type { HostSettings, Login, TunnelStatus } from "#lib/host.ts";
import TunnelPageHarness from "./TunnelPageHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const baseSettings = (managed: "image" | "nixos" = "image"): HostSettings =>
  ({
    managed,
    domain: { dashboard_label: "homelab", domains: [{ name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true }] },
    tunnel: {
      enabled: true,
      name: "homelab",
      zone: "example.net",
      tunnel_id: "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0",
      credentials_set: true,
      dns_managed: true,
    },
    applied: { errors: [] },
  }) as unknown as HostSettings;

const baseStatus: TunnelStatus = {
  state: "connected",
  connections: 4,
  want: 4,
  colos: ["ams", "fra"],
  version: "2026.10.0",
  zone: "example.net",
  recent_errors: [],
  routes: [
    { route_id: 1, hostname: "photos.example.net", public: false, dns: "added", protection: "protected" },
  ],
};

function setupClient(managed: "image" | "nixos" = "image") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(keys.host.settings, baseSettings(managed));
  client.setQueryData(keys.host.tunnelStatus, baseStatus);
  client.setQueryData(keys.host.tunnelLogin, { state: "idle" } satisfies Login);
  return client;
}

describe("Settings → Cloudflare Tunnel page", () => {
  it("shows only the connector and links to Routes on an image host", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { ...baseSettings("image"), tunnel: { ...baseSettings("image").tunnel, enabled: false } },
      response: new Response(null, { status: 200 }),
    } as never);

    render(TunnelPageHarness, { props: { client: setupClient("image") } });

    expect(screen.getByText("Connection")).toBeTruthy();
    expect(screen.getByText("1 proxy rule")).toBeTruthy();
    const link = screen.getByRole("link", { name: "Go to Proxy Rules" });
    expect(link.getAttribute("href")).toBe("/settings/proxy-rules");
    expect(screen.queryByRole("button", { name: "Add Proxy Rule" })).toBeNull();

    // Toggling the tunnel sends only { enabled }, without routes.
    await fireEvent.click(screen.getByRole("switch", { name: "Cloudflare Tunnel" }));
    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put.mock.calls[0]![0]).toBe("/host-settings/tunnel");
    expect(put.mock.calls[0]![1]).toEqual({ body: { enabled: false } });
  });

  it("shows read-only published routes on a NixOS host", () => {
    render(TunnelPageHarness, { props: { client: setupClient("nixos") } });

    expect(screen.getByRole("link", { name: "photos.example.net" })).toBeTruthy();
    expect(screen.getByText("Protected")).toBeTruthy();
    expect(screen.queryByRole("switch", { name: "Cloudflare Tunnel" })).toBeNull();
  });
});
