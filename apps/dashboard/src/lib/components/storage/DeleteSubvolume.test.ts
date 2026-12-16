import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import Harness from "./DeleteSubvolumeHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const path = "/pool/media";
const identity = "pool-id/42";
const preview = { identity, files: 2, bytes: 5300, non_empty: true, snapshots: true };
const ok = (data: unknown) => ({ data, response: new Response() }) as never;
const blocked = {
  error: { code: "subvolume_blocked", detail: "Remove /pool/media from backup Daily first." },
  response: new Response(null, { status: 409 }),
} as never;
const button = { name: "Delete" };
const consent = { name: "DELETE ALL DATA" };

it("deletes an empty subvolume without authorizing data loss", async () => {
  vi.spyOn(api, "GET").mockResolvedValue(ok({ identity, files: 0, bytes: 0, non_empty: false, snapshots: false }));
  const del = vi.spyOn(api, "DELETE").mockResolvedValue(ok(undefined));
  const onClose = vi.fn();
  render(Harness, { props: { onClose } });
  await fireEvent.click(await screen.findByRole("button", button));
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(del).toHaveBeenCalledWith("/storage/subvolume", { params: { query: { path, identity, delete_all_data: false } } });
  await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
});

it("requires consent, shows retained space and withdraws deletion on an execution refusal", async () => {
  vi.spyOn(api, "GET").mockResolvedValue(ok(preview));
  const del = vi.spyOn(api, "DELETE").mockResolvedValue(blocked);
  render(Harness, { props: { onClose: vi.fn() } });
  const box = await screen.findByRole("checkbox", consent);
  const remove = screen.getByRole("button", button);
  expect(screen.getByText("2")).toBeTruthy();
  expect(screen.getByText("5.3 KB")).toBeTruthy();
  expect(screen.getByText(/cannot undo/)).toBeTruthy();
  expect(screen.getByText(/will not be freed/)).toBeTruthy();
  expect(remove).toHaveProperty("disabled", true);
  await fireEvent.click(box);
  expect(remove).toHaveProperty("disabled", false);
  await fireEvent.click(remove);
  expect((await screen.findByRole("alert")).textContent).toContain("backup Daily");
  expect(del).toHaveBeenCalledWith("/storage/subvolume", { params: { query: { path, identity, delete_all_data: true } } });
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByRole("button", button)).toBeNull();
});

it("requires consent even with only empty directories", async () => {
  vi.spyOn(api, "GET").mockResolvedValue(ok({ ...preview, files: 0, bytes: 0, snapshots: false }));
  render(Harness, { props: { onClose: vi.fn() } });
  expect(await screen.findByRole("checkbox", consent)).toBeTruthy();
  expect(screen.getByRole("button", button)).toHaveProperty("disabled", true);
});

it("offers no deletion while checking or when a dependency blocks it", async () => {
  vi.spyOn(api, "GET").mockResolvedValue(blocked);
  render(Harness, { props: { onClose: vi.fn() } });
  expect(screen.queryByRole("button", button)).toBeNull();
  expect((await screen.findByRole("alert")).textContent).toContain("backup Daily");
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByRole("button", button)).toBeNull();
  expect(screen.getByRole("button", { name: "Close" })).toBeTruthy();
});
