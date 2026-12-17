import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import { keys } from "#lib/api/sync.ts";
import type { HostSettings, Login, SigninStatus, TunnelStatus } from "#lib/host.ts";
import type { HostRoute } from "#lib/routes.ts";
import DomainPageHarness from "./DomainPageHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSettings(
  over: {
    managed?: HostSettings["managed"];
    domain?: Partial<HostSettings["domain"]>;
    tunnel?: Partial<HostSettings["tunnel"]>;
    signin?: Partial<HostSettings["signin"]>;
  } = {},
): HostSettings {
  return {
    managed: over.managed ?? "image",
    host: { hostname: "homelab", timezone: "UTC", ssh_keys: [] },
    domain: {
      dashboard_label: "homelab",
      domains: [{ name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true }],
      ...over.domain,
    },
    network: { lan: ["192.168.1.0/24"], ipv4: { mode: "dhcp", dns: [] } },
    firewall: { openings: [] },
    wireguard: { enabled: false, listen_port: 51820, address: "", endpoint: "", peers: [] },
    tunnel: {
      enabled: false,
      credentials_set: false,
      dns_managed: false,
      ...over.tunnel,
    },
    tailscale: { enabled: false, advertise_routes: [], exit_node: false, accept_dns: true, ssh: false },
    ddns: { enabled: false, name: "" },
    smtp: { enabled: false, host: "", port: 587, tls: "starttls", username: "", password_set: false },
    signin: {
      enabled: false,
      provider_route_id: 0,
      client_secret_set: false,
      gate_label: "",
      callback_urls: [],
      ...over.signin,
    },
    time: { clock: "24h", ntp: [] },
    console: { keyboard: "us" },
    wired: [],
    time_sync: { synced: true },
    applied: { errors: [] },
  };
}

const sampleRoutes: HostRoute[] = [
  {
    id: 1,
    label: "auth",
    domain: "home.example.com",
    host: "auth.home.example.com",
    stack: "pocket-id",
    port: 1411,
    suggestion: "suggested",
    serving: true,
    publish: false,
    public: false,
    require_signin: false,
    created_at: 1,
    updated_at: 1,
  },
  {
    id: 2,
    label: "app",
    domain: "home.example.com",
    host: "app.home.example.com",
    stack: "app",
    port: 8080,
    suggestion: "suggested",
    serving: true,
    publish: false,
    public: false,
    require_signin: false,
    created_at: 1,
    updated_at: 1,
  },
];

const tunnelConfigured: Partial<HostSettings["tunnel"]> = {
  enabled: true,
  name: "homelab",
  zone: "example.net",
  tunnel_id: "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0",
  credentials_set: true,
  dns_managed: true,
};

const baseTunnelStatus: TunnelStatus = {
  state: "connected",
  connections: 4,
  want: 4,
  colos: ["ams", "fra"],
  version: "2026.10.0",
  zone: "example.net",
  recent_errors: [],
  routes: [{ route_id: 1, hostname: "photos.example.net", public: false, dns: "added", protection: "protected" }],
};

function setupClient(opts: {
  settings?: HostSettings;
  tunnelStatus?: TunnelStatus;
  tunnelLogin?: Login;
  signinStatus?: SigninStatus;
  routes?: HostRoute[];
}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(keys.host.settings, opts.settings ?? makeSettings());
  client.setQueryData(keys.host.tunnelStatus, opts.tunnelStatus ?? baseTunnelStatus);
  client.setQueryData(keys.host.tunnelLogin, opts.tunnelLogin ?? ({ state: "idle" } satisfies Login));
  client.setQueryData(keys.host.signinStatus, opts.signinStatus ?? ({ state: "off", recent_errors: [] } satisfies SigninStatus));
  client.setQueryData(keys.routes, opts.routes ?? sampleRoutes);
  return client;
}

describe("Settings → Domains & Web page", () => {
  it("shows domains, Cloudflare Tunnel connector, and links to Proxy Rules on an image host", async () => {
    const initial = makeSettings({ tunnel: tunnelConfigured });
    const toggled = makeSettings({ tunnel: { ...tunnelConfigured, enabled: false } });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: toggled,
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation(((path: string) => {
      if (path === "/host-settings/tunnel/status") return Promise.resolve({ data: baseTunnelStatus, response: new Response(null, { status: 200 }) });
      if (path === "/settings/status") return Promise.resolve({ data: { tiles: {} }, response: new Response(null, { status: 200 }) });
      return Promise.resolve({ data: toggled, response: new Response(null, { status: 200 }) });
    }) as never);

    render(DomainPageHarness, { props: { client: setupClient({ settings: initial }) } });

    expect(screen.getByRole("heading", { name: "Domains & Web" })).toBeTruthy();
    expect(document.getElementById("domains")).toBeTruthy();
    const tunnel = within(document.getElementById("tunnel")!);
    expect(tunnel.getByText("Connection")).toBeTruthy();
    expect(tunnel.getByText("1 proxy rule")).toBeTruthy();
    const link = tunnel.getByRole("link", { name: "Go to Proxy Rules" });
    expect(link.getAttribute("href")).toBe("/settings/proxy-rules");
    expect(tunnel.queryByRole("button", { name: "Add Proxy Rule" })).toBeNull();

    // Toggling the tunnel sends only { enabled }, without routes.
    await fireEvent.click(tunnel.getByRole("switch", { name: "Cloudflare Tunnel" }));
    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put.mock.calls[0]![0]).toBe("/host-settings/tunnel");
    expect(put.mock.calls[0]![1]).toEqual({ body: { enabled: false } });
  });

  it("shows read-only published routes on a NixOS host", () => {
    const nix = makeSettings({ managed: "nixos", tunnel: tunnelConfigured });
    render(DomainPageHarness, { props: { client: setupClient({ settings: nix }) } });

    const tunnel = within(document.getElementById("tunnel")!);
    expect(tunnel.getByRole("link", { name: "photos.example.net" })).toBeTruthy();
    expect(tunnel.getByText("Protected")).toBeTruthy();
    expect(tunnel.queryByRole("switch", { name: "Cloudflare Tunnel" })).toBeNull();
  });

  it("configures a sign-in provider route, client ID, and client secret without env var names", async () => {
    const initial = makeSettings();
    const saved = makeSettings({
      signin: {
        enabled: true,
        provider_route_id: 1,
        provider_host: "auth.home.example.com",
        issuer_url: "https://auth.home.example.com",
        client_id: "pocket-client",
        client_secret_set: true,
        gate_label: "gate",
        callback_urls: ["https://gate.home.example.com/oauth2/callback"],
      },
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: saved,
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation(((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: sampleRoutes, response: new Response(null, { status: 200 }) });
      if (path === "/host-settings/signin/status") {
        return Promise.resolve({ data: { state: "running", recent_errors: [] }, response: new Response(null, { status: 200 }) });
      }
      if (path === "/settings/status") return Promise.resolve({ data: { tiles: {} }, response: new Response(null, { status: 200 }) });
      return Promise.resolve({ data: saved, response: new Response(null, { status: 200 }) });
    }) as never);

    render(DomainPageHarness, { props: { client: setupClient({ settings: initial }) } });

    const signin = within(document.getElementById("signin")!);
    expect(signin.getByText("No proxy rules require sign-in yet.")).toBeTruthy();

    await fireEvent.change(signin.getByLabelText("Provider Proxy Rule"), { target: { value: "1" } });
    expect(signin.getByText("https://auth.home.example.com")).toBeTruthy();

    await fireEvent.input(signin.getByLabelText("Client ID"), { target: { value: "pocket-client" } });
    await fireEvent.input(signin.getByLabelText("Client Secret"), { target: { value: "super-secret" } });
    await fireEvent.input(signin.getByLabelText("Gate Label"), { target: { value: "gate" } });
    await fireEvent.click(signin.getByRole("button", { name: "Apply" }));

    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put).toHaveBeenCalledWith("/host-settings/signin", {
      body: {
        provider_route_id: 1,
        client_id: "pocket-client",
        client_secret: "super-secret",
        gate_label: "gate",
      },
    });
  });

  it("shows sign-in callback URLs with copy buttons, live gate status, and recent errors", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    const configured = makeSettings({
      signin: {
        enabled: true,
        provider_route_id: 1,
        provider_host: "auth.home.example.com",
        issuer_url: "https://auth.home.example.com",
        client_id: "pocket-client",
        client_secret_set: true,
        gate_label: "signin",
        callback_urls: [
          "https://signin.home.example.com/oauth2/callback",
          "https://signin.extra.example.net/oauth2/callback",
        ],
      },
    });
    render(DomainPageHarness, {
      props: {
        client: setupClient({
          settings: configured,
          signinStatus: { state: "down", recent_errors: ["oidc discovery failed: connection refused"] },
        }),
      },
    });

    const signin = within(document.getElementById("signin")!);
    expect(signin.getByText("Down")).toBeTruthy();
    expect(signin.getByText("https://signin.home.example.com/oauth2/callback")).toBeTruthy();
    expect(signin.getByText("https://signin.extra.example.net/oauth2/callback")).toBeTruthy();
    expect(signin.getByText("oidc discovery failed: connection refused")).toBeTruthy();

    const copyBtns = signin.getAllByRole("button", { name: "Copy" });
    await fireEvent.click(copyBtns[0]!);
    expect(writeText).toHaveBeenCalledWith("https://signin.home.example.com/oauth2/callback");
  });

  it("renders read-only sign-in section on NixOS-managed hosts", () => {
    const nix = makeSettings({ managed: "nixos" });
    render(DomainPageHarness, { props: { client: setupClient({ settings: nix }) } });
    const signin = within(document.getElementById("signin")!);
    expect(signin.queryByRole("button", { name: "Apply" })).toBeNull();
  });
});
