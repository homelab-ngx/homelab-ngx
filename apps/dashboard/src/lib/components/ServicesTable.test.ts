import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type ServiceInfo, type Stack } from "../api/client.ts";
import Harness from "./ServicesTableHarness.test.svelte";

const unit = (name: string, active_state: string, stack = "media"): ServiceInfo =>
  ({ name, stack, active_state, sub_state: "", type: "Native", description: "", unit_name: name + ".service", started_at: null }) as ServiceInfo;

const manifest = { version: "9", name: "media", routes: [], storage: [], egress: [], gpu: false, health: { units: [] }, services: [{ unit: "plex.service", icon: "plex" }] };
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

const show = (services: ServiceInfo[]) => render(Harness, { props: { client: new QueryClient(), stack: stack(), services } });

describe("ServicesTable", () => {
  afterEach(cleanup);

  it("names each service without its stack, with its icon and its disk use", () => {
    const { container } = show([{ ...unit("media-plex", "active"), disk_bytes: 2_400_000_000 }, unit("media-sonarr", "failed")]);

    expect(screen.getByText("plex")).toBeTruthy();
    expect(screen.getByText("failed")).toBeTruthy();
    // plex has an icon in the manifest; sonarr gets the letter tile.
    expect(container.querySelector("img")?.getAttribute("src")).toBe("/api/stacks/media/icon?unit=plex.service&rev=abcdef0123");
    expect(container.querySelectorAll("img")).toHaveLength(1);
    const cells = [...container.querySelectorAll("tbody tr")].map((r) => [...r.querySelectorAll("td")].map((c) => c.textContent?.trim()));
    expect(cells[0]![4]).toBe("2.4 GB");
    // sonarr has no measurement (it runs as root, or was never measured).
    expect(cells[1]![4]).toBe("–");
    expect(screen.queryByRole("link", { name: "Logs" })).toBeNull();
  });

  it("shows a disabled service as disabled, with Enable as its only action", async () => {
    const del = vi.spyOn(api, "DELETE").mockResolvedValue({ data: undefined, response: new Response(null, { status: 204 }) } as never);
    try {
      show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }]);
      expect(screen.getByText("disabled")).toBeTruthy();
      await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for sonarr" }), { key: "Enter" });
      const items = await screen.findAllByRole("menuitem");
      expect(items.map((i) => i.textContent?.trim())).toEqual(["Enable"]);
      await fireEvent.click(items[0]!);
      expect(del).toHaveBeenCalledWith("/services/{unit}/mask", { params: { path: { unit: "media-sonarr" } } });
    } finally {
      del.mockRestore();
    }
  });

  it("confirms before it disables a service", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: undefined, response: new Response(null, { status: 204 }) } as never);
    try {
      show([unit("media-plex", "active"), unit("media-sonarr", "active")]);
      await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for plex" }), { key: "Enter" });
      await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
      expect(await screen.findByText("Disable plex?")).toBeTruthy();
      expect(screen.getByText("Stops now and stays stopped after restarts and updates.")).toBeTruthy();
      expect(put).not.toHaveBeenCalled();
      await fireEvent.click(screen.getByRole("button", { name: "Disable" }));
      expect(put).toHaveBeenCalledWith("/services/{unit}/mask", { params: { path: { unit: "media-plex" } } });
    } finally {
      put.mockRestore();
    }
  });

  it("does not offer to disable the last enabled service", async () => {
    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }]);
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for plex" }), { key: "Enter" });
    expect(await screen.findByRole("menuitem", { name: "Logs" })).toBeTruthy();
    expect((await screen.findByRole("menuitem", { name: "Disable…" })).hasAttribute("data-disabled")).toBe(true);
  });

  it("shows a condition-skipped service as skipped", () => {
    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), skipped: true }]);
    expect(screen.getByText("skipped")).toBeTruthy();
  });

  describe("manifest v14 services, groups, dependencies and enable needs", () => {
    const v14Services = [
      { unit: "vpn.service", label: "VPN", required: true },
      { unit: "qbittorrent.service", label: "qBittorrent" },
      { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"] },
      { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"] },
    ];
    const v14Manifest = {
      version: "14",
      name: "torrent",
      routes: [],
      storage: [],
      egress: [],
      gpu: false,
      health: { units: ["vpn.service", "qbittorrent.service", "qui.service", "deluged.service", "delugeweb.service"] },
      services: v14Services,
    };
    const v14Stack = (disabled: string[] = []): Stack =>
      ({
        ...stack("torrent"),
        disabled_services: disabled,
        fetched: { rev: "abcdef0123", url: "", at: "", manifest: v14Manifest, services: v14Services },
        approved: { rev: "abcdef0123", url: "", at: "", manifest: v14Manifest, services: v14Services },
      }) as unknown as Stack;
    const rows = () => [
      unit("torrent-vpn", "active", "torrent"),
      unit("torrent-qbittorrent", "active", "torrent"),
      unit("torrent-qui", "active", "torrent"),
      unit("torrent-deluged", "active", "torrent"),
      unit("torrent-delugeweb", "active", "torrent"),
    ];

    it("locks Disable on a required service", async () => {
      render(Harness, { props: { client: new QueryClient(), stack: v14Stack(), services: rows() } });
      await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for vpn" }), { key: "Enter" });
      expect((await screen.findByRole("menuitem", { name: "Disable…" })).hasAttribute("data-disabled")).toBe(true);
    });

    it("names a service group and its units when disabling any unit of the group", async () => {
      render(Harness, { props: { client: new QueryClient(), stack: v14Stack(), services: rows() } });
      await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for delugeweb" }), { key: "Enter" });
      await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
      expect(await screen.findByText("Disable Deluge?")).toBeTruthy();
      expect(screen.getByText("Disables deluged and delugeweb. Both stop now and stay stopped until enabled.")).toBeTruthy();
    });

    it("names manifest dependents and disables them together on confirm", async () => {
      const put = vi
        .spyOn(api, "PUT")
        .mockResolvedValue({ data: v14Stack(["qbittorrent.service", "qui.service"]), response: new Response(null, { status: 200 }) } as never);
      try {
        render(Harness, { props: { client: new QueryClient(), stack: v14Stack(), services: rows() } });
        await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for qbittorrent" }), { key: "Enter" });
        await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
        expect(await screen.findByText("Disable qBittorrent?")).toBeTruthy();
        expect(screen.getByText("qui needs it and is disabled too. Both stop now and stay stopped until enabled.")).toBeTruthy();
        expect(screen.getByText("torrent-qbittorrent")).toBeTruthy();
        expect(screen.getByText("torrent-qui")).toBeTruthy();
        await fireEvent.click(screen.getByRole("button", { name: "Disable both" }));
        expect(put).toHaveBeenCalledWith("/stacks/{name}/services", {
          params: { path: { name: "torrent" } },
          body: { disabled: ["qbittorrent.service", "qui.service"] },
        });
      } finally {
        put.mockRestore();
      }
    });

    it("confirms enabling needed disabled services when enabling a dependent", async () => {
      const del = vi.spyOn(api, "DELETE").mockResolvedValue({ data: undefined, response: new Response(null, { status: 204 }) } as never);
      try {
        const disabledRows = [
          unit("torrent-vpn", "active", "torrent"),
          { ...unit("torrent-qbittorrent", "inactive", "torrent"), masked: true },
          { ...unit("torrent-qui", "inactive", "torrent"), masked: true },
        ];
        render(Harness, { props: { client: new QueryClient(), stack: v14Stack(["qbittorrent.service", "qui.service"]), services: disabledRows } });
        await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for qui" }), { key: "Enter" });
        await fireEvent.click(await screen.findByRole("menuitem", { name: "Enable" }));
        expect(await screen.findByText("Enable qui?")).toBeTruthy();
        expect(screen.getByText("qui needs qBittorrent, which is enabled too.")).toBeTruthy();
        await fireEvent.click(screen.getByRole("button", { name: "Enable both" }));
        expect(del).toHaveBeenCalledWith("/services/{unit}/mask", { params: { path: { unit: "torrent-qui" } } });
      } finally {
        del.mockRestore();
      }
    });

    it("transitions the Disable dialog to offer dependents on 409 needed_by from systemd", async () => {
      const put = vi
        .spyOn(api, "PUT")
        .mockResolvedValueOnce({
          error: { code: "needed_by", detail: "plex.service is needed by sonarr.service", needed_by: ["sonarr.service"], service: "plex.service" },
          response: new Response(null, { status: 409 }),
        } as never)
        .mockResolvedValueOnce({ data: stack(), response: new Response(null, { status: 200 }) } as never);
      try {
        show([unit("media-plex", "active"), unit("media-sonarr", "active"), unit("media-radarr", "active")]);
        await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for plex" }), { key: "Enter" });
        await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable…" }));
        await fireEvent.click(screen.getByRole("button", { name: "Disable" }));
        expect(await screen.findByRole("button", { name: "Disable both" })).toBeTruthy();
        await fireEvent.click(screen.getByRole("button", { name: "Disable both" }));
        expect(put).toHaveBeenLastCalledWith("/stacks/{name}/services", {
          params: { path: { name: "media" } },
          body: { disabled: ["plex.service", "sonarr.service"] },
        });
      } finally {
        put.mockRestore();
      }
    });
  });
});
