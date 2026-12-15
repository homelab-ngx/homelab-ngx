import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import type { ImageStatus } from "./core.ts";
import Harness from "./ImageCardHarness.test.svelte";

const img = (over: Partial<ImageStatus> = {}): ImageStatus => ({
  booted: "0.0.202611182048",
  installed: [
    { version: "0.0.202611182048", state: "booted" },
    { version: "0.0.202611181531", state: "good" },
  ],
  available: [],
  pending_reboot: false,
  core: { active: "0.0.202611182129", installed: [], available: [] },
  source: "github:example/example",
  release: { url: "", latest: "0.0.202611182129", checked_at: null },
  ...over,
});
const show = (image: ImageStatus, onStarted?: (d: import("./core.ts").CoreDeploy) => void) =>
  render(Harness, { props: { client: new QueryClient(), image, onStarted } });
const text = () => document.body.textContent ?? "";

afterEach(cleanup);

describe("ImageCard", () => {
  it("offers the newest download as one update and lists no older one", () => {
    show(img({ available: ["0.2.2", "0.1.0"], core: { active: "0.0.202611182129", installed: [], available: ["0.2.2", "0.1.0"] } }));
    expect(screen.getByRole("button", { name: "Update to 0.2.2" })).toBeTruthy();
    expect(text()).toContain("Staged");
    expect(text()).toContain("Requires reboot");
    expect(text()).not.toContain("0.1.0");
  });
  it("labels installed images by role and omits the normal count", () => {
    show(img());
    expect(text()).toContain("Up to date");
    expect(text()).toContain("OS Images");
    expect(text()).toContain("Active");
    expect(text()).toContain("Fallback");
    expect(text()).not.toContain("2 installed");
    expect(text()).not.toMatch(/\bgood\b|staged|Install\b/);
    expect(screen.queryByRole("button", { name: /^Update to/ })).toBeNull();
  });
  it("asks for the reboot when an update waits for one", () => {
    show(img({ pending_reboot: true, installed: [{ version: "0.2.2", state: "pending" }, { version: "0.0.202611182048", state: "booted" }] }));
    expect(text()).toContain("Pending reboot");
    expect(screen.getByRole("button", { name: "Reboot Host" })).toBeTruthy();
  });
  it("says a version that did not start, outside the fold", () => {
    show(img({ fell_back_from: "0.2.2", installed: [{ version: "0.2.2", state: "bad" }, { version: "0.0.202611182048", state: "booted" }] }));
    expect(text()).toContain("OS Image 0.2.2 failed to start.");
  });
  it("shows the core and the image apart, with no row for the core", () => {
    show(img());
    const field = (name: string) => [...document.querySelectorAll("dt")].find((d) => d.textContent === name)?.nextElementSibling?.textContent;
    expect(field("Live Extension")).toBe("0.0.202611182129");
    expect(field("OS Image")).toBe("0.0.202611182048");
    expect(field("Running")).toBeUndefined();
    expect(text()).not.toContain("Dashboard");
  });
  it("says whether the newest release needs a reboot before it is downloaded", () => {
    const release = (image: string) => ({ url: "", latest: "0.2.2", image, checked_at: null });
    show(img({ release: release("0.0.202611182048") }));
    expect(text()).toContain("No reboot required");
    cleanup();
    show(img({ release: release("0.2.2") }));
    expect(text()).toContain("Requires reboot");
  });
  it("offers to download when a newer release exists on the server", () => {
    show(img({ release: { url: "", latest: "0.2.2", checked_at: null } }));
    expect(text()).toContain("Update available");
    expect(screen.getByRole("button", { name: "Download 0.2.2" })).toBeTruthy();
  });
  it("hides the build without a source", () => {
    show(img({ source: "" }));
    expect(screen.queryByRole("button", { name: "Build from Main" })).toBeNull();
  });
  it("reports the returned deploy to onStarted when Check now runs", async () => {
    const returned = {
      id: 42,
      kind: "download",
      rev: "",
      version: "0.2.2",
      phase: "Up to date (0.2.2)",
      unchanged: true,
      steps: ["verify", "download", "prepare"],
      result: "healthy",
      reason: "",
      failed_units: [],
      started_at: "2026-11-27T10:00:00Z",
      finished_at: "2026-11-27T10:00:00Z",
      log: "",
    };
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: returned,
      response: new Response(null, { status: 200 }),
    } as never);
    const onStarted = vi.fn();
    try {
      show(img(), onStarted);
      await fireEvent.click(screen.getByRole("button", { name: "Check for Updates" }));
      await vi.waitFor(() => expect(onStarted).toHaveBeenCalledWith(returned));
    } finally {
      post.mockRestore();
    }
  });
  it("warns when rebooting now would interrupt a running backup", async () => {
    const get = vi.spyOn(api, "GET").mockResolvedValue({
      data: { phase: "idle", steps: [], busy: ["backup All stacks except Immich"], affected_jobs: [], frozen: [], boot_id: "b1", expected_seconds: 90 },
      response: new Response(null, { status: 200 }),
    } as never);
    try {
      show(img({ available: ["0.2.2"], core: { active: "0.0.202611182129", installed: [], available: ["0.2.2"] } }));
      await fireEvent.click(screen.getByRole("button", { name: "Update to 0.2.2" }));
      expect(text()).not.toContain("Interrupted:");
      expect(screen.getByRole("button", { name: "Update" })).toBeTruthy();

      await fireEvent.click(screen.getByLabelText("Now"));
      await vi.waitFor(() => expect(text()).toContain("backup All stacks except Immich"));
      expect(text()).toContain("Interrupted:");
      expect(screen.getByRole("button", { name: "Update Anyway" })).toBeTruthy();

      await fireEvent.click(screen.getByLabelText("At"));
      expect(text()).not.toContain("Interrupted:");
      expect(screen.getByRole("button", { name: "Update" })).toBeTruthy();
    } finally {
      get.mockRestore();
    }
  });
  it("offers Update When Jobs Finish by default for a Live Extension update during active work", async () => {
    const get = vi.spyOn(api, "GET").mockResolvedValue({
      data: {
        phase: "idle",
        steps: [],
        busy: [],
        affected_jobs: [
          { id: 4, feature: "backups", action: "backup.run", target_label: "Nightly", state: "running", impact: "backup", severity: "warning", can_cancel: true },
        ],
        frozen: [],
        boot_id: "b1",
        expected_seconds: 90,
      },
      response: new Response(null, { status: 200 }),
    } as never);
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { id: 12, job_id: 12, kind: "install", rev: "", phase: "Queued", steps: ["apply"], result: "running", reason: "", failed_units: [], started_at: "2026-12-15T18:00:00Z", finished_at: null, log: "" },
      response: new Response(null, { status: 202 }),
    } as never);
    try {
      // Live Extension-only update (no OS Image available).
      show(img({ available: [], core: { active: "0.7.0", installed: ["0.7.0"], available: ["0.7.1"] } }));
      await vi.waitFor(() => expect(get).toHaveBeenCalled());
      await fireEvent.click(screen.getByRole("button", { name: "Update to 0.7.1" }));
      await vi.waitFor(() => expect(text()).toContain("Backup Run: Nightly"));
      expect(screen.getByRole("button", { name: "Update When Jobs Finish" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Update Now" })).toBeTruthy();

      await fireEvent.click(screen.getByRole("button", { name: "Update When Jobs Finish" }));
      await vi.waitFor(() =>
        expect(post).toHaveBeenCalledWith("/system-updates/image/release", { body: { reboot: "", wait_for_jobs: true } }),
      );
    } finally {
      get.mockRestore();
      post.mockRestore();
    }
  });

  it("distinguishes running Live Extension version from pending restart and deferred pending reboot versions", () => {
    const field = (name: string) => [...document.querySelectorAll("dt")].find((d) => d.textContent === name)?.nextElementSibling?.textContent;
    show(
      img({
        booted: "0.7.0",
        core: { active: "0.7.1", running: "0.7.0", pending_restart: "0.7.1", installed: ["0.7.1", "0.7.0"], available: [] },
      }),
    );
    expect(field("Live Extension")).toBe("0.7.0");
    expect(text()).toContain("Pending restart 0.7.1");
    expect(text()).toContain("Pending restart");
    cleanup();

    show(
      img({
        booted: "0.7.0",
        pending_reboot: true,
        installed: [
          { version: "0.8.0", state: "pending" },
          { version: "0.7.0", state: "booted" },
        ],
        core: { active: "0.7.0", running: "0.7.0", pending_reboot: "0.8.0", installed: ["0.7.0"], available: ["0.8.0"] },
      }),
    );
    expect(field("Live Extension")).toBe("0.7.0");
    expect(text()).toContain("Pending reboot 0.8.0");
  });
});
