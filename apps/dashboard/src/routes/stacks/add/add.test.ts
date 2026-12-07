import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Stack } from "#lib/api/client.ts";
import Harness from "./AddHarness.test.svelte";

vi.mock("$app/navigation", () => ({ goto: vi.fn(async () => {}) }));
vi.mock("$app/state", () => ({ page: { url: new URL("http://localhost/stacks/add") } }));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const addedStack = (name: string): Stack =>
  ({
    name,
    label: "",
    address: "",
    source: `github:alice/${name}`,
    source_dirty: false,
    created_at: "2026-11-26T00:00:00Z",
    fetched: {
      at: "2026-11-26T00:00:00Z",
      rev: "abcdef1234567890",
      url: `git+ssh://git@github.com/alice/${name}.git?ref=main&rev=abcdef1234567890`,
      manifest: {
        name,
        version: "7",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        storage: [],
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

describe("stacks/add", () => {
  it("shows nothing about SSH keys when adding a public repository", async () => {
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValue({ data: addedStack("public-app"), response: new Response(null, { status: 201 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "https://github.com/alice/public-app" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy());
    expect(post).toHaveBeenCalledWith("/stacks", { body: { source: "github:alice/public-app", name: undefined } });
    expect(screen.queryByText("Deploy key needed")).toBeNull();
  });

  it("shows the deploy key and link on private_repo, then retries to install", async () => {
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
      } as never);

    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    render(Harness, { props: { client: new QueryClient() } });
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
    expect(post).toHaveBeenCalledTimes(2);
  });

  it("walks through Services, Access and Configure, enforcing needs and declining path variables", async () => {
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
        services: [
          { unit: "vpn.service", label: "VPN", required: true },
          { unit: "qbittorrent.service", label: "qBittorrent" },
          { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"] },
          { unit: "transmission.service", label: "Transmission" },
          { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"] },
        ],
        grants: [
          { key: "route:qui.home.example", kind: "route", subject: "qui.home.example", fields: [{ name: "port", value: "7476" }] },
          { key: "route:transmission.home.example", kind: "route", subject: "transmission.home.example", fields: [{ name: "port", value: "9091" }] },
          {
            key: "storage:MEDIA_DIR",
            kind: "storage",
            subject: "MEDIA_DIR",
            fields: [
              { name: "mount", value: "/pool/media" },
              { name: "mode", value: "read-write" },
            ],
            may_fail: true,
            requires_restart: true,
          },
        ],
        manifest: {
          name: "torrent",
          version: "14",
          containers: false,
          gpu: false,
          egress: [],
          ports: [],
          routes: [
            { host: "qui.home.example", port: 7476 },
            { host: "transmission.home.example", port: 9091 },
          ],
          storage: [],
          health: { units: ["vpn.service", "qbittorrent.service", "qui.service", "transmission.service", "deluged.service", "delugeweb.service"] },
        },
      },
    } as unknown as Stack;

    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({ data: torrent, response: new Response(null, { status: 201 }) } as never)
      .mockResolvedValueOnce({ data: torrent, response: new Response(null, { status: 200 }) } as never)
      .mockResolvedValueOnce({ data: torrent, response: new Response(null, { status: 202 }) } as never);

    render(Harness, { props: { client: new QueryClient() } });
    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "https://github.com/homelab-ngx/stack-torrent" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    // Step 2: Services
    await vi.waitFor(() => expect(screen.getByText("VPN")).toBeTruthy());
    const checkboxes = () => screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(checkboxes()).toHaveLength(5);
    expect(checkboxes()[0]!.disabled).toBe(true); // VPN required
    expect(checkboxes().every((c) => c.checked)).toBe(true);

    // Unchecking qBittorrent unchecks qui too with a hint.
    await fireEvent.click(checkboxes()[1]!);
    expect(checkboxes()[1]!.checked).toBe(false);
    expect(checkboxes()[2]!.checked).toBe(false);
    expect(screen.getByText("qui is off too: it needs qBittorrent.")).toBeTruthy();

    // Checking qui re-checks qBittorrent.
    await fireEvent.click(checkboxes()[2]!);
    expect(checkboxes()[1]!.checked).toBe(true);
    expect(checkboxes()[2]!.checked).toBe(true);

    // Uncheck Transmission and Deluge.
    await fireEvent.click(checkboxes()[3]!);
    await fireEvent.click(checkboxes()[4]!);

    // Next -> Step 3: Access
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText("qui.home.example")).toBeTruthy();
    const grantBoxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(grantBoxes).toHaveLength(3);

    // Decline Transmission's route (no warning) and MEDIA_DIR storage (may fail warning).
    await fireEvent.click(grantBoxes[1]!);
    expect(screen.getByText("declined")).toBeTruthy();
    expect(screen.queryByText(/may not start/)).toBeNull();

    await fireEvent.click(grantBoxes[2]!);
    expect(screen.getByText("may fail")).toBeTruthy();
    expect(screen.getByText("Without storage, the stack may not start. A failed start rolls back.")).toBeTruthy();

    // Next -> Step 4: Configure; MEDIA_DIR is not asked for and Approve and install is enabled.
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
          disabled: ["transmission.service", "deluged.service"],
          declined: ["route:transmission.home.example", "storage:MEDIA_DIR"],
        },
      }),
    );
    expect(post).toHaveBeenCalledWith("/stacks/{name}/start", { params: { path: { name: "torrent" } } });
  });

  it("locks the last remaining checked service in the Services step", async () => {
    const players: Stack = {
      ...addedStack("players"),
      fetched: {
        at: "2026-12-07T00:00:00Z",
        rev: "111222333",
        url: "github:alice/players",
        services: [
          { unit: "plex.service", label: "Plex" },
          { unit: "jellyfin.service", label: "Jellyfin" },
        ],
        grants: [],
        manifest: {
          name: "players",
          version: "14",
          containers: false,
          gpu: false,
          egress: [],
          ports: [],
          routes: [],
          storage: [],
          health: { units: ["plex.service", "jellyfin.service"] },
        },
      },
    } as unknown as Stack;

    vi.spyOn(api, "POST").mockResolvedValueOnce({ data: players, response: new Response(null, { status: 201 }) } as never);
    render(Harness, { props: { client: new QueryClient() } });
    await fireEvent.input(screen.getByPlaceholderText("https://github.com/owner/homelab-paperless"), {
      target: { value: "https://github.com/alice/players" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Read the repo" }));

    await vi.waitFor(() => expect(screen.getByText("Plex")).toBeTruthy());
    const boxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    await fireEvent.click(boxes[0]!);
    expect(boxes[0]!.checked).toBe(false);
    expect(boxes[1]!.checked).toBe(true);
    expect(boxes[1]!.disabled).toBe(true);
    expect(screen.getByText("last one")).toBeTruthy();
    expect(screen.getByText("A stack runs at least one service.")).toBeTruthy();

    // No grants -> Next skips Access straight to Configure.
    await fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByRole("button", { name: "Approve and install" })).toBeTruthy();
  });
});
