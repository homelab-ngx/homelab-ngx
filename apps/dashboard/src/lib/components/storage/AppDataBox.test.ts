import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schema } from "../../api/client.ts";
import AppDataBox from "./AppDataBox.svelte";

const cachePool: Schema<"Pool"> = {
  uuid: "u-cache",
  label: "App data",
  role: "cache",
  state: "mounted",
  mountdir: "/cache",
  mount_path: "/cache",
  auto_mount: true,
  data_replicas: 1,
  metadata_replicas: 1,
  disks: [],
} as unknown as Schema<"Pool">;

const configured: Schema<"AppDataStatus"> = {
  path: "/cache/appdata",
  pool_uuid: cachePool.uuid,
  pool_label: cachePool.label,
  pool_role: "cache",
  folder: "appdata",
  mounted: true,
  stacks_on_app_data: 3,
  stacks_on_system: 0,
};

afterEach(cleanup);

describe("AppDataBox", () => {
  it("shows only the green glyph by default and puts the snapshot note in its tooltip", async () => {
    render(AppDataBox, {
      props: { appData: configured, pools: [cachePool], onSetup: vi.fn() },
    });

    expect(screen.queryByText(/snapshotted before backups/i)).toBeNull();
    const mark = screen.getByRole("img", { name: "Snapshotted before backups" });
    const trigger = mark.parentElement as HTMLElement;
    await fireEvent.focus(trigger);
    expect(await screen.findByText("Snapshotted before backups")).toBeTruthy();
  });

  it("shows a no snapshot support warning when app data is on the system disk", () => {
    render(AppDataBox, {
      props: {
        appData: { stacks_on_app_data: 0, stacks_on_system: 2, suggested_pool_uuid: cachePool.uuid },
        pools: [cachePool],
        onSetup: vi.fn(),
      },
    });

    expect(screen.getByText("no snapshot support")).toBeTruthy();
    expect(screen.queryByText("system disk")).toBeNull();
    expect(screen.getByText("App data is on the system disk. Backups cannot snapshot it.")).toBeTruthy();
  });

  it("keeps bad state pills when the array is unmounted or read-only", () => {
    render(AppDataBox, {
      props: { appData: { ...configured, mounted: false }, pools: [cachePool], onSetup: vi.fn() },
    });
    expect(screen.getByText("not mounted")).toBeTruthy();

    cleanup();
    render(AppDataBox, {
      props: { appData: { ...configured, read_only: true }, pools: [cachePool], onSetup: vi.fn() },
    });
    expect(screen.getByText("read-only")).toBeTruthy();
  });
});
