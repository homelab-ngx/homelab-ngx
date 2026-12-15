import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schema, Stack } from "../api/client.ts";
import type { StackCalls, StackEnabledCheck, StackEnabledCheckIn } from "../check-session.svelte.ts";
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
    fetched: { rev: "abcdef123456", manifest: { variables: [], health: { units: [] } } },
    approved: { rev: "111111111111", manifest: { variables: [], health: { units: [] } } },
    variables: variables_ready ? [] : [{ name: "API_KEY", kind: "secret", required: true, set: false, secret: true, in_env: false, declared: true, source: "unset", description: "" }],
  }) as unknown as Stack;

const checkResp = (overrides: Partial<StackEnabledCheck> = {}): StackEnabledCheck => ({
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

/** A fake of the daemon calls whose check answers from the request body. */
function fakeCalls(check: (body: StackEnabledCheckIn) => StackEnabledCheck) {
  return {
    add: vi.fn<StackCalls["add"]>(() => Promise.reject(new Error("not used"))),
    check: vi.fn<StackCalls["check"]>(async (_name, body) => check(body)),
    approve: vi.fn<StackCalls["approve"]>(async (name) => ({ ...stack(true), name })),
    start: vi.fn<StackCalls["start"]>(async () => ({})),
    update: vi.fn<StackCalls["update"]>(async () => ({})),
    setEnabled: vi.fn<StackCalls["setEnabled"]>(async (name) => ({ ...stack(true), name })),
    remove: vi.fn<StackCalls["remove"]>(async () => undefined),
  } satisfies StackCalls;
}

const show = (s: Stack, calls: StackCalls) =>
  render(Harness, { props: { client: new QueryClient(), calls, stack: s, onClose: () => {} } });

describe("ReviewDialog", () => {
  it("disables Approve and update and links to Settings until required variables are ready", async () => {
    show(stack(false), fakeCalls(() => checkResp({ variables_ready: false, missing_variables: ["API_KEY"] })));

    const link = await screen.findByRole("link", { name: "Go to Settings" });
    expect(link.getAttribute("href")).toBe("/stacks/media/settings");
    expect(await screen.findByText(/needs values first: API_KEY/)).toBeTruthy();

    const btn = screen.getByRole("button", { name: "Approve and Update" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
  });

  it("enables Approve and update when variables are ready", async () => {
    show(stack(true), fakeCalls(() => checkResp()));

    await vi.waitFor(() => {
      const btn = screen.getByRole("button", { name: "Approve and Update" }) as HTMLButtonElement;
      expect(btn.disabled).toBe(false);
    });
    expect(screen.queryByRole("link", { name: "Open configuration" })).toBeNull();
  });

  it("checks the fetched commit", async () => {
    const calls = fakeCalls(() => checkResp());
    show(stack(true), calls);
    await vi.waitFor(() => expect(calls.check).toHaveBeenCalledWith("media", { rev: "abcdef123456" }));
  });

  it("explains when variables are sealed to another host's key", async () => {
    const locked = {
      ...stack(false),
      variables_key_mismatch: true,
      variables_error: "variables are sealed to another host's age key",
    } as Stack;
    show(locked, fakeCalls(() => checkResp({ variables_ready: false })));

    expect(await screen.findByText(/sealed to another host's key/)).toBeTruthy();
    expect(screen.queryByText(/needs values first/)).toBeNull();
    expect(screen.getByRole("link", { name: "Go to Settings" }).getAttribute("href")).toBe("/stacks/media/settings");
    expect((screen.getByRole("button", { name: "Approve and Update" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a package update section only when packages also moved", async () => {
    const calls = fakeCalls(() => checkResp());
    const base = stack(true);
    show(base, calls);
    expect(screen.queryByText("Package Update")).toBeNull();
    cleanup();

    const withPackages = {
      ...base,
      nixpkgs: "nixos-26.11",
      nixpkgs_rev: "2222222bbb",
      generations: [{ id: 2, rev: "111111111111", built_at: "", failed: false, nixpkgs_rev: "1111111aaa" }],
      update_state: "needs_approval",
      update_reasons: ["definition", "packages"],
    } as Stack;
    show(withPackages, calls);
    expect(screen.getByText("Package Update")).toBeTruthy();
    expect(screen.getByText("NixOS 26.11")).toBeTruthy();
    expect(screen.getByText("1111111 → 2222222")).toBeTruthy();
  });

  it("shows checkboxes for added services and grant changes only, and approves with the proposal", async () => {
    const services: Schema<"StackServiceVerdict">[] = [
      { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
      { unit: "transmission.service", label: "Transmission", on: true, locked: false },
      { unit: "deluged.service", label: "Deluge", on: true, locked: false },
      { unit: "flood.service", label: "Flood", needs: ["transmission.service"], on: true, locked: false, added: true },
    ];
    const grants: Schema<"StackGrantVerdict">[] = [
      { key: "route:deluge.home.example", kind: "route", subject: "deluge.home.example", fields: [{ name: "port", value: "8112" }], on: true },
      {
        key: "route:flood.home.example",
        kind: "route",
        subject: "flood.home.example",
        fields: [{ name: "port", value: "3000" }],
        on: true,
        change: "added",
        needs_approval: true,
      },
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
        change: "added",
        needs_approval: true,
      },
    ];
    // The stored choice declines deluge's route and disables deluged; a toggle applies on top.
    const calls = fakeCalls((body) => {
      const disabled = new Set(body.disabled ?? ["deluged.service"]);
      const declined = new Set(body.declined ?? ["route:deluge.home.example"]);
      const t = body.toggle;
      if (t?.service) {
        if (t.on) disabled.delete(t.service);
        else disabled.add(t.service);
      }
      if (t?.grant) {
        if (t.on) declined.delete(t.grant);
        else declined.add(t.grant);
      }
      return checkResp({
        disabled: [...disabled],
        declined: [...declined],
        services: services.map((v) => ({ ...v, on: !disabled.has(v.unit) })),
        grants: grants.map((g) => ({ ...g, on: !declined.has(g.key) })),
        toggle_target: t?.service ?? t?.grant,
      });
    });

    const s = {
      ...stack(true),
      name: "torrent",
      label: "Torrent",
      fetched: { rev: "9c1e2ab000", url: "", at: "", manifest: { variables: [], health: { units: [] } } },
    } as unknown as Stack;

    show(s, calls);
    expect(await screen.findByText("flood · needs Transmission")).toBeTruthy();
    expect(screen.queryByText("Deluge")).toBeNull();
    expect(screen.queryByText("deluge.home.example")).toBeNull();

    const boxes = () => screen.getAllByRole("checkbox") as HTMLInputElement[];
    await vi.waitFor(() => expect(boxes().every((b) => !b.disabled)).toBe(true));
    expect(boxes()).toHaveLength(3);

    await fireEvent.click(boxes()[0]!);
    expect(await screen.findByText("Disabled")).toBeTruthy();
    expect(calls.check).toHaveBeenLastCalledWith("torrent", {
      rev: "9c1e2ab000",
      disabled: ["deluged.service"],
      declined: ["route:deluge.home.example"],
      toggle: { service: "flood.service", on: false },
    });

    await vi.waitFor(() => expect(boxes()[2]!.disabled).toBe(false));
    await fireEvent.click(boxes()[2]!);
    expect(await screen.findByText("May fail")).toBeTruthy();
    expect(screen.getByText("The stack may not start without storage. A failed start rolls back.")).toBeTruthy();

    await vi.waitFor(() => expect((screen.getByRole("button", { name: "Approve and Update" }) as HTMLButtonElement).disabled).toBe(false));
    await fireEvent.click(screen.getByRole("button", { name: "Approve and Update" }));
    await vi.waitFor(() =>
      expect(calls.approve).toHaveBeenCalledWith("torrent", {
        rev: "9c1e2ab000",
        disabled: ["deluged.service", "flood.service"],
        declined: ["route:deluge.home.example", "storage:EXTRA"],
      }),
    );
    await vi.waitFor(() => expect(calls.update).toHaveBeenCalledWith("torrent"));
  });

  it("renders renamed announce entries as changed rows with old → new and removed grants in the same table", async () => {
    const calls = fakeCalls(() =>
      checkResp({
        grants: [
          {
            key: "announce:_smb._tcp:$SMB_NAME",
            kind: "announce",
            subject: "_smb._tcp",
            fields: [
              { name: "name", old: "", value: "SMB_NAME" },
              { name: "port", value: "445" },
            ],
            on: true,
            change: "changed",
            needs_approval: true,
          },
          {
            key: "announce:_device-info._tcp:$SMB_NAME",
            kind: "announce",
            subject: "_device-info._tcp",
            fields: [
              { name: "name", old: "", value: "SMB_NAME" },
              { name: "txt", value: "model=MacSamba" },
            ],
            on: true,
            change: "changed",
            needs_approval: true,
          },
          { key: "port:445", kind: "port", subject: "445", fields: [], on: true },
        ],
      }),
    );
    const s = {
      ...stack(true),
      name: "samba",
      label: "Samba",
      commits: [
        { rev: "0252cdc000", subject: "Finder shows the host's name for the server, or SMB_NAME when it is set" },
        { rev: "55ebd43000", subject: "docs: the README repeats the manifest as it is now" },
      ],
      fetched: { rev: "0252cdc000", url: "", at: "", manifest: { variables: [], health: { units: [] } } },
    } as unknown as Stack;

    show(s, calls);
    expect(screen.getByText('Update Stack "Samba"')).toBeTruthy();
    expect(await screen.findByText("2 changed")).toBeTruthy();
    const table = screen.getByRole("table");
    expect(table.querySelectorAll("tbody tr")).toHaveLength(2);
    expect(screen.getByText("_smb._tcp")).toBeTruthy();
    expect(screen.getByText("_device-info._tcp")).toBeTruthy();
    expect(screen.getByText("model=MacSamba")).toBeTruthy();
    expect(screen.getAllByText("stack name")).toHaveLength(2);
    expect(screen.getAllByText("SMB_NAME")).toHaveLength(2);
  });
});
