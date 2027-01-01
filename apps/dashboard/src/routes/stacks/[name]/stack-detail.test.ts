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
    reset_app_data: {
      folders: [
        { key: "/var/lib/photos", label: "Photos", path: "/cache/photos/root/var/lib/photos" },
        { key: "/var/backup/photos", label: "Backups", path: "/cache/photos/root/var/backup/photos" },
      ],
      backup_destination: "Offsite",
    },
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
  it("renders breadcrumb, header controls, text-only tabs, 4-cell metrics strip, services card, and read-only details", () => {
    setup(baseStack());

    // Breadcrumb & header identity
    const stacksLink = screen.getByRole("link", { name: "Stacks" });
    expect(stacksLink.getAttribute("href")).toBe("/stacks");
    expect(stacksLink.closest("p")?.textContent?.replace(/\s+/g, " ").trim()).toBe("Stacks /");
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

    // Full-width text-only tabs (no icons, no vertical divider)
    const navEl = screen.getByRole("navigation", { name: "Stack" });
    const tabLinks = within(navEl).getAllByRole("link");
    expect(tabLinks.map((a) => a.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "Overview",
      "Logs",
      "Settings",
      "Network & Grants 1",
      "Source Code",
    ]);
    expect(navEl.querySelectorAll("svg").length).toBe(0);
    expect(navEl.querySelector(".border-l")).toBeNull();
    expect(within(navEl).getByRole("link", { name: "Overview" }).getAttribute("aria-current")).toBe("page");

    // 4-cell metrics strip with scaled values and subtitles
    const metrics = screen.getByLabelText("Runtime metrics");
    expect(within(metrics).getByText("CPU")).toBeTruthy();
    const cpuValue = within(metrics).getByText("4%");
    expect(cpuValue.className).toContain("text-lg");
    expect(cpuValue.className).toContain("md:text-xl");
    expect(within(metrics).getByText("2 of 2 active")).toBeTruthy();
    expect(within(metrics).getByText("Memory")).toBeTruthy();
    const memValue = within(metrics).getByText("2.4 GB");
    expect(memValue.className).toContain("text-lg");
    expect(memValue.className).toContain("md:text-xl");
    expect(within(metrics).getByText("Uptime")).toBeTruthy();
    const uptimeValue = within(metrics).getByText("3 h 15 min");
    expect(uptimeValue.className).toContain("text-lg");
    expect(uptimeValue.className).toContain("md:text-xl");
    expect(within(metrics).getByText(/^Started /)).toBeTruthy();
    expect(within(metrics).getByText("Address")).toBeTruthy();
    const addrValue = within(metrics).getByText("10.99.0.10");
    expect(addrValue.className).toContain("text-lg");
    expect(addrValue.className).toContain("md:text-xl");

    // Services card with View Logs link
    const servicesHeading = screen.getByRole("heading", { level: 2, name: "Services" });
    const servicesSection = servicesHeading.closest("section")!;
    expect(within(servicesSection).getByText("2 of 2 active")).toBeTruthy();
    expect(within(servicesSection).getByRole("link", { name: "View Logs" }).getAttribute("href")).toBe("/stacks/photos/logs");

    // Read-only Details 2-column card
    expect(screen.queryByRole("heading", { level: 2, name: "Details & Runtime" })).toBeNull();
    const detailsHeading = screen.getByRole("heading", { level: 2, name: "Details" });
    const detailsSection = detailsHeading.closest("section")!;
    expect(within(detailsSection).getByRole("button", { name: "Versions (v14)" })).toBeTruthy();
    expect(within(detailsSection).getByRole("link", { name: "homelab-ngx/stack-immich" })).toBeTruthy();
    expect(within(detailsSection).getByText("abcdef1")).toBeTruthy();
    expect(within(detailsSection).getByText("main")).toBeTruthy();
    expect(within(detailsSection).getByText("/cache/photos")).toBeTruthy();
    expect(within(detailsSection).queryByText("Apps")).toBeNull();
    expect(within(detailsSection).queryByText("Immich 2.1.0")).toBeNull();
    expect(within(detailsSection).getByText("Autostart")).toBeTruthy();
    expect(within(detailsSection).getByText("On")).toBeTruthy();
    expect(within(detailsSection).getByRole("link", { name: "Edit" }).getAttribute("href")).toBe("/stacks/photos/settings#runtime");
    expect(within(detailsSection).getByText("Quiet Updates")).toBeTruthy();
    expect(within(detailsSection).getByText("Host setting")).toBeTruthy();
    expect(within(detailsSection).queryByRole("switch", { name: "Autostart" })).toBeNull();
    expect(within(detailsSection).queryByRole("combobox", { name: "Quiet Updates" })).toBeNull();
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

  it("lists the apps first in the update band, by name, and sets their rows apart from the others", () => {
    setup(
      baseStack({
        update_state: "needs_approval",
        update_reasons: ["definition", "app"],
        new_grants: [{ key: "port:9696/tcp", kind: "port", subject: "9696/tcp", fields: [] }],
        new_services: [{ unit: "prowlarr.service" }] as Stack["new_services"],
        app_updates: [
          { package: "config.services.prowlarr.package", from: "2.0.5", to: "2.1.0" },
          { package: "config.services.sabnzbd.package", from: "4.5.3", to: "4.5.5" },
          // The same app by another attribute: the rows are keyed by package.
          { package: "sabnzbd", from: "4.5.3", to: "4.5.5" },
        ],
      }),
      { showOverview: true },
    );
    const band = screen.getByRole("heading", { level: 2, name: "Definition and App Update" }).closest("section")!;
    expect(band.textContent).not.toContain("config.services");
    expect([...band.querySelectorAll("dt")].map((dt) => dt.textContent)).toEqual([
      "prowlarr",
      "sabnzbd",
      "sabnzbd",
      "Definition",
      "Access",
      "New Grants",
      "New Services",
      "Packages",
      "Channel",
    ]);

    const app = band.querySelector("dt")!;
    expect(app.classList.contains("label")).toBe(true);
    expect(app.nextElementSibling?.textContent).toBe("2.0.5 → 2.1.0");
    const channel = within(band).getByText("Channel");
    for (const el of [app, app.nextElementSibling!]) expect(el.classList.contains("font-semibold")).toBe(true);
    for (const el of [channel, channel.nextElementSibling!]) expect(el.classList.contains("font-semibold")).toBe(false);
  });

  it("adapts header controls and metrics strip for frozen and stopped stacks", () => {
    setup(baseStack({ frozen: true }));
    expect(screen.getByRole("button", { name: "Thaw" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Shell" })).toBeNull();
    expect(screen.getByRole("link", { name: /photos\.home\.example/ }).className).toContain("opacity-60");
    const frozenMetrics = screen.getByLabelText("Runtime metrics");
    expect(within(frozenMetrics).getAllByText("Frozen").length).toBeGreaterThan(0);
    expect(within(frozenMetrics).queryByText(/^Started /)).toBeNull();

    cleanup();
    setup(baseStack({ running: false, frozen: false, health: { state: "stopped", active: 0, total: 2, failed: [] } }));
    expect(screen.getByRole("button", { name: "Start" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Shell" })).toBeNull();
    const stoppedMetrics = screen.getByLabelText("Runtime metrics");
    expect(within(stoppedMetrics).getAllByText("Stopped").length).toBeGreaterThan(0);
    expect(within(stoppedMetrics).queryByText(/active$/)).toBeNull();
    expect(within(stoppedMetrics).queryByText(/^Started /)).toBeNull();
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
    expect(menuItems.map((m) => m.textContent?.trim())).toEqual(["Freeze", "Force Update", "Rename Stack", "Reset App Data", "Remove Stack"]);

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

  it("opens the Versions modal from the Details header button for built and unbuilt attempts", async () => {
    setup(baseStack());
    await fireEvent.click(screen.getByRole("button", { name: "Versions (v14)" }));
    expect(await screen.findByText("Versions of Photos")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));

    cleanup();
    const unbuiltAttempt = {
      id: 1,
      stack: "photos",
      kind: "install",
      from_generation: 0,
      to_generation: 0,
      rev: "abcdef1234567890abcdef1234567890abcdef12",
      started_at: "2026-12-10T10:00:00Z",
      result: "build_failed",
      reason: "build failed",
      changes: [],
    } as unknown as StackUpdate;
    setup(baseStack({ generation: 0, generations: [] }), { updates: [unbuiltAttempt] });
    const viewBtn = screen.getByRole("button", { name: "View Versions" });
    await fireEvent.click(viewBtn);
    expect(await screen.findByText("Versions of Photos")).toBeTruthy();
  });

  it("renders read-only Autostart and Quiet Updates values with an Edit link to settings", () => {
    setup(baseStack({ autostart: false, quiet_updates: "on" }));
    const details = screen.getByRole("heading", { level: 2, name: "Details" }).closest("section")!;
    expect(within(details).getByText("Off")).toBeTruthy();
    expect(within(details).getByText("On")).toBeTruthy();
    expect(within(details).getByRole("link", { name: "Edit" }).getAttribute("href")).toBe("/stacks/photos/settings#runtime");

    cleanup();
    setup(baseStack({ autostart: true, quiet_updates: "off" }));
    const detailsOff = screen.getByRole("heading", { level: 2, name: "Details" }).closest("section")!;
    expect(within(detailsOff).getByText("On")).toBeTruthy();
    expect(within(detailsOff).getByText("Off")).toBeTruthy();
  });

  it("shows Network & Grants count pill and Settings warn mark accurately", () => {
    const stackWithAccess = baseStack({
      approved: {
        at: "2026-12-10T00:00:00Z",
        rev: "abcdef1234567890abcdef1234567890abcdef12",
        url: "github:homelab-ngx/stack-immich",
        manifest: { name: "photos", version: "1.0", health: { units: ["immich.service"] } },
        grants: [
          { kind: "route", key: "route:photos", subject: "photos.home.example", fields: [] },
          { kind: "gpu", key: "gpu", subject: "GPU", fields: [] },
          { kind: "port", key: "port:2283/tcp", subject: "2283/tcp", fields: [] },
        ],
      } as Stack["approved"],
      declined_grants: ["port:2283/tcp"],
      links: [{ target: "proxy", direction: "outbound", running: true, updated_at: "2026-12-10T00:00:00Z" }],
      added_egress: [{ to: "lan", port: 5432, proto: "tcp", updated_at: "2026-12-10T00:00:00Z" }],
      variables_ready: false,
    });

    nav.url.href = "http://localhost/stacks/photos/access";
    setup(stackWithAccess, { showOverview: false });
    const navEl = screen.getByRole("navigation", { name: "Stack" });
    const accessTab = within(navEl).getByRole("link", { name: /Network & Grants/ });
    // 1 host route + 1 active non-route grant (gpu; port declined) + 1 link + 1 added_egress = 4
    expect(accessTab.textContent?.replace(/\s+/g, " ").trim()).toBe("Network & Grants 4");
    const countPill = accessTab.querySelector("span.rounded-full")!;
    expect(countPill.className).toContain("bg-accent-soft");
    expect(countPill.className).toContain("text-accent");
    expect(within(navEl).getByRole("link", { name: /Settings/ }).textContent).toContain("needs values");

    cleanup();
    nav.url.href = "http://localhost/stacks/photos";
    setup(
      baseStack({
        approved: {
          at: "2026-12-10T00:00:00Z",
          rev: "abcdef1234567890abcdef1234567890abcdef12",
          url: "github:homelab-ngx/stack-immich",
          manifest: { name: "photos", version: "1.0", health: { units: ["immich.service"] } },
          grants: [],
        } as Stack["approved"],
        links: [],
        added_egress: [],
      }),
      { routes: [] },
    );
    const navEmpty = screen.getByRole("navigation", { name: "Stack" });
    const accessEmpty = within(navEmpty).getByRole("link", { name: "Network & Grants" });
    expect(accessEmpty.querySelector("span.rounded-full")).toBeNull();
  });

  it("checks one stack for updates from the header and shows the result or the error", async () => {
    setup(baseStack());
    const res = (data: unknown) => ({ data, response: new Response(null, { status: 200 }) });
    let answer!: (v: unknown) => void;
    const post = vi.spyOn(api, "POST").mockImplementation((() => new Promise((resolve) => (answer = resolve))) as never);

    await fireEvent.click(screen.getByRole("button", { name: "Check for Updates" }));
    expect(post).toHaveBeenCalledWith("/stacks/{name}/fetch", { params: { path: { name: "photos" } } });
    expect((screen.getByRole("button", { name: "Checking…" }) as HTMLButtonElement).disabled).toBe(true);
    answer(res(baseStack()));
    expect(await screen.findByText("Up to date")).toBeTruthy();

    post.mockResolvedValue({ error: { code: "fetch_failed", detail: "the source did not answer" }, response: new Response(null, { status: 502 }) } as never);
    await fireEvent.click(screen.getByRole("button", { name: "Check for Updates" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Photos");
    expect(alert.textContent).toContain("the source did not answer");
    expect(screen.queryByText("Up to date")).toBeNull();
  });

  it("forces an update after a confirmation, and not while the stack is busy", async () => {
    setup(baseStack());
    const post = vi
      .spyOn(api, "POST")
      .mockImplementation((async () => ({ data: baseStack(), response: new Response(null, { status: 202 }) })) as never);
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for Photos" }), { key: "Enter" });
    const force = await screen.findByRole("menuitem", { name: "Force Update" });
    expect(force.getAttribute("title")).toBe("Build the approved version again and restart the stack.");
    await fireEvent.click(force);
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText('Force Update "Photos"')).toBeTruthy();
    expect(post).not.toHaveBeenCalled();
    await fireEvent.click(within(dialog).getByRole("button", { name: "Force Update" }));
    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/stacks/{name}/update", { params: { path: { name: "photos" } }, body: { force: true } }),
    );
    await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    cleanup();
    setup(baseStack({ operation: { kind: "update", phase: "", started_at: "2026-12-17T10:00:00Z" } as Stack["operation"] }));
    expect((screen.getByRole("button", { name: "Check for Updates" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for Photos" }), { key: "Enter" });
    expect((await screen.findByRole("menuitem", { name: "Force Update" })).getAttribute("aria-disabled")).toBe("true");
  });

  it("explains force update of a stopped stack and names the gate that blocks it", async () => {
    setup(baseStack({ running: false }));
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for Photos" }), { key: "Enter" });
    const force = await screen.findByRole("menuitem", { name: "Force Update" });
    expect(force.getAttribute("title")).toBe("Build the approved version again. The stack stays stopped.");
    await fireEvent.click(force);
    expect((await screen.findByRole("dialog")).textContent).toContain("The stack stays stopped.");

    cleanup();
    setup(baseStack({ update_blocker: { disabled: ["redis.service"] } }));
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for Photos" }), { key: "Enter" });
    const blocked = await screen.findByRole("menuitem", { name: "Force Update" });
    expect(blocked.getAttribute("aria-disabled")).toBe("true");
    expect(blocked.getAttribute("title")).toBe("Enable redis.service before updating.");
  });

  it("shows the update band when the check finds a commit", async () => {
    const found = baseStack({ update_state: "commits_available", update_reasons: ["definition"], commits: [] });
    const { client } = setup(baseStack());
    vi.spyOn(api, "GET").mockImplementation((async (path: string) => ({
      data: path === "/stacks/{name}" ? found : path === "/services" ? baseServices : path === "/routes" ? baseRoutes : path === "/stack-updates" ? [] : {},
      response: new Response(null, { status: 200 }),
    })) as never);
    vi.spyOn(api, "POST").mockImplementation((async () => ({ data: found, response: new Response(null, { status: 200 }) })) as never);
    await fireEvent.click(screen.getByRole("button", { name: "Check for Updates" }));
    expect(await screen.findByRole("heading", { name: "Definition Update" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Update" })).toBeTruthy();
    expect(screen.queryByText("Up to date")).toBeNull();
    client.clear();
  });
});
