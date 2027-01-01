import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema } from "../../api/client.ts";
import Harness from "./SubvolumeProfileHarness.test.svelte";

const TB = 1e12;
const GB = 1e9;
const done = { data: undefined, response: new Response(null, { status: 204 }) } as never;

const disk = (name: string, kind: "ssd" | "hdd", bcachefs_label: string, used?: number) =>
  ({
    name,
    path: `/dev/${name}`,
    kind,
    bcachefs_label,
    size: kind === "ssd" ? TB : 4 * TB,
    model: "Disk",
    friendly_name: "Disk",
    state: "rw",
    ...(used !== undefined ? { usage: { size_bytes: kind === "ssd" ? TB : 4 * TB, used_bytes: used, used_percent: Math.round((used / (kind === "ssd" ? TB : 4 * TB)) * 100) } } : {}),
  }) as Schema<"Disk">;

const tieredPool = (over: Partial<Schema<"Pool">> = {}): Schema<"Pool"> =>
  ({
    uuid: "u-1",
    label: "Pool",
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
    disks: [disk("sda", "hdd", "hdd.hdd1", 1.2 * TB), disk("sdb", "ssd", "ssd.ssd1", 920 * GB), disk("sdc", "hdd", "hdd.hdd2", 1.1 * TB)],
    usage: {
      total_bytes: 9 * TB,
      used_bytes: 2.3 * TB,
      available_bytes: 6.7 * TB,
      used_percent: 25.5,
      cached_bytes: 846 * GB,
      reconcile_metadata_bytes: 4.89 * GB,
    },
    ...over,
  }) as Schema<"Pool">;

afterEach(cleanup);

describe("SubvolumeProfileDialog", () => {
  it("saves profile and copy changes, warning on 1 copy and SSD spill", async () => {
    const patch = vi.spyOn(api, "PATCH").mockResolvedValue(done);
    const onClose = vi.fn();
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          pool: tieredPool(),
          subvolume: { id: "256", path: "/pool/media", used_bytes: -1, profile: "cached" },
          onClose,
        },
      });

      const save = screen.getByRole("button", { name: "Save" });
      expect(save).toHaveProperty("disabled", true);

      await fireEvent.click(screen.getByRole("radio", { name: /Hot/ }));
      expect(screen.getByText("The array stores additional copies on HDDs.")).toBeTruthy();

      await fireEvent.click(screen.getByRole("radio", { name: /^1$/ }));
      expect(screen.getByText("No disk redundancy for this subvolume.")).toBeTruthy();
      expect(screen.queryByText("The array stores additional copies on HDDs.")).toBeNull();

      await fireEvent.click(save);
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(patch).toHaveBeenCalledWith("/storage/subvolume", {
        body: { path: "/pool/media", profile: "hot", copies: 1 },
      });
    } finally {
      patch.mockRestore();
    }
  });

  it("hides placement on untiered pools and preserves custom targets when changing copies", async () => {
    const patch = vi.spyOn(api, "PATCH").mockResolvedValue(done);
    const onClose = vi.fn();
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          pool: tieredPool(),
          subvolume: { id: "257", path: "/pool/custom", used_bytes: -1, profile: "custom", data_replicas: 1 },
          onClose,
        },
      });
      expect(screen.getByText("Custom bcachefs targets are set.")).toBeTruthy();

      await fireEvent.click(screen.getByRole("radio", { name: /2\s*Default/ }));
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(patch).toHaveBeenCalledWith("/storage/subvolume", {
        body: { path: "/pool/custom", copies: 0 },
      });
    } finally {
      patch.mockRestore();
    }

    cleanup();
    const untiered = tieredPool({
      foreground_target: "",
      promote_target: "",
      background_target: "",
      metadata_target: "",
      disks: [disk("nvme0n1", "ssd", "nvme.a"), disk("nvme1n1", "ssd", "nvme.b")],
    });
    render(Harness, {
      props: {
        client: new QueryClient(),
        pool: untiered,
        subvolume: { id: "258", path: "/pool/db", used_bytes: -1 },
      },
    });
    expect(screen.queryByRole("radio", { name: /Hot/ })).toBeNull();
    expect(screen.getByRole("radio", { name: /^1$/ })).toBeTruthy();
  });
});

describe("PoolBox stats and PhysicalDisksBox disk details", () => {
  it("keeps the SSD requirement visible when usage details are closed", async () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        pool: tieredPool(),
      },
    });

    const summary = screen.getByText("Usage Details").closest("summary")!;
    expect(summary.parentElement).toHaveProperty("open", false);
    const warning = screen.getByRole("button", { name: "Metadata copies need 1 more SSD" });
    expect(warning.closest("details")).toBeNull();
    await fireEvent.click(warning);
    expect(screen.getByRole("tooltip", { hidden: true }).textContent).toContain("This array has 1 of the 2 required.");
    await fireEvent.keyDown(warning, { key: "Escape" });
    await fireEvent.click(summary);
    expect(summary.parentElement).toHaveProperty("open", true);
    expect(screen.getByText("846 GB")).toBeTruthy();
    expect(screen.getByText("4.9 GB")).toBeTruthy();
  });

  it("keeps disk faults visible during removal with details closed", () => {
    const pool = tieredPool({
      operation: { kind: "remove", disk: "/dev/sda", phase: "moving", started_at: "", left_bytes: GB, total_bytes: TB },
    });
    pool.disks[0]!.health = { passed: true, bad_sectors: 8, checked_at: "", power_on_hours: 200, temperature_c: 34 };
    render(Harness, { props: { client: new QueryClient(), pool, view: "disks" } });
    expect(screen.getByText("8 bad sectors")).toBeTruthy();
    expect(screen.getByRole("progressbar")).toBeTruthy();
  });

  it("shows per-disk labels, usage, spare disks, and Remove Disk in PhysicalDisksBox", async () => {
    const onRemoveDisk = vi.fn();
    render(Harness, {
      props: {
        client: new QueryClient(),
        pool: tieredPool(),
        view: "disks",
        spare: [{ ...disk("sdd", "hdd", ""), serial: "SN-SPARE", contents: "" }],
        onRemoveDisk,
      },
    });

    expect(screen.getByText(/920 GB/)).toBeTruthy();
    expect(screen.getByText("· 92%")).toBeTruthy();
    for (const details of screen.getAllByRole("button", { name: /^Details for/ })) await fireEvent.click(details);
    expect(screen.getByText("hdd.hdd1")).toBeTruthy();
    expect(screen.getByText("ssd.ssd1")).toBeTruthy();
    expect(screen.getByText("SN-SPARE")).toBeTruthy();
    expect(screen.getAllByText("Spare").length).toBeGreaterThan(0);

    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for sdb" }), { key: "Enter" });
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Remove Disk" }));
    expect(onRemoveDisk).toHaveBeenCalledTimes(1);
  });

  it("places Rename inside the array card's overflow menu", async () => {
    const onRename = vi.fn();
    render(Harness, {
      props: {
        client: new QueryClient(),
        pool: tieredPool({ label: "Tank" }),
        onRename,
      },
    });

    expect(screen.queryByRole("button", { name: /^Rename/ })).toBeNull();
    const trigger = screen.getByRole("button", { name: "More actions for Tank" });
    await fireEvent.keyDown(trigger, { key: "Enter" });
    const item = await screen.findByRole("menuitem", { name: "Rename Pool" });
    await fireEvent.click(item);
    expect(onRename).toHaveBeenCalledTimes(1);

    cleanup();
    const onCacheRename = vi.fn();
    render(Harness, {
      props: {
        client: new QueryClient(),
        pool: tieredPool({ label: "App data", role: "cache", mountdir: "/cache", mount_path: "/cache" }),
        busy: true,
        onRename: onCacheRename,
      },
    });
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for App data" }), { key: "Enter" });
    const cacheItem = await screen.findByRole("menuitem", { name: "Rename Cache" });
    expect(cacheItem.getAttribute("aria-disabled")).toBe("true");
  });
});
