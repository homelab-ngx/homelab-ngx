import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import type { CoreDeploy, ImageStatus } from "#lib/components/core/core.ts";

vi.hoisted(() => {
  if (typeof window !== "undefined" && !window.matchMedia) {
    Object.defineProperty(window, "matchMedia", {
      writable: true,
      value: () => ({
        matches: false,
        media: "",
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }),
    });
  }
});

import Harness from "./UpdatesPageHarness.test.svelte";

const nowIso = () => new Date().toISOString();

const baseImage = (): ImageStatus => ({
  booted: "0.7.12",
  installed: [
    { version: "0.7.12", state: "booted" },
    { version: "0.7.10", state: "good" },
  ],
  available: [],
  pending_reboot: false,
  core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18"], available: [] },
  source: "github:example/example",
  release: { url: "", latest: "0.7.18", image: "0.7.12", checked_at: nowIso() },
});

const deploy = (over: Partial<CoreDeploy>): CoreDeploy => ({
  id: 1,
  kind: "download",
  rev: "",
  version: "0.7.18",
  phase: "Up to date (0.7.18)",
  steps: ["verify", "download", "prepare"],
  result: "healthy",
  reason: "",
  failed_units: [],
  started_at: nowIso(),
  finished_at: nowIso(),
  log: "",
  ...over,
});

function mockApi(
  deploys: CoreDeploy[],
  opts: {
    image?: ImageStatus;
    imageError?: { detail: string; status?: number };
    onPostCheck?: () => ImageStatus;
    jobsData?: unknown;
    onGetJobs?: (params: unknown) => void;
  } = {},
) {
  let currentImage = opts.image ?? baseImage();
  const get = vi.spyOn(api, "GET").mockImplementation(((path: string, reqOpts?: unknown) => {
    const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });
    if (path === "/system-updates/deploys") return ok(deploys);
    if (path === "/system-updates/image") {
      if (opts.imageError) {
        return Promise.resolve({
          error: { detail: opts.imageError.detail },
          response: new Response(null, { status: opts.imageError.status ?? 500 }),
        });
      }
      return ok(currentImage);
    }
    if (path === "/system-updates/changelog") return ok({ releases: [] });
    if (path === "/settings/assistant") return ok({ configured: false });
    if (path === "/jobs") {
      opts.onGetJobs?.(reqOpts);
      return ok(opts.jobsData ?? { jobs: [], counts: { running: 0, queued: 0, unread_failed: 0 }, has_more: false });
    }
    if (path === "/stacks-settings") return ok({ quiet_updates: "off" });
    if (path === "/system/power") {
      return ok({ phase: "idle", steps: [], busy: [], affected_jobs: [], frozen: [], boot_id: "b1", expected_seconds: 90 });
    }
    return ok(undefined);
  }) as never);
  const post = vi.spyOn(api, "POST").mockImplementation(((path: string) => {
    if (path === "/system-updates/image/check" && opts.onPostCheck) {
      currentImage = opts.onPostCheck();
      return Promise.resolve({ data: currentImage, response: new Response(null, { status: 200 }) });
    }
    return Promise.resolve({ data: undefined, response: new Response(null, { status: 200 }) });
  }) as never);
  return {
    post,
    restore() {
      get.mockRestore();
      post.mockRestore();
    },
  };
}

const renderPage = () =>
  render(Harness, {
    props: {
      client: new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    },
  });

afterEach(cleanup);

describe("Updates page", () => {
  it("reverts to the normal state after a healthy deploy instead of showing DeployCard", async () => {
    const { restore } = mockApi([
      deploy({ id: 5, kind: "build", steps: ["fetch", "build", "prepare"], step: "prepare", phase: "Prepared 0.7.18", result: "healthy" }),
    ]);
    try {
      renderPage();
      await vi.waitFor(() => expect(screen.getByRole("button", { name: "Check for Updates" })).toBeTruthy());
      expect(document.body.textContent).not.toContain("Building from main");
      expect(document.body.textContent).not.toContain("Verify Signature");
    } finally {
      restore();
    }
  });

  it("checks for updates via check-only endpoint without downloading", async () => {
    const next = { ...baseImage(), release: { url: "", latest: "0.7.19", image: "0.7.19", checked_at: nowIso() } };
    const { post, restore } = mockApi([], { onPostCheck: () => next });
    try {
      renderPage();
      const checkBtn = await vi.waitFor(() => screen.getByRole("button", { name: "Check for Updates" }));
      await fireEvent.click(checkBtn);
      await vi.waitFor(() => expect(screen.getByRole("button", { name: "Update to v0.7.19" })).toBeTruthy());
      expect(post).toHaveBeenCalledWith("/system-updates/image/check");
      expect(post).not.toHaveBeenCalledWith("/system-updates/image/download", expect.anything());
    } finally {
      restore();
    }
  });

  it("shows a dismissible DeployCard for a recent build failure", async () => {
    const { restore } = mockApi([
      deploy({ id: 12, kind: "build", steps: ["fetch", "build", "prepare"], step: "build", phase: "Build", result: "build_failed", reason: "build error" }),
    ]);
    try {
      renderPage();
      await vi.waitFor(() => expect(document.body.textContent).toContain("Building from main"));
      expect(screen.getByRole("heading", { level: 2, name: /Building from main/ })).toBeTruthy();
      expect(document.body.textContent).toContain("build error");
      expect(screen.getByRole("alert").className).toContain("bg-bad-soft");

      await fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(document.body.textContent).not.toContain("Building from main");
    } finally {
      restore();
    }
  });

  it("omits duplicate header Reboot Host button when pending_reboot hero CTA is shown", async () => {
    const { restore } = mockApi([]);
    try {
      renderPage();
      const headerBtn = await vi.waitFor(() => screen.getByRole("button", { name: "Reboot Host" }));
      expect(headerBtn.className).not.toContain("btn-primary");
    } finally {
      restore();
    }
    cleanup();

    const pending = mockApi([], {
      image: {
        ...baseImage(),
        pending_reboot: true,
        installed: [
          { version: "0.7.19", state: "pending", tries_left: 3 },
          { version: "0.7.12", state: "booted" },
        ],
      },
    });
    try {
      renderPage();
      const btns = await vi.waitFor(() => screen.getAllByRole("button", { name: "Reboot Host" }));
      expect(btns).toHaveLength(1);
      expect(btns[0]!.className).toContain("btn-primary");
    } finally {
      pending.restore();
    }
  });

  it("renders image query error inside a bad alert box", async () => {
    const { restore } = mockApi([], {
      imageError: { detail: "Updates are only available on the OS Image.", status: 400 },
    });
    try {
      renderPage();
      const alert = await vi.waitFor(() => screen.getByRole("alert"));
      expect(alert.textContent).toContain("Updates are only available on the OS Image.");
      expect(alert.className).toContain("bg-bad-soft");
      expect(alert.className).toContain("text-bad");
    } finally {
      restore();
    }
  });

  it("queries all jobs without a before cursor and shows Waiting for jobs inside the release hero card", async () => {
    const calls: unknown[] = [];
    const { restore } = mockApi([], {
      image: { ...baseImage(), core: { active: "0.7.18", running: "0.7.18", installed: ["0.7.18"], available: ["0.7.19"] } },
      jobsData: {
        jobs: [
          {
            id: 25,
            feature: "updates",
            action: "update.extension",
            target: { kind: "live_extension", id: "live-extension", label: "Live Extension" },
            initiator: { kind: "operator" },
            state: "queued",
            steps: ["apply", "restart", "health"],
            progress: null,
            wait: { code: "jobs_running", detail: "The Live Extension will install after the backup finishes." },
            error: null,
            links: {},
            attempt: 1,
            retried_by: [],
            read_at: null,
            can_cancel: true,
            can_retry: false,
            item_count: 0,
            items: [],
            created_at: nowIso(),
            started_at: null,
            updated_at: nowIso(),
            finished_at: null,
          },
        ],
        counts: { running: 1, queued: 1, unread_failed: 0 },
        has_more: false,
      },
      onGetJobs: (opts) => calls.push(opts),
    });
    try {
      renderPage();
      await vi.waitFor(() => expect(document.body.textContent).toContain("Waiting for jobs"));
      expect(document.body.textContent).toContain("The Live Extension will install after the backup finishes.");
      expect(screen.getByRole("button", { name: "Cancel Update" })).toBeTruthy();
      expect(calls[0]).toEqual({ params: { query: { filter: "all", before: undefined, limit: 50 } } });
    } finally {
      restore();
    }
  });
});
