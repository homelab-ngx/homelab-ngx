import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import { keys } from "#lib/api/sync.ts";
import type { HostSettings, SigninStatus } from "#lib/host.ts";
import type { HostRoute } from "#lib/routes.ts";
import SigninPageHarness from "./SigninPageHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSettings(over: Partial<HostSettings["signin"]> = {}, managed: HostSettings["managed"] = "image"): HostSettings {
  return {
    managed,
    host: { hostname: "homelab", timezone: "UTC", ssh_keys: [] },
    domain: {
      dashboard_label: "homelab",
      domains: [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true },
        { name: "extra.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    },
    network: { lan: ["192.168.1.0/24"], ipv4: { mode: "dhcp", dns: [] } },
    firewall: { openings: [] },
    wireguard: { enabled: false, listen_port: 51820, address: "", endpoint: "", peers: [] },
    tunnel: { enabled: false, credentials_set: false, dns_managed: false },
    tailscale: { enabled: false, advertise_routes: [], exit_node: false, accept_dns: true, ssh: false },
    ddns: { enabled: false, name: "" },
    smtp: { enabled: false, host: "", port: 587, tls: "starttls", username: "", password_set: false },
    signin: {
      enabled: false,
      provider_route_id: 0,
      client_secret_set: false,
      gate_label: "",
      callback_urls: [],
      ...over,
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

function setupClient(s: HostSettings, st: SigninStatus, routes = sampleRoutes) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(keys.host.settings, s);
  client.setQueryData(keys.host.signinStatus, st);
  client.setQueryData(keys.routes, routes);
  return client;
}

describe("Settings Sign-in page", () => {
  it("configures a provider route, client ID and client secret without env var names", async () => {
    const initial = makeSettings();
    const saved = makeSettings({
      enabled: true,
      provider_route_id: 1,
      provider_host: "auth.home.example.com",
      issuer_url: "https://auth.home.example.com",
      client_id: "pocket-client",
      client_secret_set: true,
      gate_label: "gate",
      callback_urls: ["https://gate.home.example.com/oauth2/callback"],
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: saved,
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: sampleRoutes, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/host-settings/signin/status") {
        return Promise.resolve({ data: { state: "running", recent_errors: [] }, response: new Response(null, { status: 200 }) }) as never;
      }
      return Promise.resolve({ data: saved, response: new Response(null, { status: 200 }) }) as never;
    });

    render(SigninPageHarness, {
      props: { client: setupClient(initial, { state: "off", recent_errors: [] }) },
    });

    expect(screen.getByText("No proxy rules require sign-in yet.")).toBeTruthy();

    await fireEvent.change(screen.getByLabelText("Provider Proxy Rule"), { target: { value: "1" } });
    expect(screen.getByText("https://auth.home.example.com")).toBeTruthy();

    await fireEvent.input(screen.getByLabelText("Client ID"), { target: { value: "pocket-client" } });
    await fireEvent.input(screen.getByLabelText("Client Secret"), { target: { value: "super-secret" } });
    await fireEvent.input(screen.getByLabelText("Gate Label"), { target: { value: "gate" } });
    await fireEvent.click(screen.getByRole("button", { name: "Apply" }));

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

  it("shows callback URLs with copy buttons, live gate status, and recent errors", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    const configured = makeSettings({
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
    });
    render(SigninPageHarness, {
      props: {
        client: setupClient(configured, {
          state: "down",
          recent_errors: ["oidc discovery failed: connection refused"],
        }),
      },
    });

    expect(screen.getByText("Down")).toBeTruthy();
    expect(screen.getByText("https://signin.home.example.com/oauth2/callback")).toBeTruthy();
    expect(screen.getByText("https://signin.extra.example.net/oauth2/callback")).toBeTruthy();
    expect(screen.getByText("oidc discovery failed: connection refused")).toBeTruthy();

    const copyBtns = screen.getAllByRole("button", { name: "Copy" });
    await fireEvent.click(copyBtns[0]!);
    expect(writeText).toHaveBeenCalledWith("https://signin.home.example.com/oauth2/callback");
  });

  it("is read-only on NixOS-managed hosts", () => {
    const nix = makeSettings({}, "nixos");
    render(SigninPageHarness, {
      props: { client: setupClient(nix, { state: "off", recent_errors: [] }) },
    });
    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull();
  });
});
