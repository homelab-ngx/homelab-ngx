import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import type { PathsWithMethod } from "openapi-typescript-helpers";
import { afterEach, describe, expect, it, vi } from "vitest";
import { goto } from "$app/navigation";
import { api, ProblemError, type Marketplace, type MarketplaceSearchApp, type Schema, type Stack } from "#lib/api/client.ts";
import type { paths } from "#lib/api/schema.gen.ts";
import type { StackCalls, StackEnabledCheck, StackEnabledCheckIn } from "#lib/check-session.svelte.ts";
import Harness from "./AddHarness.test.svelte";

// The page reads ?stack= from $app/state; a reactive URL lets goto() change it under the page.
const nav = vi.hoisted(() => ({ url: new URL("http://localhost/stacks/add") }));
vi.mock("$app/state", async () => {
  const { SvelteURL } = await import("svelte/reactivity");
  nav.url = new SvelteURL("http://localhost/stacks/add");
  return { page: { url: nav.url } };
});
vi.mock("$app/navigation", () => ({
  goto: vi.fn(async (to: string) => {
    nav.url.href = new URL(to, nav.url).href;
  }),
}));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.mocked(goto).mockClear();
  nav.url.href = "http://localhost/stacks/add";
});

// ---- the daemon's GETs and the marketplace POSTs (not the session's) ----

type Method = "get" | "post";
type RoutePath<M extends Method> = PathsWithMethod<paths, M>;
/** The JSON body of a path's success answer (200 or 201). */
type RouteData<M extends Method, P extends RoutePath<M>> = paths[P][M] extends {
  responses: { 200: { content: { "application/json": infer D } } };
}
  ? D
  : paths[P][M] extends { responses: { 201: { content: { "application/json": infer D } } } }
    ? D
    : never;
interface RouteInit {
  params?: { path?: Record<string, string | number>; query?: Record<string, unknown> };
  body?: unknown;
}
type Routes<M extends Method> = { [P in RoutePath<M>]?: (init: RouteInit) => RouteData<M, P> };

/** A client method answering from routes; any other path fails as an unreachable daemon. */
function routeMethod(routes: Partial<Record<string, (init: RouteInit) => unknown>>) {
  return async (url: string, init: RouteInit = {}) => {
    const route = routes[url];
    if (!route) throw new TypeError(`unmocked ${url}`);
    return { data: route(init), response: new Response(null, { status: 200 }) };
  };
}

// openapi-fetch's method is generic per path; the routes above carry the per-path types.
const mockGet = (routes: Routes<"get">) => vi.spyOn(api, "GET").mockImplementation(routeMethod(routes) as typeof api.GET);
const mockPost = (routes: Routes<"post">) => vi.spyOn(api, "POST").mockImplementation(routeMethod(routes) as typeof api.POST);

// ---- the session's calls: a fake that answers from the request ----

interface FakeDaemon {
  /** Reads a source; throw a ProblemError to refuse it. */
  add?: (source: string, name?: string) => Stack;
  /** Answers a check from its body. */
  check: (name: string, body: StackEnabledCheckIn) => StackEnabledCheck;
}

function fakeCalls(d: FakeDaemon) {
  /** What the fake daemon holds: added stacks, served to GET /stacks/{name} too. */
  const stacks = new Map<string, Stack>();
  const known = (name: string): Stack => {
    const s = stacks.get(name);
    if (!s) throw new ProblemError(404, "stack_not_found", `stack "${name}" not found`);
    return s;
  };
  const calls = {
    add: vi.fn<StackCalls["add"]>(async (source, name) => {
      if (!d.add) throw new TypeError("add not expected");
      const s = d.add(source, name);
      stacks.set(s.name, s);
      return s;
    }),
    check: vi.fn<StackCalls["check"]>(async (name, body) => {
      known(name);
      return d.check(name, body);
    }),
    approve: vi.fn<StackCalls["approve"]>(async (name) => known(name)),
    start: vi.fn<StackCalls["start"]>(async (name) => known(name)),
    update: vi.fn<StackCalls["update"]>(async () => {
      throw new TypeError("update not expected in Add");
    }),
    setEnabled: vi.fn<StackCalls["setEnabled"]>(async () => {
      throw new TypeError("setEnabled not expected in Add");
    }),
    remove: vi.fn<StackCalls["remove"]>(async (name) => {
      known(name);
      stacks.delete(name);
    }),
  } satisfies StackCalls;
  return { calls, stacks, known };
}

/** A proposal from a check body: disabled and declined with the toggle applied, and what switched along. */
function propose(body: StackEnabledCheckIn, opts: { dependents?: Record<string, string[]>; disabled?: string[] } = {}) {
  const disabled = new Set(body.disabled ?? opts.disabled ?? []);
  const declined = new Set(body.declined ?? []);
  const switched: string[] = [];
  const t = body.toggle;
  if (t?.service) {
    for (const u of [t.service, ...(t.on ? [] : (opts.dependents?.[t.service] ?? []))]) {
      const was = disabled.has(u);
      if (t.on) disabled.delete(u);
      else disabled.add(u);
      if (u !== t.service && was !== disabled.has(u)) switched.push(u);
    }
  }
  if (t?.grant) {
    if (t.on) declined.delete(t.grant);
    else declined.add(t.grant);
  }
  return { disabled, declined, switched, target: t?.service ?? t?.grant };
}

function render_(calls: StackCalls) {
  return render(Harness, { props: { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }), calls } });
}

const addedStack = (name: string, source = `github:alice/${name}`): Stack => ({
  name,
  label: "",
  address: "",
  source,
  source_parts: { name: `alice/${name}`, owner: "alice", web_url: `https://github.com/alice/${name}`, local: false },
  source_dirty: false,
  created_at: "2026-11-26T00:00:00Z",
  fetched: {
    at: "2026-11-26T00:00:00Z",
    rev: "abcdef1234567890",
    url: `git+ssh://git@github.com/alice/${name}.git?ref=main&rev=abcdef1234567890`,
    manifest: {
      name,
      version: "1.0",
      health: { units: [name] },
    },
  },
  commits: [],
  generation: 0,
  generations: [],
  new_grants: [],
  declined_grants: [],
  restart_needed: false,
  idle_grants: [],
  running: false,
  want_running: false,
  autostart: true,
  frozen: false,
  update_state: "up_to_date",
  update_reasons: [],
  folders: [],
  disabled_services: [],
  grant_changes: [],
  new_services: [],
  app_updates: [],
  app_versions: [],
  quiet_updates: "default",
  added_egress: [],
  links: [],
  health: { state: "not-installed", active: 0, total: 0, failed: [] },
  network: { address: "", gateway: "", nodes: [], other_stacks: 0, reachable_from: [] },
  variables: [],
  variables_ready: true,
});

/** A one-service stack with no grants: the wizard goes straight to Configure. */
const singleCheck = (name: string): StackEnabledCheck => ({
  disabled: [],
  declined: [],
  switched: [],
  services: [{ unit: `${name}.service`, on: true, locked: true, lock_reason: "last_service", added: true }],
  grants: [],
  variables_ready: true,
  missing_variables: [],
  restart_needed: false,
});

const privateRepo = (pub: string, fingerprint: string, deployKeyUrl: string) =>
  new ProblemError(403, "private_repo", "cannot access private repository", {
    code: "private_repo",
    public_key: pub,
    fingerprint,
    deploy_key_url: deployKeyUrl,
    host_key: true,
  });

const defaultMarketplaces: Marketplace[] = [
  {
    id: 1,
    source: "github:homelab-ngx/marketplace",
    name: "homelab-ngx/marketplace",
    stacks: 23,
    skipped: 0,
    fetched_at: "2026-12-08T04:00:00Z",
    state: "fetched",
  },
  {
    id: 2,
    source: "github:kim/homelab-marketplace",
    name: "kim/homelab-marketplace",
    stacks: 4,
    skipped: 1,
    fetched_at: "2026-12-05T04:00:00Z",
    state: "failed",
    error: "invalid_index",
    error_at: "2026-12-08T05:00:00Z",
  },
];

const fixtureApps: MarketplaceSearchApp[] = [
  {
    unit: "actual.service",
    label: "Actual Budget",
    description: "A local-first personal finance app.",
    upstream: "https://actualbudget.org",
    icon: "actual-budget",
    source: "github:homelab-ngx/stack-actual",
    source_parts: { name: "homelab-ngx/stack-actual", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-actual", local: false },
    stack: "actual",
    stack_apps: 1,
    version: "1.1",
    featured: false,
    installed: 0,
  },
  {
    unit: "bazarr.service",
    label: "Bazarr",
    description: "Subtitles companion.",
    upstream: "https://www.bazarr.media",
    icon: "bazarr",
    source: "github:homelab-ngx/stack-arr",
    source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
    stack: "arr",
    stack_apps: 3,
    version: "1.1",
    featured: false,
    installed: 2,
  },
  {
    unit: "immich-server.service",
    label: "Immich",
    description: "Self-hosted photo and video management.",
    upstream: "https://immich.app",
    icon: "immich",
    source: "github:homelab-ngx/stack-immich",
    source_parts: { name: "homelab-ngx/stack-immich", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-immich", local: false },
    stack: "immich",
    stack_apps: 1,
    version: "1.1",
    featured: true,
    installed: 1,
  },
  {
    unit: "radarr.service",
    label: "Radarr",
    description: "Movie organizer for usenet and torrent users.",
    upstream: "https://radarr.video",
    icon: "radarr",
    source: "github:homelab-ngx/stack-arr",
    source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
    stack: "arr",
    stack_apps: 3,
    version: "1.1",
    featured: false,
    installed: 2,
  },
  {
    unit: "rtorrent.service",
    label: "rTorrent",
    description: "A BitTorrent client for ncurses.",
    upstream: "https://github.com/rakshasa/rtorrent",
    icon: "rtorrent",
    source: "github:kim/stack-rtorrent",
    source_parts: { name: "kim/stack-rtorrent", owner: "kim", web_url: "https://github.com/kim/stack-rtorrent", local: false },
    stack: "rtorrent",
    stack_apps: 1,
    version: "1.1",
    featured: false,
    problem: "fetch_failed",
    problem_detail: "git ls-remote: connection timed out",
    installed: 0,
  },
  {
    unit: "",
    label: "kim/stack-jellyfin",
    description: "",
    source: "github:kim/stack-jellyfin",
    source_parts: { name: "kim/stack-jellyfin", owner: "kim", web_url: "https://github.com/kim/stack-jellyfin", local: false },
    stack: "",
    stack_apps: 0,
    version: "",
    featured: false,
    problem: "manifest_too_new",
    problem_detail: "manifest version 2.0 needs a newer host",
    installed: 0,
  },
  {
    unit: "sonarr.service",
    label: "Sonarr",
    description: "Smart PVR for newsgroup and bittorrent users.",
    upstream: "https://sonarr.tv",
    icon: "sonarr",
    source: "github:homelab-ngx/stack-arr",
    source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
    stack: "arr",
    stack_apps: 3,
    version: "1.1",
    featured: false,
    installed: 2,
  },
];

function mockMarketplaceGet(
  opts: {
    marketplaces?: Marketplace[];
    search?: (q: string) => MarketplaceSearchApp[];
    stacks?: Map<string, Stack>;
  } = {},
) {
  return mockGet({
    "/marketplaces": () => opts.marketplaces ?? defaultMarketplaces,
    "/marketplaces-search": (init) => {
      const q = init.params?.query?.q;
      return opts.search ? opts.search(typeof q === "string" ? q : "") : fixtureApps;
    },
    "/stacks/{name}": (init) => {
      const s = opts.stacks?.get(String(init.params?.path?.name ?? ""));
      if (!s) throw new TypeError("unmocked stack");
      return s;
    },
  });
}

async function selectGitKind() {
  await fireEvent.click(screen.getByRole("radio", { name: "Git Repository" }));
}

async function readGit(url: string) {
  await selectGitKind();
  await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), { target: { value: url } });
  await fireEvent.click(screen.getByRole("button", { name: "Read Source" }));
}

const isGitKind = () => (screen.getByRole("radio", { name: "Git Repository" }) as HTMLInputElement).checked;

describe("stacks/add (Git repository)", () => {
  it("shows nothing about SSH keys when adding a public repository", async () => {
    const fake = fakeCalls({
      add: (source) => addedStack("public-app", source),
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    await readGit("https://github.com/alice/public-app");

    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    // The pasted URL goes to the daemon as it is: the daemon reads it.
    expect(fake.calls.add).toHaveBeenCalledWith("https://github.com/alice/public-app", undefined);
    expect(screen.queryByText("Deploy Key Needed")).toBeNull();
  });

  it("sends any pasted text, has no branch box, and shows the daemon's invalid_source", async () => {
    const fake = fakeCalls({
      add: (source) => {
        if (!source.startsWith("github:")) throw new ProblemError(400, "invalid_source", "not a source: use github:owner/repo or a git URL");
        return addedStack("x", source);
      },
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    await selectGitKind();
    const read = screen.getByRole("button", { name: "Read Source" }) as HTMLButtonElement;
    expect(read.disabled).toBe(true);
    expect(screen.queryByPlaceholderText("default branch")).toBeNull();

    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "not a url" },
    });
    expect(read.disabled).toBe(false);
    expect(screen.queryByText(/Not a git URL/)).toBeNull();
    await fireEvent.click(read);

    await vi.waitFor(() => expect(screen.getByRole("alert").textContent).toContain("not a source"));
    expect(fake.calls.add).toHaveBeenCalledWith("not a url", undefined);
    expect(fake.calls.check).not.toHaveBeenCalled();
  });

  it("sends a folder path as typed", async () => {
    const fake = fakeCalls({
      add: (source) => addedStack("media", source),
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    await fireEvent.click(screen.getByRole("radio", { name: "Local Directory" }));
    await fireEvent.input(screen.getByPlaceholderText("/srv/stacks/paperless"), { target: { value: "/srv/stacks/media" } });
    await fireEvent.click(screen.getByRole("button", { name: "Read Source" }));

    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.add).toHaveBeenCalledWith("/srv/stacks/media", undefined);
  });

  it("shows the deploy key and link on private_repo, then retries to install", async () => {
    const pub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPrivateRepoKey homelab-ngx";
    let keyAdded = false;
    const fake = fakeCalls({
      add: (source) => {
        if (!keyAdded) throw privateRepo(pub, "SHA256:privfp789", "https://github.com/alice/private-app/settings/keys/new");
        return addedStack("private-app", source);
      },
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    render_(fake.calls);
    await readGit("https://github.com/alice/private-app");

    await vi.waitFor(() => expect(screen.getByText("Deploy Key Needed")).toBeTruthy());
    expect(screen.getByText(pub)).toBeTruthy();
    expect(screen.getByText("SHA256:privfp789")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open Deploy Keys" }).getAttribute("href")).toBe(
      "https://github.com/alice/private-app/settings/keys/new",
    );

    await fireEvent.click(screen.getByRole("button", { name: "Copy Key" }));
    expect(writeText).toHaveBeenCalledWith(pub);

    // The operator adds the key to the repository, then retries.
    keyAdded = true;
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(screen.queryByText("Deploy Key Needed")).toBeNull();
    expect(fake.calls.add).toHaveBeenCalledTimes(2);
    expect(fake.calls.add).toHaveBeenLastCalledWith("https://github.com/alice/private-app", undefined);
  });

  it("walks through Services, Access and Configure using daemon check verdicts", async () => {
    const torrent: Stack = {
      ...addedStack("torrent", "github:homelab-ngx/stack-torrent"),
      variables_ready: false,
      variables: [
        {
          name: "VPN_PRIVATE_KEY",
          kind: "secret",
          declared: true,
          required: true,
          secret: true,
          in_env: false,
          set: true,
          source: "stored",
          description: "",
        },
        {
          name: "MEDIA_DIR",
          kind: "path",
          declared: true,
          required: true,
          secret: false,
          in_env: false,
          set: false,
          source: "unset",
          mount: "/pool/media",
          description: "",
        },
      ],
      fetched: {
        at: "2026-12-07T00:00:00Z",
        rev: "4d62b0d1234567890",
        url: "github:homelab-ngx/stack-torrent",
        manifest: {
          name: "torrent",
          version: "1.0",
          health: { units: ["vpn.service", "transmission.service", "qui.service"] },
        },
      },
    };

    // Turning Transmission off switches Qui (which needs it) off too.
    const dependents = { "transmission.service": ["qui.service"] };
    const services: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required", added: true },
      { unit: "transmission.service", label: "Transmission", on: true, locked: false, added: true },
      { unit: "qui.service", label: "Qui", on: true, locked: false, added: true },
    ];
    // A first install: every grant is added and waits for approval.
    const grants: Schema<"StackGrantVerdict">[] = [
      {
        key: "route:qui.home.example",
        kind: "route",
        subject: "qui.home.example",
        fields: [{ name: "port", value: "7476" }],
        on: true,
        change: "added",
        needs_approval: true,
      },
      {
        key: "storage:MEDIA_DIR",
        kind: "storage",
        subject: "MEDIA_DIR",
        fields: [
          { name: "mount", value: "/pool/media" },
          { name: "mode", value: "read-write" },
        ],
        may_fail: true,
        needs_restart: true,
        on: true,
        change: "added",
        needs_approval: true,
      },
    ];
    const fake = fakeCalls({
      add: () => torrent,
      check: (_name, body) => {
        expect(body.rev).toBe("4d62b0d1234567890");
        const p = propose(body, { dependents });
        // MEDIA_DIR is unset; declining its storage grant leaves nothing missing.
        const missing = p.declined.has("storage:MEDIA_DIR") ? [] : ["MEDIA_DIR"];
        return {
          disabled: [...p.disabled],
          declined: [...p.declined],
          switched: p.switched,
          toggle_target: p.target,
          services: services.map((s) => ({ ...s, on: !p.disabled.has(s.unit) })),
          grants: grants.map((g) => ({ ...g, on: !p.declined.has(g.key) })),
          variables_ready: missing.length === 0,
          missing_variables: missing,
          restart_needed: false,
        };
      },
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    await readGit("https://github.com/homelab-ngx/stack-torrent");

    // Step 2: Services
    await vi.waitFor(() => expect(screen.getByText("VPN")).toBeTruthy());
    expect(fake.calls.check).toHaveBeenCalledWith("torrent", { rev: "4d62b0d1234567890" });
    const checkboxes = () => screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(checkboxes()).toHaveLength(3);
    expect(checkboxes()[0]!.disabled).toBe(true);
    await fireEvent.click(checkboxes()[1]!);
    await vi.waitFor(() => expect(checkboxes().map((b) => b.checked)).toEqual([true, false, false]));
    expect(fake.calls.check).toHaveBeenLastCalledWith("torrent", {
      rev: "4d62b0d1234567890",
      disabled: [],
      declined: [],
      toggle: { service: "transmission.service", on: false },
    });
    expect(screen.getByText("Qui is also off, since it needs Transmission.")).toBeTruthy();

    // Next -> Step 3: Access; Back returns to Services and Next comes back.
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText("qui.home.example")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(screen.getByText("Transmission")).toBeTruthy();
    expect(checkboxes().map((b) => b.checked)).toEqual([true, false, false]);
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));

    const grantBoxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    await fireEvent.click(grantBoxes[1]!);
    expect(await screen.findByText("May fail")).toBeTruthy();
    expect(screen.getByText("The stack may not start without storage. A failed start rolls back.")).toBeTruthy();
    expect(fake.calls.check).toHaveBeenLastCalledWith("torrent", {
      rev: "4d62b0d1234567890",
      disabled: ["transmission.service", "qui.service"],
      declined: [],
      toggle: { grant: "storage:MEDIA_DIR", on: false },
    });

    // Next -> Step 4: Configure
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.queryByText("MEDIA_DIR")).toBeNull();
    const installBtn = screen.getByRole("button", { name: "Approve and Install" }) as HTMLButtonElement;
    expect(installBtn.disabled).toBe(false);

    // Back returns to Access, then Next returns to Configure.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(screen.getByText("qui.home.example")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));

    // Approve and install sends the proposal's disabled + declined at once, then starts.
    expect(fake.calls.approve).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Approve and Install" }));
    await vi.waitFor(() => expect(fake.calls.start).toHaveBeenCalledWith("torrent"));
    expect(fake.calls.approve).toHaveBeenCalledWith("torrent", {
      rev: "4d62b0d1234567890",
      disabled: ["transmission.service", "qui.service"],
      declined: ["storage:MEDIA_DIR"],
    });
    expect(fake.calls.setEnabled).not.toHaveBeenCalled();
  });

  it("shows the 32-character Name hint on invalid stack name", async () => {
    mockMarketplaceGet();
    render_(fakeCalls({ check: () => singleCheck("x") }).calls);
    await selectGitKind();
    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "BAD_NAME" } });
    expect(screen.getByText("Up to 32 lowercase letters, digits and dashes, starting with a letter.")).toBeTruthy();
  });
});

describe("stacks/add (Marketplace)", () => {
  it("opens on Marketplace by default with top-level app rows, part-of stack links only for multi-app stacks, and the daemon's installed count", async () => {
    mockMarketplaceGet();
    render_(fakeCalls({ check: () => singleCheck("x") }).calls);

    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    expect(await screen.findByText("Actual Budget")).toBeTruthy();

    // Multi-app stack entries show a quiet "Stack <stack>" line linking to the stack repo; one-app stacks do not.
    const sonarrRow = screen.getByText("Sonarr").closest("tr")!;
    const partOfLink = within(sonarrRow).getByRole("link", { name: "arr" });
    expect(partOfLink.getAttribute("href")).toBe("https://github.com/homelab-ngx/stack-arr");
    expect(partOfLink.getAttribute("rel")).toBe("noopener noreferrer nofollow");

    const actualRow = screen.getByText("Actual Budget").closest("tr")!;
    expect(within(actualRow).queryByText(/^Stack /)).toBeNull();
    expect(within(actualRow).queryByText(/Installed/)).toBeNull();
    expect(within(actualRow).getByRole("button", { name: "Add" })).toBeTruthy();

    // Previously-fetched failed marketplace does not show the top alert.
    expect(screen.queryByText(/could not be fetched/)).toBeNull();

    const immichRow = screen.getByText("Immich").closest("tr")!;
    expect(within(immichRow).queryByText(/^Stack /)).toBeNull();
    expect(within(immichRow).getAllByText("Installed").length).toBeGreaterThan(0);
    expect(within(immichRow).getByRole("button", { name: "Add" })).toBeTruthy();

    // Installed twice: the count shows, and Add is still offered.
    expect(within(sonarrRow).getAllByText("Installed (2)").length).toBeGreaterThan(0);
    expect(within(sonarrRow).getByRole("button", { name: "Add" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add Under Another Name" })).toBeNull();

    expect(within(immichRow).getAllByText("Featured").length).toBeGreaterThan(0);
    expect(within(sonarrRow).queryByText("Featured")).toBeNull();
  });

  it("shows a stack's problem and offers no Add, a last-read listing included", async () => {
    mockMarketplaceGet();
    render_(fakeCalls({ check: () => singleCheck("x") }).calls);

    // A failed fetch that kept the last listing: the app shows, but cannot be added.
    const rtorrentRow = (await screen.findByText("rTorrent")).closest("tr")!;
    expect(within(rtorrentRow).getByText("kim/stack-rtorrent")).toBeTruthy();
    const fetchFailed = within(rtorrentRow).getAllByRole("button", { name: "Fetch failed" });
    expect(fetchFailed[0]!.getAttribute("title")).toBe("git ls-remote: connection timed out");
    expect(within(rtorrentRow).queryByRole("button", { name: "Add" })).toBeNull();
    expect(within(rtorrentRow).queryByText(/Installed/)).toBeNull();

    // A manifest this host cannot read: one row named after the repo, with no unit.
    const jellyfinRow = screen.getAllByText("kim/stack-jellyfin")[0]!.closest("tr")!;
    const tooNew = within(jellyfinRow).getAllByRole("button", { name: "Needs newer host" });
    await fireEvent.click(tooNew[0]!);
    expect(within(jellyfinRow).getAllByText("manifest version 2.0 needs a newer host").length).toBeGreaterThan(0);
    expect(within(jellyfinRow).queryByRole("button", { name: "Add" })).toBeNull();
    expect(within(jellyfinRow).queryByRole("button", { name: "Continue" })).toBeNull();
  });

  it("adds a stack with no apps without picking one", async () => {
    const empty: MarketplaceSearchApp = {
      unit: "",
      label: "actual",
      description: "Actual Budget.",
      source: "github:homelab-ngx/stack-actual",
      source_parts: { name: "homelab-ngx/stack-actual", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-actual", local: false },
      stack: "actual",
      stack_apps: 0,
      version: "1.1",
      featured: false,
      installed: 0,
    };
    const fake = fakeCalls({
      add: (source) => addedStack("actual", source),
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ search: () => [empty], stacks: fake.stacks });

    render_(fake.calls);
    const row = (await screen.findByText("actual")).closest("tr")!;
    await fireEvent.click(within(row).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.check).toHaveBeenCalledWith("actual", { rev: "abcdef1234567890" });
  });

  it("debounces search 150ms and renders matching top-level apps", async () => {
    vi.useFakeTimers();
    const get = mockMarketplaceGet({
      search: (q) => (q === "torrent" ? fixtureApps.filter((a) => a.label === "Sonarr" || a.label === "Radarr") : fixtureApps),
    });

    render_(fakeCalls({ check: () => singleCheck("x") }).calls);
    await vi.waitFor(() => expect(screen.getByText("Actual Budget")).toBeTruthy());

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search Apps" }), { target: { value: "torrent" } });
    expect(get).not.toHaveBeenCalledWith("/marketplaces-search", { params: { query: { q: "torrent" } } });

    await vi.advanceTimersByTimeAsync(150);
    await vi.waitFor(() => expect(screen.queryByText("Actual Budget")).toBeNull());

    expect(screen.getByText("Sonarr")).toBeTruthy();
    expect(screen.getByText("Radarr")).toBeTruthy();
    expect(screen.queryByText("Bazarr")).toBeNull();
  });

  it("hands off Add to the right step and reuses the fetched stack on Back then Add", async () => {
    const fake = fakeCalls({
      add: (source) => addedStack("actual", source),
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    const actualRow = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    // Single-service stack with no grants skips Services and Access: straight to Configure.
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.add).toHaveBeenCalledWith("github:homelab-ngx/stack-actual", undefined);
    expect(fake.calls.check).toHaveBeenCalledWith("actual", { rev: "abcdef1234567890", app: "actual.service" });
    const steps = within(screen.getByRole("list", { name: "Steps" })).getAllByRole("listitem");
    expect(steps[3]!.getAttribute("aria-current")).toBe("step");

    // Back skips to Source (Marketplace); Add on the same row reuses the stack: no second add, no second check.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    const actualRowAgain = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRowAgain).getByRole("button", { name: "Add" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.add).toHaveBeenCalledTimes(1);
    expect(fake.calls.check).toHaveBeenCalledTimes(1);
  });

  it("sends the picked app with the check and renders the daemon's preselection", async () => {
    const arrApp = (unit: string, label: string): MarketplaceSearchApp => ({
      unit,
      label,
      description: `${label}.`,
      source: "github:homelab-ngx/stack-arr",
      source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
      stack: "arr",
      stack_apps: 2,
      version: "1.1",
      featured: false,
      installed: 0,
    });
    const arrApps = [arrApp("sonarr.service", "Sonarr"), arrApp("radarr.service", "Radarr")];

    const services: Schema<"StackServiceVerdict">[] = [
      { unit: "sonarr.service", label: "Sonarr", on: true, locked: false, added: true },
      { unit: "radarr.service", label: "Radarr", on: true, locked: false, added: true },
      { unit: "postgresql.service", label: "PostgreSQL", on: true, locked: false, added: true },
    ];
    // The daemon's preselection: the picked app's sibling apps start off, support services stay on.
    const others: Record<string, string[]> = { "sonarr.service": ["radarr.service"], "radarr.service": ["sonarr.service"] };
    const fake = fakeCalls({
      add: (source) => addedStack("arr", source),
      check: (_name, body) => {
        const p = propose(body, { disabled: body.app ? others[body.app] : [] });
        return {
          disabled: [...p.disabled],
          declined: [...p.declined],
          switched: p.switched,
          services: services.map((s) => ({ ...s, on: !p.disabled.has(s.unit) })),
          grants: [],
          variables_ready: true,
          missing_variables: [],
          restart_needed: false,
        };
      },
    });
    mockMarketplaceGet({ search: () => arrApps, stacks: fake.stacks });

    render_(fake.calls);
    const sonarrRow = (await screen.findByText("Sonarr")).closest("tr")!;
    await fireEvent.click(within(sonarrRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByText("PostgreSQL")).toBeTruthy());
    expect(fake.calls.check).toHaveBeenCalledWith("arr", { rev: "abcdef1234567890", app: "sonarr.service" });
    const boxes = () => (screen.getAllByRole("checkbox") as HTMLInputElement[]).map((b) => b.checked);
    expect(boxes()).toEqual([true, false, true]);

    // Back to Marketplace and Add on Radarr reuses the fetched stack but checks again with Radarr picked.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    const radarrRow = (await screen.findByText("Radarr")).closest("tr")!;
    await fireEvent.click(within(radarrRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(boxes()).toEqual([false, true, true]));
    expect(fake.calls.check).toHaveBeenLastCalledWith("arr", { rev: "abcdef1234567890", app: "radarr.service" });
    expect(fake.calls.add).toHaveBeenCalledTimes(1);
  });

  it("continues an added stack at ?stack=<name>", async () => {
    const fake = fakeCalls({
      check: (name, body) => {
        expect(body).toEqual({ rev: "abcdef1234567890" });
        return {
          ...singleCheck(name),
          services: [
            { unit: "immich-server.service", label: "Immich", on: true, locked: false, added: true },
            { unit: "postgresql.service", label: "PostgreSQL", on: true, locked: true, lock_reason: "required", added: true },
          ],
        };
      },
    });
    fake.stacks.set("immich", addedStack("immich", "github:homelab-ngx/stack-immich"));
    mockMarketplaceGet({ stacks: fake.stacks });
    nav.url.href = "http://localhost/stacks/add?stack=immich";

    render_(fake.calls);
    await vi.waitFor(() => expect(screen.getByText("PostgreSQL")).toBeTruthy());
    expect(fake.calls.check).toHaveBeenCalledWith("immich", { rev: "abcdef1234567890" });
    expect(fake.calls.add).not.toHaveBeenCalled();
  });

  it("asks for another name on the Marketplace step on stack_exists, keeping the picked app", async () => {
    const fake = fakeCalls({
      add: (source, name) => {
        if (!name || name === "arr") throw new ProblemError(409, "stack_exists", 'stack "arr" already exists');
        return addedStack(name, source);
      },
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    const sonarrRow = (await screen.findByText("Sonarr")).closest("tr")!;
    await fireEvent.click(within(sonarrRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Set another name below."));
    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    expect(isGitKind()).toBe(false);
    expect(screen.queryByPlaceholderText("https://github.com/owner/homelab-paperless")).toBeNull();
    const nameInput = screen.getByLabelText("Name");
    await vi.waitFor(() => expect(document.activeElement).toBe(nameInput));
    expect(fake.calls.check).not.toHaveBeenCalled();

    await fireEvent.input(nameInput, { target: { value: "arr2" } });
    await fireEvent.submit(nameInput.closest("form")!);
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.add).toHaveBeenLastCalledWith("github:homelab-ngx/stack-arr", "arr2");
    expect(fake.calls.check).toHaveBeenCalledWith("arr2", { rev: "abcdef1234567890", app: "sonarr.service" });

    // Back, then Add on the same app again: the stack just added under arr2 continues, with no second add.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    const sonarrAgain = (await screen.findByText("Sonarr")).closest("tr")!;
    await fireEvent.click(within(sonarrAgain).getByRole("button", { name: "Add" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.add).toHaveBeenCalledTimes(2);
    expect(fake.calls.check).toHaveBeenCalledTimes(1);
  });

  it("shows the deploy-key card for a private repo added from Marketplace", async () => {
    const pub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMarketplaceKey homelab-ngx";
    let keyAdded = false;
    const fake = fakeCalls({
      add: (source) => {
        if (!keyAdded) throw privateRepo(pub, "SHA256:mkfp", "https://github.com/homelab-ngx/stack-actual/settings/keys/new");
        return addedStack("actual", source);
      },
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet({ stacks: fake.stacks });

    render_(fake.calls);
    const actualRow = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByText("Deploy Key Needed")).toBeTruthy());
    expect(screen.getByText(pub)).toBeTruthy();

    keyAdded = true;
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and Install" })).toBeTruthy());
    expect(fake.calls.add).toHaveBeenLastCalledWith("github:homelab-ngx/stack-actual", undefined);
    expect(fake.calls.check).toHaveBeenCalledWith("actual", { rev: "abcdef1234567890", app: "actual.service" });
  });

  it("shows alert for never-fetched failed marketplace and manages marketplaces in the dialog", async () => {
    const failedNeverFetched: Marketplace[] = [
      {
        id: 1,
        source: "github:homelab-ngx/marketplace",
        name: "homelab-ngx/marketplace",
        stacks: 0,
        skipped: 0,
        state: "failed",
        error: "fetch_failed",
      },
      defaultMarketplaces[1]!,
    ];
    mockMarketplaceGet({ marketplaces: failedNeverFetched, search: () => [] });
    const post = mockPost({
      "/marketplaces/{id}/refresh": () => defaultMarketplaces[0]!,
      "/marketplaces": () => defaultMarketplaces[0]!,
    });

    render_(fakeCalls({ check: () => singleCheck("x") }).calls);

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("homelab-ngx/marketplace could not be fetched.");
    expect(screen.getByText("No apps are listed. A marketplace lists its apps once it is fetched.")).toBeTruthy();

    // Open Marketplaces dialog via the link in the alert.
    await fireEvent.click(within(alert).getByRole("button", { name: "Manage Marketplaces" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("invalid index")).toBeTruthy();

    // Refresh all sends one request per row.
    await fireEvent.click(within(dialog).getByRole("button", { name: "Refresh All" }));
    await vi.waitFor(() => {
      expect(post).toHaveBeenCalledWith("/marketplaces/{id}/refresh", { params: { path: { id: 1 } } });
      expect(post).toHaveBeenCalledWith("/marketplaces/{id}/refresh", { params: { path: { id: 2 } } });
    });

    // Add Marketplace shows confirm step with Cancel, Back, Add Marketplace and the not-reviewed alert.
    expect((within(dialog).getByRole("button", { name: "Add Marketplace" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.input(within(dialog).getByLabelText("Marketplace URL"), {
      target: { value: "https://github.com/alex/homelab-market" },
    });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Add Marketplace" }));

    expect(await within(dialog).findByText("https://github.com/alex/homelab-market")).toBeTruthy();
    expect(within(dialog).getByText(/Listings are not reviewed by homelab-ngx/)).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Back" })).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole("button", { name: "Add Marketplace" }));
    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/marketplaces", { body: { source: "https://github.com/alex/homelab-market" } }),
    );
  });

  it("stays on the Marketplace step on iface_taken, and another kind of source drops the name box", async () => {
    const fake = fakeCalls({
      add: () => {
        throw new ProblemError(409, "iface_taken", 'interface prefix for "actual" is already taken');
      },
      check: (name) => singleCheck(name),
    });
    mockMarketplaceGet();

    render_(fake.calls);
    const actualRow = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByRole("alert").textContent).toContain("already taken"));
    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    await vi.waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Name")));
    expect(screen.getByText("Actual Budget")).toBeTruthy();
    expect(fake.calls.check).not.toHaveBeenCalled();

    // Git repository and back: the name asked for the marketplace app goes, and so does the error.
    await selectGitKind();
    await fireEvent.click(screen.getByRole("radio", { name: "Marketplace" }));
    expect(screen.queryByLabelText("Name")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(fake.calls.add).toHaveBeenCalledTimes(1);
  });

  it("shows empty messages when no marketplaces are configured or a search has no matches", async () => {
    vi.useFakeTimers();
    mockMarketplaceGet({ marketplaces: [], search: () => [] });
    render_(fakeCalls({ check: () => singleCheck("x") }).calls);

    expect(await screen.findByText("No marketplaces are added. Add one under Manage Marketplaces.")).toBeTruthy();

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search Apps" }), { target: { value: "paperless" } });
    await vi.advanceTimersByTimeAsync(150);
    expect(await screen.findByText("No app matches “paperless”.")).toBeTruthy();
  });
});
