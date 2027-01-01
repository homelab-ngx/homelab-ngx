import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schema } from "../../api/client.ts";
import PoolBox from "./PoolBoxHarness.test.svelte";

const pool = (over: Partial<Schema<"Pool">> = {}): Schema<"Pool"> =>
  ({
    uuid: "u-cache",
    label: "nvme",
    role: "cache",
    state: "mounted",
    mountdir: "/cache",
    mount_path: "/cache",
    auto_mount: true,
    data_replicas: 1,
    metadata_replicas: 1,
    disks: [],
    ...over,
  }) as unknown as Schema<"Pool">;

const props = (p: Schema<"Pool">, appDataPath?: string) => ({
  pool: p,
  folders: [],
  busy: false,
  mounting: false,
  appDataPath,
  onMount: vi.fn(),
  onRename: vi.fn(),
  onAutoMount: vi.fn(),
  onAddDisk: vi.fn(),
  onUnmount: vi.fn(),
  onDelete: vi.fn(),
  onEndRemoval: vi.fn(),
});

afterEach(cleanup);

describe("PoolBox", () => {
  it("marks a mounted array by the glyph before its path, without the word", () => {
    render(PoolBox, { props: props(pool()) });
    const path = screen.getByTitle("Mounted");
    expect(path.textContent?.replace(/\s+/g, " ").trim()).toBe("Mounted at/cache");
    expect(screen.queryByText("mounted")).toBeNull();
  });

  it("names an unmounted or read-only array's state in words", () => {
    render(PoolBox, { props: props(pool({ state: "unmounted" })) });
    expect(screen.getByText("Unmounted")).toBeTruthy();
    expect(screen.queryByTitle("Mounted")).toBeNull();
    cleanup();
    render(PoolBox, { props: props(pool({ read_only: true })) });
    expect(screen.getByText("Read-only")).toBeTruthy();
    expect(screen.queryByTitle("Mounted")).toBeNull();
  });

  it("tags the array that holds app data, and only that one", () => {
    render(PoolBox, { props: props(pool(), "/cache/appdata") });
    expect(screen.getByText("App Data")).toBeTruthy();
    cleanup();
    render(PoolBox, { props: props(pool()) });
    expect(screen.queryByText("App Data")).toBeNull();
  });

  it("renders compact summary with segment breakdown, Manage menu items, and View Disks action", async () => {
    const base = props(
      pool({
        data_replicas: 2,
        disks: [
          { name: "nvme0n1", path: "/dev/nvme0n1", kind: "ssd", size: 2e12, state: "rw" },
          { name: "sda", path: "/dev/sda", kind: "hdd", size: 8e12, state: "rw" },
        ] as Schema<"Disk">[],
        usage: { total_bytes: 8e12, used_bytes: 2e12, available_bytes: 6e12, used_percent: 25 },
      }),
    );
    const onViewDisks = vi.fn();
    render(PoolBox, {
      props: {
        ...base,
        folders: [{ id: "1", path: "/cache/media", used_bytes: 5e11 }],
        onViewDisks,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Copies" }));
    expect(screen.getByRole("tooltip", { hidden: true }).textContent).toContain("each data block");
    expect(screen.getByText("Cache")).toBeTruthy();
    expect(screen.getByText("2 disks (1 SSD, 1 HDD)")).toBeTruthy();
    expect(screen.getByTitle("media · 500 GB")).toBeTruthy();
    expect(screen.queryByText("media")).toBeNull();
    expect(screen.queryByText("Usage Details")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "View Disks" }));
    expect(onViewDisks).toHaveBeenCalledTimes(1);

    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for nvme" }), { key: "Enter" });
    expect(await screen.findByRole("menuitem", { name: "Rename Cache" })).toBeTruthy();
    expect(screen.getByRole("menuitemcheckbox", { name: "Mount at Startup" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("menuitem", { name: "Add Disk" }));
    expect(base.onAddDisk).toHaveBeenCalledTimes(1);
  });
});
