import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vitest";
import type { ServiceInfo, Stack } from "../api/client.ts";
import Harness from "./StacksTableHarness.test.svelte";

afterEach(cleanup);

const unit = (name: string, active_state: string, stack = "media", extra: Partial<ServiceInfo> = {}): ServiceInfo =>
  ({
    name,
    stack,
    active_state,
    sub_state: "",
    type: "Native",
    description: "",
    unit_name: name + ".service",
    started_at: null,
    ...extra,
  }) as ServiceInfo;

const stack = (name: string, extra: Partial<Stack> = {}): Stack =>
  ({
    name,
    source: "github:o/" + name,
    running: true,
    want_running: true,
    frozen: false,
    nixpkgs: "nixos-26.11",
    health: { state: "running", active: 2, total: 2, failed: [] },
    generation: 2,
    generations: [{ id: 2, rev: "abcdef0123", built_at: "", failed: false }],
    fetched: { rev: "abcdef0123", url: "", at: "", manifest: { version: "1.0", name, health: { units: [] } }, grants: [] },
    approved: { rev: "abcdef0123", url: "", at: "", manifest: { version: "1.0", name, health: { units: [] } }, grants: [] },
    update_state: "up_to_date",
    update_reasons: [],
    commits: [],
    new_grants: [],
    declined_grants: [],
    variables_ready: true,
    restart_needed: false,
    idle_grants: [],
    variables: [],
    app_versions: [],
    usage: { cpu_percent: 4, memory_bytes: 512_000_000 },
    ...extra,
  }) as unknown as Stack;

describe("StacksTable (Grid view)", () => {
  it("renders stacks expanded by default with service sub-rows and rolls up disk usage", () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: [stack("media", { label: "Media" })],
        services: [
          unit("media-plex", "active", "media", { disk_bytes: 1_000_000 }),
          unit("media-sonarr", "failed", "media", { disk_bytes: 2_000_000 }),
        ],
      },
    });
    expect(screen.getByRole("link", { name: "Media" }).getAttribute("href")).toBe("/stacks/media");
    // Both service sub-rows are visible when expanded by default.
    expect(screen.getByText("plex")).toBeTruthy();
    expect(screen.getByText("sonarr")).toBeTruthy();
    // Rolled up disk column shows 3.0 MB on the stack row.
    expect(screen.getByText("3.0 MB")).toBeTruthy();
    // Collapsed inline service icon strip is not shown while expanded.
    expect(screen.queryByRole("list", { name: "Services of Media" })).toBeNull();
  });

  it("collapses a stack row to show service icons inline on the stack row", async () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: [stack("media", { label: "Media" })],
        services: [
          unit("media-plex", "active", "media"),
          unit("media-sonarr", "failed", "media"),
        ],
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Collapse services for Media" }));
    // Service sub-rows are hidden.
    expect(screen.queryByText("plex")).toBeNull();
    // Service icons appear inline on the stack row.
    const strip = screen.getByRole("list", { name: "Services of Media" });
    expect(within(strip).getByText("plex: Running")).toBeTruthy();
    expect(within(strip).getByText("sonarr: Failed")).toBeTruthy();

    // Expanding again brings sub-rows back.
    await fireEvent.click(screen.getByRole("button", { name: "Expand services for Media" }));
    expect(screen.getByText("plex")).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Services of Media" })).toBeNull();
  });

  it("collapses and expands all stacks from the table header toggle", async () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: [stack("media", { label: "Media" }), stack("photos", { label: "Photos" })],
        services: [unit("media-plex", "active", "media"), unit("photos-immich", "active", "photos")],
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Collapse all stacks" }));
    expect(screen.queryByText("plex")).toBeNull();
    expect(screen.queryByText("immich")).toBeNull();
    expect(screen.getByRole("list", { name: "Services of Media" })).toBeTruthy();
    expect(screen.getByRole("list", { name: "Services of Photos" })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Expand all stacks" }));
    expect(screen.getByText("plex")).toBeTruthy();
    expect(screen.getByText("immich")).toBeTruthy();
  });

  it("shows uptime for running stacks and active services, a dash otherwise", () => {
    const ago = (sec: number) => new Date(Date.now() - sec * 1000 - 5_000).toISOString();
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: [stack("media", { label: "Media", started_at: ago(3 * 86_400 + 4 * 3_600) }), stack("photos", { label: "Photos", running: false, usage: undefined })],
        services: [unit("media-plex", "active", "media", { started_at: ago(2 * 3_600) }), unit("media-sonarr", "failed")],
      },
    });
    expect(screen.getByRole("columnheader", { name: "Uptime" })).toBeTruthy();
    // The column, and the narrow-screen line under the state.
    expect(screen.getByText("3 d 4 h")).toBeTruthy();
    expect(screen.getByText("Up 3 d 4 h")).toBeTruthy();
    expect(screen.getByText("2 h")).toBeTruthy();
    const photos = screen.getByRole("link", { name: "Photos" }).closest("tr")!;
    expect(within(photos).queryByText(/^Up /)).toBeNull();
  });
});
