import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type Stack } from "../api/client.ts";
import Harness from "./StackLinksHarness.test.svelte";

const allStacks = [
  { name: "home", label: "Home" },
  { name: "media", label: "Media" },
  { name: "downloads", label: "Downloads" },
  { name: "photos", label: "Photos" },
];

const makeStack = (links: Schema<"StackLink">[] = [], over: Partial<Stack> = {}): Stack =>
  ({
    name: "home",
    label: "Home",
    running: true,
    links,
    network: {
      address: "10.99.4.2",
      gateway: "10.99.4.1",
      nodes: [],
      reachable_from: [],
      other_stacks: 2,
    },
    ...over,
  }) as unknown as Stack;

afterEach(cleanup);

describe("StackLinks", () => {
  it("lists outbound, inbound, and two-way links in one list with Remove on every row", async () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: allStacks,
        stack: makeStack([
          {
            target: "downloads",
            direction: "inbound",
            address: "10.99.5.2",
            running: true,
            frozen: false,
            idle: false,
            updated_at: "2026-12-01T10:00:00Z",
          },
          {
            target: "media",
            direction: "outbound",
            address: "10.99.2.2",
            running: false,
            frozen: false,
            idle: true,
            idle_reason_code: "stack_stopped",
            updated_at: "2026-12-01T10:00:00Z",
          },
        ]),
      },
    });

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByRole("link", { name: "Media" }).getAttribute("href")).toBe("/stacks/media/access");
    expect(screen.getByText(/Outbound →/)).toBeTruthy();
    expect(screen.getByText("Idle")).toBeTruthy();
    expect(screen.getByText("Stack stopped")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Make Media two-way" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove Media" })).toBeTruthy();

    expect(screen.getByRole("link", { name: "Downloads" }).getAttribute("href")).toBe("/stacks/downloads/access");
    expect(screen.getByText(/Inbound ←/)).toBeTruthy();
    expect(screen.getByText("Active")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Make Downloads two-way" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove Downloads" })).toBeTruthy();

    // Picker inside the modal excludes self ("home") and already-linked stacks in any direction ("media", "downloads").
    await fireEvent.click(screen.getByRole("button", { name: "Add Link" }));
    const dialog = await screen.findByRole("dialog", { name: "Add Stack Link" });
    const select = within(dialog).getByLabelText("Other Stack") as HTMLSelectElement;
    expect([...select.options].map((o) => o.value)).toEqual(["", "photos"]);
  });

  it("allows one-way and two-way links via POST /stacks/{name}/links", async () => {
    const updated = makeStack([
      {
        target: "photos",
        direction: "two_way",
        address: "10.99.1.2",
        running: true,
        frozen: false,
        idle: false,
        updated_at: "2026-12-01T12:00:00Z",
      },
    ]);
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([]),
        },
      });
      expect(screen.getByText("No links to other stacks.")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Add Link" }));
      const dialog = await screen.findByRole("dialog", { name: "Add Stack Link" });
      await fireEvent.change(within(dialog).getByLabelText("Other Stack"), { target: { value: "photos" } });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Two-Way ↔" }));
      await fireEvent.click(within(dialog).getByRole("button", { name: "Allow" }));
      expect(post).toHaveBeenCalledWith("/stacks/{name}/links", {
        params: { path: { name: "home" } },
        body: { target: "photos", two_way: true },
      });
      await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect((await screen.findByRole("status")).textContent).toBe("Allowed two-way access with Photos.");
    } finally {
      post.mockRestore();
    }
  });

  it("upgrades a one-way link to two-way inline via POST /stacks/{name}/links", async () => {
    const updated = makeStack([
      {
        target: "media",
        direction: "two_way",
        address: "10.99.2.2",
        running: true,
        frozen: false,
        idle: false,
        updated_at: "2026-12-01T12:00:00Z",
      },
    ]);
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([
            {
              target: "media",
              direction: "outbound",
              address: "10.99.2.2",
              running: true,
              frozen: false,
              idle: false,
              updated_at: "2026-12-01T10:00:00Z",
            },
          ]),
        },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Make Media two-way" }));
      expect(post).toHaveBeenCalledWith("/stacks/{name}/links", {
        params: { path: { name: "home" } },
        body: { target: "media", two_way: true },
      });
      expect((await screen.findByRole("status")).textContent).toBe("Allowed two-way access with Media.");
    } finally {
      post.mockRestore();
    }
  });

  it("removes a link via DELETE /stacks/{name}/links/{target}", async () => {
    const del = vi.spyOn(api, "DELETE").mockResolvedValue({ data: makeStack([]), response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([
            {
              target: "media",
              direction: "two_way",
              address: "10.99.2.2",
              running: true,
              frozen: false,
              idle: false,
              updated_at: "2026-12-01T10:00:00Z",
            },
          ]),
        },
      });
      expect(screen.getByText("Two-way ↔")).toBeTruthy();
      expect(screen.getByText("10.99.2.2")).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Make Media two-way" })).toBeNull();
      await fireEvent.click(screen.getByRole("button", { name: "Remove Media" }));
      expect(del).toHaveBeenCalledWith("/stacks/{name}/links/{target}", {
        params: { path: { name: "home", target: "media" } },
      });
      expect((await screen.findByRole("status")).textContent).toBe("Removed the link to Media.");
    } finally {
      del.mockRestore();
    }
  });

  it("shows an error alert when POST fails and stays enabled even when variables.age is unreadable", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      error: { code: "unknown_target", detail: 'no stack named "photos" is installed' },
      response: new Response(null, { status: 422 }),
    } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stacks: allStacks,
          stack: makeStack([], { variables_error: "variables are sealed to another host's age key" }),
        },
      });
      const addButton = screen.getByRole("button", { name: "Add Link" }) as HTMLButtonElement;
      expect(addButton.disabled).toBe(false);
      await fireEvent.click(addButton);
      const dialog = await screen.findByRole("dialog", { name: "Add Stack Link" });
      const select = within(dialog).getByLabelText("Other Stack") as HTMLSelectElement;
      expect(select.disabled).toBe(false);
      await fireEvent.change(select, { target: { value: "photos" } });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Allow" }));
      expect((await within(dialog).findByRole("alert")).textContent).toContain('no stack named "photos" is installed');
      expect(screen.getByRole("dialog")).toBeTruthy();
    } finally {
      post.mockRestore();
    }
  });

  it("disables Add Link when all other stacks are already linked", () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stacks: allStacks,
        stack: makeStack([
          { target: "media", direction: "outbound", address: "10.99.2.2", running: true, frozen: false, idle: false, updated_at: "2026-12-01T10:00:00Z" },
          { target: "downloads", direction: "inbound", address: "10.99.5.2", running: true, frozen: false, idle: false, updated_at: "2026-12-01T10:00:00Z" },
          { target: "photos", direction: "two_way", address: "10.99.1.2", running: true, frozen: false, idle: false, updated_at: "2026-12-01T10:00:00Z" },
        ]),
      },
    });
    expect((screen.getByRole("button", { name: "Add Link" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
