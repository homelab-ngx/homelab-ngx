import { QueryClient } from "@tanstack/svelte-query";
import { describe, expect, it } from "vitest";
import type { Stack } from "./client";
import { markStale, keys, poll, pollWhile, servicesQuery, stackQuery, stacksQuery, watchEnds } from "./sync";

const stack = (name: string, op?: { finished?: boolean }): Stack =>
  ({
    name,
    generation: 1,
    operation: op ? { kind: "update", phase: "", started_at: "2026-01-01T00:00:00Z", finished_at: op.finished ? "2026-01-01T00:01:00Z" : undefined } : undefined,
  }) as unknown as Stack;

/** A client whose named answers are loaded, so that making one stale shows. */
function loaded(...loadedKeys: readonly (readonly unknown[])[]) {
  const client = new QueryClient();
  for (const k of loadedKeys) client.setQueryData(k, k === keys.stacks ? [] : {});
  return client;
}
const isStale = (client: QueryClient, key: readonly unknown[]) => client.getQueryState(key)?.isInvalidated ?? false;

describe("how often", () => {
  it("reads fast only while the answer says something runs", () => {
    const every = pollWhile((n: number) => n > 0);
    expect(every({ state: { data: 1 } })).toBe(poll.live);
    expect(every({ state: { data: 0 } })).toBe(poll.normal);
    expect(every({ state: {} })).toBe(poll.normal);
    expect(pollWhile((n: number) => n > 0, false)({ state: { data: 0 } })).toBe(false);
  });

  it("reads the stacks fast while one is changing", () => {
    const every = stacksQuery().refetchInterval;
    expect(every({ state: { data: [stack("a"), stack("b", {})] } })).toBe(poll.live);
    expect(every({ state: { data: [stack("a"), stack("b", { finished: true })] } })).toBe(poll.normal);
    expect(stackQuery("a").refetchInterval({ state: { data: stack("a", {}) } })).toBe(poll.live);
  });

  it("reads the services as often as the stacks", () => {
    const client = new QueryClient();
    const every = servicesQuery(client).refetchInterval;
    expect(every()).toBe(poll.normal);
    client.setQueryData(keys.stacks, [stack("a", {})]);
    expect(every()).toBe(poll.live);
    client.setQueryData(keys.stacks, [stack("a", { finished: true })]);
    expect(every()).toBe(poll.normal);
    // A stack's own page holds only that stack's answer.
    client.setQueryData(keys.stack("b"), stack("b", {}));
    expect(every()).toBe(poll.live);
  });
});

describe("what a change makes stale", () => {
  it("a stack change makes its services, history and coverage stale, and nothing else", async () => {
    const client = loaded(keys.stacks, keys.stack("a"), keys.services, keys.updates("a"), keys.backups.coverage, keys.storage, keys.host.settings);
    await markStale(client, "stacks");
    for (const k of [keys.stacks, keys.stack("a"), keys.services, keys.updates("a"), keys.backups.coverage]) expect(isStale(client, k)).toBe(true);
    expect(isStale(client, keys.storage)).toBe(false);
    expect(isStale(client, keys.host.settings)).toBe(false);
  });

  it("a host setting leaves the answers kept below it alone", async () => {
    const client = loaded(keys.host.settings, keys.host.tailscale, keys.settingsStatus);
    await markStale(client, "hostSettings");
    expect(isStale(client, keys.host.settings)).toBe(true);
    expect(isStale(client, keys.settingsStatus)).toBe(true);
    expect(isStale(client, keys.host.tailscale)).toBe(false);
  });

  it("with nothing named, everything is stale", async () => {
    const client = loaded(keys.stacks, keys.storage, keys.backups.list);
    await markStale(client);
    for (const k of [keys.stacks, keys.storage, keys.backups.list]) expect(isStale(client, k)).toBe(true);
  });
});

describe("an operation ended", () => {
  it("makes the services stale the moment a stack's operation ends", () => {
    const client = loaded(keys.services);
    const stop = watchEnds(client);
    client.setQueryData(keys.stacks, [stack("a", {}), stack("b")]);
    expect(isStale(client, keys.services)).toBe(false);
    client.setQueryData(keys.stacks, [stack("a", { finished: true }), stack("b")]);
    expect(isStale(client, keys.services)).toBe(true);
    stop();
  });

  it("works from a stack's own answer, and only for that stack", () => {
    const client = loaded(keys.services);
    const stop = watchEnds(client);
    client.setQueryData(keys.stack("a"), stack("a", {}));
    client.setQueryData(keys.stack("b"), stack("b"));
    expect(isStale(client, keys.services)).toBe(false);
    client.setQueryData(keys.stack("a"), stack("a", { finished: true }));
    expect(isStale(client, keys.services)).toBe(true);
    stop();
  });

  it("is not set off by an answer that says nothing about operations", () => {
    const client = loaded(keys.services);
    const stop = watchEnds(client);
    client.setQueryData(keys.stacks, [stack("a", {})]);
    client.setQueryData(keys.sshKeys, { keys: [] });
    expect(isStale(client, keys.services)).toBe(false);
    stop();
  });

  it("does nothing for a stack that was never seen running", () => {
    const client = loaded(keys.services);
    const stop = watchEnds(client);
    client.setQueryData(keys.stacks, [stack("a", { finished: true })]);
    expect(isStale(client, keys.services)).toBe(false);
    stop();
  });

  it("makes the image and the reboot state stale when a core update ends", () => {
    const client = loaded(keys.image, keys.changelog, keys.power);
    const stop = watchEnds(client);
    client.setQueryData(keys.deploys, [{ id: 7, result: "running" }]);
    expect(isStale(client, keys.image)).toBe(false);
    client.setQueryData(keys.deploys, [{ id: 7, result: "healthy" }]);
    for (const k of [keys.image, keys.changelog, keys.power]) expect(isStale(client, k)).toBe(true);
    stop();
  });
});
