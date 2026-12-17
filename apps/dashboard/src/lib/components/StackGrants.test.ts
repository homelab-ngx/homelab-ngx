import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schema, Stack } from "../api/client.ts";
import type { StackCalls, StackEnabledCheck, StackEnabledCheckIn } from "../check-session.svelte.ts";
import Harness from "./StackGrantsHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const grantsStack = (declined: string[] = []): Stack =>
  ({
    name: "torrent",
    label: "Torrent",
    running: true,
    generation: 1,
    declined_grants: declined,
    disabled_services: [],
    new_grants: [],
    new_services: [],
    approved: {
      at: "",
      rev: "4d62b0d1234",
      url: "",
      grants: [
        { key: "route:qui.home.example", kind: "route", subject: "qui.home.example", fields: [{ name: "port", value: "7476" }], reason: "Web UI for downloads." },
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
        { key: "api:read", kind: "api", subject: "read", fields: [], requires_restart: true },
      ],
      manifest: {
        name: "torrent",
        version: "1.0",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        health: { units: ["vpn.service"] },
      },
    },
    fetched: {
      at: "",
      rev: "4d62b0d1234",
      url: "",
      manifest: {
        name: "torrent",
        version: "1.0",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        health: { units: ["vpn.service"] },
      },
    },
  }) as unknown as Stack;

const grants: Schema<"StackGrantVerdict">[] = [
  { key: "route:qui.home.example", kind: "route", subject: "qui.home.example", fields: [{ name: "port", value: "7476" }], reason: "Web UI for downloads.", on: true },
  { key: "route:transmission.home.example", kind: "route", subject: "transmission.home.example", fields: [{ name: "port", value: "9091" }], on: true },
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
  { key: "api:read", kind: "api", subject: "read", fields: [], needs_restart: true, on: true },
];

/** The daemon's check in change mode: the stored declined grants with the toggle on top. */
function answer(stored: string[], body: StackEnabledCheckIn): StackEnabledCheck {
  const declined = new Set(body.declined ?? stored);
  const t = body.toggle;
  if (t?.grant) {
    if (t.on) declined.delete(t.grant);
    else declined.add(t.grant);
  }
  const toggled = grants.find((g) => g.key === t?.grant);
  return {
    disabled: [],
    declined: grants.filter((g) => declined.has(g.key)).map((g) => g.key),
    switched: [],
    services: [],
    grants: grants.map((g) => ({ ...g, on: !declined.has(g.key) })),
    variables_ready: true,
    missing_variables: [],
    restart_needed: Boolean(toggled?.needs_restart),
    toggle_target: t?.grant,
  };
}

/** A fake of the daemon calls whose check answers from the request body. */
function fakeCalls(stored: string[] = []) {
  return {
    add: vi.fn<StackCalls["add"]>(() => Promise.reject(new Error("not used"))),
    check: vi.fn<StackCalls["check"]>(async (_name, body) => answer(stored, body)),
    approve: vi.fn<StackCalls["approve"]>(() => Promise.reject(new Error("not used"))),
    start: vi.fn<StackCalls["start"]>(() => Promise.reject(new Error("not used"))),
    update: vi.fn<StackCalls["update"]>(() => Promise.reject(new Error("not used"))),
    setEnabled: vi.fn<StackCalls["setEnabled"]>(async (_name, body) => grantsStack(body.declined ?? stored)),
    remove: vi.fn<StackCalls["remove"]>(async () => undefined),
  } satisfies StackCalls;
}

const show = (declined: string[] = []) => {
  const calls = fakeCalls(declined);
  const r = render(Harness, { props: { client: new QueryClient(), calls, stack: grantsStack(declined) } });
  return { ...r, calls };
};

describe("StackGrants", () => {
  it("lists allowed and declined grants with Now and After restart labels", async () => {
    show(["route:transmission.home.example"]);

    const qui = await screen.findByRole("button", { name: "qui.home.example" });
    expect(screen.queryByText("Web UI for downloads.")).toBeNull();
    await fireEvent.click(qui);
    expect(screen.getByText("Web UI for downloads.")).toBeTruthy();
    expect(screen.getByText("transmission.home.example")).toBeTruthy();
    expect(screen.getByText("MEDIA_DIR")).toBeTruthy();
    expect(screen.getByText("/pool/media")).toBeTruthy();
    expect(screen.getByText("read-write")).toBeTruthy();
    expect(screen.getAllByText("Now").length).toBeGreaterThan(0);
    expect(screen.getAllByText("After restart").length).toBeGreaterThan(0);
    expect(screen.getAllByRole("button", { name: "Decline" })).toHaveLength(3);
    expect(screen.getAllByRole("button", { name: "Approve" })).toHaveLength(1);
  });

  it("declines a live route without showing a restart hint", async () => {
    const { calls } = show();
    await screen.findByText("qui.home.example");
    await fireEvent.click(screen.getAllByRole("button", { name: "Decline" })[0]!);

    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("torrent", { declined: ["route:qui.home.example"] }));
    expect(calls.check).toHaveBeenCalledWith("torrent", { toggle: { grant: "route:qui.home.example", on: false } });
    expect(screen.queryByText(/applies after a restart/)).toBeNull();
  });

  it("approves a declined route", async () => {
    const { calls } = show(["route:transmission.home.example"]);
    await fireEvent.click(await screen.findByRole("button", { name: "Approve" }));

    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("torrent", { declined: [] }));
  });

  it("shows restart hint and may-fail warning for storage grants", async () => {
    const { calls, rerender } = show();
    await screen.findByText("MEDIA_DIR");
    await fireEvent.click(screen.getAllByRole("button", { name: "Decline" })[2]!);

    await vi.waitFor(() => expect(calls.setEnabled).toHaveBeenCalledWith("torrent", { declined: ["storage:MEDIA_DIR"] }));
    // The page passes the written stack back down; the hint stays.
    await rerender({ client: new QueryClient(), calls, stack: grantsStack(["storage:MEDIA_DIR"]) });
    expect(await screen.findByText(/may not start without storage\./)).toBeTruthy();
    expect(screen.getByText(/The change applies after a restart\./)).toBeTruthy();
  });

  it("marks approved grants that appear in stack.idle_grants as idle with their reason", async () => {
    const s = grantsStack();
    s.idle_grants = [
      {
        key: "route:qui.home.example",
        kind: "egress",
        subject: "qui.home.example",
        fields: [],
        reason_code: "no_tailnet",
      },
    ];
    render(Harness, { props: { client: new QueryClient(), calls: fakeCalls(), stack: s } });

    expect(await screen.findByText("Idle")).toBeTruthy();
    expect(screen.getByText("Tailscale not set up")).toBeTruthy();
  });

  it("shows the manifest subtitle and empty state when a stack has no grants", async () => {
    const calls = fakeCalls();
    calls.check.mockResolvedValue({
      disabled: [],
      declined: [],
      switched: [],
      services: [],
      grants: [],
      variables_ready: true,
      missing_variables: [],
      restart_needed: false,
    });
    render(Harness, { props: { client: new QueryClient(), calls, stack: grantsStack() } });

    expect(screen.getByText("Permissions declared by the manifest.")).toBeTruthy();
    expect(await screen.findByText("No grants.")).toBeTruthy();
  });
});
