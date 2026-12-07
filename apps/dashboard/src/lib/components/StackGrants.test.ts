import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Stack } from "../api/client.ts";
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
        version: "14",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        storage: [],
        health: { units: ["vpn.service"] },
      },
    },
    fetched: {
      at: "",
      rev: "4d62b0d1234",
      url: "",
      manifest: {
        name: "torrent",
        version: "14",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        storage: [],
        health: { units: ["vpn.service"] },
      },
    },
  }) as unknown as Stack;

describe("StackGrants", () => {
  it("lists approved and declined grants with live vs next restart labels", () => {
    render(Harness, { props: { client: new QueryClient(), stack: grantsStack(["route:transmission.home.example"]) } });

    expect(screen.getByText("qui.home.example")).toBeTruthy();
    expect(screen.getByText("Web UI for downloads.")).toBeTruthy();
    expect(screen.getByText("transmission.home.example")).toBeTruthy();
    expect(screen.getByText("MEDIA_DIR")).toBeTruthy();
    expect(screen.getByText("/pool/media")).toBeTruthy();
    expect(screen.getByText("read-write")).toBeTruthy();
    expect(screen.getAllByText("live").length).toBeGreaterThan(0);
    expect(screen.getAllByText("next restart").length).toBeGreaterThan(0);
    expect(screen.getAllByRole("button", { name: "Decline" })).toHaveLength(3);
    expect(screen.getAllByRole("button", { name: "Approve" })).toHaveLength(1);
  });

  it("declines a live route without showing a restart hint", async () => {
    const updated = grantsStack(["route:qui.home.example"]);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient(), stack: grantsStack() } });
    await fireEvent.click(screen.getAllByRole("button", { name: "Decline" })[0]!);

    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/stacks/{name}/grants", {
        params: { path: { name: "torrent" } },
        body: { declined: ["route:qui.home.example"] },
      }),
    );
    expect(screen.queryByText(/Applies on next restart/)).toBeNull();
  });

  it("approves a declined route via PUT /stacks/{name}/grants", async () => {
    const updated = grantsStack([]);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);

    render(Harness, { props: { client: new QueryClient(), stack: grantsStack(["route:transmission.home.example"]) } });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));

    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/stacks/{name}/grants", {
        params: { path: { name: "torrent" } },
        body: { declined: [] },
      }),
    );
  });

  it("shows restart hint and may-fail warning for storage grants", async () => {
    const updated = grantsStack(["storage:MEDIA_DIR"]);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);

    const { rerender } = render(Harness, { props: { client: new QueryClient(), stack: grantsStack() } });
    await fireEvent.click(screen.getAllByRole("button", { name: "Decline" })[2]!);

    await vi.waitFor(() =>
      expect(put).toHaveBeenCalledWith("/stacks/{name}/grants", {
        params: { path: { name: "torrent" } },
        body: { declined: ["storage:MEDIA_DIR"] },
      }),
    );
    await rerender({ client: new QueryClient(), stack: updated });
    expect(screen.getByText(/Without storage, the stack may not start\./)).toBeTruthy();
    expect(screen.getByText(/Applies on next restart\./)).toBeTruthy();
  });
});
