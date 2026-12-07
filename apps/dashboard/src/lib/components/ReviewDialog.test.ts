import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Stack } from "../api/client.ts";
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
    fetched: { rev: "abcdef123456", manifest: { routes: [], storage: [], variables: [], egress: [], ports: [], gpu: false, containers: false, health: { units: [] } } },
    approved: { rev: "111111111111", manifest: { routes: [], storage: [], variables: [], egress: [], ports: [], gpu: false, containers: false, health: { units: [] } } },
    variables: variables_ready ? [] : [{ name: "API_KEY", kind: "secret", required: true, set: false, secret: true, in_env: false, declared: true, source: "unset", description: "" }],
  }) as unknown as Stack;

describe("ReviewDialog", () => {
  it("disables Approve and update and links to Configuration until required variables are ready", () => {
    render(Harness, { props: { client: new QueryClient(), stack: stack(false), onClose: () => {} } });

    const link = screen.getByRole("link", { name: "Open settings" });
    expect(link.getAttribute("href")).toBe("/stacks/media/settings");

    const btn = screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
  });

  it("enables Approve and update when variables are ready", () => {
    render(Harness, { props: { client: new QueryClient(), stack: stack(true), onClose: () => {} } });

    expect(screen.queryByRole("link", { name: "Open configuration" })).toBeNull();
    const btn = screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(false);
  });

  it("explains when variables are sealed to another host's key", () => {
    const locked = {
      ...stack(false),
      variables_key_mismatch: true,
      variables_error: "variables are sealed to another host's age key",
    } as Stack;
    render(Harness, { props: { client: new QueryClient(), stack: locked, onClose: () => {} } });

    expect(screen.getByText(/sealed to another host's key/)).toBeTruthy();
    expect(screen.queryByText(/Needs values first/)).toBeNull();
    expect(screen.getByRole("link", { name: "Open settings" }).getAttribute("href")).toBe("/stacks/media/settings");
    expect((screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a package update section only when packages also moved", () => {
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
    const post = vi
      .spyOn(api, "POST")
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
        services: [
          { unit: "vpn.service", label: "VPN", required: true },
          { unit: "transmission.service", label: "Transmission" },
          { unit: "deluged.service", label: "Deluge" },
          { unit: "flood.service", label: "Flood", needs: ["transmission.service"] },
        ],
        manifest: {
          name: "torrent",
          version: "14",
          routes: [],
          storage: [],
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
    expect(screen.getByText("New services")).toBeTruthy();
    expect(screen.getByText("Flood")).toBeTruthy();
    expect(screen.getByText("flood · needs Transmission")).toBeTruthy();
    // Earlier services are not shown as checkboxes.
    expect(screen.queryByText("Deluge")).toBeNull();

    const boxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(boxes).toHaveLength(3); // 1 new service + 2 new grants
    expect(boxes.every((b) => b.checked)).toBe(true);

    // Uncheck Flood and EXTRA storage grant.
    await fireEvent.click(boxes[0]!);
    await fireEvent.click(boxes[2]!);
    expect(screen.getByText("off")).toBeTruthy();
    expect(screen.getByText("may fail")).toBeTruthy();
    expect(screen.getByText("Without storage, the stack may not start. A failed start rolls back.")).toBeTruthy();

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

  it("enables Approve and update when an unset required path grant is unchecked", async () => {
    const s = {
      ...stack(false),
      new_services: [],
      new_grants: [
        {
          key: "storage:DATA_DIR",
          kind: "storage",
          subject: "DATA_DIR",
          fields: [
            { name: "mount", value: "/data" },
            { name: "mode", value: "read-write" },
          ],
          may_fail: true,
        },
      ],
      grant_changes: [
        {
          change: "added",
          key: "storage:DATA_DIR",
          kind: "storage",
          subject: "DATA_DIR",
          fields: [
            { name: "mount", value: "/data" },
            { name: "mode", value: "read-write" },
          ],
          may_fail: true,
          needs_approval: true,
        },
      ],
      variables: [
        { name: "DATA_DIR", kind: "path", required: true, set: false, secret: false, in_env: false, declared: true, source: "unset", description: "" },
      ],
    } as unknown as Stack;

    render(Harness, { props: { client: new QueryClient(), stack: s, onClose: () => {} } });
    const btn = screen.getByRole("button", { name: "Approve and update" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);

    await fireEvent.click(screen.getByRole("checkbox"));
    expect(btn.disabled).toBe(false);
  });

  it("renders renamed announce entries as changed rows with old → new and removed grants in the same table", () => {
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
        manifest: { routes: [], storage: [], variables: [], egress: [], ports: [], gpu: false, containers: false, health: { units: [] } },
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
