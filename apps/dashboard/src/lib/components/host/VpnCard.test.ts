import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import type { AddedDevice, HostSettings } from "#lib/host.ts";
import VpnCard from "./VpnCard.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSettings(overrides: {
  wireguard?: Partial<HostSettings["wireguard"]>;
  ddns?: Partial<HostSettings["ddns"]>;
  domain?: HostSettings["domain"];
  managed?: HostSettings["managed"];
} = {}): HostSettings {
  return {
    managed: overrides.managed ?? "image",
    host: { hostname: "homelab", timezone: "UTC", ssh_keys: [] },
    domain: overrides.domain ?? { dashboard_label: "", domains: [] },
    network: { lan: ["192.168.1.0/24"], ipv4: { mode: "dhcp", dns: [] } },
    firewall: { openings: [] },
    wireguard: {
      enabled: false,
      listen_port: 51820,
      address: "",
      endpoint: "",
      peers: [],
      ...overrides.wireguard,
    },
    tunnel: { enabled: false, credentials_set: false, dns_managed: false },
    tailscale: { enabled: false, advertise_routes: [], exit_node: false, accept_dns: true, ssh: false, login_server: "" },
    ddns: {
      enabled: false,
      name: "",
      ...overrides.ddns,
    },
    smtp: { enabled: false, host: "", port: 587, tls: "starttls", username: "", password_set: false },
    signin: { enabled: false, provider_route_id: 0, client_secret_set: false, gate_label: "", callback_urls: [] },
    time: { clock: "24h", ntp: [] },
    console: { keyboard: "us" },
    wired: [{ name: "enp3s0", mac: "02:00:5e:00:53:10", addresses: ["192.168.1.10"], subnets: ["192.168.1.0/24"] }],
    time_sync: { synced: true },
    applied: { errors: [] },
  };
}

describe("VpnCard", () => {
  it("shows only the master Enable row and quiet hint when WireGuard is off and unconfigured", () => {
    render(VpnCard, {
      props: {
        settings: makeSettings(),
        readOnly: false,
        onSaved: vi.fn(),
      },
    });

    expect(screen.getByText("Off")).toBeTruthy();
    const toggle = screen.getByRole("switch", { name: "Enable WireGuard VPN" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(screen.getByText("Turn on WireGuard to set up the VPN subnet, endpoint, and devices.")).toBeTruthy();
    expect(screen.queryByLabelText("VPN Subnet")).toBeNull();
    expect(screen.queryByLabelText("Public Endpoint")).toBeNull();
    expect(screen.queryByRole("switch", { name: "Dynamic DNS" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add Device" })).toBeNull();
  });

  it("enables WireGuard, detects public IP, validates subnet, and applies settings", async () => {
    const initial = makeSettings();
    const savedSettings = makeSettings({
      wireguard: {
        enabled: true,
        address: "10.10.0.1/24",
        listen_port: 51820,
        endpoint: "203.0.113.5:51820",
        public_key: "host-pub-key-123",
        peers: [],
      },
    });

    const get = vi.spyOn(api, "GET").mockResolvedValue({
      data: { ip: "203.0.113.5" },
      response: new Response(null, { status: 200 }),
    } as never);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: savedSettings,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(VpnCard, { props: { settings: initial, readOnly: false, onSaved } });

    await fireEvent.click(screen.getByRole("switch", { name: "Enable WireGuard VPN" }));
    expect(screen.getByText("Give the host's VPN address, such as 10.10.0.1/24.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Forward UDP 51820 to 192.168.1.10")).toBeTruthy();

    await fireEvent.input(screen.getByLabelText("VPN Subnet"), { target: { value: "10.10.0.1/24" } });
    await fireEvent.click(screen.getByRole("button", { name: "Detect IP" }));

    await vi.waitFor(() => expect(get).toHaveBeenCalledWith("/host-settings/wireguard/public-address"));
    expect((screen.getByLabelText("Public Endpoint") as HTMLInputElement).value).toBe("203.0.113.5:51820");

    await fireEvent.click(screen.getByRole("button", { name: "Apply" }));
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/wireguard", {
        body: {
          enabled: true,
          listen_port: 51820,
          address: "10.10.0.1/24",
          endpoint: "203.0.113.5:51820",
          peers: [],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledWith(savedSettings);
  });

  it("adds a device by public key via modal and persists it on Apply", async () => {
    const initial = makeSettings({
      wireguard: {
        enabled: true,
        address: "10.10.0.1/24",
        listen_port: 51820,
        endpoint: "vpn.example.com:51820",
        public_key: "host-pub-key-123",
        peers: [],
      },
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: initial,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(VpnCard, { props: { settings: initial, readOnly: false, onSaved } });

    expect(screen.getByText("No devices configured.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Add by Public Key" }));

    const submitAdd = await screen.findByRole("button", { name: "Add" }) as HTMLButtonElement;
    expect(submitAdd.disabled).toBe(true);

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "laptop" } });
    await fireEvent.input(screen.getByLabelText("Public Key"), { target: { value: "laptop-pub-key-xyz" } });
    await fireEvent.input(screen.getByLabelText("Address"), { target: { value: "10.10.0.2/32" } });
    expect(submitAdd.disabled).toBe(false);

    await fireEvent.click(submitAdd);
    await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.getByText("laptop")).toBeTruthy();
    expect(screen.getByText("10.10.0.2/32")).toBeTruthy();
    expect(screen.getByText("laptop-pub-key-xyz")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Apply" }));
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/wireguard", {
        body: {
          enabled: true,
          listen_port: 51820,
          address: "10.10.0.1/24",
          endpoint: "vpn.example.com:51820",
          peers: [{ name: "laptop", public_key: "laptop-pub-key-xyz", address: "10.10.0.2/32" }],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("views a peer config and removes a peer via the row menu", async () => {
    const initial = makeSettings({
      wireguard: {
        enabled: true,
        address: "10.10.0.1/24",
        listen_port: 51820,
        endpoint: "vpn.example.com:51820",
        public_key: "host-pub-key-123",
        peers: [{ name: "phone", public_key: "phone-pub-key-1", address: "10.10.0.2/32" }],
      },
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: makeSettings({
        wireguard: {
          enabled: true,
          address: "10.10.0.1/24",
          listen_port: 51820,
          endpoint: "vpn.example.com:51820",
          public_key: "host-pub-key-123",
          peers: [],
        },
      }),
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(VpnCard, { props: { settings: initial, readOnly: false, onSaved } });

    await fireEvent.click(screen.getByRole("button", { name: "View Config" }));
    expect(await screen.findByText("Config for phone")).toBeTruthy();
    expect(screen.getByText(/PublicKey = host-pub-key-123/)).toBeTruthy();
    expect(screen.getByText(/Address = 10\.10\.0\.2\/32/)).toBeTruthy();
    expect(screen.getByText(/Endpoint = vpn\.example\.com:51820/)).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "More actions for phone" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Device" }));
    expect(screen.getByText("No devices configured.")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Apply" }));
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/host-settings/wireguard", {
        body: {
          enabled: true,
          listen_port: 51820,
          address: "10.10.0.1/24",
          endpoint: "vpn.example.com:51820",
          peers: [],
        },
      }),
    );
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("creates a device via Add Device and displays QR config before saving on close", async () => {
    const initial = makeSettings({
      wireguard: {
        enabled: true,
        address: "10.10.0.1/24",
        listen_port: 51820,
        endpoint: "vpn.example.com:51820",
        public_key: "host-pub-key-123",
        peers: [],
      },
    });
    const updatedSettings = makeSettings({
      wireguard: {
        enabled: true,
        address: "10.10.0.1/24",
        listen_port: 51820,
        endpoint: "vpn.example.com:51820",
        public_key: "host-pub-key-123",
        peers: [{ name: "tablet", public_key: "tablet-pub-key", address: "10.10.0.2/32" }],
      },
    });
    const addedPayload: AddedDevice = {
      config: "[Interface]\nPrivateKey = secret\nAddress = 10.10.0.2/32\n",
      settings: updatedSettings,
    };

    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: addedPayload,
      response: new Response(null, { status: 200 }),
    } as never);
    const onSaved = vi.fn();

    render(VpnCard, { props: { settings: initial, readOnly: false, onSaved } });

    await fireEvent.click(screen.getByRole("button", { name: "Add Device" }));
    await fireEvent.input(await screen.findByLabelText("Name"), { target: { value: "tablet" } });
    const dialogAddBtn = screen.getAllByRole("button", { name: "Add Device" }).at(-1)!;
    await fireEvent.click(dialogAddBtn);

    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/host-settings/wireguard/peers", { body: { name: "tablet" } }),
    );
    expect(await screen.findByText("Config for tablet")).toBeTruthy();
    expect(screen.getByRole("img", { name: "QR code of the config" })).toBeTruthy();
    expect(screen.getByText(/PrivateKey = secret/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "Download Config" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy Config" })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onSaved).toHaveBeenCalledWith(updatedSettings);
  });

  it("shows Dynamic DNS requirement hint when unconfigured and status when active", () => {
    render(VpnCard, {
      props: {
        settings: makeSettings({
          wireguard: {
            enabled: true,
            address: "10.10.0.1/24",
            listen_port: 51820,
            endpoint: "",
            public_key: "host-pub-key-123",
            peers: [],
          },
        }),
        readOnly: false,
        onSaved: vi.fn(),
      },
    });

    const ddnsSwitch = screen.getByRole("switch", { name: "Dynamic DNS" }) as HTMLButtonElement;
    expect(ddnsSwitch.disabled).toBe(true);
    expect(screen.getByRole("link", { name: "Domains" }).getAttribute("href")).toBe("/settings/domain");

    cleanup();

    render(VpnCard, {
      props: {
        settings: makeSettings({
          domain: {
            dashboard_label: "homelab",
            domains: [{ name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true }],
          },
          ddns: {
            enabled: true,
            name: "vpn",
            status: {
              record: "vpn.home.example.com",
              ips: ["203.0.113.5"],
              at: new Date().toISOString(),
            },
          },
          wireguard: {
            enabled: true,
            address: "10.10.0.1/24",
            listen_port: 51820,
            endpoint: "",
            public_key: "host-pub-key-123",
            peers: [],
          },
        }),
        readOnly: false,
        onSaved: vi.fn(),
      },
    });

    expect(screen.getByText(".home.example.com")).toBeTruthy();
    expect(screen.getByText("vpn.home.example.com → 203.0.113.5")).toBeTruthy();
  });

  it("uses the saved Dynamic DNS name for View Config and accepts a typed endpoint when turned off", async () => {
    const initial = makeSettings({
      domain: {
        dashboard_label: "homelab",
        domains: [{ name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true }],
      },
      ddns: { enabled: true, name: "remote" },
      wireguard: {
        enabled: true,
        address: "10.10.0.1/24",
        listen_port: 51821,
        endpoint: "old-vpn.example.net:51820",
        public_key: "host-pub-key-123",
        peers: [{ name: "phone", public_key: "phone-pub-key-1", address: "10.10.0.2/32" }],
      },
    });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: initial,
      response: new Response(null, { status: 200 }),
    } as never);
    render(VpnCard, { props: { settings: initial, readOnly: false, onSaved: vi.fn() } });

    expect(screen.queryByRole("textbox", { name: "Public Endpoint" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Detect IP" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "View Config" }));
    expect(await screen.findByText(/Endpoint = remote\.home\.example\.com:51821/)).toBeTruthy();
    expect(screen.queryByText(/old-vpn\.example\.net/)).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));

    await fireEvent.click(screen.getByRole("switch", { name: "Dynamic DNS" }));
    const input = screen.getByRole<HTMLInputElement>("textbox", { name: "Public Endpoint" });
    expect(input.value).toBe("old-vpn.example.net:51820");
    const endpoint = "new-vpn.example.net:51821";
    await fireEvent.input(input, { target: { value: endpoint } });
    expect(input.validity.valid).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Apply" }));
    await vi.waitFor(() => {
      expect(put).toHaveBeenCalledWith("/host-settings/wireguard", {
        body: expect.objectContaining({ endpoint }),
      });
      expect(put).toHaveBeenCalledWith("/host-settings/ddns", { body: { enabled: false, name: "remote" } });
    });
  });

  it("hides edit actions when NixOS-managed (readOnly) while keeping View Config", () => {
    render(VpnCard, {
      props: {
        settings: makeSettings({
          managed: "nixos",
          wireguard: {
            enabled: true,
            address: "10.10.0.1/24",
            listen_port: 51820,
            endpoint: "vpn.example.com:51820",
            public_key: "host-pub-key-123",
            peers: [{ name: "phone", public_key: "phone-pub-key-1", address: "10.10.0.2/32" }],
          },
        }),
        readOnly: true,
        onSaved: vi.fn(),
      },
    });

    expect(screen.getByText("On")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Detect IP" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add Device" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add by Public Key" })).toBeNull();
    expect(screen.queryByRole("button", { name: /More actions for/ })).toBeNull();
    expect(screen.getByRole("button", { name: "View Config" })).toBeTruthy();
  });
});
