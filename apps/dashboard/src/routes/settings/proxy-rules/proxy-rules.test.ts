import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Stack } from "#lib/api/client.ts";
import { keys } from "#lib/api/sync.ts";
import type { HostSettings, TunnelStatus } from "#lib/host.ts";
import type { HostRoute } from "#lib/routes.ts";
import ProxyRulesPageHarness from "./ProxyRulesPageHarness.test.svelte";

const pageState = vi.hoisted(() => ({ url: new URL("http://localhost/settings/proxy-rules") }));
vi.mock("$app/state", () => ({ page: pageState }));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  pageState.url = new URL("http://localhost/settings/proxy-rules");
});

const settings = (
  managed: "image" | "nixos" = "image",
  tunnel: HostSettings["tunnel"] = { enabled: false, credentials_set: false, dns_managed: false },
  signin: HostSettings["signin"] = { enabled: false, provider_route_id: 0, client_secret_set: false, gate_label: "", callback_urls: [] },
  domainsOverride?: HostSettings["domain"]["domains"],
): HostSettings =>
  ({
    managed,
    domain: {
      dashboard_label: "homelab",
      domains: domainsOverride ?? [
        { name: "home.example.com", dns_provider: "cloudflare", dns_credentials_set: true },
        { name: "extra.example.net", dns_provider: "", dns_credentials_set: false },
      ],
    },
    tunnel,
    signin,
  }) as unknown as HostSettings;

const stacks: Stack[] = [
  {
    name: "immich",
    label: "Photos",
    running: true,
    approved: {
      grants: [
        { key: "route:photos.home.example.com", kind: "route", subject: "photos.home.example.com", fields: [{ name: "port", value: "2283" }] },
      ],
    },
  },
  {
    name: "arr",
    label: "Media",
    running: false,
    approved: {
      grants: [
        { key: "route:sonarr.home.example.com", kind: "route", subject: "sonarr.home.example.com", fields: [{ name: "port", value: "8989" }] },
      ],
    },
  },
] as unknown as Stack[];

const routesData: HostRoute[] = [
  {
    id: 1,
    label: "photos",
    domain: "home.example.com",
    host: "photos.home.example.com",
    stack: "immich",
    port: 2283,
    max_body: "50GB",
    grant_key: "route:photos.home.example.com",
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
    label: "legacy",
    domain: "extra.example.net",
    host: "legacy.extra.example.net",
    stack: "arr",
    port: 8989,
    grant_key: "route:legacy.home.example.com",
    suggestion: "removed",
    serving: false,
    publish: false,
    public: false,
    require_signin: false,
    created_at: 1,
    updated_at: 1,
  },
];

function setupClient(
  managed: "image" | "nixos" = "image",
  initialRoutes = routesData,
  tunnel?: HostSettings["tunnel"],
  tunnelStatus?: TunnelStatus,
  signin?: HostSettings["signin"],
  domainsOverride?: HostSettings["domain"]["domains"],
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(keys.routes, initialRoutes);
  client.setQueryData(keys.stacks, stacks);
  client.setQueryData(keys.host.settings, settings(managed, tunnel, signin, domainsOverride));
  if (tunnelStatus) client.setQueryData(keys.host.tunnelStatus, tunnelStatus);
  return client;
}

describe("Proxy Rules page", () => {
  it("lists host routes, flags removed suggestions, and adds a new route", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        id: 3,
        label: "pics",
        domain: "extra.example.net",
        host: "pics.extra.example.net",
        stack: "immich",
        port: 2283,
        suggestion: "none",
        serving: true,
        publish: false,
        public: false,
        created_at: 2,
        updated_at: 2,
      },
      response: new Response(null, { status: 201 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: routesData, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image"), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient() } });

    expect(screen.getByRole("link", { name: "photos.home.example.com" }).getAttribute("href")).toBe("https://photos.home.example.com");
    expect(screen.getByRole("link", { name: "legacy.extra.example.net" })).toBeTruthy();
    expect(screen.getAllByText("No longer suggested").length).toBeGreaterThan(0);
    expect(screen.getByText("Serving")).toBeTruthy();
    expect(screen.getByText("Stopped")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Add Proxy Rule" }));
    const dialog = screen.getByRole("dialog");
    await fireEvent.input(within(dialog).getByLabelText("Label"), { target: { value: "pics" } });
    await fireEvent.change(within(dialog).getByLabelText("Domain"), { target: { value: "extra.example.net" } });
    expect(within(dialog).getByText("https://pics.extra.example.net")).toBeTruthy();
    await fireEvent.change(within(dialog).getByLabelText("Stack"), { target: { value: "immich" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Add Proxy Rule" }));

    await vi.waitFor(() => expect(post).toHaveBeenCalled());
    expect(post.mock.calls[0]![0]).toBe("/routes");
    expect((post.mock.calls[0]![1] as { body: unknown }).body).toEqual({
      label: "pics",
      domain: "extra.example.net",
      stack: "immich",
      port: 2283,
      publish: false,
      require_signin: false,
    });
  });

  it("edits a route to rename and move domain, and confirms removal with decline notice", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { ...routesData[0], label: "gallery", domain: "extra.example.net", host: "gallery.extra.example.net" },
      response: new Response(null, { status: 200 }),
    } as never);
    const del = vi.spyOn(api, "DELETE").mockResolvedValue({
      data: undefined,
      response: new Response(null, { status: 204 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: routesData, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image"), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient() } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for photos.home.example.com" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Edit Proxy Rule" }));
    const editDialog = screen.getByRole("dialog");
    expect(within(editDialog).queryByLabelText("Stack")).toBeNull();
    expect(within(editDialog).getByText("Photos")).toBeTruthy();
    expect(within(editDialog).getByLabelText("Port")).toBeTruthy();
    await fireEvent.input(within(editDialog).getByLabelText("Label"), { target: { value: "gallery" } });
    await fireEvent.change(within(editDialog).getByLabelText("Domain"), { target: { value: "extra.example.net" } });
    await fireEvent.click(within(editDialog).getByRole("button", { name: "Save Proxy Rule" }));

    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put.mock.calls[0]![0]).toBe("/routes/{id}");
    expect(put.mock.calls[0]![1]).toEqual({
      params: { path: { id: 1 } },
      body: { label: "gallery", domain: "extra.example.net", port: 2283, max_body: "50GB", publish: false, require_signin: false },
    });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for photos.home.example.com" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Proxy Rule" }));
    const rmDialog = screen.getByRole("dialog");
    expect(within(rmDialog).getByText(/declines the stack's suggested route grant/i)).toBeTruthy();
    await fireEvent.click(within(rmDialog).getByRole("button", { name: "Remove Proxy Rule" }));

    await vi.waitFor(() => expect(del).toHaveBeenCalled());
    expect(del.mock.calls[0]![0]).toBe("/routes/{id}");
    expect(del.mock.calls[0]![1]).toEqual({ params: { path: { id: 1 } } });
  });

  it("shows read-only state on NixOS-managed hosts", () => {
    render(ProxyRulesPageHarness, { props: { client: setupClient("nixos") } });
    expect(screen.getByText(/managed by NixOS/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add Proxy Rule" })).toBeNull();
  });

  it("shows a restart notice after renaming a suggested route of a running stack and restarts it", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { ...routesData[0], label: "pics", domain: "extra.example.net", host: "pics.extra.example.net" },
      response: new Response(null, { status: 200 }),
    } as never);
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { ...stacks[0], restart_needed: false },
      response: new Response(null, { status: 202 }),
    } as never);
    let currentStacks = stacks.map((s) => ({ ...s, restart_needed: false }));
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: routesData, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: currentStacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image"), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient() } });
    expect(screen.queryByText(/so its apps use the new address/i)).toBeNull();

    // Rename suggested route on running stack -> notice appears.
    await fireEvent.click(screen.getByRole("button", { name: "More actions for photos.home.example.com" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Edit Proxy Rule" }));
    const editDialog = screen.getByRole("dialog");
    await fireEvent.input(within(editDialog).getByLabelText("Label"), { target: { value: "pics" } });
    await fireEvent.change(within(editDialog).getByLabelText("Domain"), { target: { value: "extra.example.net" } });
    currentStacks = [{ ...stacks[0]!, restart_needed: true } as Stack, stacks[1]!];
    await fireEvent.click(within(editDialog).getByRole("button", { name: "Save Proxy Rule" }));

    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    const notice = await screen.findByRole("status");
    expect(notice.textContent).toContain("Restart Photos so its apps use the new address.");
    expect(within(notice).getByRole("link", { name: "Photos" }).getAttribute("href")).toBe("/stacks/immich");

    // Clicking Restart posts to /stacks/{name}/restart and clears notice once restart_needed is false.
    currentStacks = [{ ...stacks[0]!, restart_needed: false } as Stack, stacks[1]!];
    await fireEvent.click(within(notice).getByRole("button", { name: "Restart" }));
    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/stacks/{name}/restart", { params: { path: { name: "immich" } } }));
    await vi.waitFor(() => expect(screen.queryByText(/so its apps use the new address/i)).toBeNull());
  });

  it("does not show a restart notice for body-limit-only edits", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { ...routesData[0], max_body: "10GB" },
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: routesData, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image"), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient() } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for photos.home.example.com" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Edit Proxy Rule" }));
    const editDialog = screen.getByRole("dialog");
    await fireEvent.input(within(editDialog).getByLabelText("Body Limit"), { target: { value: "10GB" } });
    await fireEvent.click(within(editDialog).getByRole("button", { name: "Save Proxy Rule" }));
    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText(/so its apps use the new address/i)).toBeNull();
  });

  it("does not show a restart notice after removing a route of a stopped stack", async () => {
    const del = vi.spyOn(api, "DELETE").mockResolvedValue({
      data: undefined,
      response: new Response(null, { status: 204 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: routesData, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image"), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient() } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for legacy.extra.example.net" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Proxy Rule" }));
    await fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Remove Proxy Rule" }));
    await vi.waitFor(() => expect(del).toHaveBeenCalledTimes(1));
    expect(del.mock.calls[0]![1]).toEqual({ params: { path: { id: 2 } } });
    await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText(/so its apps use the new address/i)).toBeNull();
  });

  it("shows a restart notice after removing a suggested route of a running stack", async () => {
    const del = vi.spyOn(api, "DELETE").mockResolvedValue({
      data: undefined,
      response: new Response(null, { status: 204 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: routesData, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image"), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient() } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for photos.home.example.com" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Proxy Rule" }));
    await fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Remove Proxy Rule" }));
    await vi.waitFor(() => expect(del).toHaveBeenCalledTimes(1));
    expect(del.mock.calls[0]![1]).toEqual({ params: { path: { id: 1 } } });
    const notice = await screen.findByRole("status");
    expect(notice.textContent).toContain("Restart Photos so its apps use the new address.");
  });

  it("offers Publish switch only on domains in the tunnel zone, shows tunnel state, and supports Mark Public and Check Again", async () => {
    const tunnel: HostSettings["tunnel"] = {
      enabled: true,
      name: "homelab",
      zone: "example.net",
      credentials_set: true,
      dns_managed: true,
    };
    const publishedRoutes: HostRoute[] = [
      routesData[0]!, // home.example.com (outside zone example.net)
      { ...routesData[1]!, publish: true, public: false, tunnel_path: "^/api" }, // extra.example.net (inside zone example.net)
    ];
    const tunnelStatus: TunnelStatus = {
      state: "connected",
      connections: 4,
      want: 4,
      colos: ["ams"],
      recent_errors: [],
      routes: [
        {
          route_id: 2,
          hostname: "legacy.extra.example.net",
          path: "^/api",
          public: false,
          dns: "added",
          protection: "open",
        },
      ],
    };
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { ...publishedRoutes[1], public: true },
      response: new Response(null, { status: 200 }),
    } as never);
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: tunnelStatus,
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: publishedRoutes, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/host-settings/tunnel/status") return Promise.resolve({ data: tunnelStatus, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image", tunnel), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient("image", publishedRoutes, tunnel, tunnelStatus) } });

    // Route on home.example.com is outside zone -> no Publish switch.
    expect(screen.queryByRole("switch", { name: "Publish photos.home.example.com" })).toBeNull();
    // Route on extra.example.net is in zone -> has Publish switch and open warning; Mark Public lives in RowMenu.
    const sw = screen.getByRole("switch", { name: "Publish legacy.extra.example.net" });
    expect(sw.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText(/answers without Cloudflare Access/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Mark Public" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "More actions for legacy.extra.example.net" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Mark Public" }));
    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put.mock.calls[0]![1]).toEqual({
      params: { path: { id: 2 } },
      body: {
        label: "legacy",
        domain: "extra.example.net",
        port: 8989,
        publish: true,
        public: true,
        tunnel_path: "^/api",
        require_signin: false,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for legacy.extra.example.net" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Check Again" }));
    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/host-settings/tunnel/routes/{hostname}/check", {
      params: { path: { hostname: "legacy.extra.example.net" } },
    }));
  });

  it("shows Require sign-in switch with disabled reasons and toggles sign-in on eligible routes", async () => {
    const tunnel: HostSettings["tunnel"] = {
      enabled: true,
      name: "homelab",
      zone: "example.net",
      credentials_set: true,
      dns_managed: true,
    };
    const signin: HostSettings["signin"] = {
      enabled: true,
      provider_route_id: 3,
      provider_host: "auth.home.example.com",
      issuer_url: "https://auth.home.example.com",
      client_id: "cid",
      client_secret_set: true,
      gate_label: "signin",
      callback_urls: ["https://signin.home.example.com/oauth2/callback"],
    };
    const allRoutes: HostRoute[] = [
      routesData[0]!,
      { ...routesData[1]!, publish: true },
      {
        id: 3,
        label: "auth",
        domain: "home.example.com",
        host: "auth.home.example.com",
        stack: "immich",
        port: 2283,
        suggestion: "none",
        serving: true,
        publish: false,
        public: false,
        require_signin: false,
        created_at: 1,
        updated_at: 1,
      },
    ];
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { ...allRoutes[0], require_signin: true },
      response: new Response(null, { status: 200 }),
    } as never);
    vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/routes") return Promise.resolve({ data: allRoutes, response: new Response(null, { status: 200 }) }) as never;
      if (path === "/stacks") return Promise.resolve({ data: stacks, response: new Response(null, { status: 200 }) }) as never;
      return Promise.resolve({ data: settings("image", tunnel, signin), response: new Response(null, { status: 200 }) }) as never;
    });

    render(ProxyRulesPageHarness, { props: { client: setupClient("image", allRoutes, tunnel, undefined, signin) } });

    const pubSw = screen.getByRole("switch", { name: "Require sign-in for legacy.extra.example.net" });
    expect((pubSw as HTMLButtonElement).disabled).toBe(true);
    expect(pubSw.getAttribute("title")).toBe("Turn Publish off first.");

    const provSw = screen.getByRole("switch", { name: "Require sign-in for auth.home.example.com" });
    expect((provSw as HTMLButtonElement).disabled).toBe(true);
    expect(provSw.getAttribute("title")).toBe("This proxy rule is the sign-in provider.");

    const okSw = screen.getByRole("switch", { name: "Require sign-in for photos.home.example.com" });
    expect((okSw as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(okSw);
    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put.mock.calls[0]![1]).toEqual({
      params: { path: { id: 1 } },
      body: {
        label: "photos",
        domain: "home.example.com",
        port: 2283,
        max_body: "50GB",
        publish: false,
        require_signin: true,
      },
    });
  });

  it("hides the Sign-in column when no sign-in provider is configured and no route uses sign-in, and shows disabled switches when a route uses sign-in", () => {
    render(ProxyRulesPageHarness, { props: { client: setupClient("image", routesData) } });
    expect(screen.queryByRole("columnheader", { name: "Sign-in" })).toBeNull();
    expect(screen.queryByRole("switch", { name: /Require sign-in/ })).toBeNull();

    cleanup();

    const withSigninRoute: HostRoute[] = [{ ...routesData[0]!, require_signin: true }, routesData[1]!];
    render(ProxyRulesPageHarness, { props: { client: setupClient("image", withSigninRoute) } });
    expect(screen.getByRole("columnheader", { name: "Sign-in" })).toBeTruthy();
    const sw = screen.getByRole("switch", { name: "Require sign-in for legacy.extra.example.net" });
    expect((sw as HTMLButtonElement).disabled).toBe(true);
    expect(sw.getAttribute("title")).toBe("Set up a sign-in provider in Settings first.");
  });

  it("renders Open to Anyone as a Switch inside RouteForm", async () => {
    const tunnel: HostSettings["tunnel"] = {
      enabled: true,
      name: "homelab",
      zone: "example.net",
      credentials_set: true,
      dns_managed: true,
    };
    const publishedRoute: HostRoute = { ...routesData[1]!, publish: true, public: false };
    render(ProxyRulesPageHarness, { props: { client: setupClient("image", [publishedRoute], tunnel) } });

    await fireEvent.click(screen.getByRole("button", { name: "More actions for legacy.extra.example.net" }));
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Edit Proxy Rule" }));
    const dialog = screen.getByRole("dialog");
    await fireEvent.click(within(dialog).getByText("Advanced"));
    const sw = within(dialog).getByRole("switch", { name: "Open to Anyone" });
    expect(sw.getAttribute("aria-checked")).toBe("false");
  });

  it("splits manual and stack proxy rules into separate sections", () => {
    const manualRoute: HostRoute = {
      id: 3,
      label: "pics",
      domain: "extra.example.net",
      host: "pics.extra.example.net",
      stack: "immich",
      port: 2283,
      suggestion: "none",
      serving: true,
      publish: false,
      public: false,
      require_signin: false,
      created_at: 2,
      updated_at: 2,
    };

    render(ProxyRulesPageHarness, { props: { client: setupClient("image", [manualRoute, ...routesData]) } });

    const customSection = screen.getByRole("region", { name: "Custom Proxy Rules" });
    const stackSection = screen.getByRole("region", { name: "Stack Proxy Rules" });

    expect(screen.getByRole("button", { name: "Add Proxy Rule" })).toBeTruthy();
    expect(within(customSection).getByRole("link", { name: "pics.extra.example.net" })).toBeTruthy();
    expect(within(customSection).queryByRole("button", { name: "Add Proxy Rule" })).toBeNull();
    expect(within(customSection).queryByRole("link", { name: "photos.home.example.com" })).toBeNull();
    expect(within(customSection).queryByRole("link", { name: "legacy.extra.example.net" })).toBeNull();
    expect(within(customSection).queryByRole("columnheader", { name: "Source" })).toBeNull();

    expect(within(stackSection).getByRole("link", { name: "photos.home.example.com" })).toBeTruthy();
    expect(within(stackSection).getByRole("link", { name: "legacy.extra.example.net" })).toBeTruthy();
    expect(within(stackSection).queryByRole("link", { name: "pics.extra.example.net" })).toBeNull();
    expect(within(stackSection).queryByRole("button", { name: "Add Proxy Rule" })).toBeNull();
    expect(within(stackSection).getByRole("columnheader", { name: "Source" })).toBeTruthy();
    expect(within(stackSection).getAllByText("No longer suggested").length).toBeGreaterThan(0);
  });

  it("omits the Source column in Stack Proxy Rules when no stack rule is removed", () => {
    render(ProxyRulesPageHarness, { props: { client: setupClient("image", [routesData[0]!]) } });

    const customSection = screen.getByRole("region", { name: "Custom Proxy Rules" });
    const stackSection = screen.getByRole("region", { name: "Stack Proxy Rules" });

    expect(within(customSection).getByText("No custom proxy rules.")).toBeTruthy();
    expect(within(stackSection).getByRole("link", { name: "photos.home.example.com" })).toBeTruthy();
    expect(within(stackSection).queryByRole("columnheader", { name: "Source" })).toBeNull();
  });

  it("shows quiet empty strips on a fresh host, with a Domains & Web notice only when no domains exist", () => {
    render(ProxyRulesPageHarness, { props: { client: setupClient("image", []) } });

    const customSection = screen.getByRole("region", { name: "Custom Proxy Rules" });
    const stackSection = screen.getByRole("region", { name: "Stack Proxy Rules" });

    expect(within(customSection).getByText("No custom proxy rules.")).toBeTruthy();
    expect(within(stackSection).getByText("No stack proxy rules.")).toBeTruthy();
    const addBtn = screen.getByRole("button", { name: "Add Proxy Rule" }) as HTMLButtonElement;
    expect(addBtn.disabled).toBe(false);
    expect(screen.queryByRole("link", { name: "Domains & Web" })).toBeNull();

    cleanup();

    render(ProxyRulesPageHarness, {
      props: { client: setupClient("image", [], undefined, undefined, undefined, []) },
    });

    const disabledAddBtn = screen.getByRole("button", { name: "Add Proxy Rule" }) as HTMLButtonElement;
    expect(disabledAddBtn.disabled).toBe(true);
    expect(disabledAddBtn.getAttribute("title")).toBe("Add a domain in Domains & Web first.");
    const setupLink = screen.getByRole("link", { name: "Domains & Web" });
    expect(setupLink.getAttribute("href")).toBe("/settings/domain");
  });

  it("applies ?stack=<name> filter across both sections", () => {
    pageState.url = new URL("http://localhost/settings/proxy-rules?stack=immich");
    render(ProxyRulesPageHarness, { props: { client: setupClient("image", routesData) } });

    expect(screen.getByText(/1 proxy rule/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "Show All" }).getAttribute("href")).toBe("/settings/proxy-rules");

    const customSection = screen.getByRole("region", { name: "Custom Proxy Rules" });
    const stackSection = screen.getByRole("region", { name: "Stack Proxy Rules" });

    expect(within(customSection).getByText("No custom proxy rules target this stack.")).toBeTruthy();
    expect(within(stackSection).getByRole("link", { name: "photos.home.example.com" })).toBeTruthy();
    expect(within(stackSection).queryByRole("link", { name: "legacy.extra.example.net" })).toBeNull();
  });
});
