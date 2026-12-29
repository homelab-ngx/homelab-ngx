import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vitest";
import type { Stack, StackUpdate } from "../api/client.ts";
import { keys } from "../api/queries.ts";
import Harness from "./OperationCardHarness.test.svelte";

const stack = (operation: object): Stack =>
  ({ name: "ha", generation: 5, generations: [], operation: { kind: "update", started_at: new Date().toISOString(), steps: ["fetch", "build", "switch", "health"], step: "build", ...operation } }) as unknown as Stack;
const attempt = (over: Partial<StackUpdate> = {}): StackUpdate =>
  ({ id: 7, stack: "ha", kind: "update", result: "running", changes: [], started_at: new Date().toISOString(), ...over }) as unknown as StackUpdate;

/** A client that already holds attempt 7 with this log, so nothing is fetched. */
const withLog = (log: string, over: Partial<StackUpdate> = {}) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, refetchInterval: false } } });
  client.setQueryData(keys.update(7), attempt({ log, ...over }));
  return client;
};

afterEach(cleanup);

describe("OperationCard", () => {
  it("shows how far the build is and what is building", () => {
    const build = {
      built: 2,
      to_build: 9,
      fetched: 598,
      to_fetch: 632,
      fetched_bytes: 1_200_000_000,
      to_fetch_bytes: 1_400_000_000,
      fetching: 3,
      building: [{ name: "hub-0.8.4", phase: "installPhase", started_at: new Date().toISOString() }],
    };
    render(Harness, { props: { client: withLog(""), stack: stack({ phase: "building 66bc947", build }), attempt: attempt() } });
    expect(screen.getByRole("progressbar", { name: "Packages built" }).getAttribute("aria-valuenow")).toBe("22");
    expect(screen.getByRole("progressbar", { name: "Packages fetched" }).getAttribute("aria-valuenow")).toBe("86");
    expect(screen.getByText("of 9")).toBeTruthy();
    expect(document.body.textContent?.replace(/\s+/g, " ")).toMatch(/598 of 632 · 1\.2 GB of 1\.4 GB/);
    expect(screen.getByRole("row", { name: /hub-0\.8\.4 install/ })).toBeTruthy();
    expect(screen.queryByText(/goes back/)).toBeNull();
  });

  const nix = { client: "iets", cpu_limit: 4, fallbacks: [] as string[] };
  const text = () => document.body.textContent?.replace(/\s+/g, " ") ?? "";
  const show = (operation: object, over: Partial<StackUpdate> = {}) => {
    cleanup();
    render(Harness, { props: { client: withLog("", over), stack: stack(operation), attempt: attempt(over) } });
  };

  it("names the Nix client and its CPU limit while it builds", () => {
    show({ nix });
    expect(text()).toMatch(/Nix Client iets · up to 4 cores/);
    expect(text()).not.toContain("Nix Fallback");
    show({ nix: { ...nix, cpu_limit: 1 } });
    expect(text()).toMatch(/up to 1 core(?!s)/);
    show({ nix: { ...nix, cpu_limit: 1.5 } });
    expect(text()).toContain("up to 1.5 cores");
    show({ nix: { ...nix, cpu_limit: undefined } });
    expect(text()).toContain("Nix Client iets");
    expect(text()).not.toContain("up to");
    show({ nix, step: "switch" });
    expect(text()).not.toContain("Nix Client");
    show({});
    expect(text()).not.toContain("Nix Client");
  });

  it("marks what fell back to Nix, also after the build and at the end", () => {
    const fell = { ...nix, fallbacks: ["nix flake lock", "nix build"] };
    for (const [op, over] of [
      [{ nix: fell }, {}],
      [{ nix: fell, step: "health" }, {}],
      [{ nix: fell, finished_at: new Date().toISOString() }, { result: "healthy" }],
    ] as [object, Partial<StackUpdate>][]) {
      show(op, over);
      expect(text()).toMatch(/Nix Fallback nix flake lock ?nix build/);
      expect(text().includes("up to")).toBe(!("step" in op) && !("finished_at" in op));
    }
  });

  it("shows no meters before nix has a plan, or once the build is over", () => {
    const build = { built: 0, to_build: 0, fetched: 0, to_fetch: 0, fetched_bytes: 0, to_fetch_bytes: 0, fetching: 0, building: [] };
    render(Harness, { props: { client: withLog(""), stack: stack({ phase: "building 66bc947", build }), attempt: attempt() } });
    expect(screen.queryByRole("progressbar")).toBeNull();
  });

  it("shows one package's output while an update runs", async () => {
    const log = "19:19:01 building 66bc947\nhub-0.8.4> compiling\ncassava-0.5> linking\n";
    render(Harness, { props: { client: withLog(log), stack: stack({ phase: "building 66bc947" }), attempt: attempt() } });
    expect(document.querySelector("pre")?.textContent).toBe(log.trimEnd());
    await fireEvent.change(screen.getByRole("combobox", { name: "Package" }), { target: { value: "cassava-0.5" } });
    expect(document.querySelector("pre")?.textContent).toBe("linking");
  });

  it("opens a failed update on the package that failed", () => {
    const failed = { result: "build_failed" } as Partial<StackUpdate>;
    const op = { phase: "building 66bc947", error: "building: exit 1", finished_at: new Date().toISOString() };
    const log = `other-1.0> fine\nhub-0.8.4> boom\nerror: builder for '/nix/store/${"a".repeat(32)}-hub-0.8.4.drv' failed`;
    render(Harness, { props: { client: withLog(log, failed), stack: stack(op), attempt: attempt(failed) } });
    expect(document.querySelector("pre")?.textContent).toBe("boom");
  });

  it("shows what a finished update of a stopped stack did", () => {
    const done = { result: "healthy", started_at: new Date().toISOString() } as Partial<StackUpdate>;
    const op = { phase: "built generation 2", steps: ["fetch", "build"], finished_at: new Date().toISOString() };
    const log = `building '/nix/store/${"a".repeat(32)}-etc.drv'\ncopying path '/nix/store/${"a".repeat(32)}-glibc' from 'https://cache'`;
    render(Harness, { props: { client: withLog(log, done), stack: stack(op), attempt: attempt(done) } });
    expect(document.body.textContent?.replace(/\s+/g, " ")).toMatch(/Built 1 package Fetched 1 package/);
    expect(screen.queryByText("Switch")).toBeNull();
    expect(screen.getByText("Output")).toBeTruthy();
  });

  it("shows no output of an older attempt after a restart", () => {
    const old = { result: "healthy", started_at: new Date(Date.now() - 3_600_000).toISOString() } as Partial<StackUpdate>;
    const op = { kind: "restart", phase: "running generation 2", steps: undefined, step: undefined, finished_at: new Date().toISOString() };
    render(Harness, { props: { client: withLog("x", old), stack: stack(op), attempt: attempt(old) } });
    expect(document.querySelector("pre")).toBeNull();
  });

  it("shows no output for another stack's attempt", () => {
    render(Harness, { props: { client: withLog("x"), stack: stack({ phase: "building" }), attempt: attempt({ stack: "other" }) } });
    expect(document.querySelector("pre")).toBeNull();
  });
});
