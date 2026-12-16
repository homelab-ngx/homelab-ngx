import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { goto } from "$app/navigation";
import { api, type Schema, type ServiceInfo, type Stack, type StackUpdate } from "#lib/api/client.ts";
import { keys } from "#lib/api/queries.ts";
import type { StackCalls, StackEnabledCheck } from "#lib/check-session.svelte.ts";
import Harness from "./StackDetailHarness.test.svelte";

const nav = vi.hoisted(() => ({
  url: new URL("http://localhost/stacks/photos"),
  params: { name: "photos" },
}));

vi.mock("$app/state", async () => {
  const { SvelteURL } = await import("svelte/reactivity");
  nav.url = new SvelteURL("http://localhost/stacks/photos");
  return {
    page: {
      get url() {
        return nav.url;
      },
      get params() {
        return nav.params;
      },
    },
  };
});

vi.mock("$app/navigation", () => ({
  goto: vi.fn(async (to: string) => {
    nav.url.href = new URL(to, nav.url).href;
  }),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.mocked(goto).mockClear();
  nav.params.name = "photos";
  nav.url.href = "http://localhost/stacks/photos";
});

const baseStack = (overrides: Partial<Stack> = {}): Stack =>
  ({
    name: "photos",
    label: "Photos",
    address: "10.99.0.10",
    source: "github:homelab-ngx/stack-immich",
    source_parts: {
      name: "homelab-ngx/stack-immich",
      owner: "homelab-ngx",
      web_url: "https://github.com/homelab-ngx/stack-immich",
      branch: "main",
      local: false,
    },
    source_dirty: false,
    created_at: "2026-11-26T00:00:00Z",
    started_at: new Date(Date.now() - 3 * 3600_000 - 15 * 60_000).toISOString(),
    fetched: {
      at: "2026-12-10T00:00:00Z",
      rev: "abcdef1234567890abcdef1234567890abcdef12",
      url: "github:homelab-ngx/stack-immich",
      manifest: {
        name: "photos",
        version: "1.0",
        nixpkgs: "nixos-26.05",
        health: { units: ["immich.service"] },
        services: [{ unit: "immich.service", icon: "immich" }],
      },
    },
    approved: {
      at: "2026-12-10T00:00:00Z",
      rev: "abcdef1234567890abcdef1234567890abcdef12",
      url: "github:homelab-ngx/stack-immich",
      manifest: {
        name: "photos",
        version: "1.0",
        nixpkgs: "nixos-26.05",
        health: { units: ["immich.service"] },
        services: [{ unit: "immich.service", icon: "immich" }],
      },
      grants: [{ kind: "route", key: "route:photos", subject: "photos.home.example", fields: [] }],
    },
    commits: [],
    generation: 14,
    generations: [
      {
        id: 14,
        rev: "abcdef1234567890abcdef1234567890abcdef12",
        nixpkgs_rev: "11111112222222",
        built_at: "2026-12-10T10:00:00Z",
        failed: false,
      },
    ],
    new_grants: [],
    declined_grants: [],
    restart_needed: false,
    idle_grants: [],
    running: true,
    want_running: true,
    autostart: true,
    frozen: false,
    update_state: "up_to_date",
    update_reasons: [],
    folders: [{ path: "/pool/uploads", mount: "/uploads", readonly: false }],
    disabled_services: [],
    grant_changes: [],
    new_services: [],
    app_updates: [],
    app_versions: [{ name: "Immich", unit: "immich.service", version: "2.1.0" }],
    quiet_updates: "default",
    added_egress: [],
    links: [],
    health: { state: "running", active: 2, total: 2, failed: [] },
    network: { address: "10.99.0.10", gateway: "10.99.0.1", nodes: [], other_stacks: 0, reachable_from: [] },
    variables: [
      {
        name: "LIBRARY",
        kind: "path",
        declared: true,
        required: true,
        secret: false,
        in_env: true,
        set: true,
        source: "stored",
        value: "/pool/photos",
        mount: "/data/library",
        description: "",
      },
    ],
    variables_ready: true,
    usage: { cpu_percent: 4.2, memory_bytes: 2_400_000_000 },
    app_data: { state: "ready", path: "/cache/photos", on_system: false, array: "Cache" },
    ...overrides,
  }) as unknown as Stack;

const baseServices: ServiceInfo[] = [
  {
    name: "photos-immich",
    stack: "photos",
    active_state: "active",
    sub_state: "running",
    type: "Native",
    description: "Immich",
    unit_name: "photos-immich.service",
    started_at: null,
    usage: { cpu_percent: 3.1, memory_bytes: 1_800_000_000 },
    disk_bytes: 500_000_000,
  } as ServiceInfo,
  {
    name: "photos-postgres",
    stack: "photos",
    active_state: "active",
    sub_state: "running",
    type: "Native",
    description: "Postgres",
    unit_name: "photos-postgres.service",
    started_at: null,
    usage: { cpu_percent: 1.1, memory_bytes: 600_000_000 },
    disk_bytes: 100_000_000,
  } as ServiceInfo,
];

const baseRoutes: Schema<"HostRoute">[] = [
  {
    id: 1,
    stack: "photos",
    label: "photos",
    domain: "home.example",
    host: "photos.home.example",
    port: 2283,
    max_body: "50G",
    suggestion: "suggested",
    publish: false,
    require_signin: false,
    changed: false,
  } as unknown as Schema<"HostRoute">,
];

const checkResp: StackEnabledCheck = {
  disabled: [],
  declined: [],
  switched: [],
  services: [
    { unit: "immich.service", icon: "immich", on: true, locked: false },
    { unit: "postgres.service", on: true, locked: false },
  ],
  grants: [],
  variables_ready: true,
  missing_variables: [],
  restart_needed: false,
};

function fakeCalls(): StackCalls {
  return {
    add: vi.fn<StackCalls["add"]>(),
    check: vi.fn<StackCalls["check"]>(async () => checkResp),
    approve: vi.fn<StackCalls["approve"]>(),
    start: vi.fn<StackCalls["start"]>(),
    update: vi.fn<StackCalls["update"]>(),
    setEnabled: vi.fn<StackCalls["setEnabled"]>(),
    remove: vi.fn<StackCalls["remove"]>(),
  };
}

function setup(
  stack: Stack,
  opts: { services?: ServiceInfo[]; routes?: Schema<"HostRoute">[]; updates?: StackUpdate[]; showOverview?: boolean } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  const svcs = opts.services ?? baseServices;
  const routes = opts.routes ?? baseRoutes;
  const updates = opts.updates ?? [];
  client.setQueryData(keys.stack(stack.name), stack);
  client.setQueryData(keys.services, svcs);
  client.setQueryData(keys.routes, routes);
  client.setQueryData(keys.updates(stack.name), updates);
  client.setQueryData(keys.assistant, { provider: "none" });

  vi.spyOn(api, "GET").mockImplementation((async (path: string) => {
    const ok = (data: unknown) => ({ data, response: new Response(null, { status: 200 }) });
    if (path === "/stacks/{name}") return ok(stack);
    if (path === "/services") return ok(svcs);
    if (path === "/routes") return ok(routes);
    if (path === "/stack-updates") return ok(updates);
    if (path === "/settings/assistant") return ok({ provider: "none" });
    return ok({});
  }) as never);

  const result = render(Harness, {
    props: { client, calls: fakeCalls(), showOverview: opts.showOverview ?? true },
  });
  return { client, ...result };
}

describe("Stack detail (Version A)", () => {
  it("renders breadcrumb, header controls, underlined tabs, 4-cell metrics strip, services card, and details & runtime", () => {
    setup(baseStack());

    // Breadcrumb & header identity
    const stacksLink = screen.getByRole("link", { name: "Stacks" });
    expect(stacksLink.getAttribute("href")).toBe("/stacks");
    const header = document.querySelector("header")!;
    expect(within(header).getByRole("heading", { level: 1, name: "Photos" })).toBeTruthy();
    expect(within(header).getByText("Running")).toBeTruthy();
    const routeLink = screen.getByRole("link", { name: /photos\.home\.example/ });
    expect(routeLink.getAttribute("href")).toBe("https://photos.home.example");
    expect(screen.getByText(/Runs Immich 2\.1\.0/)).toBeTruthy();

    // Header lifecycle buttons for running stack
    expect(screen.getByRole("button", { name: "Restart" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Shell" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "More actions for Photos" })).toBeTruthy();

    // Full-width tabs
    const navEl = screen.getByRole("navigation", { name: "Stack" });
    const tabLinks = within(navEl).getAllByRole("link");
    expect(tabLinks.map((a) => a.textContent?.trim())).toEqual(["Overview", "Logs", "Settings", "Network & Grants", "Source Code"]);
    expect(within(navEl).getByRole("link", { name: "Overview" }).getAttribute("aria-current")).toBe("page");

    // 4-cell metrics strip
    const metrics = screen.getByLabelText("Runtime metrics");
    expect(within(metrics).getByText("CPU")).toBeTruthy();
    expect(within(metrics).getByText("4%")).toBeTruthy();
    expect(within(metrics).getByText("Memory")).toBeTruthy();
    expect(within(metrics).getByText("2.4 GB")).toBeTruthy();
    expect(within(metrics).getByText("Uptime")).toBeTruthy();
    expect(within(metrics).getByText("3 h 15 min")).toBeTruthy();
    expect(within(metrics).getByText("Address")).toBeTruthy();
    expect(within(metrics).getByText("10.99.0.10")).toBeTruthy();

    // Services card with View Logs link
    const servicesHeading = screen.getByRole("heading", { level: 2, name: "Services" });
    const servicesSection = servicesHeading.closest("section")!;
    expect(within(servicesSection).getByText("2 of 2 active")).toBeTruthy();
    expect(within(servicesSection).getByRole("link", { name: "View Logs" }).getAttribute("href")).toBe("/stacks/photos/logs");

    // Details & Runtime 2-column card
    const detailsHeading = screen.getByRole("heading", { level: 2, name: "Details & Runtime" });
    const detailsSection = detailsHeading.closest("section")!;
    expect(within(detailsSection).getByRole("button", { name: "View Versions" })).toBeTruthy();
    expect(within(detailsSection).getByRole("link", { name: "homelab-ngx/stack-immich" })).toBeTruthy();
    expect(within(detailsSection).getByText("abcdef1")).toBeTruthy();
    expect(within(detailsSection).getByText("main")).toBeTruthy();
    expect(within(detailsSection).getByText("/cache/photos")).toBeTruthy();
    expect(within(detailsSection).getByText("Immich 2.1.0")).toBeTruthy();
    expect(within(detailsSection).getByRole("switch", { name: "Autostart" })).toBeTruthy();
    expect(within(detailsSection).getByRole("combobox", { name: "Quiet Updates" })).toBeTruthy();
  });

  it("shows the update band on Overview without duplicating UpdateChip in the header, and shows UpdateChip on other tabs", () => {
    const updatable = baseStack({
      update_state: "commits_available",
      update_reasons: ["definition", "app"],
      approved: {
        at: "2026-12-11T00:00:00Z",
        rev: "999999988888887777777",
        url: "github:homelab-ngx/stack-immich",
        manifest: { name: "photos", version: "1.0", health: { units: ["immich.service"] } },
      } as Stack["approved"],
      app_updates: [{ package: "Immich", from: "2.1.0", to: "2.2.0" }],
      commits: [{ rev: "999999988888887777777", subject: "immich: bump to 2.2.0", at: "2026-12-11T00:00:00Z" }],
    });

    setup(updatable, { showOverview: true });
    expect(screen.getByRole("heading", { level: 2, name: "Definition and App Update" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Update" })).toBeTruthy();
    expect(screen.getByText("What Changed")).toBeTruthy();
    // Header UpdateChip should not duplicate the Overview update band.
    const header = document.querySelector("header")!;
    expect(within(header).queryByText("Definition and app")).toBeNull();

    cleanup();
    nav.url.href = "http://localhost/stacks/photos/logs";
    setup(updatable, { showOverview: false });
    const logsHeader = document.querySelector("header")!;
    expect(within(logsHeader).getByText("Definition and app")).toBeTruthy();
  });

  it("adapts header controls and metrics strip for frozen and stopped stacks", () => {
    setup(baseStack({ frozen: true }));
    expect(screen.getByRole("button", { name: "Thaw" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Shell" })).toBeNull();
    expect(screen.getByRole("link", { name: /photos\.home\.example/ }).className).toContain("opacity-60");
    expect(within(screen.getByLabelText("Runtime metrics")).getAllByText("Frozen").length).toBeGreaterThan(0);

    cleanup();
    setup(baseStack({ running: false, frozen: false, health: { state: "stopped", active: 0, total: 2, failed: [] } }));
    expect(screen.getByRole("button", { name: "Start" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Shell" })).toBeNull();
    expect(within(screen.getByLabelText("Runtime metrics")).getAllByText("Stopped").length).toBeGreaterThan(0);
  });

  it("opens Freeze, Rename Stack, Remove Stack from header menu and Versions from ?versions=1", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: baseStack({ frozen: true }), response: new Response(null, { status: 200 }) } as never);
    nav.url.href = "http://localhost/stacks/photos?versions=1";

    setup(baseStack());
    expect(await screen.findByText('Versions of Photos')).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));

    // Open header overflow menu
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for Photos" }), { key: "Enter" });
    const menuItems = await screen.findAllByRole("menuitem");
    expect(menuItems.map((m) => m.textContent?.trim())).toEqual(["Freeze", "Rename Stack", "Remove Stack"]);

    await fireEvent.click(menuItems[0]!);
    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/stacks/{name}/freeze", { params: { path: { name: "photos" } } }));

    // Open Remove Stack modal and verify retained paths + stop warning
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for Photos" }), { key: "Enter" });
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Stack" }));
    expect(await screen.findByText('Remove Stack "Photos"')).toBeTruthy();
    expect(screen.getByText("/pool/photos")).toBeTruthy();
    expect(screen.getByText("/pool/uploads")).toBeTruthy();
    expect(screen.getByText("Stop the stack before removing it.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Remove" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("sends PATCH /stacks/{name} when toggling Autostart and changing Quiet Updates", async () => {
    const patch = vi.spyOn(api, "PATCH").mockResolvedValue({
      data: baseStack({ autostart: false, quiet_updates: "on" }),
      response: new Response(null, { status: 200 }),
    } as never);

    setup(baseStack());

    await fireEvent.click(screen.getByRole("switch", { name: "Autostart" }));
    await vi.waitFor(() =>
      expect(patch).toHaveBeenCalledWith("/stacks/{name}", {
        params: { path: { name: "photos" } },
        body: { autostart: false },
      }),
    );

    await fireEvent.change(screen.getByRole("combobox", { name: "Quiet Updates" }), { target: { value: "on" } });
    await vi.waitFor(() =>
      expect(patch).toHaveBeenCalledWith("/stacks/{name}", {
        params: { path: { name: "photos" } },
        body: { quiet_updates: "on" },
      }),
    );
  });
});
