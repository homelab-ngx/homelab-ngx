import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema } from "../../api/client.ts";
import Harness from "./PoolDialogsHarness.test.svelte";

const disk = (name: string, kind: "ssd" | "hdd", contents = "") =>
  ({ name, path: `/dev/${name}`, kind, contents, size: 4e12, model: "Disk", friendly_name: "Disk" }) as Schema<"Disk">;
const done = { data: {}, response: new Response(null, { status: 201 }) } as never;

afterEach(cleanup);

describe("CreatePoolDialog", () => {
  it("makes a Pool from the ticked disks, with as many copies as they allow", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue(done);
    const onClose = vi.fn();
    try {
      render(Harness, { props: { client: new QueryClient(), spare: [disk("sdb", "hdd"), disk("sdc", "hdd"), disk("sda", "ssd")], pools: [{ mount_path: "/pool", mountdir: "/pool" }], onClose } });
      const create = screen.getByRole("button", { name: "Create Pool" });
      expect(screen.getByText("/pool2")).toBeTruthy();
      await fireEvent.input(screen.getByLabelText("Label (optional)"), { target: { value: "Vault" } });
      expect(create).toHaveProperty("disabled", true);
      expect(screen.getByText("Pick at least one disk.")).toBeTruthy();
      expect(screen.getByRole("radio", { name: "2" })).toHaveProperty("disabled", true);

      await fireEvent.click(screen.getByRole("checkbox", { name: /sdb/ }));
      expect(screen.getByText("A disk failure can cause data loss. Use two copies or back up critical data.")).toBeTruthy();
      await fireEvent.click(screen.getByRole("checkbox", { name: /sda/ }));
      expect(screen.queryByText(/disk failure can cause data loss/)).toBeNull();
      expect(screen.getByText("Fast disks: 1 SSD · Storage disks: 1 HDD")).toBeTruthy();
      // Two disks: a Pool keeps two copies unless changed; switching to 1 copy warns again.
      expect(screen.getByRole("radio", { name: "2" })).toHaveProperty("checked", true);
      await fireEvent.click(screen.getByRole("radio", { name: "1" }));
      expect(screen.getByText("A disk failure can cause data loss. Use two copies or back up critical data.")).toBeTruthy();
      await fireEvent.click(screen.getByRole("radio", { name: "2" }));
      expect(screen.queryByText(/disk failure can cause data loss/)).toBeNull();
      await fireEvent.click(create);
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(post).toHaveBeenCalledWith("/storage/pools", {
        body: { role: "pool", label: "Vault", disks: ["/dev/sdb", "/dev/sda"], copies: 2, confirm: undefined },
      });
    } finally {
      post.mockRestore();
    }
  });

  it("makes a Cache with one copy and warns of an HDD in it", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue(done);
    try {
      render(Harness, { props: { client: new QueryClient(), spare: [disk("nvme0n1p4", "ssd"), disk("sdb", "hdd")], onClose: () => {} } });
      await fireEvent.click(screen.getByRole("radio", { name: /Cache/ }));
      expect(screen.getByText("/cache")).toBeTruthy();
      await fireEvent.click(screen.getByRole("checkbox", { name: /nvme0n1p4/ }));
      await fireEvent.click(screen.getByRole("checkbox", { name: /sdb/ }));
      expect(screen.getByText("An HDD is slow for app data. A Cache is meant for SSDs.")).toBeTruthy();
      expect(screen.getByRole("radio", { name: "1" })).toHaveProperty("checked", true);
      await fireEvent.click(screen.getByRole("button", { name: "Create Cache" }));
      await vi.waitFor(() => expect(post).toHaveBeenCalled());
      expect(post).toHaveBeenCalledWith("/storage/pools", {
        body: { role: "cache", label: undefined, disks: ["/dev/nvme0n1p4", "/dev/sdb"], copies: 1, confirm: undefined },
      });
    } finally {
      post.mockRestore();
    }
  });

  it("erases a disk with contents only once the label is typed, the default one when none is given", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue(done);
    try {
      render(Harness, { props: { client: new QueryClient(), spare: [disk("sdg", "hdd", 'ext4 "Data"')], initial: ["/dev/sdg"], onClose: () => {} } });
      expect(screen.getByRole("checkbox", { name: /sdg/ })).toHaveProperty("checked", true);
      const create = screen.getByRole("button", { name: "Erase and Create" });
      expect(screen.getByText("Everything on sdg will be permanently erased.")).toBeTruthy();
      expect(create).toHaveProperty("disabled", true);
      await fireEvent.input(screen.getByLabelText("Type Pool to confirm"), { target: { value: "Pool" } });
      await fireEvent.click(create);
      await vi.waitFor(() => expect(post).toHaveBeenCalled());
      expect(post).toHaveBeenCalledWith("/storage/pools", { body: { role: "pool", label: undefined, disks: ["/dev/sdg"], copies: 1, confirm: "Pool" } });
    } finally {
      post.mockRestore();
    }
  });

  it("refuses a tenth array of a role before asking the daemon", async () => {
    const pools = ["/pool", "/pool2", "/pool3", "/pool4", "/pool5", "/pool6", "/pool7", "/pool8", "/pool9"].map((p) => ({ mount_path: p, mountdir: p }));
    render(Harness, { props: { client: new QueryClient(), spare: [disk("sdb", "hdd")], pools, onClose: () => {} } });
    await fireEvent.click(screen.getByRole("checkbox", { name: /sdb/ }));
    expect(screen.getByText("All nine Pool mount points are taken.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Create Pool" })).toHaveProperty("disabled", true);
    await fireEvent.click(screen.getByRole("radio", { name: /Cache/ }));
    expect(screen.getByRole("button", { name: "Create Cache" })).toHaveProperty("disabled", false);
  });
});

describe("DeletePoolDialog", () => {
  const pool = { uuid: "u-1", role: "pool", label: "vault", mount_path: "/pool", disks: [disk("sdb", "hdd"), disk("sdc", "hdd")] } as Schema<"Pool">;

  it("deletes once the Pool's label is typed", async () => {
    const del = vi.spyOn(api, "DELETE").mockResolvedValue(done);
    const onClose = vi.fn();
    try {
      render(Harness, { props: { client: new QueryClient(), pool, onClose } });
      const button = screen.getByRole("button", { name: "Erase and Delete" });
      await fireEvent.input(screen.getByLabelText("Type vault to confirm"), { target: { value: "vaul" } });
      expect(button).toHaveProperty("disabled", true);
      await fireEvent.input(screen.getByLabelText("Type vault to confirm"), { target: { value: "vault" } });
      await fireEvent.click(button);
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(del).toHaveBeenCalledWith("/storage/pools/{uuid}", { params: { path: { uuid: "u-1" }, query: { confirm: "vault" } } });
    } finally {
      del.mockRestore();
    }
  });

  it("names the stacks that use the pool and offers no delete", () => {
    render(Harness, { props: { client: new QueryClient(), pool, users: ["Photos", "Media"], onClose: () => {} } });
    expect(screen.getByText("These stacks use the Pool: Photos, Media. Move or remove them first.")).toBeTruthy();
    expect(screen.queryByLabelText("Type vault to confirm")).toBeNull();
    expect(screen.getByRole("button", { name: "Erase and Delete" })).toHaveProperty("disabled", true);
  });
});

describe("ImportDialog", () => {
  const found = (over: Partial<Schema<"Found">> = {}) =>
    ({
      uuid: "f-1",
      fs_label: "tank",
      disks: [disk("sdf", "hdd"), disk("sdg", "hdd")],
      missing: [],
      encrypted: false,
      data_replicas: 2,
      compression: "lz4",
      tiered: false,
      size: 8e12,
      state: "unmounted",
      mountdir: "",
      ...over,
    }) as Schema<"Found">;

  it("imports with the role and label picked, at the role's next mount path", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue(done);
    const onClose = vi.fn();
    try {
      render(Harness, { props: { client: new QueryClient(), found: found(), pools: [{ mount_path: "/pool", mountdir: "/pool" }], onClose } });
      expect(screen.getByText("/pool2")).toBeTruthy();
      expect(screen.getByText("/cache")).toBeTruthy();
      await fireEvent.click(screen.getByRole("radio", { name: /Cache/ }));
      expect(screen.getByText("An HDD is slow for app data. A Cache is meant for SSDs.")).toBeTruthy();
      await fireEvent.input(screen.getByLabelText("Label (optional)"), { target: { value: "Tank" } });
      await fireEvent.click(screen.getByRole("button", { name: "Import as Cache" }));
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(post).toHaveBeenCalledWith("/storage/import", { body: { uuid: "f-1", role: "cache", label: "Tank" } });
    } finally {
      post.mockRestore();
    }
  });

  it("names a missing member and does not import", () => {
    render(Harness, { props: { client: new QueryClient(), found: found({ missing: ["sdh"] }), onClose: () => {} } });
    expect(screen.getByText("A member is missing: sdh. Plug in every disk to import.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Import as Pool" })).toHaveProperty("disabled", true);
  });

  it("refuses an encrypted file system", () => {
    render(Harness, { props: { client: new QueryClient(), found: found({ encrypted: true }), onClose: () => {} } });
    expect(screen.getByText("The file system is encrypted, which is not supported yet.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Import as Pool" })).toHaveProperty("disabled", true);
  });
});

describe("RenameArrayDialog", () => {
  it("changes only the label", async () => {
    const patch = vi.spyOn(api, "PATCH").mockResolvedValue(done);
    const onClose = vi.fn();
    try {
      const pool = { uuid: "u-1", role: "cache", label: "Cache", mount_path: "/cache", disks: [] } as unknown as Schema<"Pool">;
      render(Harness, { props: { client: new QueryClient(), pool, rename: true, onClose } });
      const button = screen.getByRole("button", { name: "Rename" });
      expect(button).toHaveProperty("disabled", true);
      await fireEvent.input(screen.getByLabelText("Label"), { target: { value: "App data " } });
      await fireEvent.click(button);
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(patch).toHaveBeenCalledWith("/storage/pools/{uuid}", { params: { path: { uuid: "u-1" } }, body: { label: "App data" } });
    } finally {
      patch.mockRestore();
    }
  });
});
