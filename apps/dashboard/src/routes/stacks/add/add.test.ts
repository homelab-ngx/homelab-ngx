import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Marketplace, type MarketplaceSearchApp, type Schema, type Stack } from "#lib/api/client.ts";
import Harness from "./AddHarness.test.svelte";

vi.mock("$app/navigation", () => ({ goto: vi.fn(async () => {}) }));
vi.mock("$app/state", () => ({ page: { url: new URL("http://localhost/stacks/add") } }));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const addedStack = (name: string, source = `github:alice/${name}`): Stack =>
  ({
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
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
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
    variables: [],
    variables_ready: true,
  }) as unknown as Stack;

const singleCheck = (name: string): Schema<"StackEnabledCheck"> => ({
  disabled: [],
  declined: [],
  switched: [],
  services: [{ unit: `${name}.service`, on: true, locked: true, lock_reason: "last_service" }],
  grants: [],
  variables_ready: true,
  missing_variables: [],
  restart_needed: false,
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
    readable: true,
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
    readable: true,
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
    readable: true,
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
    readable: true,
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
    version: "2.0",
    readable: false,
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
    readable: true,
    installed: 2,
  },
];

function mockMarketplaceGet(
  opts: {
    marketplaces?: Marketplace[];
    search?: (q: string) => MarketplaceSearchApp[];
    stack?: (name: string) => Stack;
  } = {},
) {
  const mps = opts.marketplaces ?? defaultMarketplaces;
  return vi.spyOn(api, "GET").mockImplementation(((path: string, init?: { params?: { query?: { q?: string }; path?: { name?: string } } }) => {
    if (path === "/marketplaces") {
      return Promise.resolve({ data: mps, response: new Response(null, { status: 200 }) });
    }
    if (path === "/marketplaces-search") {
      const q = init?.params?.query?.q ?? "";
      const data = opts.search ? opts.search(q) : fixtureApps;
      return Promise.resolve({ data, response: new Response(null, { status: 200 }) });
    }
    if (path === "/stacks/{name}" && opts.stack) {
      const n = init?.params?.path?.name ?? "";
      return Promise.resolve({ data: opts.stack(n), response: new Response(null, { status: 200 }) });
    }
    return Promise.reject(new TypeError(`unmocked GET ${path}`));
  }) as never);
}

async function selectGitKind() {
  await fireEvent.click(screen.getByRole("radio", { name: "Git repository" }));
}

describe("stacks/add (Git repository)", () => {
  it("shows nothing about SSH keys when adding a public repository", async () => {
    mockMarketplaceGet();
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: addedStack("public-app"), response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: singleCheck("public-app"), response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    await selectGitKind();
    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "https://github.com/alice/public-app" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    // The pasted URL goes to the daemon as it is: the daemon reads it.
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "https://github.com/alice/public-app", name: undefined } });
    expect(screen.queryByText("Deploy key needed")).toBeNull();
  });

  it("sends any pasted text, has no branch box, and shows the daemon's invalid_source", async () => {
    mockMarketplaceGet();
    const post = vi.spyOn(api, "POST").mockResolvedValueOnce({
      error: { code: "invalid_source", detail: "not a source: use github:owner/repo or a git URL" },
      response: new Response(null, { status: 400 }),
    } as never);

    render(Harness, { props: { client: new QueryClient() } });
    await selectGitKind();
    const read = screen.getByRole("button", { name: "Read the repo" }) as HTMLButtonElement;
    expect(read.disabled).toBe(true);
    expect(screen.queryByPlaceholderText("default branch")).toBeNull();

    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "not a url" },
    });
    expect(read.disabled).toBe(false);
    expect(screen.queryByText(/Not a git URL/)).toBeNull();
    await fireEvent.click(read);

    await vi.waitFor(() => expect(screen.getByRole("alert").textContent).toContain("not a source"));
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "not a url", name: undefined } });
  });

  it("sends a folder path as typed", async () => {
    mockMarketplaceGet();
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: addedStack("media"), response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: singleCheck("media"), response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    await fireEvent.click(screen.getByRole("radio", { name: "Local folder" }));
    await fireEvent.input(screen.getByPlaceholderText("/srv/stacks/paperless"), { target: { value: "/srv/stacks/media" } });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "/srv/stacks/media", name: undefined } });
  });

  it("shows the deploy key and link on private_repo, then retries to install", async () => {
    mockMarketplaceGet();
    const pub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPrivateRepoKey homelab-ngx";
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({
        error: {
          code: "private_repo",
          detail: "cannot access private repository",
          public_key: pub,
          fingerprint: "SHA256:privfp789",
          deploy_key_url: "https://github.com/alice/private-app/settings/keys/new",
          host_key: true,
        },
        response: new Response(null, { status: 403 }),
      } as never)
      .mockResolvedValueOnce({
        data: addedStack("private-app"),
        response: new Response(null, { status: 201 }),
      } as never)
      .mockResolvedValueOnce({
        data: singleCheck("private-app"),
        response: new Response(null, { status: 200 }),
      } as never);

    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    render(Harness, { props: { client: new QueryClient() } });
    await selectGitKind();
    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "https://github.com/alice/private-app" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    await vi.waitFor(() => expect(screen.getByText("Deploy key needed")).toBeTruthy());
    expect(screen.getByText(pub)).toBeTruthy();
    expect(screen.getByText("SHA256:privfp789")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open deploy keys" }).getAttribute("href")).toBe(
      "https://github.com/alice/private-app/settings/keys/new",
    );

    await fireEvent.click(screen.getByRole("button", { name: "Copy key" }));
    expect(writeText).toHaveBeenCalledWith(pub);

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledTimes(3);
  });

  it("walks through Services, Access and Configure using daemon check verdicts", async () => {
    mockMarketplaceGet();
    const torrent: Stack = {
      ...addedStack("torrent"),
      source: "github:homelab-ngx/stack-torrent",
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
          containers: false,
          gpu: false,
          egress: [],
          ports: [],
          routes: [{ host: "qui.home.example", port: 7476 }],
          health: { units: ["vpn.service", "transmission.service"] },
        },
      },
    } as unknown as Stack;

    const services: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "transmission.service", label: "Transmission", on: true, locked: false },
    ];
    const grants: Schema<"StackGrantVerdict">[] = [
      { key: "route:qui.home.example", kind: "route", subject: "qui.home.example", fields: [{ name: "port", value: "7476" }], on: true },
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
      },
    ];
    const check0: Schema<"StackEnabledCheck"> = {
      disabled: [],
      declined: [],
      switched: [],
      services,
      grants,
      variables_ready: false,
      missing_variables: ["MEDIA_DIR"],
      restart_needed: false,
    };
    const check1: Schema<"StackEnabledCheck"> = {
      ...check0,
      disabled: ["transmission.service"],
      services: [services[0]!, { ...services[1]!, on: false }],
      toggle_target: "transmission.service",
    };
    const check2: Schema<"StackEnabledCheck"> = {
      ...check1,
      declined: ["storage:MEDIA_DIR"],
      grants: [grants[0]!, { ...grants[1]!, on: false }],
      variables_ready: true,
      missing_variables: [],
      toggle_target: "storage:MEDIA_DIR",
    };

    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: torrent, response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: check0, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: check1, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: check2, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: torrent, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: torrent, response: new Response(null, { status: 202 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    await selectGitKind();
    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "https://github.com/homelab-ngx/stack-torrent" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    // Step 2: Services
    await vi.waitFor(() => expect(screen.getByText("VPN")).toBeTruthy());
    const checkboxes = () => screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(checkboxes()).toHaveLength(2);
    expect(checkboxes()[0]!.disabled).toBe(true);
    await fireEvent.click(checkboxes()[1]!);
    await vi.waitFor(() => expect(checkboxes()[1]!.checked).toBe(false));

    // Next -> Step 3: Access
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText("qui.home.example")).toBeTruthy();
    const grantBoxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    await fireEvent.click(grantBoxes[1]!);
    expect(await screen.findByText("may fail")).toBeTruthy();
    expect(screen.getByText("May not start without storage. Failed starts roll back.")).toBeTruthy();

    // Next -> Step 4: Configure
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.queryByText("MEDIA_DIR")).toBeNull();
    const installBtn = screen.getByRole("button", { name: "Approve and install" }) as HTMLButtonElement;
    expect(installBtn.disabled).toBe(false);

    // Back returns to Access, then Next returns to Configure.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(screen.getByText("qui.home.example")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));

    // Approve and install sends disabled + declined atomically, then starts.
    await fireEvent.click(screen.getByRole("button", { name: "Approve and install" }));
    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/stacks/{name}/approve", {
        params: { path: { name: "torrent" } },
        body: {
          rev: "4d62b0d1234567890",
          disabled: ["transmission.service"],
          declined: ["storage:MEDIA_DIR"],
        },
      }),
    );
    expect(post).toHaveBeenCalledWith("/stacks/{name}/start", { params: { path: { name: "torrent" } } });
  });

  it("shows the 32-character Name hint on invalid stack name", async () => {
    mockMarketplaceGet();
    render(Harness, { props: { client: new QueryClient() } });
    await selectGitKind();
    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "BAD_NAME" } });
    expect(screen.getByText("Up to 32 lowercase letters, digits and dashes, starting with a letter.")).toBeTruthy();
  });
});

describe("stacks/add (Marketplace)", () => {
  it("opens on Marketplace by default with top-level app rows, part-of stack links only for multi-app stacks, and the daemon's installed count", async () => {
    mockMarketplaceGet();
    render(Harness, { props: { client: new QueryClient() } });

    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    expect(await screen.findByText("Actual Budget")).toBeTruthy();

    // Multi-app stack entries show quiet "part of <stack>" linking to the stack repo; one-app stacks do not.
    const sonarrRow = screen.getByText("Sonarr").closest("tr")!;
    const partOfLink = within(sonarrRow).getByRole("link", { name: "arr" });
    expect(partOfLink.getAttribute("href")).toBe("https://github.com/homelab-ngx/stack-arr");
    expect(partOfLink.getAttribute("rel")).toBe("noopener noreferrer nofollow");

    const actualRow = screen.getByText("Actual Budget").closest("tr")!;
    expect(within(actualRow).queryByText(/part of/)).toBeNull();
    expect(within(actualRow).queryByText(/Installed/)).toBeNull();
    expect(within(actualRow).getByRole("button", { name: "Add" })).toBeTruthy();

    // Previously-fetched failed marketplace does not show the top alert.
    expect(screen.queryByText(/could not be fetched/)).toBeNull();

    const immichRow = screen.getByText("Immich").closest("tr")!;
    expect(within(immichRow).queryByText(/part of/)).toBeNull();
    expect(within(immichRow).getAllByText("Installed").length).toBeGreaterThan(0);
    expect(within(immichRow).getByRole("button", { name: "Add" })).toBeTruthy();

    // Installed twice: the count shows, and Add is still offered.
    expect(within(sonarrRow).getAllByText("Installed (2)").length).toBeGreaterThan(0);
    expect(within(sonarrRow).getByRole("button", { name: "Add" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add under another name" })).toBeNull();

    const rtorrentRow = screen.getByText("rTorrent").closest("tr")!;
    expect(within(rtorrentRow).getByText("kim/stack-rtorrent")).toBeTruthy();
    expect(within(rtorrentRow).getAllByText("needs update").length).toBeGreaterThan(0);
    expect(within(rtorrentRow).queryByRole("button", { name: "Add" })).toBeNull();
    expect(within(rtorrentRow).queryByRole("button", { name: "Continue" })).toBeNull();
  });

  it("debounces search 150ms and renders matching top-level apps", async () => {
    vi.useFakeTimers();
    const get = mockMarketplaceGet({
      search: (q) => {
        if (q === "torrent") {
          return fixtureApps.filter((a) => a.label === "Sonarr" || a.label === "Radarr");
        }
        return fixtureApps;
      },
    });

    render(Harness, { props: { client: new QueryClient() } });
    await vi.waitFor(() => expect(screen.getByText("Actual Budget")).toBeTruthy());

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "torrent" } });
    expect(get).not.toHaveBeenCalledWith("/marketplaces-search", { params: { query: { q: "torrent" } } });

    await vi.advanceTimersByTimeAsync(150);
    await vi.waitFor(() => expect(screen.queryByText("Actual Budget")).toBeNull());

    expect(screen.getByText("Sonarr")).toBeTruthy();
    expect(screen.getByText("Radarr")).toBeTruthy();
    expect(screen.queryByText("Bazarr")).toBeNull();
  });

  it("hands off Add to the right step and reuses the fetched stack on Back then Add", async () => {
    mockMarketplaceGet();
    const actual = addedStack("actual", "github:homelab-ngx/stack-actual");
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: actual, response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: singleCheck("actual"), response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const actualRow = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    // Single-service stack with no grants jumps straight to Configure.
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "github:homelab-ngx/stack-actual", name: undefined } });
    expect(post).toHaveBeenCalledTimes(2);

    // Back returns to Marketplace, then Add on the same row reuses the stack without POST /stacks again.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    const actualRowAgain = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRowAgain).getByRole("button", { name: "Add" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledTimes(2);
  });

  it("preselects the picked app in the Services step for multi-app stacks while keeping support services on", async () => {
    const arrApps: MarketplaceSearchApp[] = [
      {
        unit: "sonarr.service",
        label: "Sonarr",
        description: "Smart PVR.",
        source: "github:homelab-ngx/stack-arr",
        source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
        stack: "arr",
        stack_apps: 2,
        version: "1.1",
        readable: true,
        installed: 0,
      },
      {
        unit: "radarr.service",
        label: "Radarr",
        description: "Movie manager.",
        source: "github:homelab-ngx/stack-arr",
        source_parts: { name: "homelab-ngx/stack-arr", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-arr", local: false },
        stack: "arr",
        stack_apps: 2,
        version: "1.1",
        readable: true,
        installed: 0,
      },
    ];
    mockMarketplaceGet({ search: () => arrApps });

    const arrStack: Stack = {
      ...addedStack("arr", "github:homelab-ngx/stack-arr"),
      fetched: {
        ...addedStack("arr", "github:homelab-ngx/stack-arr").fetched,
        manifest: {
          ...addedStack("arr", "github:homelab-ngx/stack-arr").fetched.manifest,
          services: [
            { unit: "sonarr.service", label: "Sonarr", description: "Smart PVR." },
            { unit: "radarr.service", label: "Radarr", description: "Movie manager." },
            { unit: "postgresql.service", label: "PostgreSQL" },
          ],
        },
      },
    } as unknown as Stack;

    const baseCheck: Schema<"StackEnabledCheck"> = {
      disabled: [],
      declined: [],
      switched: [],
      services: [
        { unit: "sonarr.service", label: "Sonarr", on: true, locked: false },
        { unit: "radarr.service", label: "Radarr", on: true, locked: false },
        { unit: "postgresql.service", label: "PostgreSQL", on: true, locked: false },
      ],
      grants: [],
      variables_ready: true,
      missing_variables: [],
      restart_needed: false,
    };
    const sonarrOnlyCheck: Schema<"StackEnabledCheck"> = {
      ...baseCheck,
      disabled: ["radarr.service"],
      services: [
        { unit: "sonarr.service", label: "Sonarr", on: true, locked: false },
        { unit: "radarr.service", label: "Radarr", on: false, locked: false },
        { unit: "postgresql.service", label: "PostgreSQL", on: true, locked: false },
      ],
    };
    const radarrOnlyCheck: Schema<"StackEnabledCheck"> = {
      ...baseCheck,
      disabled: ["sonarr.service"],
      services: [
        { unit: "sonarr.service", label: "Sonarr", on: false, locked: false },
        { unit: "radarr.service", label: "Radarr", on: true, locked: false },
        { unit: "postgresql.service", label: "PostgreSQL", on: true, locked: false },
      ],
    };

    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: arrStack, response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: baseCheck, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: sonarrOnlyCheck, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: baseCheck, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: radarrOnlyCheck, response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const sonarrRow = (await screen.findByText("Sonarr")).closest("tr")!;
    await fireEvent.click(within(sonarrRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByText("PostgreSQL")).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/stacks/{name}/enabled/check", {
      params: { path: { name: "arr" } },
      body: { rev: "abcdef1234567890", disabled: ["radarr.service"] },
    });
    const boxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(boxes.map((b) => b.checked)).toEqual([true, false, true]);

    // Back to Marketplace and Add on Radarr reuses the fetched stack but switches preselection to Radarr.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    const radarrRow = (await screen.findByText("Radarr")).closest("tr")!;
    await fireEvent.click(within(radarrRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect((screen.getAllByRole("checkbox") as HTMLInputElement[]).map((b) => b.checked)).toEqual([false, true, true]));
    expect(post.mock.calls.filter((c) => (c as unknown[])[0] === "/stacks")).toHaveLength(1);
  });

  it("asks for another name on the Marketplace step on stack_exists, keeping the picked app", async () => {
    mockMarketplaceGet();
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({
        error: { code: "stack_exists", detail: 'stack "arr" already exists' },
        response: new Response(null, { status: 409 }),
      } as never)
      .mockResolvedValueOnce({ data: addedStack("arr2", "github:homelab-ngx/stack-arr"), response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: singleCheck("arr2"), response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const sonarrRow = (await screen.findByText("Sonarr")).closest("tr")!;
    await fireEvent.click(within(sonarrRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Set another name below."));
    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    expect(screen.queryByPlaceholderText("https://github.com/owner/homelab-paperless")).toBeNull();
    const nameInput = screen.getByLabelText("Name");
    expect(document.activeElement).toBe(nameInput);

    await fireEvent.input(nameInput, { target: { value: "arr2" } });
    await fireEvent.submit(nameInput.closest("form")!);
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenNthCalledWith(2, "/stacks", { body: { source: "github:homelab-ngx/stack-arr", name: "arr2" } });
  });

  it("shows the deploy-key card for a private repo added from Marketplace", async () => {
    mockMarketplaceGet();
    const pub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMarketplaceKey homelab-ngx";
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({
        error: {
          code: "private_repo",
          detail: "cannot access private repository",
          public_key: pub,
          fingerprint: "SHA256:mkfp",
          deploy_key_url: "https://github.com/homelab-ngx/stack-actual/settings/keys/new",
        },
        response: new Response(null, { status: 403 }),
      } as never)
      .mockResolvedValueOnce({ data: addedStack("actual", "github:homelab-ngx/stack-actual"), response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: singleCheck("actual"), response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const actualRow = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByText("Deploy key needed")).toBeTruthy());
    expect(screen.getByText(pub)).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "github:homelab-ngx/stack-actual", name: undefined } });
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
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValue({ data: defaultMarketplaces[0], response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("homelab-ngx/marketplace could not be fetched.");
    expect(screen.getByText("No apps yet. A marketplace lists them once it is fetched.")).toBeTruthy();

    // Open Marketplaces dialog via the link in the alert.
    await fireEvent.click(within(alert).getByRole("button", { name: "Marketplaces" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("invalid index")).toBeTruthy();

    // Refresh all sends one request per row.
    await fireEvent.click(within(dialog).getByRole("button", { name: "Refresh all" }));
    await vi.waitFor(() => {
      expect(post).toHaveBeenCalledWith("/marketplaces/{id}/refresh", { params: { path: { id: 1 } } });
      expect(post).toHaveBeenCalledWith("/marketplaces/{id}/refresh", { params: { path: { id: 2 } } });
    });

    // Add a marketplace shows confirm step with Close, Back, Add marketplace and the not-reviewed alert.
    expect((within(dialog).getByRole("button", { name: "Add" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.input(within(dialog).getByLabelText("Marketplace URL"), {
      target: { value: "https://github.com/alex/homelab-market" },
    });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));

    expect(await within(dialog).findByText("https://github.com/alex/homelab-market")).toBeTruthy();
    expect(within(dialog).getByText(/Listings are not reviewed by homelab-ngx/)).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Close" })).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Back" })).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole("button", { name: "Add marketplace" }));
    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/marketplaces", { body: { source: "https://github.com/alex/homelab-market" } }),
    );
  });

  it("stays on the Marketplace step on iface_taken", async () => {
    mockMarketplaceGet();
    vi.spyOn(api, "POST").mockResolvedValueOnce({
      error: { code: "iface_taken", detail: 'interface prefix for "actual" is already taken' },
      response: new Response(null, { status: 409 }),
    } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const actualRow = (await screen.findByText("Actual Budget")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect(screen.getByRole("alert").textContent).toContain("already taken"));
    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
    expect(screen.getByText("Actual Budget")).toBeTruthy();
  });

  it("shows empty messages when no marketplaces are configured or a search has no matches", async () => {
    vi.useFakeTimers();
    mockMarketplaceGet({ marketplaces: [], search: () => [] });
    render(Harness, { props: { client: new QueryClient() } });

    expect(await screen.findByText("No marketplaces. Add one under Marketplaces.")).toBeTruthy();

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "paperless" } });
    await vi.advanceTimersByTimeAsync(150);
    expect(await screen.findByText("No app matches “paperless”.")).toBeTruthy();
  });
});
