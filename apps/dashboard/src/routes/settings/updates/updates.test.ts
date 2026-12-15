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

const image: ImageStatus = {
  booted: "0.2.2",
  installed: [
    { version: "0.2.2", state: "booted" },
    { version: "0.2.1", state: "good" },
  ],
  available: [],
  pending_reboot: false,
  core: { active: "0.2.2", installed: ["0.2.2"], available: [] },
  source: "github:example/example",
  release: { url: "", latest: "0.2.2", checked_at: nowIso() },
};

const deploy = (over: Partial<CoreDeploy>): CoreDeploy => ({
  id: 1,
  kind: "download",
  rev: "",
  version: "0.2.2",
  phase: "Up to date (0.2.2)",
  steps: ["verify", "download", "prepare"],
  result: "healthy",
  reason: "",
  failed_units: [],
  started_at: nowIso(),
  finished_at: nowIso(),
  log: "",
  ...over,
});

function mockApi(deploys: CoreDeploy[], onPostDownload?: () => CoreDeploy, jobsData?: unknown, onGetJobs?: (params: unknown) => void) {
  const get = vi.spyOn(api, "GET").mockImplementation(((path: string, opts?: unknown) => {
    const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });
    if (path === "/system-updates/deploys") return ok(deploys);
    if (path === "/system-updates/image") return ok(image);
    if (path === "/system-updates/changelog") return ok({ releases: [] });
    if (path === "/settings/assistant") return ok({ configured: false });
    if (path === "/jobs") {
      onGetJobs?.(opts);
      return ok(jobsData ?? { jobs: [], counts: { running: 0, queued: 0, unread_failed: 0 }, has_more: false });
    }
    if (path === "/stacks-settings") return ok({ quiet_updates: "off" });
    if (path === "/system/power") {
      return ok({ phase: "idle", steps: [], busy: [], affected_jobs: [], frozen: [], boot_id: "b1", expected_seconds: 90 });
    }
    return ok(undefined);
  }) as never);
  const post = vi.spyOn(api, "POST").mockImplementation(((path: string) => {
    if (path === "/system-updates/image/download" && onPostDownload) {
      return Promise.resolve({ data: onPostDownload(), response: new Response(null, { status: 200 }) });
    }
    return Promise.resolve({ data: undefined, response: new Response(null, { status: 200 }) });
  }) as never);
  return () => {
    get.mockRestore();
    post.mockRestore();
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
    const restore = mockApi([deploy({ id: 5, kind: "build", steps: ["fetch", "build", "prepare"], step: "prepare", phase: "Prepared 0.2.2", result: "healthy" })]);
    try {
      renderPage();
      await vi.waitFor(() => expect(screen.getByRole("button", { name: "Check for Updates" })).toBeTruthy());
      expect(document.body.textContent).not.toContain("Building from main");
      expect(document.body.textContent).not.toContain("Verify Signature");
      expect(document.body.textContent).not.toContain("OS Image is up to date.");
    } finally {
      restore();
    }
  });

  it("shows a quiet inline notice without step bars when Check now is up to date", async () => {
    const instant = deploy({ id: 9, kind: "download", phase: "Up to date (0.2.2)", unchanged: true, result: "healthy" });
    const restore = mockApi([], () => instant);
    try {
      renderPage();
      const checkBtn = await vi.waitFor(() => screen.getByRole("button", { name: "Check for Updates" }));
      await fireEvent.click(checkBtn);
      await vi.waitFor(() => expect(document.body.textContent).toContain("OS Image is up to date."));
      expect(document.body.textContent).not.toContain("Verify Signature");

      await fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(document.body.textContent).not.toContain("OS Image is up to date.");
    } finally {
      restore();
    }
  });

  it("shows a dismissible DeployCard for a recent failure", async () => {
    const restore = mockApi([
      deploy({ id: 12, kind: "build", steps: ["fetch", "build", "prepare"], step: "build", phase: "Build", result: "build_failed", reason: "build error" }),
    ]);
    try {
      renderPage();
      await vi.waitFor(() => expect(document.body.textContent).toContain("Building from main"));
      expect(document.body.textContent).toContain("build error");

      await fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(document.body.textContent).not.toContain("Building from main");
    } finally {
      restore();
    }
  });

  it("queries all jobs without a before cursor and shows queued update banner for job id >= 20", async () => {
    const calls: unknown[] = [];
    const restore = mockApi(
      [],
      undefined,
      {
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
            wait: { code: "jobs_running", detail: "Waiting for active jobs before Live Extension update." },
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
      (opts) => calls.push(opts),
    );
    try {
      renderPage();
      await vi.waitFor(() => expect(document.body.textContent).toContain("Host Update Queued"));
      expect(document.body.textContent).toContain("Waiting for active jobs before Live Extension update.");
      expect(calls[0]).toEqual({ params: { query: { filter: "all", before: undefined, limit: 50 } } });
    } finally {
      restore();
    }
  });
});
