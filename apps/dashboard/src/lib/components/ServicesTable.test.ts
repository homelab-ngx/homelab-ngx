import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type ServiceInfo, type Stack } from "../api/client.ts";
import Harness from "./ServicesTableHarness.test.svelte";

const unit = (name: string, active_state: string, stack = "media"): ServiceInfo =>
  ({ name, stack, active_state, sub_state: "", type: "Native", description: "", unit_name: name + ".service", started_at: null }) as ServiceInfo;

const manifest = { version: "1.0", name: "media", routes: [], egress: [], gpu: false, health: { units: [] }, services: [{ unit: "plex.service", icon: "plex" }] };
const stack = (name = "media"): Stack =>
  ({
    name,
    source: "github:o/" + name,
    running: true,
    want_running: true,
    generation: 2,
    generations: [{ id: 2, rev: "abcdef0123", built_at: "", failed: false }],
    fetched: { rev: "abcdef0123", url: "", at: "", manifest },
    approved: { rev: "abcdef0123", url: "", at: "", manifest },
    update_state: "up_to_date",
    update_reasons: [],
    commits: [],
    new_grants: [],
    declined_grants: [],
    variables_ready: true,
    restart_needed: false,
    idle_grants: [],
    variables: [],
  }) as unknown as Stack;

const checkResp = (overrides: Partial<Schema<"StackEnabledCheck">> = {}): Schema<"StackEnabledCheck"> => ({
  disabled: [],
  declined: [],
  switched: [],
  services: [
    { unit: "plex.service", icon: "plex", on: true, locked: false },
    { unit: "sonarr.service", on: true, locked: false },
  ],
  grants: [],
  variables_ready: true,
  missing_variables: [],
  restart_needed: false,
  ...overrides,
});

const show = (services: ServiceInfo[], s: Stack = stack()) => render(Harness, { props: { client: new QueryClient(), stack: s, services } });

describe("ServicesTable", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("names each service without its stack, with its icon and its disk use", () => {
    vi.spyOn(api, "POST").mockResolvedValue({ data: checkResp(), response: new Response(null, { status: 200 }) } as never);
    const { container } = show([{ ...unit("media-plex", "active"), disk_bytes: 2_400_000_000 }, unit("media-sonarr", "failed")]);

    expect(screen.getByText("plex")).toBeTruthy();
    expect(screen.getByText("failed")).toBeTruthy();
    expect(container.querySelector("img")?.getAttribute("src")).toBe("/api/stacks/media/icon?unit=plex.service&rev=abcdef0123");
    expect(container.querySelectorAll("img")).toHaveLength(1);
    const cells = [...container.querySelectorAll("tbody tr")].map((r) => [...r.querySelectorAll("td")].map((c) => c.textContent?.trim()));
    expect(cells[0]![4]).toBe("2.4 GB");
    expect(cells[1]![4]).toBe("–");
    expect(screen.queryByRole("link", { name: "Logs" })).toBeNull();
  });

  it("shows a disabled service as disabled and enables it via PUT /stacks/{name}/enabled", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({
      data: checkResp({ disabled: [], switched: [], toggle_target: "sonarr.service" }),
      response: new Response(null, { status: 200 }),
    } as never);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: stack(), response: new Response(null, { status: 200 }) } as never);

    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }]);
    expect(screen.getByText("disabled")).toBeTruthy();
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for sonarr" }), { key: "Enter" });
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((i) => i.textContent?.trim())).toEqual(["Enable"]);
    await fireEvent.click(items[0]!);
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/stacks/{name}/enabled", {
        params: { path: { name: "media" } },
        body: { disabled: [] },
      }),
    );
  });

  it("checks and confirms before disabling a service via PUT /stacks/{name}/enabled", async () => {
    vi.spyOn(api, "POST")
      .mockResolvedValueOnce({ data: checkResp(), response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({
        data: checkResp({ disabled: ["plex.service"], switched: [], toggle_target: "plex.service" }),
        response: new Response(null, { status: 200 }),
      } as never);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: stack(), response: new Response(null, { status: 200 }) } as never);

    show([unit("media-plex", "active"), unit("media-sonarr", "active")]);
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for plex" }), { key: "Enter" });
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
    expect(await screen.findByText("Disable plex?")).toBeTruthy();
    expect(screen.getByText("Stops now and stays stopped after restarts and updates.")).toBeTruthy();
    expect(put).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Disable" }));
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/stacks/{name}/enabled", {
        params: { path: { name: "media" } },
        body: { disabled: ["plex.service"] },
      }),
    );
  });

  it("renders Disable as disabled when the daemon verdict marks the service locked", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({
      data: checkResp({
        disabled: ["sonarr.service"],
        services: [
          { unit: "plex.service", icon: "plex", on: true, locked: true, lock_reason: "last_service" },
          { unit: "sonarr.service", on: false, locked: false },
        ],
      }),
      response: new Response(null, { status: 200 }),
    } as never);

    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }]);
    await vi.waitFor(async () => {
      await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for plex" }), { key: "Enter" });
      expect((await screen.findByRole("menuitem", { name: "Disable…" })).hasAttribute("data-disabled")).toBe(true);
    });
  });

  it("shows a condition-skipped service as skipped", () => {
    vi.spyOn(api, "POST").mockResolvedValue({ data: checkResp(), response: new Response(null, { status: 200 }) } as never);
    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), skipped: true }]);
    expect(screen.getByText("skipped")).toBeTruthy();
  });

  it("names a service group and its units when disabling any unit of the group", async () => {
    const verdicts: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"], on: true, locked: false },
    ];
    vi.spyOn(api, "POST")
      .mockResolvedValueOnce({ data: checkResp({ services: verdicts }), response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({
        data: checkResp({ services: verdicts, disabled: ["deluged.service"], switched: [], toggle_target: "deluged.service" }),
        response: new Response(null, { status: 200 }),
      } as never);

    show([unit("torrent-vpn", "active", "torrent"), unit("torrent-deluged", "active", "torrent"), unit("torrent-delugeweb", "active", "torrent")], stack("torrent"));
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for delugeweb" }), { key: "Enter" });
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
    expect(await screen.findByText("Disable Deluge?")).toBeTruthy();
    expect(screen.getByText("Disables deluged and delugeweb. Both stop now and stay stopped until enabled.")).toBeTruthy();
  });

  it("displays daemon-returned switched services in the disable confirmation dialog", async () => {
    const verdicts: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "qbittorrent.service", label: "qBittorrent", on: true, locked: false },
      { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"], on: true, locked: false },
    ];
    vi.spyOn(api, "POST")
      .mockResolvedValueOnce({ data: checkResp({ services: verdicts }), response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({
        data: checkResp({
          services: verdicts,
          disabled: ["qbittorrent.service", "qui.service"],
          switched: ["qui.service"],
          toggle_target: "qbittorrent.service",
        }),
        response: new Response(null, { status: 200 }),
      } as never);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: stack("torrent"), response: new Response(null, { status: 200 }) } as never);

    show([unit("torrent-vpn", "active", "torrent"), unit("torrent-qbittorrent", "active", "torrent"), unit("torrent-qui", "active", "torrent")], stack("torrent"));
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for qbittorrent" }), { key: "Enter" });
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
    expect(await screen.findByText("Disable qBittorrent?")).toBeTruthy();
    expect(screen.getByText("qui needs it and is disabled too. Both stop now and stay stopped until enabled.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Disable both" }));
    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/stacks/{name}/enabled", {
        params: { path: { name: "torrent" } },
        body: { disabled: ["qbittorrent.service", "qui.service"] },
      }),
    );
  });
});
