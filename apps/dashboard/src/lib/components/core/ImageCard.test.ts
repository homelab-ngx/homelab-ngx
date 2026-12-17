import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema } from "#lib/api/client.ts";
import type { ReleaseNote } from "./changelog.ts";
import type { CoreDeploy, ImageStatus } from "./core.ts";
import Harness from "./ImageCardHarness.test.svelte";

const img = (over: Partial<ImageStatus> = {}): ImageStatus => ({
  booted: "0.7.12",
  installed: [
    { version: "0.7.12", state: "booted" },
    { version: "0.7.10", state: "good" },
  ],
  available: [],
  pending_reboot: false,
  core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18", "0.7.17"], available: [] },
  source: "github:example/example",
  release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: "2026-12-15T10:42:00Z" },
  ...over,
});

const sampleNotes: ReleaseNote[] = [
  {
    version: "0.7.19",
    date: "2026-12-15",
    changes: [
      { area: "dashboard", text: "Show which jobs are waiting for a backup to finish." },
      { area: "image", text: "Fix a startup delay on hosts with USB disks." },
    ],
    url: "https://github.com/homelab-ngx/homelab-ngx/releases/tag/v0.7.19",
  },
  {
    version: "0.7.18",
    date: "2026-12-12",
    changes: [{ area: "dashboard", text: "Show the active Live Extension version after a restart." }],
    url: "https://github.com/homelab-ngx/homelab-ngx/releases/tag/v0.7.18",
  },
  {
    version: "0.7.17",
    date: "2026-12-10",
    changes: [{ area: "storage", text: "Show free space before adding a disk to a pool." }],
  },
];

const show = (
  image: ImageStatus,
  opts: {
    releases?: readonly ReleaseNote[];
    deploy?: CoreDeploy;
    queuedUpdate?: Schema<"Job">;
    busy?: boolean;
    onStarted?: (d: CoreDeploy) => void;
    onChecked?: (st: ImageStatus) => void;
    onReboot?: () => void;
  } = {},
) => render(Harness, { props: { client: new QueryClient(), image, ...opts } });

const text = () => document.body.textContent ?? "";

afterEach(cleanup);

describe("ImageCard", () => {
  it("shows Up to date, component versions, Release Notes after Versions on This Host, and default Check for Updates when current", () => {
    show(img(), { releases: sampleNotes });
    expect(text()).toContain("Up to date");
    expect(text()).toContain("Live Extension");
    expect(text()).toContain("0.7.18");
    expect(text()).toContain("OS Image");
    expect(text()).toContain("0.7.12");
    expect(text()).toContain("Show the active Live Extension version after a restart.");
    expect(text()).toContain("Versions on This Host");
    expect(text()).toContain("Earlier Releases");
    const checkBtn = screen.getByRole("button", { name: "Check for Updates" });
    expect(checkBtn).toBeTruthy();
    expect(checkBtn.className).not.toContain("btn-primary");
    expect(screen.queryByRole("button", { name: /^Update to/ })).toBeNull();
    expect(screen.queryByLabelText("Time of the automatic update")).toBeNull();

    const versionsOnHost = screen.getByText("Versions on This Host");
    const releaseNote = screen.getByText("Show the active Live Extension version after a restart.");
    expect(versionsOnHost.compareDocumentPosition(releaseNote) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("hides automatic update time when off and shows inline max-w-36 input when on", () => {
    show(img({ auto_install_at: "" }));
    expect(screen.queryByLabelText("Time of the automatic update")).toBeNull();
    cleanup();

    show(img({ auto_install_at: "04:00" }));
    const timeInput = screen.getByLabelText("Time of the automatic update") as HTMLInputElement;
    expect(timeInput.value).toBe("04:00");
    expect(timeInput.className).toContain("max-w-36");
  });

  it("calls check-only endpoint without starting a download on Check for Updates", async () => {
    const updated = img({ release: { url: "", latest: "0.7.19", image: "0.7.19", checked_at: "2026-12-15T10:50:00Z" } });
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: updated,
      response: new Response(null, { status: 200 }),
    } as never);
    const onChecked = vi.fn();
    try {
      show(img(), { releases: sampleNotes, onChecked });
      await fireEvent.click(screen.getByRole("button", { name: "Check for Updates" }));
      await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/system-updates/image/check"));
      expect(onChecked).toHaveBeenCalledWith(updated);
      expect(post).not.toHaveBeenCalledWith("/system-updates/image/download", expect.anything());
    } finally {
      post.mockRestore();
    }
  });

  it("shows release hero, changelog, reboot indicator, and pins displayed version on Update click", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        id: 10,
        kind: "download",
        rev: "",
        version: "0.7.19",
        phase: "Verify signature",
        step: "verify",
        steps: ["verify", "download", "prepare"],
        result: "running",
        reason: "",
        failed_units: [],
        started_at: "2026-12-15T10:50:00Z",
        finished_at: null,
        log: "",
      },
      response: new Response(null, { status: 202 }),
    } as never);
    const onStarted = vi.fn();
    try {
      show(img({ release: { url: "", latest: "0.7.19", image: "0.7.19", checked_at: "2026-12-15T10:42:00Z" } }), {
        releases: sampleNotes,
        onStarted,
      });
      expect(text()).toContain("Homelab-ngx v0.7.19");
      expect(text()).toContain("Update available");
      expect(text()).toContain("Reboot required");
      const incomingNote = screen.getByText("Show which jobs are waiting for a backup to finish.");
      const versionsHeading = screen.getByRole("heading", { name: "Versions" });
      expect(incomingNote.compareDocumentPosition(versionsHeading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      const cta = screen.getByRole("button", { name: "Update to v0.7.19" });
      expect(cta.className).toContain("btn-primary");
      await fireEvent.click(cta);
      await vi.waitFor(() =>
        expect(post).toHaveBeenCalledWith("/system-updates/image/download", { body: { version: "0.7.19" } }),
      );
      expect(onStarted).toHaveBeenCalled();
    } finally {
      post.mockRestore();
    }
  });

  it("shows No reboot required for a Live Extension-only release and keeps OS Image Up to date", () => {
    show(img({ release: { url: "", latest: "0.7.19", image: "0.7.12", checked_at: "2026-12-15T10:42:00Z" } }), {
      releases: sampleNotes,
    });
    expect(text()).toContain("Homelab-ngx v0.7.19");
    expect(text()).toContain("No reboot required");
    expect(text()).toContain("Available 0.7.19");
    expect(text()).toContain("Up to date");
  });

  it("shows downloading and staging progress inline inside the release hero card", () => {
    const downloading: CoreDeploy = {
      id: 21,
      kind: "download",
      rev: "",
      version: "0.7.19",
      phase: "Download",
      step: "download",
      steps: ["verify", "download", "prepare"],
      result: "running",
      reason: "",
      failed_units: [],
      started_at: new Date(Date.now() - 38_000).toISOString(),
      finished_at: null,
      log: "",
    };
    show(img({ release: { url: "", latest: "0.7.19", image: "0.7.19", checked_at: "2026-12-15T10:42:00Z" } }), {
      releases: sampleNotes,
      deploy: downloading,
      busy: true,
    });
    expect(text()).toContain("Downloading");
    expect(text()).toContain("Signature verified");
    expect(text()).toContain("Download files");
    cleanup();

    show(img({ release: { url: "", latest: "0.7.19", image: "0.7.19", checked_at: "2026-12-15T10:42:00Z" } }), {
      releases: sampleNotes,
      deploy: { ...downloading, step: "prepare", phase: "Prepare" },
      busy: true,
    });
    expect(text()).toContain("Staging");
    expect(text()).toContain("Downloaded");
    expect(text()).toContain("Prepare files");
  });

  it("shows Ready to install for staged release and opens reboot choices modal", async () => {
    const get = vi.spyOn(api, "GET").mockResolvedValue({
      data: { phase: "idle", steps: [], busy: ["backup Nightly"], affected_jobs: [], frozen: [], boot_id: "b1", expected_seconds: 90 },
      response: new Response(null, { status: 200 }),
    } as never);
    try {
      show(img({ available: ["0.7.19"], core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18"], available: ["0.7.19"] } }), {
        releases: sampleNotes,
      });
      expect(text()).toContain("Ready to install");
      const installBtn = screen.getByRole("button", { name: "Install v0.7.19" });
      expect(installBtn.className).toContain("btn-primary");
      await fireEvent.click(installBtn);
      expect(screen.getByRole("button", { name: "Install" })).toBeTruthy();
      const timeInput = screen.getByLabelText("Reboot time") as HTMLInputElement;
      expect(timeInput.disabled).toBe(true);
      await fireEvent.click(screen.getByLabelText("At"));
      expect(timeInput.disabled).toBe(false);

      await fireEvent.click(screen.getByLabelText("Now"));
      await vi.waitFor(() => expect(text()).toContain("backup Nightly"));
      expect(screen.getByRole("button", { name: "Update Anyway" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Update When Jobs Finish" })).toBeTruthy();
    } finally {
      get.mockRestore();
    }
  });

  it("offers Update When Jobs Finish for a staged Live Extension during active work and posts to /image/core", async () => {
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
      data: { id: 12, job_id: 12, kind: "core-update", rev: "", phase: "Queued", steps: ["apply", "restart", "health"], result: "running", reason: "", failed_units: [], started_at: "2026-12-15T18:00:00Z", finished_at: null, log: "" },
      response: new Response(null, { status: 202 }),
    } as never);
    try {
      show(img({ available: [], core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18"], available: ["0.7.19"] } }), {
        releases: sampleNotes,
      });
      await vi.waitFor(() => expect(get).toHaveBeenCalled());
      await fireEvent.click(screen.getByRole("button", { name: "Install v0.7.19" }));
      await vi.waitFor(() => expect(text()).toContain("Backup Run: Nightly"));
      await fireEvent.click(screen.getByRole("button", { name: "Update When Jobs Finish" }));
      await vi.waitFor(() =>
        expect(post).toHaveBeenCalledWith("/system-updates/image/core", { body: { wait_for_jobs: true } }),
      );
    } finally {
      get.mockRestore();
      post.mockRestore();
    }
  });

  it("shows Pending reboot and Pending restart states independently per component", () => {
    show(
      img({
        pending_reboot: true,
        installed: [
          { version: "0.7.19", state: "pending", tries_left: 3 },
          { version: "0.7.12", state: "booted" },
        ],
        core: { active: "0.7.19", running: "0.7.19", installed: ["0.7.19", "0.7.18"], available: [] },
      }),
      { releases: sampleNotes },
    );
    expect(text()).toContain("Pending reboot");
    expect(text()).toContain("Reboot the host to activate OS Image 0.7.19.");
    expect(screen.getByRole("button", { name: "Reboot Host" })).toBeTruthy();
    cleanup();

    show(
      img({
        core: { active: "0.7.19", running: "0.7.18", pending_restart: "0.7.19", installed: ["0.7.19", "0.7.18"], available: [] },
      }),
      { releases: sampleNotes },
    );
    expect(text()).toContain("Pending restart");
    expect(text()).toContain("System Services will restart automatically. Stacks will keep running.");
  });

  it("keeps component failures separate so one failure does not mark the other failed", () => {
    // OS Image failed to boot, Live Extension is Up to date.
    show(
      img({
        fell_back_from: "0.7.19",
        installed: [
          { version: "0.7.19", state: "bad" },
          { version: "0.7.12", state: "booted" },
        ],
        core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18"], available: [] },
        release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: "2026-12-15T10:42:00Z" },
      }),
    );
    expect(text()).toContain("Failed 0.7.19");
    expect(text()).toContain("Fallback active");
    expect(text()).toContain("Up to date");
    cleanup();

    // Live Extension rolled back, OS Image is Up to date.
    show(
      img({
        core: { active: "0.7.18", running: "0.7.18", fell_back_from: "0.7.19", installed: ["0.7.19", "0.7.18"], available: [] },
        release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: "2026-12-15T10:42:00Z" },
      }),
    );
    expect(text()).toContain("Failed 0.7.19");
    expect(text()).toContain("Rolled back");
    expect(text()).toContain("Up to date");
  });

  it("shows failed check (offline) and failed download with View Logs and Retry", async () => {
    show(
      img({
        release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: "2026-12-15T10:42:00Z", error: "dial tcp: no such host" },
      }),
      { releases: sampleNotes },
    );
    expect(text()).toContain("Check failed");
    expect(text()).toContain("Could not reach the release server");
    expect(text()).toContain("dial tcp: no such host");
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    cleanup();

    const failed: CoreDeploy = {
      id: 33,
      kind: "download",
      rev: "",
      version: "0.7.19",
      phase: "Download",
      step: "download",
      steps: ["verify", "download", "prepare"],
      result: "failed",
      reason: "The release server timed out",
      failed_units: [],
      started_at: "2026-12-15T10:42:00Z",
      finished_at: "2026-12-15T10:43:00Z",
      log: "GET 0.7.19: context deadline exceeded",
    };
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { ...failed, id: 34, result: "running", finished_at: null },
      response: new Response(null, { status: 202 }),
    } as never);
    try {
      show(img({ release: { url: "", latest: "0.7.19", image: "0.7.19", checked_at: "2026-12-15T10:42:00Z" } }), {
        releases: sampleNotes,
        deploy: failed,
      });
      expect(text()).toContain("Download failed");
      expect(text()).toContain("The release server timed out");
      expect(screen.getByRole("button", { name: "View Logs" })).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      await vi.waitFor(() =>
        expect(post).toHaveBeenCalledWith("/system-updates/image/download", { body: { version: "0.7.19" } }),
      );
    } finally {
      post.mockRestore();
    }
  });

  it("hides Development without a source", () => {
    show(img({ source: "" }));
    expect(screen.queryByText("Development")).toBeNull();
  });
});
