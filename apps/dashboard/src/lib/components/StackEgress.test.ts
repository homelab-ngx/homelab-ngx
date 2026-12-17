import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type Stack } from "../api/client.ts";
import Harness from "./StackEgressHarness.test.svelte";

const makeStack = (added_egress: Schema<"StackEgress">[] = [], over: Partial<Stack> = {}): Stack =>
  ({
    name: "home",
    label: "Home",
    running: true,
    added_egress,
    ...over,
  }) as unknown as Stack;

afterEach(cleanup);

describe("StackEgress", () => {
  it("lists added egress entries with port ranges and idle reasons", () => {
    render(Harness, {
      props: {
        client: new QueryClient(),
        stack: makeStack([
          {
            to: "host",
            port: 25,
            proto: "tcp",
            addresses: ["10.99.4.1"],
            updated_at: "2026-12-01T10:00:00Z",
          },
          {
            to: "lan",
            port: 8000,
            port_end: 8100,
            proto: "udp",
            addresses: ["192.0.2.0/24"],
            updated_at: "2026-12-01T10:00:00Z",
          },
          {
            to: "tailnet",
            port: 8443,
            proto: "tcp",
            idle: true,
            idle_reason_code: "no_tailnet",
            updated_at: "2026-12-01T10:00:00Z",
          },
        ]),
      },
    });

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByText("25/tcp")).toBeTruthy();
    expect(screen.getByText("8000-8100/udp")).toBeTruthy();
    expect(screen.getByText("192.0.2.0/24")).toBeTruthy();
    expect(screen.getByText("Tailscale not set up")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove Host 25/tcp" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove LAN 8000-8100/udp" })).toBeTruthy();
  });

  it("adds a custom address port range via PUT /stacks/{name}/egress", async () => {
    const updated = makeStack([
      {
        to: "192.0.2.50",
        port: 8000,
        port_end: 8100,
        proto: "udp",
        addresses: ["192.0.2.50/32"],
        updated_at: "2026-12-01T12:00:00Z",
      },
    ]);
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: updated, response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stack: makeStack([]),
        },
      });
      expect(screen.getByText("No extra outbound rules.")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
      const dialog = await screen.findByRole("dialog", { name: "Add Outbound Rule" });
      await fireEvent.change(within(dialog).getByLabelText("Destination"), { target: { value: "custom" } });
      await fireEvent.input(within(dialog).getByLabelText("Address or CIDR"), { target: { value: "192.0.2.50" } });
      await fireEvent.input(within(dialog).getByLabelText("Port or Range"), { target: { value: "8000-8100" } });
      await fireEvent.change(within(dialog).getByLabelText("Protocol"), { target: { value: "udp" } });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Allow" }));

      expect(put).toHaveBeenCalledWith("/stacks/{name}/egress", {
        params: { path: { name: "home" } },
        body: { egress: [{ to: "192.0.2.50", port: 8000, port_end: 8100, proto: "udp" }] },
      });
      await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect((await screen.findByRole("status")).textContent).toBe("Allowed 192.0.2.50 8000-8100/udp.");
    } finally {
      put.mockRestore();
    }
  });

  it("rejects an invalid port range client-side without calling PUT", async () => {
    const put = vi.spyOn(api, "PUT");
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stack: makeStack([]),
        },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
      const dialog = await screen.findByRole("dialog", { name: "Add Outbound Rule" });
      await fireEvent.input(within(dialog).getByLabelText("Port or Range"), { target: { value: "8100-8000" } });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Allow" }));
      expect(put).not.toHaveBeenCalled();
      expect((await within(dialog).findByRole("alert")).textContent).toContain("The range must not end before it starts.");
      expect(screen.getByRole("dialog")).toBeTruthy();
    } finally {
      put.mockRestore();
    }
  });

  it("removes an entry via PUT /stacks/{name}/egress", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({ data: makeStack([]), response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stack: makeStack([
            {
              to: "host",
              port: 25,
              proto: "tcp",
              addresses: ["10.99.4.1"],
              updated_at: "2026-12-01T10:00:00Z",
            },
          ]),
        },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Remove Host 25/tcp" }));
      expect(put).toHaveBeenCalledWith("/stacks/{name}/egress", {
        params: { path: { name: "home" } },
        body: { egress: [] },
      });
      expect((await screen.findByRole("status")).textContent).toBe("Removed Host 25/tcp.");
    } finally {
      put.mockRestore();
    }
  });

  it("shows server errors and disables controls when variables are unreadable", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      error: { code: "invalid_egress", detail: 'egress[0].to: "0.0.0.0/0" covers every address' },
      response: new Response(null, { status: 422 }),
    } as never);
    try {
      render(Harness, {
        props: {
          client: new QueryClient(),
          stack: makeStack([]),
        },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
      const dialog = await screen.findByRole("dialog", { name: "Add Outbound Rule" });
      await fireEvent.change(within(dialog).getByLabelText("Destination"), { target: { value: "custom" } });
      await fireEvent.input(within(dialog).getByLabelText("Address or CIDR"), { target: { value: "0.0.0.0/0" } });
      await fireEvent.input(within(dialog).getByLabelText("Port or Range"), { target: { value: "80" } });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Allow" }));
      expect((await within(dialog).findByRole("alert")).textContent).toContain("covers every address");
      expect(screen.getByRole("dialog")).toBeTruthy();
    } finally {
      put.mockRestore();
    }

    cleanup();
    render(Harness, {
      props: {
        client: new QueryClient(),
        stack: makeStack(
          [
            {
              to: "host",
              port: 25,
              proto: "tcp",
              addresses: ["10.99.4.1"],
              updated_at: "2026-12-01T10:00:00Z",
            },
          ],
          { variables_error: "variables are sealed to another host's age key" },
        ),
      },
    });
    expect((screen.getByRole("button", { name: "Add Rule" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Remove Host 25/tcp" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
