import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vitest";
import type { ServiceInfo, Stack } from "../api/client.ts";
import StackGrid from "./StackGrid.svelte";

const unit = (name: string, active_state: string, stack = "media"): ServiceInfo =>
  ({ name, stack, active_state, sub_state: "", type: "Native", description: "", unit_name: name + ".service", started_at: null }) as ServiceInfo;

const manifest = (icon?: string) => ({
  version: "1.0",
  name: "x",
  health: { units: [] },
  ...(icon ? { icon } : {}),
});
const routeGrants = (hosts: string[]) =>
  hosts.map((host) => ({
    key: `route:${host}`,
    kind: "route" as const,
    subject: host,
    fields: [{ name: "port" as const, value: "80" }],
  }));
const stack = (name: string, extra: Partial<Stack> = {}, icon?: string, hosts: string[] = []): Stack =>
  ({
    name,
    source: "github:o/" + name,
    running: true,
    want_running: true,
    health: { state: "running", active: 0, total: 0, failed: [] },
    generation: 2,
    generations: [{ id: 2, rev: "abcdef0123", built_at: "", failed: false }],
    fetched: { rev: "abcdef0123", url: "", at: "", manifest: manifest(icon), grants: routeGrants(hosts) },
    approved: { rev: "abcdef0123", url: "", at: "", manifest: manifest(icon), grants: routeGrants(hosts) },
    update_state: "up_to_date",
    update_reasons: [],
    commits: [],
    new_grants: [],
    declined_grants: [],
    variables_ready: true,
    restart_needed: false,
    idle_grants: [],
    variables: [],
    ...extra,
  }) as unknown as Stack;

const card = (name: string) => screen.getByRole("link", { name: new RegExp(name) });

describe("StackGrid", () => {
  afterEach(cleanup);

  it("links each card to its stack, titled by its label, with its icon", () => {
    const { container } = render(StackGrid, {
      props: {
        stacks: [stack("media", { label: "Movies & TV" }, "plex"), stack("photos", { label: "Photos" })],
        services: [],
        view: "minimal",
      },
    });
    expect(card("Movies & TV").getAttribute("href")).toBe("/stacks/media");
    expect(within(card("Movies & TV")).getByText("media")).toBeTruthy();
    expect(within(card("Photos")).queryByText("photos")).toBeNull();
    expect(container.querySelector("img")?.getAttribute("src")).toBe("/api/stacks/media/icon?rev=abcdef0123");
  });

  it("marks a failed service in the minimal strip and counts it", () => {
    render(StackGrid, { props: { stacks: [stack("media", { health: { state: "degraded", active: 1, total: 2, failed: ["media-sonarr"] } })], services: [unit("media-plex", "active"), unit("media-sonarr", "failed")], view: "minimal" } });
    expect(within(card("media")).getByText(/degraded/i)).toBeTruthy();
    expect(within(card("media")).getByText("1/2")).toBeTruthy();
    expect(within(card("media")).getByText("sonarr: Failed")).toBeTruthy();
    // Minimal shows the services as icons, not rows.
    expect(within(card("media")).queryByText("plex")).toBeNull();
  });

  it("leaves a disabled service out of the count and shows it as disabled in detail", () => {
    const services = [unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }];
    render(StackGrid, { props: { stacks: [stack("media", { health: { state: "running", active: 1, total: 1, failed: [] } })], services, view: "detailed" } });
    expect(within(card("media")).getAllByText("Running").length).toBeGreaterThan(0);
    expect(within(card("media")).queryByText("1/2")).toBeNull();
    expect(within(card("media")).getByText("sonarr")).toBeTruthy();
    expect(within(card("media")).getByText("Disabled")).toBeTruthy();
  });

  it("shows a condition-skipped service as skipped in detail", () => {
    const services = [unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), skipped: true }];
    render(StackGrid, { props: { stacks: [stack("media", { health: { state: "running", active: 1, total: 1, failed: [] } })], services, view: "detailed" } });
    expect(within(card("media")).getAllByText("Running").length).toBeGreaterThan(0);
    expect(within(card("media")).getByText("sonarr")).toBeTruthy();
    expect(within(card("media")).getByText("Skipped")).toBeTruthy();
  });

  it("says what kind of update is waiting and when one needs approval", () => {
    const stacks = [
      stack("email", { update_state: "commits_available", update_reasons: ["definition"] } as Partial<Stack>),
      stack("photos", { update_state: "commits_available", update_reasons: ["packages"] } as Partial<Stack>),
      stack("arr", { update_state: "commits_available", update_reasons: ["definition", "packages"] } as Partial<Stack>),
      stack("vault", { update_state: "commits_available", update_reasons: ["owners"] } as Partial<Stack>),
      stack("media", { update_state: "needs_approval", update_reasons: ["definition"] } as Partial<Stack>),
    ];
    render(StackGrid, { props: { stacks, services: [], view: "minimal" } });
    expect(within(card("email")).getByText("Definition update")).toBeTruthy();
    expect(within(card("photos")).getByText("Package update")).toBeTruthy();
    expect(within(card("arr")).getByText("Definition and packages")).toBeTruthy();
    expect(within(card("vault")).getByText("Rebuild needed")).toBeTruthy();
    expect(within(card("media")).getByText("Awaiting approval")).toBeTruthy();
  });

  it("adds a direct external link for one approved route and a route menu for several", async () => {
    const stacks = [
      stack("bare", {}),
      stack("photos", {}, undefined, ["photos.example.com"]),
      stack("media", {}, undefined, ["movies.example.com", "tv.example.com"]),
    ];
    render(StackGrid, { props: { stacks, services: [], view: "minimal" } });

    expect(card("photos").getAttribute("href")).toBe("/stacks/photos");
    const direct = screen.getByRole("link", { name: "Open Web UI" });
    expect(direct.getAttribute("href")).toBe("https://photos.example.com");
    expect(direct.getAttribute("target")).toBe("_blank");

    const trigger = screen.getByRole("button", { name: "Open Web Routes for media" });
    expect(trigger.textContent?.trim()).toBe("2");
    await fireEvent.click(trigger);
    const movies = await screen.findByRole("menuitem", { name: "movies.example.com" });
    const tv = screen.getByRole("menuitem", { name: "tv.example.com" });
    expect(movies.getAttribute("href")).toBe("https://movies.example.com");
    expect(tv.getAttribute("href")).toBe("https://tv.example.com");
  });

  it("shows a sole service name as subtitle in minimal view when it differs from the title", () => {
    render(StackGrid, {
      props: {
        stacks: [
          stack("media", { label: "Media" }),
          stack("forgejo", { label: "Forgejo" }),
          stack("tv", { label: "Movies & TV" }),
        ],
        services: [
          unit("media-jellyfin", "active", "media"),
          unit("forgejo-forgejo", "active", "forgejo"),
          unit("tv-jellyfin", "active", "tv"),
        ],
        view: "minimal",
      },
    });
    expect(within(card("Media")).getByText("jellyfin")).toBeTruthy();
    expect(within(card("Forgejo")).queryByText("forgejo")).toBeNull();
    expect(within(card("Movies & TV")).getByText("tv")).toBeTruthy();
    expect(within(card("Movies & TV")).queryByText("jellyfin")).toBeNull();
  });

  it("does not repeat a sole service name in the header subtitle in detailed view", () => {
    render(StackGrid, {
      props: {
        stacks: [stack("media", { label: "Media" })],
        services: [unit("media-jellyfin", "active", "media")],
        view: "detailed",
      },
    });
    // Appears once in the service row, not duplicated in the header.
    expect(within(card("Media")).getAllByText("jellyfin")).toHaveLength(1);
  });

  it("shows a running stack's uptime in both card views and none for a stopped one", () => {
    const started = new Date(Date.now() - (2 * 86_400 + 3 * 3_600) * 1000 - 5_000).toISOString();
    for (const view of ["minimal", "detailed"] as const) {
      render(StackGrid, {
        props: {
          stacks: [stack("media", { started_at: started }), stack("photos", { running: false, health: { state: "stopped", active: 0, total: 0, failed: [] } })],
          services: [],
          view,
        },
      });
      expect(within(card("media")).getByText("Up 2 d 3 h")).toBeTruthy();
      expect(within(card("photos")).queryByText(/^Up /)).toBeNull();
      cleanup();
    }
  });
});
