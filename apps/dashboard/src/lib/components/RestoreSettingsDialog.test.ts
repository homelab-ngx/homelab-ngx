import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api/client.ts";
import type { BrowseSnapshotDetail } from "../backups.ts";
import Harness from "./RestoreSettingsDialogHarness.test.svelte";

const snapshot = {
  destination_id: 3,
  destination_name: "Offsite",
  id: "cccc3333cccc3333",
  short_id: "cccc3333",
  kind: "server",
  time: "2026-12-01T04:00:00Z",
  backup: "Nightly",
  server_id: "s1",
  server_name: "homelab",
  core_version: "0.7.9",
  format: 1,
  newer_format: false,
  size: 4096,
  files: 1,
  skipped_folders: [],
  folders: [],
  sections: [
    { kind: "backups", count: 2 },
    { kind: "notifications", count: 1 },
    { kind: "arrays", count: 1 },
  ],
} as unknown as BrowseSnapshotDetail;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("RestoreSettingsDialog", () => {
  it("restores the picked sections and shows each section's result", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        destination_id: 3, snapshot_id: snapshot.id, server_id: "s1", server_name: "homelab", core_version: "0.7.9",
        taken_at: snapshot.time, result: "partial",
        sections: [
          { kind: "arrays", result: "restored", error: "", count: 1, kept: [],
            arrays: [{ uuid: "u1", label: "Media", outcome: "imported", error: "" }] },
          { kind: "backups", result: "failed", error: "a backup is running", count: 0, kept: [], arrays: [] },
        ],
      },
      response: new Response(),
    } as never);

    render(Harness, { props: { client: new QueryClient(), snapshot } });
    await fireEvent.click(screen.getByLabelText("Include Notification Channels"));
    await fireEvent.click(screen.getByRole("button", { name: "Restore Server Settings" }));

    await waitFor(() => expect(screen.getByText("a backup is running")).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/restore-settings", {
      params: { path: { id: 3 } },
      body: { snapshot: snapshot.id, sections: ["backups", "arrays"] },
    });
    expect(screen.getByText("Imported")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restore Server Settings" })).toBeNull();
  });

  it("refuses a snapshot from a newer core", () => {
    render(Harness, { props: { client: new QueryClient(), snapshot: { ...snapshot, newer_format: true } } });
    const btn = screen.getByRole("button", { name: "Restore Server Settings" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    expect(screen.getByRole("alert").textContent).toContain("Live Extension 0.7.9 or later");
  });
});
