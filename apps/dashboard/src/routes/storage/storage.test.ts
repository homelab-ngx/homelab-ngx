import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import Harness from "./StoragePageHarness.test.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Storage page", () => {
  it("shows the header link to Storage Settings", async () => {
    vi.spyOn(api, "GET").mockImplementation(((path: string) => {
      const ok = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) });
      if (path === "/storage") {
        return ok({
          pools: [],
          found: [],
          subvolumes: [],
          unassigned: [],
          partitions: [],
          app_data: { stacks_on_app_data: 0, stacks_on_system: 0 },
        });
      }
      if (path === "/stacks") return ok([]);
      if (path === "/stacks-store") {
        return ok({
          used_bytes: 5e9,
          free_bytes: 8e10,
          total_bytes: 1e11,
          own_partition: false,
          freed_bytes: 0,
          collecting: false,
          bases: [],
        });
      }
      return ok({});
    }) as never);

    render(Harness, { props: { client: new QueryClient() } });
    expect(await screen.findByText("No Cache or Pool configured.")).toBeTruthy();
    const link = screen.getByRole("link", { name: "Storage Settings" });
    expect(link.getAttribute("href")).toBe("/settings/storage");
  });
});
