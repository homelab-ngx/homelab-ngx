import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type Stack } from "../api/client.ts";
import Harness from "./ReviewDialogHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const stack = (variables_ready: boolean): Stack =>
  ({
    name: "media",
    label: "Movies & TV",
    generation: 2,
    variables_ready,
    commits: [{ rev: "abcdef12", subject: "Bump version" }],
    new_grants: [
      {
        key: "storage:/srv",
        kind: "storage",
        subject: "/srv",
        fields: [
          { name: "mount", value: "/data" },
          { name: "mode", value: "read-only" },
        ],
      },
    ],
    grant_changes: [
      {
        change: "added",
        key: "storage:/srv",
        kind: "storage",
        subject: "/srv",
        fields: [
          { name: "mount", value: "/data" },
          { name: "mode", value: "read-only" },
        ],
        needs_approval: true,
      },
    ],
    fetched: { rev: "abcdef123456", manifest: { routes: [], variables: [], egress: [], ports: [], gpu: false, containers: false, health: { units: [] } } },
    approved: { rev: "111111111111", manifest: { routes: [], variables: [], egress: [], ports: [], gpu: false, containers: false, health: { units: [] } } },
    variables: variables_ready ? [] : [{ name: "API_KEY", kind: "secret", required: true, set: false, secret: true, in_env: false, declared: true, source: "unset", description: "" }],
  }) as unknown as Stack;

const checkResp = (overrides: Partial<Schema<"StackEnabledCheck">> = {}): Schema<"StackEnabledCheck"> => ({
  disabled: [],
  declined: [],
  switched: [],
  services: [],
  grants: [],
  variables_ready: true,
  missing_variables: [],
  restart_needed: false,
  ...overrides,
});

describe("ReviewDialog", () => {
  it("disables Approve and update and links to Settings until required variables are ready", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({
      data: checkResp({ variables_ready: false, missing_variables: ["API_KEY"] }),
      response: new Response(null, { status: 200 }),
    } as never);
    render(Harness, { props: { client: new QueryClient(), stack: stack(false), onClose: () => {} } });

    const link = await screen.findByRole("link", { name: "Open settings" });
    expect(link.getAttribute("href")).toBe("/stacks/media/settings");

    const btn = screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
  });

  it("enables Approve and update when variables are ready", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({ data: checkResp(), response: new Response(null, { status: 200 }) } as never);
    render(Harness, { props: { client: new QueryClient(), stack: stack(true), onClose: () => {} } });

    await vi.waitFor(() => {
      const btn = screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement;
      expect(btn.disabled).toBe(false);
    });
    expect(screen.queryByRole("link", { name: "Open configuration" })).toBeNull();
  });

  it("explains when variables are sealed to another host's key", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({
      data: checkResp({ variables_ready: false }),
      response: new Response(null, { status: 200 }),
    } as never);
    const locked = {
      ...stack(false),
      variables_key_mismatch: true,
      variables_error: "variables are sealed to another host's age key",
    } as Stack;
    render(Harness, { props: { client: new QueryClient(), stack: locked, onClose: () => {} } });

    expect(await screen.findByText(/sealed to another host's key/)).toBeTruthy();
    expect(screen.queryByText(/Needs values first/)).toBeNull();
    expect(screen.getByRole("link", { name: "Open settings" }).getAttribute("href")).toBe("/stacks/media/settings");
    expect((screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a package update section only when packages also moved", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({ data: checkResp(), response: new Response(null, { status: 200 }) } as never);
    const base = stack(true);
    render(Harness, { props: { client: new QueryClient(), stack: base, onClose: () => {} } });
    expect(screen.queryByText("Package update")).toBeNull();
    cleanup();

    const withPackages = {
      ...base,
      nixpkgs: "nixos-26.11",
      nixpkgs_rev: "2222222bbb",
      generations: [{ id: 2, rev: "111111111111", built_at: "", failed: false, nixpkgs_rev: "1111111aaa" }],
      update_state: "needs_approval",
      update_reasons: ["definition", "packages"],
    } as Stack;
    render(Harness, { props: { client: new QueryClient(), stack: withPackages, onClose: () => {} } });
    expect(screen.getByText("Package update")).toBeTruthy();
    expect(screen.getByText("NixOS 26.11 · 1111111 → 2222222")).toBeTruthy();
  });

  it("shows checkboxes for new services and new grants only, and sends disabled and declined on approve", async () => {
    const initialSvcs: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "transmission.service", label: "Transmission", on: true, locked: false },
      { unit: "deluged.service", label: "Deluge", on: false, locked: false },
      { unit: "flood.service", label: "Flood", needs: ["transmission.service"], on: true, locked: false },
    ];
    const initialGrants: Schema<"StackGrantVerdict">[] = [
      { key: "route:flood.home.example", kind: "route", subject: "flood.home.example", fields: [{ name: "port", value: "3000" }], on: true },
      {
        key: "storage:EXTRA",
        kind: "storage",
        subject: "EXTRA",
        fields: [
          { name: "mount", value: "/extra" },
          { name: "mode", value: "read-write" },
        ],
        may_fail: true,
        needs_restart: true,
        on: true,
      },
    ];
    const post = vi
      .spyOn(api, "POST")
      .mockResolvedValueOnce({
        data: checkResp({
          disabled: ["deluged.service"],
          declined: ["route:deluge.home.example"],
          services: initialSvcs,
          grants: initialGrants,
        }),
        response: new Response(null, { status: 200 }),
      } as never)
      .mockResolvedValueOnce({
        data: checkResp({
          disabled: ["deluged.service", "flood.service"],
          declined: ["route:deluge.home.example"],
          services: initialSvcs.map((v) => (v.unit === "flood.service" ? { ...v, on: false } : v)),
          grants: initialGrants,
          toggle_target: "flood.service",
        }),
        response: new Response(null, { status: 200 }),
      } as never)
      .mockResolvedValueOnce({
        data: checkResp({
          disabled: ["deluged.service", "flood.service"],
          declined: ["route:deluge.home.example", "storage:EXTRA"],
          services: initialSvcs.map((v) => (v.unit === "flood.service" ? { ...v, on: false } : v)),
          grants: initialGrants.map((g) => (g.key === "storage:EXTRA" ? { ...g, on: false } : g)),
          toggle_target: "storage:EXTRA",
        }),
        response: new Response(null, { status: 200 }),
      } as never)
      .mockResolvedValue({ data: {}, response: new Response(null, { status: 200 }) } as never);

    const s = {
      ...stack(true),
      name: "torrent",
      label: "Torrent",
      disabled_services: ["deluged.service"],
      declined_grants: ["route:deluge.home.example"],
      new_services: [{ unit: "flood.service", label: "Flood", needs: ["transmission.service"] }],
      new_grants: [
        { key: "route:flood.home.example", kind: "route", subject: "flood.home.example", fields: [{ name: "port", value: "3000" }] },
        {
          key: "storage:EXTRA",
          kind: "storage",
          subject: "EXTRA",
          fields: [
            { name: "mount", value: "/extra" },
            { name: "mode", value: "read-write" },
          ],
          may_fail: true,
          requires_restart: true,
        },
      ],
      grant_changes: [
        { change: "added", key: "route:flood.home.example", kind: "route", subject: "flood.home.example", fields: [{ name: "port", value: "3000" }], needs_approval: true },
        {
          change: "added",
          key: "storage:EXTRA",
          kind: "storage",
          subject: "EXTRA",
          fields: [
            { name: "mount", value: "/extra" },
            { name: "mode", value: "read-write" },
          ],
          may_fail: true,
          requires_restart: true,
          needs_approval: true,
        },
      ],
      fetched: {
        rev: "9c1e2ab000",
        url: "",
        at: "",
        manifest: {
          name: "torrent",
          version: "1.0",
          routes: [],
          variables: [],
          egress: [],
          ports: [],
          gpu: false,
          containers: false,
          health: { units: ["vpn.service", "transmission.service", "deluged.service", "flood.service"] },
        },
      },
    } as unknown as Stack;

    render(Harness, { props: { client: new QueryClient(), stack: s, onClose: () => {} } });
    expect(await screen.findByText("flood · needs Transmission")).toBeTruthy();
    expect(screen.queryByText("Deluge")).toBeNull();

    const boxes = () => screen.getAllByRole("checkbox") as HTMLInputElement[];
    await vi.waitFor(() => expect(boxes().every((b) => !b.disabled)).toBe(true));
    expect(boxes()).toHaveLength(3);

    await fireEvent.click(boxes()[0]!);
    expect(await screen.findByText("off")).toBeTruthy();

    await fireEvent.click(boxes()[2]!);
    expect(await screen.findByText("may fail")).toBeTruthy();
    expect(screen.getByText("May not start without storage. Failed starts roll back.")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Approve and update" }));
    await vi.waitFor(() =>
      expect(post).toHaveBeenCalledWith("/stacks/{name}/approve", {
        params: { path: { name: "torrent" } },
        body: {
          rev: "9c1e2ab000",
          disabled: ["deluged.service", "flood.service"],
          declined: ["route:deluge.home.example", "storage:EXTRA"],
        },
      }),
    );
  });

  it("renders renamed announce entries as changed rows with old → new and removed grants in the same table", () => {
    vi.spyOn(api, "POST").mockResolvedValue({ data: checkResp(), response: new Response(null, { status: 200 }) } as never);
    const s = {
      ...stack(true),
      name: "samba",
      label: "Samba",
      commits: [
        { rev: "0252cdc000", subject: "Finder shows the host's name for the server, or SMB_NAME when it is set" },
        { rev: "55ebd43000", subject: "docs: the README repeats the manifest as it is now" },
      ],
      new_grants: [
        {
          key: "announce:_smb._tcp:$SMB_NAME",
          kind: "announce",
          subject: "_smb._tcp",
          fields: [
            { name: "name", value: "SMB_NAME" },
            { name: "port", value: "445" },
          ],
        },
        {
          key: "announce:_device-info._tcp:$SMB_NAME",
          kind: "announce",
          subject: "_device-info._tcp",
          fields: [
            { name: "name", value: "SMB_NAME" },
            { name: "txt", value: "model=MacSamba" },
          ],
        },
      ],
      grant_changes: [
        {
          change: "changed",
          key: "announce:_smb._tcp:$SMB_NAME",
          kind: "announce",
          subject: "_smb._tcp",
          fields: [
            { name: "name", old: "", value: "SMB_NAME" },
            { name: "port", value: "445" },
          ],
          needs_approval: true,
        },
        {
          change: "changed",
          key: "announce:_device-info._tcp:$SMB_NAME",
          kind: "announce",
          subject: "_device-info._tcp",
          fields: [
            { name: "name", old: "", value: "SMB_NAME" },
            { name: "txt", value: "model=MacSamba" },
          ],
          needs_approval: true,
        },
      ],
      fetched: {
        rev: "0252cdc000",
        url: "",
        at: "",
        manifest: { routes: [], variables: [], egress: [], ports: [], gpu: false, containers: false, health: { units: [] } },
      },
    } as unknown as Stack;

    render(Harness, { props: { client: new QueryClient(), stack: s, onClose: () => {} } });
    expect(screen.getByText("Update Samba · 0252cdc")).toBeTruthy();
    expect(screen.getByText("2 changed")).toBeTruthy();
    const table = screen.getByRole("table");
    expect(table.querySelectorAll("tbody tr")).toHaveLength(2);
    expect(screen.getByText("_smb._tcp")).toBeTruthy();
    expect(screen.getByText("_device-info._tcp")).toBeTruthy();
    expect(screen.getByText("model=MacSamba")).toBeTruthy();
    expect(screen.getAllByText("stack name")).toHaveLength(2);
    expect(screen.getAllByText("SMB_NAME")).toHaveLength(2);
  });
});
