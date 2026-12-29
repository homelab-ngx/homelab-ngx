import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { goto } from "$app/navigation";
import { api, type Schema } from "#lib/api/client.ts";
import type { Backup, Coverage, Destination, RestoreOperation } from "#lib/backups.ts";
import Harness from "./BackupsPageHarness.test.svelte";

const nav = vi.hoisted(() => ({ url: new URL("http://localhost/backups") }));
vi.mock("$app/state", async () => {
  const { SvelteURL } = await import("svelte/reactivity");
  nav.url = new SvelteURL("http://localhost/backups");
  return { page: { url: nav.url } };
});
vi.mock("$app/navigation", () => ({
  goto: vi.fn(async (to: string) => {
    nav.url.href = new URL(to, nav.url).href;
  }),
}));

const makeClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

const makeDestination = (over: Partial<Destination> = {}): Destination => ({
  id: 1,
  name: "Offsite Repo",
  kind: "restic",
  delete_removed: false,
  keep: { daily: 7, weekly: 4, monthly: 6, yearly: 0 },
  password_confirmed: true,
  last_check: null,
  summary: null,
  used_by: [],
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  restic: {
    repository: "s3:https://s3.example.com/homelab-backups/restic/main-repo",
    env_names: ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"],
  },
  ...over,
});

const makeBackup = (over: Partial<Backup> = {}): Backup => ({
  id: 1,
  name: "Nightly",
  enabled: true,
  schedule: "0 4 * * *",
  bwlimit: "",
  transfers: 0,
  healthcheck_url: "",
  sources: [
    {
      kind: "server",
      label: "Server Settings",
      stack: "",
      host_path: "",
      skip_folders: [],
      path: "",
      remote_path: null,
      size_only: false,
      excludes: [],
      problem: "",
      folders: [],
    },
  ],
  destinations: [{ id: 1, name: "Offsite Repo", kind: "restic", ready: true }],
  last_run: {
    id: 10,
    backup_id: 1,
    backup_name: "Nightly",
    trigger: "cron",
    started_at: "2026-12-16T04:00:00Z",
    finished_at: "2026-12-16T04:02:00Z",
    result: "success",
    error: "",
    files: 42,
    bytes: 1_048_576,
  },
  last_success: "2026-12-16T04:02:00Z",
  next_run: "2026-12-18T04:00:00Z",
  overdue: false,
  running: false,
  previewing: false,
  has_preview: false,
  recent_runs: [],
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-16T04:02:00Z",
  ...over,
});

const emptyCoverage: Coverage = { uncovered: 0, warn: true, stacks: [] };
const defaultSettings: Schema<"BackupSettings"> = { priority: "low", warn_uncovered: true, time_limit_hours: 72 };

function mockApi({
  backups = [],
  destinations = [],
  coverage = emptyCoverage,
  restores = [],
  settings = defaultSettings,
}: {
  backups?: Backup[];
  destinations?: Destination[];
  coverage?: Coverage;
  restores?: RestoreOperation[];
  settings?: Schema<"BackupSettings">;
}) {
  return vi.spyOn(api, "GET").mockImplementation(((path: string) => {
    const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });
    if (path === "/stacks") return ok([]);
    if (path === "/backups") return ok(backups);
    if (path === "/backup-destinations") return ok(destinations);
    if (path === "/backup-coverage") return ok(coverage);
    if (path === "/backup-restores") return ok(restores);
    if (path === "/backup-settings") return ok(settings);
    return ok({});
  }) as never);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.mocked(goto).mockClear();
  nav.url.href = "http://localhost/backups";
});

describe("Backups page", () => {
  it("renders 3 tabs, omits header CTAs, and shows the 3-step empty state when no backups or destinations exist", async () => {
    mockApi({});
    render(Harness, { props: { client: makeClient() } });

    expect(await screen.findByRole("heading", { name: "Set up your first Backup" })).toBeTruthy();
    expect(screen.getByText("Copy stack directories and Server Settings to off-host storage on a schedule.")).toBeTruthy();

    expect(screen.queryByRole("link", { name: "Backup Settings" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add Backup" })).toBeNull();

    const backupsTab = screen.getByRole("tab", { name: "Backups" });
    const destinationsTab = screen.getByRole("tab", { name: "Destinations" });
    const settingsTab = screen.getByRole("tab", { name: "Settings" });
    expect(backupsTab.getAttribute("aria-selected")).toBe("true");
    expect(destinationsTab.getAttribute("aria-selected")).toBe("false");
    expect(settingsTab.getAttribute("aria-selected")).toBe("false");

    expect(screen.getByRole("heading", { name: "1. Add a destination" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "2. Pick what to copy" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "3. Schedule and verify" })).toBeTruthy();

    const addButtons = screen.getAllByRole("button", { name: "Add Destination" });
    expect(addButtons).toHaveLength(1);
    await fireEvent.click(addButtons[0]!);
    expect(await screen.findByRole("dialog", { name: "Add Destination" })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await fireEvent.click(screen.getByRole("button", { name: "View Destinations" }));
    await waitFor(() => expect(destinationsTab.getAttribute("aria-selected")).toBe("true"));
    expect(screen.getByText("No destinations configured.")).toBeTruthy();
  });

  it("offers centered Add Backup CTA on empty Backups tab when destinations already exist", async () => {
    mockApi({ backups: [], destinations: [makeDestination()] });
    render(Harness, { props: { client: makeClient() } });

    expect(await screen.findByRole("heading", { name: "Set up your first Backup" })).toBeTruthy();
    expect(screen.getByRole("tab", { name: /Destinations\s*1/ })).toBeTruthy();

    const addBackupButtons = screen.getAllByRole("button", { name: "Add Backup" });
    expect(addBackupButtons).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Add Destination" })).toBeTruthy();

    await fireEvent.click(addBackupButtons[0]!);
    expect(await screen.findByRole("dialog", { name: "New Backup" })).toBeTruthy();
  });

  it("shows Run Ledger, Destinations cards, count pills, and keyboard tab navigation when populated", async () => {
    const dest = makeDestination({ used_by: ["Nightly"] });
    const backup = makeBackup();
    mockApi({ backups: [backup], destinations: [dest] });
    render(Harness, { props: { client: makeClient() } });

    expect(await screen.findByRole("link", { name: "Nightly" })).toBeTruthy();
    const backupsTab = screen.getByRole("tab", { name: /Backups\s*1/ });
    const destinationsTab = screen.getByRole("tab", { name: /Destinations\s*1/ });
    const settingsTab = screen.getByRole("tab", { name: "Settings" });

    expect(backupsTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.getByRole("button", { name: "Add Backup" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Run Now" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Nightly enabled" })).toBeTruthy();

    await fireEvent.keyDown(backupsTab, { key: "ArrowRight" });
    await waitFor(() => expect(destinationsTab.getAttribute("aria-selected")).toBe("true"));

    expect(screen.queryByRole("button", { name: "Add Backup" })).toBeNull();
    expect(screen.getByRole("button", { name: "Add Destination" })).toBeTruthy();

    const destPanel = screen.getByRole("tabpanel", { name: /Destinations/ });
    expect(within(destPanel).getByRole("link", { name: "Offsite Repo" }).getAttribute("href")).toBe("/backups/destinations/1");
    expect(within(destPanel).getByRole("link", { name: "Browse Backups" }).getAttribute("href")).toBe("/backups/destinations/1");
    const whereText = within(destPanel).getByTitle("s3:https://s3.example.com/homelab-backups/restic/main-repo");
    expect(whereText.className).toContain("truncate");
    expect(whereText.textContent).toBe("s3:https://s3.example.com/homelab-backups/restic/main-repo");
    expect(within(destPanel).getByText("7d, 4w, 6m")).toBeTruthy();
    expect(within(destPanel).getByText("Nightly")).toBeTruthy();
    expect(within(destPanel).getByRole("button", { name: "Copy URL for Offsite Repo" })).toBeTruthy();

    await fireEvent.keyDown(destinationsTab, { key: "End" });
    await waitFor(() => expect(settingsTab.getAttribute("aria-selected")).toBe("true"));

    await fireEvent.keyDown(settingsTab, { key: "Home" });
    await waitFor(() => expect(backupsTab.getAttribute("aria-selected")).toBe("true"));

    await fireEvent.keyDown(backupsTab, { key: "ArrowLeft" });
    await waitFor(() => expect(settingsTab.getAttribute("aria-selected")).toBe("true"));
  });

  it("shows the same destination keys on S3 and Restic cards with N/A where there is no value", async () => {
    const restic = makeDestination({ id: 1, name: "Offsite Repo" });
    const s3 = makeDestination({
      id: 2,
      name: "Cellar Mirror",
      kind: "s3",
      delete_removed: true,
      restic: undefined,
      s3: {
        endpoint: "https://s3.cellar.example",
        region: "local",
        bucket: "homelab-mirror",
        prefix: "backups",
        access_key_id: "CELLARKEY",
      },
    });
    mockApi({ destinations: [restic, s3] });
    render(Harness, { props: { client: makeClient() } });

    await fireEvent.click(await screen.findByRole("tab", { name: /Destinations\s*2/ }));
    const panel = await screen.findByRole("tabpanel", { name: /Destinations/ });
    const cards = within(panel).getAllByRole("listitem");
    const keys = (card: HTMLElement) => Array.from(card.querySelectorAll(".label"), (el) => el.textContent?.trim());
    const expected = [
      "Backup Format",
      "Restore Support",
      "URL",
      "Retention Rule",
      "Used By",
      "Contents",
      "Stacks",
      "Last Backup",
      "Ext. version",
      "Last Check",
    ];
    expect(keys(cards[0]!)).toEqual(expected);
    expect(keys(cards[1]!)).toEqual(expected);

    const s3Card = cards[1]!;
    expect(within(s3Card).getByText("S3")).toBeTruthy();
    expect(within(s3Card).getByRole("button", { name: "No" })).toBeTruthy();
    expect(within(s3Card).getByTitle("Removed files: Deleted. Removed or skipped files are deleted at the destination.")).toBeTruthy();
    expect(within(s3Card).getAllByText("N/A")).toHaveLength(7);
  });

  it("opens Destinations tab from #destinations hash and renders empty Destinations strip", async () => {
    nav.url.href = "http://localhost/backups#destinations";
    mockApi({ backups: [], destinations: [] });
    render(Harness, { props: { client: makeClient() } });

    const destinationsTab = screen.getByRole("tab", { name: "Destinations" });
    expect(destinationsTab.getAttribute("aria-selected")).toBe("true");
    expect(await screen.findByText("No destinations configured.")).toBeTruthy();
    const destPanel = screen.getByRole("tabpanel", { name: "Destinations" });
    expect(within(destPanel).getByRole("button", { name: "Add Destination" })).toBeTruthy();
  });

  it("embeds BackupSettingsCard inline on the Settings tab and saves changes", async () => {
    nav.url.href = "http://localhost/backups?tab=settings";
    mockApi({ settings: defaultSettings });
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: { priority: "normal", warn_uncovered: true, time_limit_hours: 72 },
      response: new Response(null, { status: 200 }),
    } as never);

    render(Harness, { props: { client: makeClient() } });

    const settingsTab = screen.getByRole("tab", { name: "Settings" });
    expect(settingsTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.queryByRole("button", { name: "Add Backup" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add Destination" })).toBeNull();

    const normalRadio = (await screen.findByRole("radio", { name: /Normal/ })) as HTMLInputElement;
    expect(screen.getByLabelText("Time Limit")).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: /Warn about directories not backed up/ })).toBeTruthy();

    await fireEvent.click(normalRadio);
    const applyBtn = screen.getByRole("button", { name: "Apply" });
    await fireEvent.click(applyBtn);

    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/backup-settings", {
        body: { priority: "normal", warn_uncovered: true, time_limit_hours: 72 },
      }),
    );
  });
});
