import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type Stack } from "../api/client.ts";
import Harness from "./StackLinksHarness.test.svelte";

const allStacks = [
  { name: "home", label: "Home" },
  { name: "media", label: "Media" },
  { name: "downloads", label: "Downloads" },
  { name: "photos", label: "Photos" },
];

const makeStack = (
  links: Schema<"StackLink">[] = [],
  reachable_from: Schema<"StackLinkPeer">[] = [],
  over: Partial<Stack> = {},
): Stack =>
  ({
    name: "home",
    label: "Home",
    running: true,
    links,
    network: {
      address: "10.99.4.2",
      gateway: "10.99.4.1",
      nodes: [],
      reachable_from,
      other_stacks: 2,
    },
    ...over,
  }) as unknown as Stack;

afterEach(cleanup);

describe("StackLinks", () => {
  it("lists outgoing links and read-only Reachable from peers", () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: allStacks,
        stack: makeStack(
          [
            {
              target: "media",
              address: "10.99.2.2",
              running: false,
              frozen: false,
              idle: true,
              idle_reason: "media is stopped",
              updated_at: "2026-12-01T10:00:00Z",
            },
          ],
          [{ stack: "downloads", address: "10.99.5.2", running: true, frozen: false }],
        ),
      },
    });

    expect(screen.getByRole("link", { name: "Media" }).getAttribute("href")).toBe("/stacks/media/access");
    expect(screen.getByText(/Idle: media is stopped/)).toBeTruthy();
    expect(screen.getByText("stopped")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove link to Media" })).toBeTruthy();

    // Reachable from is read-only: links to Downloads, no remove button for it.
    expect(screen.getByRole("link", { name: "Downloads" }).getAttribute("href")).toBe("/stacks/downloads/access");
    expect(screen.getByText("running")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Remove link to Downloads" })).toBeNull();

    // Picker excludes self ("home") and already-linked ("media").
    const select = screen.getByLabelText("Stack to link to") as HTMLSelectElement;
    expect([...select.options].map((o) => o.value)).toEqual(["", "downloads", "photos"]);
  });

  it("adds a link via PUT /stacks/{name}/links", async () => {
    const updated = makeStack([
      {
        target: "media",
        address: "10.99.2.2",
        running: true,
        frozen: false,
        idle: false,
        updated_at: "2026-12-01T10:00:00Z",
      },
      {
        target: "photos",
        address: "10.99.1.2",
        running: true,
        frozen: false,
        idle: false,
        updated_at: "2026-12-01T12:00:00Z",
      },
    ]);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([
            {
              target: "media",
              address: "10.99.2.2",
              running: true,
              frozen: false,
              idle: false,
              updated_at: "2026-12-01T10:00:00Z",
            },
          ]),
        },
      });
      await fireEvent.change(screen.getByLabelText("Stack to link to"), { target: { value: "photos" } });
      await fireEvent.click(screen.getByRole("button", { name: "Add link" }));
      expect(put).toHaveBeenCalledWith("/stacks/{name}/links", {
        params: { path: { name: "home" } },
        body: { links: ["media", "photos"] },
      });
      expect((await screen.findByRole("status")).textContent).toBe("Linked to Photos.");
    } finally {
      put.mockRestore();
    }
  });

  it("removes a link via PUT /stacks/{name}/links", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: makeStack([]), response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([
            {
              target: "media",
              address: "10.99.2.2",
              running: true,
              frozen: false,
              idle: false,
              updated_at: "2026-12-01T10:00:00Z",
            },
          ]),
        },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Remove link to Media" }));
      expect(put).toHaveBeenCalledWith("/stacks/{name}/links", {
        params: { path: { name: "home" } },
        body: { links: [] },
      });
      expect((await screen.findByRole("status")).textContent).toBe("Removed link to Media.");
    } finally {
      put.mockRestore();
    }
  });

  it("shows an error alert when PUT fails and disables controls when variables are unreadable", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      error: { code: "unknown_target", detail: 'no stack named "photos" is installed' },
      response: new Response(null, { status: 422 }),
    } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([]),
        },
      });
      await fireEvent.change(screen.getByLabelText("Stack to link to"), { target: { value: "photos" } });
      await fireEvent.click(screen.getByRole("button", { name: "Add link" }));
      expect((await screen.findByRole("alert")).textContent).toContain('no stack named "photos" is installed');
    } finally {
      put.mockRestore();
    }

    cleanup();
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: allStacks,
        stack: makeStack([], [], { variables_error: "variables are sealed to another host's age key" }),
      },
    });
    expect((screen.getByLabelText("Stack to link to") as HTMLSelectElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Add link" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
