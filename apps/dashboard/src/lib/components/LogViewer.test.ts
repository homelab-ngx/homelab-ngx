import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema } from "#lib/api/client.ts";
import { clockTime, dayDate, fullStamp } from "#lib/format.ts";
import { formatLogLines } from "#lib/logs.ts";
import type { LogUnit } from "./LogViewer.svelte";
import Harness from "./LogViewerHarness.test.svelte";

type LogEntry = Schema<"LogEntry">;
type LogPage = Schema<"LogPage">;

const nav = vi.hoisted(() => ({ replaceState: vi.fn() }));
const pageState = vi.hoisted(() => ({ url: new URL("http://localhost/settings/logs") }));
const shellMock = vi.hoisted(() => ({ copyText: vi.fn(async () => {}) }));

vi.mock("$app/navigation", () => nav);
vi.mock("$app/state", () => ({ page: pageState }));
vi.mock("#lib/shell.ts", async (importOriginal) => {
  const actual = await importOriginal<typeof import("#lib/shell.ts")>();
  return { ...actual, copyText: shellMock.copyText };
});

const UNITS: LogUnit[] = [
  { id: "homelab-daemon", label: "Daemon", group: "System Services" },
  { id: "caddy", label: "Caddy", group: "System Services" },
  { id: "backup-nightly", label: "Nightly", group: "Backups" },
];

const entry = (cursor: string, time: string, priority: number, message: string): LogEntry => ({
  cursor,
  time,
  priority,
  message,
});

function setupApi(onLogs: (query: Record<string, unknown>) => LogPage | Promise<LogPage>) {
  const logQueries: Record<string, unknown>[] = [];
  vi.spyOn(api, "GET").mockImplementation(((path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/settings/assistant") {
      return Promise.resolve({
        data: { provider: "none" },
        response: new Response(null, { status: 200 }),
      });
    }
    if (path === "/logs") {
      const query = init?.params?.query ?? {};
      logQueries.push(query);
      return Promise.resolve(onLogs(query)).then((data) => ({
        data,
        response: new Response(null, { status: 200 }),
      }));
    }
    throw new Error(`unexpected GET ${path}`);
  }) as never);
  return logQueries;
}

function show(units: LogUnit[] = UNITS, initial = "homelab-daemon", boxed = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(Harness, { props: { client, units, initial, boxed } });
}

async function openActionsMenu() {
  const trigger = screen.getByRole("button", { name: "More actions for Log actions" });
  await fireEvent.keyDown(trigger, { key: "Enter" });
}

describe("LogViewer", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    nav.replaceState.mockClear();
    shellMock.copyText.mockClear();
    pageState.url = new URL("http://localhost/settings/logs");
  });

  it("renders structured table rows chronologically with day dividers, ANSI text, and severity tints", async () => {
    const t1 = "2026-12-16T08:00:01Z";
    const t2 = "2026-12-16T08:05:02Z";
    const t3 = "2026-12-16T08:10:03Z";
    // Daemon returns newest first; LogViewer reverses to oldest -> newest.
    setupApi(() => ({
      more: false,
      entries: [
        entry("c3", t3, 3, "upstream timeout"),
        entry("c2", t2, 4, "slow response"),
        entry("c1", t1, 6, "started \x1b[32mok\x1b[0m"),
      ],
    }));

    const { container } = show();

    expect(await screen.findByRole("columnheader", { name: "Timestamp" })).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: "Level" })).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: "Message" })).toBeTruthy();
    expect(screen.getByText(dayDate(t1))).toBeTruthy();

    const rows = [...container.querySelectorAll("tbody tr")];
    // Row 0 is the day divider, rows 1..3 are the 3 log entries oldest-first.
    expect(rows).toHaveLength(4);
    expect(rows[1]!.textContent).toContain(clockTime(t1, true));
    expect(rows[1]!.textContent).toContain("INFO");
    expect(rows[1]!.textContent).toContain("started ok");
    expect(rows[1]!.textContent).not.toContain("\x1b[");

    expect(rows[2]!.textContent).toContain("WARN");
    expect(rows[2]!.textContent).toContain("slow response");
    expect(rows[2]!.className).toContain("bg-warn-soft/40");

    expect(rows[3]!.textContent).toContain("ERROR");
    expect(rows[3]!.textContent).toContain("upstream timeout");
    expect(rows[3]!.className).toContain("bg-bad-soft/50");

    expect(screen.getByText("Showing 3 lines · Daemon")).toBeTruthy();
  });

  it("toggles the live follow pill between Paused and Following", async () => {
    setupApi(() => ({
      more: false,
      entries: [entry("c1", "2026-12-16T08:00:01Z", 6, "ready")],
    }));

    show();
    await screen.findByText("ready");

    const toggle = screen.getByRole("button", { name: "Paused" });
    expect(toggle.getAttribute("aria-pressed")).toBe("false");

    await fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-pressed")).toBe("true");
    expect(toggle.textContent?.trim()).toBe("Following");

    await fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-pressed")).toBe("false");
    expect(toggle.textContent?.trim()).toBe("Paused");
  });

  it("filters by service and level and hides the service picker for a single unit", async () => {
    const logQueries = setupApi((query) => ({
      more: false,
      entries: [entry(`c-${String(query.unit)}`, "2026-12-16T08:00:01Z", query.priority === 3 ? 3 : 6, `line for ${String(query.unit)}`)],
    }));

    show([{ id: "solo", label: "Solo" }], "solo");
    await screen.findByText("line for solo");
    expect(screen.queryByRole("combobox", { name: "Service" })).toBeNull();

    cleanup();

    show(UNITS, "homelab-daemon");
    await screen.findByText("line for homelab-daemon");

    const serviceSelect = screen.getByRole("combobox", { name: "Service" }) as HTMLSelectElement;
    await fireEvent.change(serviceSelect, { target: { value: "caddy" } });
    expect(await screen.findByText("line for caddy")).toBeTruthy();

    const levelSelect = screen.getByRole("combobox", { name: "Level" }) as HTMLSelectElement;
    await fireEvent.change(levelSelect, { target: { value: "error" } });

    await vi.waitFor(() => {
      expect(logQueries.at(-1)).toMatchObject({ unit: "caddy", priority: 3 });
    });
    expect(nav.replaceState).toHaveBeenCalled();
  });

  it("expands and collapses long and multiline log rows via the chevron button", async () => {
    const tMulti = "2026-12-16T09:00:00Z";
    const tLong = "2026-12-16T09:01:00Z";
    const tShort = "2026-12-16T09:02:00Z";
    const longMsg = "a".repeat(145);
    const multiMsg = "first line\nsecond line\nthird line";

    setupApi(() => ({
      more: false,
      entries: [
        entry("c-short", tShort, 6, "short line"),
        entry("c-long", tLong, 6, longMsg),
        entry("c-multi", tMulti, 4, multiMsg),
      ],
    }));

    const { container } = show();
    await screen.findByText("short line");

    const expandButtons = screen.getAllByRole("button", { name: "Expand log line" });
    expect(expandButtons).toHaveLength(2);
    expect(screen.getByText("+2 lines")).toBeTruthy();
    expect(container.querySelector("pre")).toBeNull();

    // Expand multiline entry
    await fireEvent.click(expandButtons[0]!);
    expect(expandButtons[0]!.getAttribute("aria-expanded")).toBe("true");
    expect(expandButtons[0]!.getAttribute("aria-label")).toBe("Collapse log line");

    const pre = container.querySelector("pre");
    expect(pre).toBeTruthy();
    expect(pre!.textContent).toBe(multiMsg);
    const detailRow = pre!.closest("tr")!;
    expect(within(detailRow).getByText(fullStamp(tMulti))).toBeTruthy();
    expect(within(detailRow).getByText("homelab-daemon")).toBeTruthy();
    expect(within(detailRow).getByText("WARN")).toBeTruthy();

    // Collapse multiline entry again
    await fireEvent.click(expandButtons[0]!);
    expect(container.querySelector("pre")).toBeNull();
    expect(expandButtons[0]!.getAttribute("aria-expanded")).toBe("false");
  });

  it("loads older lines and hides Load Older Lines when no more pages exist", async () => {
    const logQueries = setupApi((query) => {
      if (!query.before) {
        return {
          more: true,
          entries: [
            entry("c4", "2026-12-16T10:04:00Z", 6, "newest line"),
            entry("c3", "2026-12-16T10:03:00Z", 6, "newer line"),
          ],
        };
      }
      return {
        more: false,
        entries: [
          entry("c2", "2026-12-16T10:02:00Z", 6, "older line"),
          entry("c1", "2026-12-16T10:01:00Z", 6, "oldest line"),
        ],
      };
    });

    const { container } = show();
    await screen.findByText("newest line");
    expect(screen.getByText("Showing 2 lines · Daemon")).toBeTruthy();

    const loadOlderBtn = screen.getByRole("button", { name: "Load Older Lines" });
    await fireEvent.click(loadOlderBtn);

    expect(await screen.findByText("oldest line")).toBeTruthy();
    expect(screen.getByText("Showing 4 lines · Daemon")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Load Older Lines" })).toBeNull();

    expect(logQueries.at(-1)).toMatchObject({ unit: "homelab-daemon", before: "c3" });

    const messages = [...container.querySelectorAll("tbody tr")].slice(1).map((tr) => tr.textContent ?? "");
    expect(messages.map((m) => ["oldest line", "older line", "newer line", "newest line"].find((x) => m.includes(x)))).toEqual([
      "oldest line",
      "older line",
      "newer line",
      "newest line",
    ]);
  });

  it("keeps Refresh Logs enabled when empty and copies logs with feedback from Log actions", async () => {
    let empty = true;
    const sample = entry("c1", "2026-12-16T11:00:00Z", 6, "hello log");
    setupApi(() => ({
      more: false,
      entries: empty ? [] : [sample],
    }));

    show();
    expect(await screen.findByText("No lines from Daemon.")).toBeTruthy();

    await openActionsMenu();
    const refreshItem = await screen.findByRole("menuitem", { name: "Refresh Logs" });
    const copyDisabled = screen.getByRole("menuitem", { name: "Copy Logs" });
    const downloadDisabled = screen.getByRole("menuitem", { name: "Download Logs" });
    expect(refreshItem.hasAttribute("data-disabled")).toBe(false);
    expect(copyDisabled.hasAttribute("data-disabled")).toBe(true);
    expect(downloadDisabled.hasAttribute("data-disabled")).toBe(true);

    empty = false;
    await fireEvent.click(refreshItem);
    expect(await screen.findByText("hello log")).toBeTruthy();

    await openActionsMenu();
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Copy Logs" }));
    await vi.waitFor(() => expect(shellMock.copyText).toHaveBeenCalledWith(formatLogLines([sample])));
    expect(screen.getByRole("status").textContent).toBe("Copied to clipboard");
  });
});
