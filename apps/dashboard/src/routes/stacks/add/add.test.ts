import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { goto } from "$app/navigation";
import { api, type Marketplace, type MarketplaceSearchStack, type Schema, type Stack } from "#lib/api/client.ts";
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

const fixtureStacks: MarketplaceSearchStack[] = [
  {
    source: "github:homelab-ngx/stack-actual",
    owner: "homelab-ngx",
    name: "actual",
    description: "Actual Budget, a local-first personal finance app.",
    icon: "actual-budget",
    version: "1.1",
    readable: true,
    services: [
      {
        unit: "actual.service",
        label: "Actual Budget",
        description: "A local-first personal finance app.",
        upstream: "https://actualbudget.org",
        icon: "actual-budget",
        matched: false,
      },
    ],
  },
  {
    source: "github:homelab-ngx/stack-arr",
    owner: "homelab-ngx",
    name: "arr",
    description: "The arr apps for TV, films and music.",
    icon: "sonarr",
    version: "1.1",
    readable: true,
    installed: { name: "arr", approved: true },
    services: [
      {
        unit: "sonarr.service",
        label: "Sonarr",
        description: "Smart PVR for newsgroup and bittorrent users.",
        upstream: "https://sonarr.tv",
        icon: "sonarr",
        matched: false,
      },
      {
        unit: "radarr.service",
        label: "Radarr",
        description: "Movie organizer for usenet and torrent users.",
        upstream: "https://radarr.video",
        icon: "radarr",
        matched: false,
      },
      {
        unit: "bazarr.service",
        label: "Bazarr",
        description: "Subtitles companion.",
        upstream: "https://www.bazarr.media",
        icon: "bazarr",
        matched: false,
      },
    ],
  },
  {
    source: "github:homelab-ngx/stack-immich",
    owner: "homelab-ngx",
    name: "immich",
    description: "Immich, the self-hosted photo and video library.",
    icon: "immich",
    version: "1.1",
    readable: true,
    installed: { name: "immich", approved: false },
    services: [
      {
        unit: "immich-server.service",
        label: "Immich",
        description: "Self-hosted photo and video management.",
        upstream: "https://immich.app",
        icon: "immich",
        matched: false,
      },
      {
        unit: "postgresql.service",
        label: "PostgreSQL",
        upstream: "https://www.postgresql.org",
        icon: "postgresql",
        matched: false,
      },
    ],
  },
  {
    source: "github:kim/stack-rtorrent",
    owner: "kim",
    name: "rtorrent",
    description: "rTorrent with ruTorrent.",
    icon: "rtorrent",
    version: "2.0",
    readable: false,
    services: [
      {
        unit: "rtorrent.service",
        label: "rTorrent",
        description: "A BitTorrent client for ncurses.",
        upstream: "https://github.com/rakshasa/rtorrent",
        icon: "rtorrent",
        matched: false,
      },
    ],
  },
];

function mockMarketplaceGet(
  opts: {
    marketplaces?: Marketplace[];
    search?: (q: string) => MarketplaceSearchStack[];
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
      const data = opts.search ? opts.search(q) : fixtureStacks;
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
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "github:alice/public-app", name: undefined } });
    expect(screen.queryByText("Deploy key needed")).toBeNull();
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
  it("opens on Marketplace by default with stack rows only, showing all four states", async () => {
    mockMarketplaceGet();
    render(Harness, { props: { client: new QueryClient() } });

    expect((screen.getByRole("radio", { name: "Marketplace" }) as HTMLInputElement).checked).toBe(true);
    expect(await screen.findByText("actual")).toBeTruthy();

    // Stack rows only: services are listed on one muted line joined by middle dots, no sub-rows.
    expect(screen.getByText("Sonarr · Radarr · Bazarr")).toBeTruthy();
    expect(screen.queryByRole("link", { name: /sonarr\.tv/ })).toBeNull();
    expect(screen.getByText("kim/stack-rtorrent")).toBeTruthy();

    // Previously-fetched failed marketplace does not show the top alert.
    expect(screen.queryByText(/could not be fetched/)).toBeNull();

    // Four states and their buttons:
    const actualRow = screen.getByText("actual").closest("tr")!;
    expect(within(actualRow).getByText("available")).toBeTruthy();
    expect(within(actualRow).getByRole("button", { name: "Add" })).toBeTruthy();

    const immichRow = screen.getByText("immich").closest("tr")!;
    expect(within(immichRow).getByText("added")).toBeTruthy();
    expect(within(immichRow).getByRole("button", { name: "Continue" })).toBeTruthy();

    const arrRow = screen.getByText("arr").closest("tr")!;
    expect(within(arrRow).getByText("installed")).toBeTruthy();
    expect(within(arrRow).getByRole("button", { name: "Add under another name" })).toBeTruthy();

    const rtorrentRow = screen.getByText("rtorrent").closest("tr")!;
    expect(within(rtorrentRow).getByText("needs update")).toBeTruthy();
    expect(within(rtorrentRow).queryByRole("button", { name: "Add" })).toBeNull();
    expect(within(rtorrentRow).queryByRole("button", { name: "Continue" })).toBeNull();
  });

  it("debounces search 150ms, renders matched sub-rows with upstream links, and shows all services when only stack matched", async () => {
    vi.useFakeTimers();
    const get = mockMarketplaceGet({
      search: (q) => {
        if (q === "torrent") {
          return [
            {
              ...fixtureStacks[1]!,
              services: fixtureStacks[1]!.services.map((s) => ({
                ...s,
                matched: s.unit === "sonarr.service" || s.unit === "radarr.service",
              })),
            },
            {
              ...fixtureStacks[2]!,
              // Stack matched only by name/description: no service has matched=true -> show all services.
              services: fixtureStacks[2]!.services.map((s) => ({ ...s, matched: false })),
            },
          ];
        }
        return fixtureStacks;
      },
    });

    render(Harness, { props: { client: new QueryClient() } });
    await vi.waitFor(() => expect(screen.getByText("actual")).toBeTruthy());

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "torrent" } });
    expect(get).not.toHaveBeenCalledWith("/marketplaces-search", { params: { query: { q: "torrent" } } });

    await vi.advanceTimersByTimeAsync(150);
    await vi.waitFor(() => expect(screen.getByText("1 more")).toBeTruthy());

    // Matched services appear as sub-rows with upstream chip links carrying nofollow.
    expect(screen.getByText("Sonarr")).toBeTruthy();
    expect(screen.getByText("Radarr")).toBeTruthy();
    expect(screen.queryByText("Bazarr")).toBeNull();
    const sonarrLink = screen.getByRole("link", { name: /sonarr\.tv/ });
    expect(sonarrLink.getAttribute("href")).toBe("https://sonarr.tv");
    expect(sonarrLink.getAttribute("rel")).toBe("noopener noreferrer nofollow");

    // Stack matched only by name/description shows all its services.
    expect(screen.getByText("Immich")).toBeTruthy();
    expect(screen.getByText("PostgreSQL")).toBeTruthy();
  });

  it("hands off Add to the right step and reuses the fetched stack on Back then Add", async () => {
    mockMarketplaceGet();
    const actual = addedStack("actual", "github:homelab-ngx/stack-actual");
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: actual, response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: singleCheck("actual"), response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const actualRow = (await screen.findByText("actual")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    // Single-service stack with no grants jumps straight to Configure.
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "github:homelab-ngx/stack-actual", name: undefined } });
    expect(post).toHaveBeenCalledTimes(2);

    // Back returns to Marketplace, then Add on the same row reuses the stack without POST /stacks again.
    await fireEvent.click(screen.getByRole("button", { name: "Back" }));
    const actualRowAgain = (await screen.findByText("actual")).closest("tr")!;
    await fireEvent.click(within(actualRowAgain).getByRole("button", { name: "Add" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledTimes(2);
  });

  it("continues an added stack at ?stack=<name>", async () => {
    const immich = addedStack("immich", "github:homelab-ngx/stack-immich");
    mockMarketplaceGet({ stack: () => immich });
    vi.spyOn(api, "POST").mockResolvedValueOnce({
      data: {
        ...singleCheck("immich"),
        services: [
          { unit: "immich-server.service", label: "Immich", on: true, locked: false },
          { unit: "postgresql.service", label: "PostgreSQL", on: true, locked: true, lock_reason: "required" },
        ],
      },
      response: new Response(null, { status: 200 }),
    } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const immichRow = (await screen.findByText("immich")).closest("tr")!;
    await fireEvent.click(within(immichRow).getByRole("button", { name: "Continue" }));

    expect(goto).toHaveBeenCalledWith("/stacks/add?stack=immich");
    await vi.waitFor(() => expect(screen.getByText("PostgreSQL")).toBeTruthy());
  });

  it("switches to Git repository with URL filled and Name focused on stack_exists", async () => {
    mockMarketplaceGet();
    vi.spyOn(api, "POST").mockResolvedValueOnce({
      error: { code: "stack_exists", detail: 'stack "actual" already exists' },
      response: new Response(null, { status: 409 }),
    } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const actualRow = (await screen.findByText("actual")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect((screen.getByRole("radio", { name: "Git repository" }) as HTMLInputElement).checked).toBe(true));
    const urlInput = screen.getByPlaceholderText("https://github.com/owner/homelab-paperless") as HTMLInputElement;
    expect(urlInput.value).toBe("https://github.com/homelab-ngx/stack-actual");
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
    expect(screen.getByRole("alert").textContent).toContain("Set another name below.");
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
    const actualRow = (await screen.findByText("actual")).closest("tr")!;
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
    expect(screen.getByText("No stacks yet. A marketplace lists them once it is fetched.")).toBeTruthy();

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
    await fireEvent.input(within(dialog).getByLabelText("Marketplace URL"), {
      target: { value: "https://github.com/alex/homelab-market" },
    });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));

    expect(await within(dialog).findByText("github:alex/homelab-market")).toBeTruthy();
    expect(within(dialog).getByText(/Listings are not reviewed by homelab-ngx/)).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Close" })).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Back" })).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole("button", { name: "Add marketplace" }));
    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/marketplaces", { body: { source: "github:alex/homelab-market" } }),
    );
  });

  it("switches to Git repository on iface_taken and on Add under another name, and shows empty states", async () => {
    mockMarketplaceGet();
    vi.spyOn(api, "POST").mockResolvedValueOnce({
      error: { code: "iface_taken", detail: 'interface prefix for "actual" is already taken' },
      response: new Response(null, { status: 409 }),
    } as never);

    render(Harness, { props: { client: new QueryClient() } });
    const actualRow = (await screen.findByText("actual")).closest("tr")!;
    await fireEvent.click(within(actualRow).getByRole("button", { name: "Add" }));

    await vi.waitFor(() => expect((screen.getByRole("radio", { name: "Git repository" }) as HTMLInputElement).checked).toBe(true));
    expect((screen.getByPlaceholderText("https://github.com/owner/homelab-paperless") as HTMLInputElement).value).toBe(
      "https://github.com/homelab-ngx/stack-actual",
    );
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));

    // Return to Marketplace and click Add under another name on the installed row.
    await fireEvent.click(screen.getByRole("radio", { name: "Marketplace" }));
    const arrRow = (await screen.findByText("arr")).closest("tr")!;
    await fireEvent.click(within(arrRow).getByRole("button", { name: "Add under another name" }));
    await vi.waitFor(() => expect((screen.getByRole("radio", { name: "Git repository" }) as HTMLInputElement).checked).toBe(true));
    expect((screen.getByPlaceholderText("https://github.com/owner/homelab-paperless") as HTMLInputElement).value).toBe(
      "https://github.com/homelab-ngx/stack-arr",
    );
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
  });

  it("shows empty messages when no marketplaces are configured or a search has no matches", async () => {
    vi.useFakeTimers();
    mockMarketplaceGet({ marketplaces: [], search: () => [] });
    render(Harness, { props: { client: new QueryClient() } });

    expect(await screen.findByText("No marketplaces. Add one under Marketplaces.")).toBeTruthy();

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "paperless" } });
    await vi.advanceTimersByTimeAsync(150);
    expect(await screen.findByText("No stack has a service matching “paperless”.")).toBeTruthy();
  });
});
