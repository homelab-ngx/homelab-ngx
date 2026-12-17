import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { tick } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type Stack } from "#lib/api/client.ts";
import type { Backup, Destination } from "#lib/backups.ts";
import type { HostSettings } from "#lib/host.ts";
import type { Frames, HostInfo, Series, Snapshot, Summary } from "#lib/metrics.ts";
import Harness from "./OverviewPageHarness.test.svelte";

const nav = vi.hoisted(() => ({
  url: new URL("http://localhost/"),
}));

vi.mock("$app/state", () => ({
  page: {
    get url() {
      return nav.url;
    },
    params: {},
  },
}));

vi.mock("$app/navigation", () => ({
  replaceState: vi.fn(),
}));

vi.mock("uplot", () => {
  class FakeUPlot {
    root: HTMLDivElement;
    legend = { idx: null };
    constructor(_opts: unknown, _data: unknown, target: HTMLElement) {
      this.root = document.createElement("div");
      target.appendChild(this.root);
    }
    setData() {}
    setSize() {}
    destroy() {
      this.root.remove();
    }
    static paths = { spline: () => undefined };
    static tzDate = (d: Date) => d;
  }
  return { default: FakeUPlot };
});

class FakeResizeObserver {
  observe() {}
  disconnect() {}
  unobserve() {}
}

class FakeEventSource {
  static latest: FakeEventSource | null = null;
  listeners = new Map<string, (e: Event) => void>();
  onerror: ((e: Event) => void) | null = null;
  closed = false;

  constructor(_url: string) {
    FakeEventSource.latest = this;
  }
  addEventListener(type: string, fn: (e: Event) => void) {
    this.listeners.set(type, fn);
  }
  close() {
    this.closed = true;
  }
  emit(type: string, payload: unknown) {
    this.listeners.get(type)?.(new MessageEvent(type, { data: JSON.stringify(payload) }));
  }
}

const makeClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

const makeSeries = (len: number, over: Partial<Series> = {}): Series => ({
  cpu: Array.from({ length: len }, () => 12),
  memory: Array.from({ length: len }, () => 2e9),
  pressure_cpu: Array.from({ length: len }, () => 1.5),
  pressure_memory: Array.from({ length: len }, () => 0.2),
  pressure_io: Array.from({ length: len }, () => 0.5),
  disk_read: Array.from({ length: len }, () => 1e6),
  disk_write: Array.from({ length: len }, () => 5e5),
  net_rx: Array.from({ length: len }, () => 2e5),
  net_tx: Array.from({ length: len }, () => 4e5),
  ...over,
});

const makeFrames = (opts: { at?: number[]; withPower?: boolean } = {}): Frames => {
  const at = opts.at ?? [1_700_000_000, 1_700_000_060];
  const len = at.length;
  const withPower = opts.withPower ?? true;
  return {
    at,
    step: 2,
    host: makeSeries(len, { cpu: Array.from({ length: len }, () => 28), memory: Array.from({ length: len }, () => 8e9) }),
    services: makeSeries(len, { cpu: Array.from({ length: len }, () => 2), memory: Array.from({ length: len }, () => 5e8) }),
    sessions: makeSeries(len, { cpu: Array.from({ length: len }, () => 1), memory: Array.from({ length: len }, () => 2e8) }),
    kernel: makeSeries(len, { cpu: Array.from({ length: len }, () => 1), memory: Array.from({ length: len }, () => 1e9) }),
    stacks: {
      media: makeSeries(len, { cpu: Array.from({ length: len }, () => 24), memory: Array.from({ length: len }, () => 6.3e9) }),
    },
    temp_cpu: Array.from({ length: len }, () => 54),
    temp_disk: Array.from({ length: len }, () => 38),
    power_cpu: withPower ? Array.from({ length: len }, () => 18) : [],
    power_wall: withPower ? Array.from({ length: len }, () => 42) : [],
    swap: Array.from({ length: len }, () => 0),
    zram: Array.from({ length: len }, () => 0),
  };
};

const makeInfo = (): HostInfo => ({
  cores: 8,
  memory_total: 32e9,
  model: "ASRock B550M Pro4",
  cpu: "AMD Ryzen 7 5700G",
  booted_at: 1_700_000_000,
});

const makeSummary = (range: Summary["range"] = "24h", withPower = true): Summary => ({
  range,
  minutes: 1440,
  net_rx: 4e9,
  net_tx: 8e9,
  temp_cpu: { avg: 52, p99: 65, minutes: 1440 },
  temp_disk: { avg: 37, p99: 41, minutes: 1440 },
  power_cpu: withPower ? { avg: 16, p99: 29, minutes: 1440 } : { avg: null, p99: null, minutes: 0 },
  power_wall: withPower ? { avg: 40, p99: 62, minutes: 1440 } : { avg: null, p99: null, minutes: 0 },
});

const makeStack = (name: string, label: string): Stack =>
  ({
    name,
    label,
    running: true,
    want_running: true,
    health: { state: "running", active: 1, total: 1, failed: [] },
    generation: 1,
    generations: [],
    commits: [],
    new_grants: [],
    declined_grants: [],
    variables_ready: true,
    restart_needed: false,
    idle_grants: [],
    variables: [],
  }) as unknown as Stack;

const makeStorage = (withPool = true): Schema<"StorageStatus"> =>
  ({
    pools: withPool
      ? [
          {
            name: "pool",
            label: "Main Pool",
            role: "pool",
            mountdir: "/pool",
            mount_path: "/pool",
            state: "mounted",
            data_replicas: 1,
            metadata_replicas: 1,
            usage: { used_bytes: 2.5e12, total_bytes: 10e12, available_bytes: 7.5e12 },
            disks: [],
          },
        ]
      : [],
    found: [],
    subvolumes: [],
    unassigned: [],
    partitions: [],
  }) as unknown as Schema<"StorageStatus">;

const makeHostSettings = (configured = true): HostSettings =>
  ({
    domain: {
      dashboard_label: "homelab",
      domains: configured ? [{ name: "home.example", dns_provider: "cloudflare", dns_credentials_set: true }] : [],
    },
    wireguard: { enabled: false, peers: [] },
    tunnel: { enabled: false, credentials_set: false, dns_managed: false, routes: [] },
    tailscale: { enabled: false },
  }) as unknown as HostSettings;

function mockApi(opts: {
  stacks?: Stack[];
  storage?: Schema<"StorageStatus">;
  host?: HostSettings;
  backups?: Backup[];
  destinations?: Destination[];
  summary?: Summary;
  history?: () => Promise<{ data?: Schema<"MetricsHistory">; error?: unknown; response: Response }>;
} = {}) {
  return vi.spyOn(api, "GET").mockImplementation(((path: string) => {
    const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });
    if (path === "/metrics/summary") return ok(opts.summary ?? makeSummary());
    if (path === "/metrics/history") {
      if (opts.history) return opts.history();
      return ok({ frames: makeFrames(), profile_changes: [] });
    }
    if (path === "/stacks") return ok(opts.stacks ?? [makeStack("media", "Media")]);
    if (path === "/storage") return ok(opts.storage ?? makeStorage(true));
    if (path === "/host-settings") return ok(opts.host ?? makeHostSettings(true));
    if (path === "/backups") return ok(opts.backups ?? ([{ id: 1, name: "daily" }] as unknown as Backup[]));
    if (path === "/backup-destinations") return ok(opts.destinations ?? ([{ id: 1, name: "offsite" }] as unknown as Destination[]));
    if (path === "/version") return ok({ version: "0.7.25" });
    return ok({});
  }) as never);
}

beforeEach(() => {
  nav.url = new URL("http://localhost/");
  FakeEventSource.latest = null;
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("EventSource", FakeEventSource);
});

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function emitSnapshot(snapshot: Snapshot) {
  await tick();
  FakeEventSource.latest?.emit("snapshot", snapshot);
  await tick();
}

describe("Overview page", () => {
  it("renders header time-range switch and unified hairline KPI strip with and without power", async () => {
    mockApi();
    render(Harness, { props: { client: makeClient() } });
    await emitSnapshot({ info: makeInfo(), frames: makeFrames({ withPower: true }) });

    expect(screen.getByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(screen.getByText("ASRock B550M Pro4")).toBeTruthy();
    expect(screen.getByText("Light load")).toBeTruthy();

    const rangeGroup = screen.getByRole("group", { name: "Time range" });
    const liveBtn = within(rangeGroup).getByRole("button", { name: "Live" });
    const dayBtn = within(rangeGroup).getByRole("button", { name: "24 Hours" });
    const weekBtn = within(rangeGroup).getByRole("button", { name: "7 Days" });
    const monthBtn = within(rangeGroup).getByRole("button", { name: "30 Days" });
    expect(liveBtn.getAttribute("aria-pressed")).toBe("true");
    expect(dayBtn.getAttribute("aria-pressed")).toBe("false");
    expect(screen.getByText("15 min")).toBeTruthy();
    expect(screen.getByText("24 h")).toBeTruthy();

    await fireEvent.click(dayBtn);
    expect(dayBtn.getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByText("1 min")).toBeTruthy();
    await fireEvent.click(weekBtn);
    expect(screen.getByText("5 min")).toBeTruthy();
    await fireEvent.click(monthBtn);
    expect(screen.getByText("30 min")).toBeTruthy();
    await fireEvent.click(liveBtn);

    const kpiStrip = screen.getByRole("region", { name: "Now" });
    expect(within(kpiStrip).getByText("28%")).toBeTruthy();
    expect(within(kpiStrip).getByText("of 8 cores")).toBeTruthy();
    expect(within(kpiStrip).getByText("54 °C")).toBeTruthy();
    expect(within(kpiStrip).getByText("38 °C")).toBeTruthy();

    const powerLink = within(kpiStrip).getByRole("link", { name: /Power/ });
    expect(powerLink.getAttribute("href")).toBe("/settings/performance");
    expect(within(powerLink).getByText("42 W")).toBeTruthy();

    const storageLink = await within(kpiStrip).findByRole("link", { name: /Storage/ });
    expect(storageLink.getAttribute("href")).toBe("/storage");
    expect(within(storageLink).getByText("25%")).toBeTruthy();

    cleanup();
    vi.restoreAllMocks();
    mockApi({ summary: makeSummary("24h", false) });
    render(Harness, { props: { client: makeClient() } });
    await emitSnapshot({ info: makeInfo(), frames: makeFrames({ withPower: false }) });

    const stripWithoutPower = screen.getByRole("region", { name: "Now" });
    expect(within(stripWithoutPower).queryByRole("link", { name: /Power/ })).toBeNull();
  });

  it("supports underlined tabs, keyboard navigation, and the Now by Stack table", async () => {
    mockApi();
    render(Harness, { props: { client: makeClient() } });
    await emitSnapshot({ info: makeInfo(), frames: makeFrames({ withPower: true }) });

    const tablist = screen.getByRole("tablist", { name: "Overview sections" });
    const computeTab = within(tablist).getByRole("tab", { name: "Compute & Stacks" });
    const ioTab = within(tablist).getByRole("tab", { name: "Disks & Network" });
    const thermalsTab = within(tablist).getByRole("tab", { name: "Thermals & Power" });

    expect(computeTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.getByRole("heading", { name: "CPU Usage" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Memory" })).toBeTruthy();

    const stackSection = screen.getByRole("region", { name: "Now, by Stack" });
    for (const col of ["Stack", "CPU", "Memory", "Received", "Sent"]) {
      expect(within(stackSection).getByRole("columnheader", { name: col })).toBeTruthy();
    }
    const sysBtn = within(stackSection).getByRole("button", { name: "System" });
    expect(sysBtn.getAttribute("aria-expanded")).toBe("false");
    await fireEvent.click(sysBtn);
    expect(sysBtn.getAttribute("aria-expanded")).toBe("true");
    expect(within(stackSection).getByText("System Services")).toBeTruthy();
    expect(within(stackSection).getByRole("link", { name: "Media" }).getAttribute("href")).toBe("/stacks/media");

    await fireEvent.keyDown(computeTab, { key: "ArrowRight" });
    expect(ioTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.getByRole("button", { name: "Waiting" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Disks" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Network" })).toBeTruthy();
    expect(await screen.findByLabelText("Network totals")).toBeTruthy();

    await fireEvent.keyDown(ioTab, { key: "ArrowRight" });
    expect(thermalsTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.getByRole("heading", { name: "Temperature" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Power" })).toBeTruthy();
    expect(screen.getByLabelText("Temperature over the span")).toBeTruthy();
    expect(screen.getByLabelText("Wall power over the span")).toBeTruthy();

    await fireEvent.keyDown(thermalsTab, { key: "ArrowRight" });
    expect(computeTab.getAttribute("aria-selected")).toBe("true");

    await fireEvent.keyDown(computeTab, { key: "End" });
    expect(thermalsTab.getAttribute("aria-selected")).toBe("true");

    await fireEvent.keyDown(thermalsTab, { key: "Home" });
    expect(computeTab.getAttribute("aria-selected")).toBe("true");

    await fireEvent.keyDown(computeTab, { key: "ArrowLeft" });
    expect(thermalsTab.getAttribute("aria-selected")).toBe("true");
  });

  it("shows fresh-host Restore banner and 4-step Get Started card with dismissal", async () => {
    mockApi({
      stacks: [],
      storage: makeStorage(false),
      host: makeHostSettings(false),
      backups: [],
      destinations: [],
    });
    render(Harness, { props: { client: makeClient() } });
    await emitSnapshot({ info: makeInfo(), frames: makeFrames({ withPower: false }) });

    const restoreSection = await screen.findByRole("region", { name: "Restore from a Backup" });
    expect(within(restoreSection).getByRole("link", { name: "Restore from a Backup" }).getAttribute("href")).toBe("/backups?add=existing");

    const startedSection = await screen.findByRole("region", { name: "Get Started" });
    expect(within(startedSection).getByText("0 of 4 done")).toBeTruthy();
    expect(within(startedSection).getByRole("link", { name: /1\. Create a Storage Pool/ }).getAttribute("href")).toBe("/storage");
    expect(within(startedSection).getByRole("link", { name: /2\. Set Up a Domain or VPN/ }).getAttribute("href")).toBe("/settings/domain");
    expect(within(startedSection).getByRole("link", { name: /3\. Add a Stack/ }).getAttribute("href")).toBe("/stacks/add");
    expect(within(startedSection).getByRole("link", { name: /4\. Configure a Backup/ }).getAttribute("href")).toBe("/backups");

    await fireEvent.click(within(startedSection).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByRole("region", { name: "Get Started" })).toBeNull();
    expect(localStorage.getItem("homelab.onboarding.dismissed")).toBe("1");
  });

  it("renders loading, empty readings, and error states for historical ranges", async () => {
    let resolveHistory!: (v: { data?: Schema<"MetricsHistory">; error?: unknown; response: Response }) => void;
    const pendingHistory = new Promise<{ data?: Schema<"MetricsHistory">; error?: unknown; response: Response }>((r) => {
      resolveHistory = r;
    });
    mockApi({ history: () => pendingHistory });
    render(Harness, { props: { client: makeClient() } });
    await emitSnapshot({ info: makeInfo(), frames: makeFrames() });

    await fireEvent.click(screen.getByRole("button", { name: "24 Hours" }));
    expect(await screen.findByText("Loading…")).toBeTruthy();

    resolveHistory({
      data: { frames: { ...makeFrames({ at: [] }) }, profile_changes: [] } as Schema<"MetricsHistory">,
      response: new Response(null, { status: 200 }),
    });
    expect(await screen.findByText("No readings are stored for this range.")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "7 Days" }));
    cleanup();
    vi.restoreAllMocks();

    mockApi({
      history: () =>
        Promise.resolve({
          error: { detail: "History store unavailable." },
          response: new Response(null, { status: 500 }),
        }),
    });
    render(Harness, { props: { client: makeClient() } });
    await emitSnapshot({ info: makeInfo(), frames: makeFrames() });
    await fireEvent.click(screen.getByRole("button", { name: "7 Days" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("History store unavailable.");
  });
});
