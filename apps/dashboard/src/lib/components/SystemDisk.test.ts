import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api/client.ts";
import Harness from "./SystemDiskHarness.test.svelte";

const GB = 1e9;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("SystemDisk", () => {
  it("labels measured series and pre-built stack base images", async () => {
    vi.spyOn(api, "GET").mockResolvedValue({
      data: {
        used_bytes: 28 * GB,
        free_bytes: 66 * GB,
        total_bytes: 200 * GB,
        own_partition: false,
        freed_bytes: 0,
        collecting: false,
        parts: [
          { kind: "stack_data", bytes: 50 * GB },
          { kind: "caches", bytes: 15 * GB },
          { kind: "logs", bytes: 4 * GB },
        ],
        bases: [
          { channel: "nixos-26.11", rev: "4d32be5000000000000000000000000000000000", state: "ready" },
        ],
      },
      response: new Response(null, { status: 200 }),
    } as never);

    render(Harness, { props: { client: new QueryClient() } });
    expect(await screen.findByText("Stack Data")).toBeTruthy();
    expect(screen.getByText("Nix Store")).toBeTruthy();
    expect(screen.getByText("Cache Files")).toBeTruthy();
    expect(screen.getByText("Other")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Help for Pre-built Stack Base Images" })).toBeTruthy();
    expect(screen.getByText("Ready")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Prepared" })).toBeNull();
  });
});
