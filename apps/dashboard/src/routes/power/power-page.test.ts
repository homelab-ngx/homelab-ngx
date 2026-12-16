import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import { probeTimeout } from "#lib/power.ts";

const state = vi.hoisted(() => {
  if (typeof Element !== "undefined" && !Element.prototype.animate) {
    Element.prototype.animate = (() => ({
      cancel() {},
      finish() {},
      onfinish: null,
      finished: Promise.resolve(),
    })) as unknown as typeof Element.prototype.animate;
  }
  return {
    page: { url: new URL("http://localhost/power?action=reboot&from=boot-1&back=%2F") },
  };
});

vi.mock("$app/state", () => state);
vi.mock("$app/navigation", () => ({
  goto: vi.fn(async () => {}),
  replaceState: vi.fn((u: URL | string) => {
    state.page.url = new URL(String(u), "http://localhost");
  }),
}));

import Harness from "./PowerPageHarness.test.svelte";

const powerStatus = (boot_id: string, phase: "idle" | "going_down" = "idle") => ({
  phase,
  action: phase === "going_down" ? "reboot" : undefined,
  steps: [],
  busy: [],
  affected_jobs: [],
  frozen: [],
  boot_id,
  expected_seconds: 60,
});

function renderPowerPage(url: string) {
  state.page.url = new URL(url, "http://localhost");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return {
    client,
    ...render(Harness, { props: { client } }),
  };
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

describe("Power page reboot detection", () => {
  it("aborts a hung probe and notices when the host returns online without manual refresh", async () => {
    vi.useFakeTimers();
    let mode: "going_down" | "hang" | "boot2" = "going_down";
    let abortedHung = false;
    const spy = vi.spyOn(api, "GET").mockImplementation(((path: string, opts?: { signal?: AbortSignal }) => {
      if (path === "/host-settings") {
        return Promise.resolve({
          data: { host: { hostname: "testbox", timezone: "UTC" }, time: { clock: "24h" }, ddns: { enabled: false } },
          response: new Response(null, { status: 200 }),
        });
      }
      if (path === "/system/power") {
        if (mode === "going_down") {
          mode = "hang";
          return Promise.resolve({ data: powerStatus("boot-1", "going_down"), response: new Response(null, { status: 200 }) });
        }
        if (mode === "hang") {
          mode = "boot2";
          return new Promise((_resolve, reject) => {
            opts?.signal?.addEventListener(
              "abort",
              () => {
                abortedHung = true;
                reject(opts.signal?.reason ?? new Error("aborted"));
              },
              { once: true },
            );
          });
        }
        return Promise.resolve({ data: powerStatus("boot-2", "idle"), response: new Response(null, { status: 200 }) });
      }
      return Promise.resolve({ data: undefined, response: new Response(null, { status: 200 }) });
    }) as never);

    try {
      renderPowerPage("/power?action=reboot&from=boot-1&back=%2F");
      await vi.advanceTimersByTimeAsync(50);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Rebooting");

      // Next poll enters the hung request; advance past probeTimeout + countdown interval.
      await vi.advanceTimersByTimeAsync(1_050);
      expect(abortedHung).toBe(false);

      await vi.advanceTimersByTimeAsync(probeTimeout + 1_100);
      expect(abortedHung).toBe(true);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Back Online");
    } finally {
      spy.mockRestore();
    }
  });

  it("recovers after proxy 502/503 responses and shows Back Online", async () => {
    vi.useFakeTimers();
    let calls = 0;
    const spy = vi.spyOn(api, "GET").mockImplementation(((path: string) => {
      if (path === "/host-settings") {
        return Promise.resolve({
          data: { host: { hostname: "testbox", timezone: "UTC" }, time: { clock: "24h" }, ddns: { enabled: false } },
          response: new Response(null, { status: 200 }),
        });
      }
      if (path === "/system/power") {
        calls++;
        if (calls === 1) {
          return Promise.resolve({ data: powerStatus("boot-1", "going_down"), response: new Response(null, { status: 200 }) });
        }
        if (calls <= 3) {
          return Promise.resolve({ error: "Bad Gateway", response: new Response("<html>502</html>", { status: 502 }) });
        }
        return Promise.resolve({ data: powerStatus("boot-2", "idle"), response: new Response(null, { status: 200 }) });
      }
      return Promise.resolve({ data: undefined, response: new Response(null, { status: 200 }) });
    }) as never);

    try {
      renderPowerPage("/power?action=reboot&from=boot-1&back=%2F");
      await vi.advanceTimersByTimeAsync(50);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Rebooting");

      await vi.advanceTimersByTimeAsync(3_500);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Back Online");
    } finally {
      spy.mockRestore();
    }
  });

  it("cancels a stalled probe and re-checks immediately when the window wakes up", async () => {
    vi.useFakeTimers();
    let phase: "hang" | "boot2" = "hang";
    let aborted = false;
    const spy = vi.spyOn(api, "GET").mockImplementation(((path: string, opts?: { signal?: AbortSignal }) => {
      if (path === "/host-settings") {
        return Promise.resolve({
          data: { host: { hostname: "testbox", timezone: "UTC" }, time: { clock: "24h" }, ddns: { enabled: false } },
          response: new Response(null, { status: 200 }),
        });
      }
      if (path === "/system/power") {
        if (phase === "hang") {
          return new Promise((_resolve, reject) => {
            opts?.signal?.addEventListener(
              "abort",
              () => {
                aborted = true;
                reject(opts.signal?.reason ?? new Error("aborted"));
              },
              { once: true },
            );
          });
        }
        return Promise.resolve({ data: powerStatus("boot-2", "idle"), response: new Response(null, { status: 200 }) });
      }
      return Promise.resolve({ data: undefined, response: new Response(null, { status: 200 }) });
    }) as never);

    try {
      renderPowerPage("/power?action=reboot&from=boot-1&back=%2F");
      await vi.advanceTimersByTimeAsync(100);
      expect(aborted).toBe(false);

      // Host is back while the earlier probe is still stalled; user focuses the tab.
      phase = "boot2";
      window.dispatchEvent(new Event("focus"));
      await vi.advanceTimersByTimeAsync(50);

      expect(aborted).toBe(true);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Back Online");
    } finally {
      spy.mockRestore();
    }
  });

  it("detects when a powered-off host is turned back on", async () => {
    vi.useFakeTimers();
    let calls = 0;
    const spy = vi.spyOn(api, "GET").mockImplementation(((path: string) => {
      if (path === "/host-settings") {
        return Promise.resolve({
          data: { host: { hostname: "testbox", timezone: "UTC" }, time: { clock: "24h" }, ddns: { enabled: false } },
          response: new Response(null, { status: 200 }),
        });
      }
      if (path === "/system/power") {
        calls++;
        if (calls === 1) return Promise.reject(new TypeError("Failed to fetch"));
        return Promise.resolve({ data: powerStatus("boot-2", "idle"), response: new Response(null, { status: 200 }) });
      }
      return Promise.resolve({ data: undefined, response: new Response(null, { status: 200 }) });
    }) as never);

    try {
      renderPowerPage("/power?action=poweroff&from=boot-1&back=%2F");
      await vi.advanceTimersByTimeAsync(50);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Off");

      await vi.advanceTimersByTimeAsync(1_100);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Back Online");
    } finally {
      spy.mockRestore();
    }
  });
});
