import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { goto } from "$app/navigation";
import { api, type Schema } from "#lib/api/client.ts";
import Harness from "./StoragePageHarness.test.svelte";

const nav = vi.hoisted(() => ({
  url: new URL("http://localhost/storage"),
}));

vi.mock("$app/state", async () => {
  const { SvelteURL } = await import("svelte/reactivity");
  nav.url = new SvelteURL("http://localhost/storage");
  return {
    page: {
      get url() {
        return nav.url;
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
  nav.url.href = "http://localhost/storage";
});

const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });

const emptyStorage = (over: Partial<Schema<"StorageStatus">> = {}): Schema<"StorageStatus"> =>
  ({
    pools: [],
    found: [],
    subvolumes: [],
    unassigned: [],
    partitions: [],
    app_data: { stacks_on_app_data: 0, stacks_on_system: 0 },
    ...over,
  }) as Schema<"StorageStatus">;

const populatedStorage = (): Schema<"StorageStatus"> =>
  ({
    pools: [
      {
        uuid: "u-cache",
        label: "nvme",
        role: "cache",
        state: "mounted",
        mountdir: "/cache",
        mount_path: "/cache",
        auto_mount: true,
        data_replicas: 1,
        metadata_replicas: 1,
        disks: [
          {
            name: "nvme0n1",
            path: "/dev/nvme0n1",
            kind: "ssd",
            size: 1e12,
            model: "Samsung 990 Pro",
            friendly_name: "Samsung 990 Pro",
            serial: "SN-NVME-1",
            state: "rw",
            health: { passed: true, bad_sectors: 0, temperature_c: 38, power_on_hours: 1200 },
          },
        ],
        usage: { total_bytes: 1e12, used_bytes: 2e11, available_bytes: 8e11, used_percent: 20 },
      },
      {
        uuid: "u-pool",
        label: "Tank",
        role: "pool",
        state: "mounted",
        mountdir: "/pool",
        mount_path: "/pool",
        auto_mount: true,
        data_replicas: 2,
        metadata_replicas: 2,
        foreground_target: "ssd",
        promote_target: "ssd",
        background_target: "hdd",
        metadata_target: "ssd",
        disks: [
          {
            name: "sda",
            path: "/dev/sda",
            kind: "hdd",
            bcachefs_label: "hdd.hdd1",
            size: 8e12,
            model: "IronWolf 8TB",
            friendly_name: "IronWolf 8TB",
            serial: "SN-HDD-1",
            state: "rw",
            health: { passed: true, bad_sectors: 0, temperature_c: 34, power_on_hours: 4300 },
          },
          {
            name: "sdb",
            path: "/dev/sdb",
            kind: "ssd",
            bcachefs_label: "ssd.ssd1",
            size: 1e12,
            model: "Crucial MX500",
            friendly_name: "Crucial MX500",
            serial: "SN-SSD-1",
            state: "rw",
            health: { passed: true, bad_sectors: 0, temperature_c: 35, power_on_hours: 2100 },
          },
        ],
        usage: { total_bytes: 8e12, used_bytes: 2e12, available_bytes: 6e12, used_percent: 25 },
      },
    ],
    found: [
      {
        uuid: "f-1",
        fs_label: "OldPool",
        state: "unmounted",
        data_replicas: 2,
        compression: "lz4",
        size: 4e12,
        encrypted: false,
        missing: [],
        disks: [{ name: "sde", path: "/dev/sde", kind: "hdd", size: 4e12 }],
      },
    ],
    subvolumes: [{ id: "256", path: "/pool/media", used_bytes: 5e11 }],
    unassigned: [
      {
        name: "sdd",
        path: "/dev/sdd",
        kind: "hdd",
        size: 4e12,
        model: "WD Red",
        friendly_name: "WD Red",
        serial: "SN-SPARE-1",
        contents: "",
        state: "",
        health: { passed: true, bad_sectors: 0, temperature_c: 31, power_on_hours: 100 },
      },
    ],
    partitions: [
      {
        uuid: "p-unmounted",
        path: "/dev/sdc1",
        disk: "sdc",
        label: "Scratch",
        mount_name: "scratch",
        fstype: "ext4",
        size: 5e11,
        state: "unmounted",
        mountdir: "",
        auto_mount: false,
        read_only: false,
      },
      {
        uuid: "p-mounted",
        path: "/dev/sdf1",
        disk: "sdf",
        label: "USB",
        mount_name: "usb",
        fstype: "ext4",
        size: 2e11,
        state: "mounted",
        mountdir: "/var/mnt/usb",
        auto_mount: true,
        read_only: false,
      },
    ],
    app_data: {
      path: "/cache/appdata",
      pool_uuid: "u-cache",
      pool_label: "nvme",
      pool_role: "cache",
      folder: "appdata",
      mounted: true,
      stacks_on_app_data: 2,
      stacks_on_system: 0,
    },
  }) as unknown as Schema<"StorageStatus">;

function mockApi(storageData: Schema<"StorageStatus">) {
  return vi.spyOn(api, "GET").mockImplementation(((path: string) => {
    if (path === "/storage") return ok(storageData);
    if (path === "/stacks") return ok([]);
    if (path === "/stacks-store") {
      return ok({
        used_bytes: 5e9,
        free_bytes: 8e10,
        total_bytes: 1e11,
        own_partition: false,
        freed_bytes: 0,
        collecting: false,
        bases: [],
      });
    }
    if (path === "/storage-settings") {
      return ok({ check_every_hours: 6, error_hold_hours: 24 });
    }
    return ok({});
  }) as never);
}

describe("Storage page", () => {
  it("shows 3 tabs and empty state without Advanced toggle or Storage Settings header link", async () => {
    mockApi(
      emptyStorage({
        unassigned: [
          {
            name: "sda",
            path: "/dev/sda",
            kind: "hdd",
            size: 4e12,
            contents: "",
            state: "",
          } as Schema<"Disk">,
        ],
      }),
    );

    render(Harness, { props: { client: new QueryClient() } });
    expect(await screen.findByText("No Cache or Pool configured.")).toBeTruthy();

    expect(screen.queryByRole("link", { name: "Storage Settings" })).toBeNull();
    expect(screen.queryByRole("switch", { name: "Advanced" })).toBeNull();

    const tablist = screen.getByRole("tablist", { name: "Storage" });
    const tabs = within(tablist).getAllByRole("tab");
    expect(tabs.map((t) => t.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "Arrays & Subvolumes",
      "Disks & Drives 1",
      "Settings",
    ]);
    expect(tabs[0]?.getAttribute("aria-selected")).toBe("true");

    const browse = screen.getByRole("link", { name: "Browse Stack Directories" });
    expect(browse.getAttribute("href")).toBe("/storage/browse");
    expect(screen.getAllByRole("button", { name: "Create Cache or Pool" })).toHaveLength(1);
    expect(screen.getByText("No snapshot support")).toBeTruthy();
  });

  it("renders side-by-side arrays, Disks & Drives inventory, and Settings tab with StorageSettingsCard", async () => {
    const getSpy = mockApi(populatedStorage());

    render(Harness, { props: { client: new QueryClient() } });

    const arrays = await screen.findByRole("region", { name: "Arrays" });
    expect(arrays.className).toContain("xl:grid-cols-2");
    expect(within(arrays).getByRole("region", { name: "nvme" })).toBeTruthy();
    expect(within(arrays).getByRole("region", { name: "Tank" })).toBeTruthy();
    const subLink = screen.getByRole("link", { name: "media" });
    expect(subLink.getAttribute("href")).toBe("/storage/browse?path=%2Fpool%2Fmedia");
    expect(screen.getByText("System Disk")).toBeTruthy();
    expect(screen.queryByText("SN-HDD-1")).toBeNull();

    expect(screen.queryByText(/Not calculated/)).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Size" }));
    expect(screen.getByRole("tooltip", { hidden: true }).textContent).toContain("Tank: Not calculated");

    // Disks & Drives tab
    await fireEvent.click(screen.getByRole("tab", { name: /Disks & Drives/ }));
    expect(await screen.findByText("Physical Disks")).toBeTruthy();
    // A disk's rarer facts open under its row.
    expect(screen.queryByText("SN-HDD-1")).toBeNull();
    for (const [name, serial] of [["nvme0n1", "SN-NVME-1"], ["sda", "SN-HDD-1"], ["sdb", "SN-SSD-1"], ["sdd", "SN-SPARE-1"]] as const) {
      await fireEvent.click(screen.getByRole("button", { name: `Details for ${name}` }));
      expect(screen.getByText(serial)).toBeTruthy();
    }
    expect(screen.getByText("4,300")).toBeTruthy();
    expect(screen.getAllByText("Fast disk").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Storage disk").length).toBeGreaterThan(0);
    expect(screen.getByText("OldPool")).toBeTruthy();
    expect(screen.getByText("Scratch")).toBeTruthy();
    expect(screen.getByText("usb")).toBeTruthy();

    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for sda" }), { key: "Enter" });
    expect(await screen.findByRole("menuitem", { name: "Remove Disk" })).toBeTruthy();

    // Settings tab
    await fireEvent.click(screen.getByRole("tab", { name: "Settings" }));
    expect(await screen.findByText("Storage Settings")).toBeTruthy();
    expect(screen.getByLabelText("Health Check")).toBeTruthy();
    expect(screen.getByLabelText("Error Warnings")).toBeTruthy();
    expect(screen.getByText("/cache/appdata")).toBeTruthy();
    expect(getSpy).toHaveBeenCalledWith("/storage-settings");
  });

  it("explains measured sizes without showing calculation times", async () => {
    const data = populatedStorage();
    data.subvolumes[0]!.measured_at = "2026-11-16T08:00:00Z";
    mockApi(data);
    render(Harness, { props: { client: new QueryClient() } });
    await fireEvent.click(await screen.findByRole("button", { name: "Size" }));
    const help = screen.getByRole("tooltip", { hidden: true });
    expect(help.textContent).toContain("before compression");
    expect(help.textContent).not.toContain("Tank");
    expect(screen.getByRole("button", { name: "Recalculate Sizes" })).toBeTruthy();
  });

  it("mounts an unassigned partition from its dialog", async () => {
    nav.url.href = "http://localhost/storage?tab=disks";
    mockApi(populatedStorage());
    const post = vi.spyOn(api, "POST").mockImplementation((() => ok({})) as never);

    render(Harness, { props: { client: new QueryClient() } });
    await fireEvent.click(await screen.findByRole("button", { name: "Mount Scratch" }));
    await fireEvent.input(await screen.findByLabelText("Mount Point"), { target: { value: "holiday" } });
    await fireEvent.click(screen.getByLabelText("Read-only"));
    await fireEvent.click(screen.getByRole("button", { name: "Mount Partition" }));

    expect(post).toHaveBeenCalledWith("/storage/partitions/{uuid}/mount", {
      params: { path: { uuid: "p-unmounted" } },
      body: { name: "holiday", read_only: true },
    });
    await waitFor(() => expect(screen.queryByLabelText("Mount Point")).toBeNull());
  });

  it("supports ?tab=settings query parameter and keyboard navigation between tabs", async () => {
    nav.url.href = "http://localhost/storage?tab=settings";
    mockApi(populatedStorage());

    render(Harness, { props: { client: new QueryClient() } });
    expect(await screen.findByText("Storage Settings")).toBeTruthy();
    const settingsTab = screen.getByRole("tab", { name: "Settings" });
    expect(settingsTab.getAttribute("aria-selected")).toBe("true");

    await fireEvent.keyDown(settingsTab, { key: "ArrowLeft" });
    expect(screen.getByRole("tab", { name: /Disks & Drives/ }).getAttribute("aria-selected")).toBe("true");
    expect(nav.url.searchParams.get("tab")).toBe("disks");

    await fireEvent.keyDown(screen.getByRole("tab", { name: /Disks & Drives/ }), { key: "Home" });
    expect(screen.getByRole("tab", { name: "Arrays & Subvolumes" }).getAttribute("aria-selected")).toBe("true");
    expect(nav.url.searchParams.get("tab")).toBeNull();

    await fireEvent.keyDown(screen.getByRole("tab", { name: "Arrays & Subvolumes" }), { key: "End" });
    expect(screen.getByRole("tab", { name: "Settings" }).getAttribute("aria-selected")).toBe("true");
    expect(nav.url.searchParams.get("tab")).toBe("settings");
  });
});
