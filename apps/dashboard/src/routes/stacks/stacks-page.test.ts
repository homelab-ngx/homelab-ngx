import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type DraftSummary, type Schema, type ServiceInfo, type Stack } from "#lib/api/client.ts";
import { setHideStopped, setStacksView } from "#lib/stacksView.svelte.ts";
import Harness from "./StacksPageHarness.test.svelte";

const makeClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

const manifest = () => ({
  version: "1.0",
  name: "x",
  health: { units: [] },
});

const makeStack = (name: string, extra: Partial<Stack> = {}): Stack =>
  ({
    name,
    source: `github:o/${name}`,
    running: true,
    want_running: true,
    health: { state: "running", active: 1, total: 1, failed: [] },
    generation: 2,
    generations: [{ id: 2, rev: "abcdef0123", built_at: "2026-12-01T10:00:00Z", failed: false }],
    fetched: { rev: "abcdef0123", url: "", at: "", manifest: manifest(), grants: [] },
    approved: { rev: "abcdef0123", url: "", at: "", manifest: manifest(), grants: [] },
    update_state: "up_to_date",
    update_reasons: [],
    commits: [],
    new_grants: [],
    declined_grants: [],
    variables_ready: true,
    restart_needed: false,
    idle_grants: [],
    variables: [],
    ...extra,
  }) as unknown as Stack;

const makeService = (name: string, stack: string, active_state = "active"): ServiceInfo =>
  ({
    name,
    stack,
    active_state,
    sub_state: active_state === "active" ? "running" : "dead",
    type: "Native",
    description: "",
    unit_name: `${name}.service`,
    started_at: null,
  }) as ServiceInfo;

const makeDraft = (name: string, extra: Partial<DraftSummary> = {}): DraftSummary => ({
  name,
  rev: "abcdef0123",
  saved_at: new Date().toISOString(),
  installed_as: [],
  ...extra,
});

function mockApi({
  stacks = [],
  services = [],
  routes = [],
  drafts = [],
}: {
  stacks?: Stack[];
  services?: ServiceInfo[];
  routes?: Schema<"HostRoute">[];
  drafts?: DraftSummary[];
}) {
  return vi.spyOn(api, "GET").mockImplementation(((path: string) => {
    const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });
    if (path === "/stacks") return ok(stacks);
    if (path === "/services") return ok(services);
    if (path === "/routes") return ok(routes);
    if (path === "/drafts") return ok(drafts);
    if (path === "/stacks-lock") return ok({ version: 1, stacks: [] });
    return ok({});
  }) as never);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  setStacksView("minimal");
  setHideStopped(false);
});

describe("Stacks page", () => {
  it("renders the Tailscale-style 3-step empty state and single Add Stack CTA when no stacks exist", async () => {
    mockApi({ stacks: [], drafts: [] });
    render(Harness, { props: { client: makeClient() } });

    expect(await screen.findByRole("heading", { name: "Add your first Stack" })).toBeTruthy();
    expect(screen.getByText("Service stacks managed on this host.")).toBeTruthy();

    const proxyLink = screen.getByRole("link", { name: "Proxy Rules" });
    expect(proxyLink.getAttribute("href")).toBe("/settings/proxy-rules");

    // Only one Add Stack CTA on the empty page (inside the centered empty state).
    const addLinks = screen.getAllByRole("link", { name: "Add Stack" });
    expect(addLinks).toHaveLength(1);
    expect(addLinks[0]?.getAttribute("href")).toBe("/stacks/add");

    const installedTab = screen.getByRole("tab", { name: "Installed" });
    const draftsTab = screen.getByRole("tab", { name: "Drafts" });
    expect(installedTab.getAttribute("aria-selected")).toBe("true");
    expect(draftsTab.getAttribute("aria-selected")).toBe("false");

    expect(screen.getByRole("heading", { name: "1. Pick a stack" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "2. Review grants" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "3. Build and run" })).toBeTruthy();

    expect(screen.queryByRole("searchbox", { name: "Search stacks or services" })).toBeNull();
    expect(screen.queryByRole("group", { name: "Stacks View" })).toBeNull();

    const restoreBtn = screen.getByRole("button", { name: "Restore Stacks" });
    await fireEvent.click(restoreBtn);
    expect(await screen.findByRole("dialog", { name: "Restore Stacks" })).toBeTruthy();
  });

  it("shows empty and populated states on the Drafts tab and supports keyboard tab switching", async () => {
    mockApi({ stacks: [], drafts: [] });
    render(Harness, { props: { client: makeClient() } });

    await screen.findByRole("heading", { name: "Add your first Stack" });
    const draftsTab = screen.getByRole("tab", { name: "Drafts" });
    await fireEvent.click(draftsTab);

    expect(draftsTab.getAttribute("aria-selected")).toBe("true");
    expect(await screen.findByRole("heading", { name: "No drafts in progress" })).toBeTruthy();
    const createDraftLink = screen.getByRole("link", { name: "Create Draft" });
    expect(createDraftLink.getAttribute("href")).toBe("/stacks/add");

    cleanup();
    vi.restoreAllMocks();

    mockApi({
      stacks: [],
      drafts: [
        makeDraft("my-app", { forked_from: "github:homelab-ngx/stack-mealie" }),
        makeDraft("installed-draft", { installed_as: ["media"] }),
      ],
    });
    render(Harness, { props: { client: makeClient() } });

    const installedTab = screen.getByRole("tab", { name: "Installed" });
    const populatedDraftsTab = await screen.findByRole("tab", { name: /Drafts\s*1/ });
    expect(installedTab.getAttribute("aria-selected")).toBe("true");

    await fireEvent.keyDown(installedTab, { key: "ArrowRight" });
    expect(populatedDraftsTab.getAttribute("aria-selected")).toBe("true");
    expect(installedTab.getAttribute("aria-selected")).toBe("false");

    const draftPanel = screen.getByRole("tabpanel", { name: /Drafts/ });
    const draftLink = within(draftPanel).getByRole("link", { name: "my-app" });
    expect(draftLink.getAttribute("href")).toBe("/stacks/drafts/my-app");
    expect(within(draftPanel).getByText("Forked from github:homelab-ngx/stack-mealie")).toBeTruthy();
    expect(within(draftPanel).getByRole("link", { name: "Open" }).getAttribute("href")).toBe("/stacks/drafts/my-app");
    expect(within(draftPanel).queryByText("installed-draft")).toBeNull();

    await fireEvent.keyDown(populatedDraftsTab, { key: "ArrowLeft" });
    expect(installedTab.getAttribute("aria-selected")).toBe("true");
    expect(populatedDraftsTab.getAttribute("aria-selected")).toBe("false");
  });

  it("preserves header summary, search, view toggle, and stopped filter when stacks exist", async () => {
    const media = makeStack("media", { label: "Media" });
    const svc = makeService("media-jellyfin", "media");
    mockApi({ stacks: [media], services: [svc] });
    render(Harness, { props: { client: makeClient() } });

    expect(await screen.findByRole("link", { name: /Media/ })).toBeTruthy();
    expect(screen.getByRole("tab", { name: /Installed\s*1/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Proxy Rules" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Add Stack" }).getAttribute("href")).toBe("/stacks/add");

    const summary = screen.getByRole("list", { name: "Summary" });
    expect(within(summary).getByText("1 stack")).toBeTruthy();
    expect(within(summary).getByText("1 service")).toBeTruthy();

    expect(screen.getByRole("group", { name: "Stacks View" })).toBeTruthy();
    const search = screen.getByRole("searchbox", { name: "Search stacks or services" });
    await fireEvent.input(search, { target: { value: "nonexistent" } });
    expect(screen.getByText("No stack matches the search.")).toBeTruthy();

    cleanup();
    vi.restoreAllMocks();

    const stopped = makeStack("stopped-app", {
      running: false,
      want_running: false,
      health: { state: "stopped", active: 0, total: 1, failed: [] },
    });
    setHideStopped(true);
    mockApi({ stacks: [stopped], services: [makeService("stopped-app-web", "stopped-app", "inactive")] });
    render(Harness, { props: { client: makeClient() } });

    expect(await screen.findByText("All stacks are stopped.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Show Stopped Stacks" }));
    expect(await screen.findByRole("link", { name: /stopped-app/ })).toBeTruthy();
  });
});
