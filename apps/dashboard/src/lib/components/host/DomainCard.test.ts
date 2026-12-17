import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import type { HostSettings } from "#lib/host.ts";
import DomainCard from "./DomainCard.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSettings(domain: HostSettings["domain"], managed: HostSettings["managed"] = "image"): HostSettings {
  return {
    managed,
    host: { hostname: "homelab", timezone: "UTC", ssh_keys: [] },
    domain,
    network: { lan: ["192.168.1.0/24"], ipv4: { mode: "dhcp", dns: [] } },
    firewall: { openings: [] },
    wireguard: { enabled: false, listen_port: 51820, address: "", endpoint: "", peers: [] },
    tunnel: { enabled: false, credentials_set: false, dns_managed: false },
    tailscale: { enabled: false, advertise_routes: [], exit_node: false, accept_dns: true, ssh: false },
    ddns: { enabled: false, name: "" },
    smtp: { enabled: false, host: "", port: 587, tls: "starttls", username: "", password_set: false },
    signin: { enabled: false, provider_route_id: 0, client_secret_set: false, gate_label: "", callback_urls: [] },
    time: { clock: "24h", ntp: [] },
    console: { keyboard: "us" },
    wired: [],
    time_sync: { synced: true },
    applied: { errors: [] },
  };
}

describe("DomainCard", () => {
  it("lists domains with primary/secondary roles and adds a new domain", async () => {
    const initial = makeSettings({
      dashboard_label: "homelab",
      domains: [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true, acme_email: "ops@example.com" },
        { name: "local.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: initial,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(DomainCard, { props: { settings: initial, readOnly: false, onSaved } });

    expect(screen.getByText("home.example.com")).toBeTruthy();
    expect(screen.getByText("local.example.net")).toBeTruthy();
    expect(screen.getByText("Primary")).toBeTruthy();
    expect(screen.getByText("Secondary")).toBeTruthy();
    expect(screen.getAllByText("Set").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Local").length).toBeGreaterThan(0);
    expect(screen.getByText("https://homelab.home.example.com")).toBeTruthy();
    expect(screen.getByText(".home.example.com")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Add Domain" }));
    const domainInput = screen.getByLabelText("Domain");
    await fireEvent.input(domainInput, { target: { value: "home.example.com" } });
    expect(screen.getByText("That domain is already listed.")).toBeTruthy();

    await fireEvent.input(domainInput, { target: { value: "pub.example.org" } });
    const providerSelect = screen.getByLabelText("DNS Provider");
    await fireEvent.change(providerSelect, { target: { value: "cloudflare" } });
    expect(screen.getByText("Enter the Cloudflare credentials.")).toBeTruthy();

    await fireEvent.input(screen.getByLabelText("API Token"), { target: { value: "tok-new" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add" }));

    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/domain", {
        body: {
          dashboard_label: "homelab",
          domains: [
            { name: "home.example.com", acme_email: "ops@example.com", dns_provider: "cloudflare" },
            { name: "local.example.net" },
            { name: "pub.example.org", dns_provider: "cloudflare", dns_credentials: { api_token: "tok-new" } },
          ],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("promotes a secondary domain to primary without resending credentials", async () => {
    const initial = makeSettings({
      dashboard_label: "lab",
      domains: [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true },
        { name: "pub.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: initial,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(DomainCard, { props: { settings: initial, readOnly: false, onSaved } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for pub.example.net" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Make Primary" }));

    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/domain", {
        body: {
          dashboard_label: "lab",
          domains: [
            { name: "pub.example.net" },
            { name: "home.example.com", dns_provider: "cloudflare" },
          ],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("removes a primary domain after confirmation and warns where the dashboard moves", async () => {
    const initial = makeSettings({
      dashboard_label: "lab",
      domains: [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true },
        { name: "pub.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: initial,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(DomainCard, { props: { settings: initial, readOnly: false, onSaved } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for home.example.com" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Domain" }));
    expect(await screen.findByText(/The dashboard moves to lab\.pub\.example\.net\./)).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/domain", {
        body: {
          dashboard_label: "lab",
          domains: [{ name: "pub.example.net" }],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("updates the dashboard name while preserving all domains", async () => {
    const initial = makeSettings({
      dashboard_label: "homelab",
      domains: [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true },
        { name: "pub.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: initial,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(DomainCard, { props: { settings: initial, readOnly: false, onSaved } });

    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    await fireEvent.input(screen.getByLabelText("Dashboard Name"), { target: { value: "panel" } });
    expect(screen.getByText("https://panel.home.example.com")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/domain", {
        body: {
          dashboard_label: "panel",
          domains: [
            { name: "home.example.com", dns_provider: "cloudflare" },
            { name: "pub.example.net" },
          ],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("renders sentence-case credentials pills for set, missing, and local domains", () => {
    const initial = makeSettings({
      dashboard_label: "homelab",
      domains: [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true },
        { name: "missing.example.org", dns_provider: "porkbun", dns_credentials_set: false },
        { name: "local.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    });
    render(DomainCard, { props: { settings: initial, readOnly: false, onSaved: vi.fn() } });

    expect(screen.getAllByText("Set").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Missing").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Local").length).toBeGreaterThan(0);
  });

  it("hides mutation controls when NixOS-managed (readOnly)", () => {
    const nixSettings = makeSettings(
      {
        dashboard_label: "homelab",
        domains: [{ name: "home.example.com", dns_provider: "", dns_credentials_set: false }],
      },
      "nixos",
    );
    render(DomainCard, { props: { settings: nixSettings, readOnly: true, onSaved: vi.fn() } });

    expect(screen.getByText("home.example.com")).toBeTruthy();
    expect(screen.getByText("https://homelab.home.example.com")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add Domain" })).toBeNull();
    expect(screen.queryByRole("button", { name: /More actions for/ })).toBeNull();
    expect(screen.queryByLabelText("Dashboard Name")).toBeNull();
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
  });
});
