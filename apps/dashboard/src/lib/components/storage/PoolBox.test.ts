import { cleanup, render, screen } from "@testing-library/svelte";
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
  advanced: false,
  busy: false,
  mounting: false,
  appDataPath,
  onMount: vi.fn(),
  onRename: vi.fn(),
  onAutoMount: vi.fn(),
  onAddDisk: vi.fn(),
  onRemoveDisk: vi.fn(),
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
    expect(screen.getByText("unmounted")).toBeTruthy();
    expect(screen.queryByTitle("Mounted")).toBeNull();
    cleanup();
    render(PoolBox, { props: props(pool({ read_only: true })) });
    expect(screen.getByText("read-only")).toBeTruthy();
    expect(screen.queryByTitle("Mounted")).toBeNull();
  });

  it("tags the array that holds app data, and only that one", () => {
    render(PoolBox, { props: props(pool(), "/cache/appdata") });
    expect(screen.getByText("App Data")).toBeTruthy();
    cleanup();
    render(PoolBox, { props: props(pool()) });
    expect(screen.queryByText("App Data")).toBeNull();
  });
});
