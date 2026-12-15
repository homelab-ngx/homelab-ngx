import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import type { RunDetail } from "../../backups.ts";
import Harness from "./RunViewHarness.test.svelte";

const baseRun: RunDetail = {
  id: 7,
  backup_id: 1,
  backup_name: "Nightly",
  trigger: "cron",
  started_at: "2026-12-09T03:00:00Z",
  finished_at: "2026-12-09T03:18:43Z",
  result: "success",
  error: "",
  files: 42,
  bytes: 1_500_000,
  progress: null,
  steps: [
    { kind: "dumps", result: "success", count: 6, live_count: 0, started_at: "2026-12-09T03:00:00Z", finished_at: "2026-12-09T03:00:41Z", error: "" },
    { kind: "snapshots", result: "success", count: 9, live_count: 0, started_at: "2026-12-09T03:00:41Z", finished_at: "2026-12-09T03:00:42Z", error: "" },
    { kind: "copy", result: "success", count: 15, live_count: 2, started_at: "2026-12-09T03:00:42Z", finished_at: "2026-12-09T03:18:42Z", error: "" },
    { kind: "cleanup", result: "success", count: 9, live_count: 0, started_at: "2026-12-09T03:18:42Z", finished_at: "2026-12-09T03:18:43Z", error: "" },
  ],
  items: [
    {
      kind: "destination",
      destination: "Repo",
      label: "",
      path: "",
      result: "success",
      files: 42,
      bytes: 1_500_000,
      started_at: "2026-12-09T03:00:42Z",
      finished_at: "2026-12-09T03:18:42Z",
      error: "",
      note: "",
    },
    {
      kind: "folder",
      destination: "Repo",
      label: "Photos",
      path: "/pool/photos",
      result: "success",
      files: 42,
      bytes: 1_500_000,
      started_at: "2026-12-09T03:00:42Z",
      finished_at: "2026-12-09T03:18:42Z",
      error: "",
      note: "",
    },
  ],
};

const answer = (data: unknown) => ({ data, response: new Response() }) as never;
const mount = (runId = 7) => render(Harness, { props: { client: new QueryClient(), runId } });

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("RunView", () => {
  it("renders dumps, snapshots, copy with live count, and cleanup steps", async () => {
    vi.spyOn(api, "GET").mockResolvedValue(answer(baseRun));
    mount();
    await waitFor(() => expect(screen.getByText("Snapshots Deleted")).toBeTruthy());

    const rows = screen.getByLabelText("Run steps").querySelectorAll("tbody tr");
    expect(rows.length).toBe(4);
    expect(rows[0]!.textContent).toContain("Dumps");
    expect(rows[0]!.textContent).toContain("6 stacks");
    expect(rows[0]!.textContent).toContain("41 s");
    expect(rows[0]!.textContent).toContain("Completed");

    expect(rows[1]!.textContent).toContain("Snapshots");
    expect(rows[1]!.textContent).toContain("9");
    expect(rows[1]!.textContent).toContain("1 s");

    expect(rows[2]!.textContent).toContain("Copy");
    expect(rows[2]!.textContent).toContain("15 directories, 2 live");
    expect(rows[2]!.textContent).toContain("18 min");

    expect(rows[3]!.textContent).toContain("Snapshots Deleted");
    expect(rows[3]!.textContent).toContain("1 s");
  });

  it("hides the live suffix when every folder was snapshotted, and hides steps on legacy runs", async () => {
    const allSnapshotted: RunDetail = {
      ...baseRun,
      steps: [{ kind: "copy", result: "success", count: 3, live_count: 0, started_at: "2026-12-09T03:00:00Z", finished_at: "2026-12-09T03:01:00Z", error: "" }],
    };
    vi.spyOn(api, "GET").mockResolvedValue(answer(allSnapshotted));
    mount();
    await waitFor(() => expect(screen.getByLabelText("Run steps")).toBeTruthy());
    const copyRow = screen.getByLabelText("Run steps").querySelector("tbody tr")!;
    expect(copyRow.textContent).toContain("3 directories");
    expect(copyRow.textContent).not.toContain("live");

    cleanup();
    vi.spyOn(api, "GET").mockResolvedValue(answer({ ...baseRun, steps: [] }));
    mount(8);
    await waitFor(() => expect(screen.getByText("Photos")).toBeTruthy());
    expect(screen.queryByLabelText("Run steps")).toBeNull();
  });
});
