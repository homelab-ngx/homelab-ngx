import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schema, ServiceInfo, Stack } from "../api/client.ts";
import type { StackCalls, StackEnabledCheck, StackEnabledCheckIn } from "../check-session.svelte.ts";
import Harness from "./ServicesTableHarness.test.svelte";

const unit = (name: string, active_state: string, stack = "media"): ServiceInfo =>
  ({ name, stack, active_state, sub_state: "", type: "Native", description: "", unit_name: name + ".service", started_at: null }) as ServiceInfo;

const manifest = { version: "1.0", name: "media", health: { units: [] }, services: [{ unit: "plex.service", icon: "plex" }] };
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

const checkResp = (overrides: Partial<StackEnabledCheck> = {}): StackEnabledCheck => ({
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

/** A fake of the daemon calls whose check answers from the request body. */
function fakeCalls(check: (body: StackEnabledCheckIn) => StackEnabledCheck = () => checkResp()) {
  return {
    add: vi.fn<StackCalls["add"]>(() => Promise.reject(new Error("not used"))),
    check: vi.fn<StackCalls["check"]>(async (_name, body) => check(body)),
    approve: vi.fn<StackCalls["approve"]>(() => Promise.reject(new Error("not used"))),
    start: vi.fn<StackCalls["start"]>(() => Promise.reject(new Error("not used"))),
    update: vi.fn<StackCalls["update"]>(() => Promise.reject(new Error("not used"))),
    setEnabled: vi.fn<StackCalls["setEnabled"]>(async (name) => stack(name)),
    remove: vi.fn<StackCalls["remove"]>(async () => undefined),
  } satisfies StackCalls;
}

const show = (services: ServiceInfo[], s: Stack = stack(), calls: StackCalls = fakeCalls()) =>
  render(Harness, { props: { client: new QueryClient(), calls, stack: s, services } });

const openMenu = async (name: string) => fireEvent.keyDown(screen.getByRole("button", { name: `More actions for ${name}` }), { key: "Enter" });

describe("ServicesTable", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("names each service without its stack, with its icon and its disk use", () => {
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

  it("stacks CPU and memory under the service name for narrow screens when usage exists", () => {
    show([
      { ...unit("media-plex", "active"), usage: { cpu_percent: 2, memory_bytes: 1_500_000_000 } },
      unit("media-sonarr", "inactive"),
    ]);

    expect(screen.getAllByText("2%").length).toBeGreaterThan(0);
    expect(screen.getAllByText("1.5 GB").length).toBeGreaterThan(0);
    // The column header, then the phone's label under plex.
    expect(screen.getAllByText("Memory")).toHaveLength(2);
  });

  it("shows a disabled service as disabled and enables it at once when nothing switches along", async () => {
    const calls = fakeCalls((body) =>
      body.toggle ? checkResp({ disabled: [], switched: [], toggle_target: "sonarr.service" }) : checkResp({ disabled: ["sonarr.service"] }),
    );

    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }], stack(), calls);
    expect(screen.getByText("disabled")).toBeTruthy();
    await openMenu("sonarr");
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((i) => i.textContent?.trim())).toEqual(["Enable"]);
    await fireEvent.click(items[0]!);
    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("media", { disabled: [] }));
    expect(calls.check).toHaveBeenCalledWith("media", { toggle: { service: "media-sonarr.service", on: true } });
    expect(screen.queryByText(/Enable Service "sonarr"/)).toBeNull();
  });

  it("confirms before enabling a service that needs another", async () => {
    const verdicts: Schema<"StackServiceVerdict">[] = [
      { unit: "qbittorrent.service", label: "qBittorrent", on: false, locked: false },
      { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"], on: false, locked: false },
    ];
    const calls = fakeCalls((body) =>
      body.toggle
        ? checkResp({ services: verdicts, disabled: [], switched: ["qbittorrent.service"], toggle_target: "qui.service" })
        : checkResp({ services: verdicts, disabled: ["qbittorrent.service", "qui.service"] }),
    );

    show(
      [{ ...unit("torrent-qbittorrent", "inactive", "torrent"), masked: true }, { ...unit("torrent-qui", "inactive", "torrent"), masked: true }],
      stack("torrent"),
      calls,
    );
    await openMenu("qui");
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Enable" }));
    expect(await screen.findByText('Enable Service "qui"')).toBeTruthy();
    expect(screen.getByText("qui needs qBittorrent, which is enabled too.")).toBeTruthy();
    expect(calls.setEnabled).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Enable" }));
    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("torrent", { disabled: [] }));
  });

  it("checks and confirms before disabling a service", async () => {
    const calls = fakeCalls((body) =>
      body.toggle ? checkResp({ disabled: ["plex.service"], switched: [], toggle_target: "plex.service" }) : checkResp(),
    );

    show([unit("media-plex", "active"), unit("media-sonarr", "active")], stack(), calls);
    await openMenu("plex");
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable Service…" }));
    expect(await screen.findByText('Disable Service "plex"')).toBeTruthy();
    expect(screen.getByText("Stops now and stays stopped after restarts and updates.")).toBeTruthy();
    expect(calls.setEnabled).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Disable" }));
    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("media", { disabled: ["plex.service"] }));
  });

  it("renders Disable as disabled when the daemon verdict marks the service locked", async () => {
    const calls = fakeCalls(() =>
      checkResp({
        disabled: ["sonarr.service"],
        services: [
          { unit: "plex.service", icon: "plex", on: true, locked: true, lock_reason: "last_service" },
          { unit: "sonarr.service", on: false, locked: false },
        ],
      }),
    );

    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), masked: true }], stack(), calls);
    await vi.waitFor(async () => {
      await openMenu("plex");
      expect((await screen.findByRole("menuitem", { name: "Disable Service…" })).hasAttribute("data-disabled")).toBe(true);
    });
  });

  it("shows a condition-skipped service as skipped", () => {
    show([unit("media-plex", "active"), { ...unit("media-sonarr", "inactive"), skipped: true }]);
    expect(screen.getByText("skipped")).toBeTruthy();
  });

  it("names a service group and its units when disabling any unit of the group", async () => {
    const verdicts: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"], on: true, locked: false },
    ];
    const calls = fakeCalls((body) =>
      body.toggle
        ? checkResp({ services: verdicts, disabled: ["deluged.service"], switched: [], toggle_target: "deluged.service" })
        : checkResp({ services: verdicts }),
    );

    show([unit("torrent-vpn", "active", "torrent"), unit("torrent-deluged", "active", "torrent"), unit("torrent-delugeweb", "active", "torrent")], stack("torrent"), calls);
    await vi.waitFor(() => expect(calls.check).toHaveBeenCalled());
    await openMenu("delugeweb");
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable Service…" }));
    expect(await screen.findByText('Disable Service "Deluge"')).toBeTruthy();
    expect(screen.getByText("Disables deluged and delugeweb. Both stop now and stay stopped until enabled.")).toBeTruthy();
  });

  it("displays daemon-returned switched services in the disable confirmation dialog", async () => {
    const verdicts: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "qbittorrent.service", label: "qBittorrent", on: true, locked: false },
      { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"], on: true, locked: false },
    ];
    const calls = fakeCalls((body) =>
      body.toggle
        ? checkResp({
            services: verdicts,
            disabled: ["qbittorrent.service", "qui.service"],
            switched: ["qui.service"],
            toggle_target: "qbittorrent.service",
          })
        : checkResp({ services: verdicts }),
    );

    show([unit("torrent-vpn", "active", "torrent"), unit("torrent-qbittorrent", "active", "torrent"), unit("torrent-qui", "active", "torrent")], stack("torrent"), calls);
    await openMenu("qbittorrent");
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable Service…" }));
    expect(await screen.findByText('Disable Service "qBittorrent"')).toBeTruthy();
    expect(screen.getByText("qui needs it and is disabled too. Both stop now and stay stopped until enabled.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Disable" }));
    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("torrent", { disabled: ["qbittorrent.service", "qui.service"] }));
  });

  it("shows a failed check as an alert", async () => {
    const calls = fakeCalls((body) => {
      if (body.toggle) throw new Error("check failed");
      return checkResp();
    });
    show([unit("media-plex", "active"), unit("media-sonarr", "active")], stack(), calls);
    await openMenu("plex");
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Disable Service…" }));
    expect((await screen.findByRole("alert")).textContent).toContain("check failed");
    expect(screen.queryByText('Disable Service "plex"')).toBeNull();
  });
});
