import { QueryClient } from "@tanstack/svelte-query";
import { describe, expect, it } from "vitest";
import type { Schema, Stack } from "#lib/api/client.ts";
import { keys } from "#lib/api/queries.ts";
import { CheckSession, type StackCalls, type StackEnabledCheck, type StackEnabledCheckIn } from "#lib/check-session.svelte.ts";

type Service = Schema<"StackServiceVerdict">;
type Grant = Schema<"StackGrantVerdict">;
type Op = "check" | "approve" | "start" | "update" | "setEnabled" | "remove";
interface Req {
  op: Op;
  name: string;
  body?: StackEnabledCheckIn | Schema<"StackApprove"> | Schema<"StackEnabledSet">;
}

/**
 * The media stack: web, and worker that needs web. Its grants against the
 * fetched commit: one added and one changed that need approval, a changed
 * one that doesn't, a removed one and an unchanged one.
 */
const services = ["web.service", "worker.service"];
const grants: Grant[] = [
  { key: "route:web", kind: "route", subject: "web.home.example", fields: [{ name: "port", value: "8080" }], on: true, change: "added", needs_approval: true },
  { key: "storage:DATA", kind: "storage", subject: "DATA", fields: [{ name: "mount", value: "/data", old: "/old" }], on: true, change: "changed", needs_approval: true, may_fail: true, needs_restart: true },
  { key: "egress:api", kind: "egress", subject: "api.example", fields: [], on: true, change: "changed", needs_approval: false },
  { key: "gpu", kind: "gpu", subject: "/dev/dri", fields: [], on: true, change: "removed", may_fail: true },
  { key: "port:80", kind: "port", subject: "80", fields: [], on: true },
];

function stackFixture(name: string, over: Partial<Stack> = {}): Stack {
  return {
    name,
    label: name,
    address: "",
    source: `github:example/${name}`,
    source_parts: { name, owner: "example", local: false },
    source_dirty: false,
    created_at: "",
    fetched: { at: "", rev: "r2", url: "", manifest: { name, version: "1.0", health: { units: [] } } },
    commits: [],
    generation: 0,
    generations: [],
    disabled_services: [],
    declined_grants: [],
    new_grants: [],
    grant_changes: [],
    new_services: [],
    restart_needed: false,
    idle_grants: [],
    running: false,
    want_running: false,
    autostart: true,
    frozen: false,
    update_reasons: [],
    app_updates: [],
    app_versions: [],
    quiet_updates: "default",
    update_state: "up_to_date",
    folders: [],
    added_egress: [],
    links: [],
    health: { state: "not-installed", active: 0, total: 0, failed: [] },
    network: { address: "", gateway: "", nodes: [], other_stacks: 0, reachable_from: [] },
    variables: [],
    variables_ready: true,
    ...over,
  };
}

interface Gate {
  match: (r: Req) => boolean;
  open: Promise<void>;
}

/** Answers from the request alone; hold() keeps a matching request waiting until released. */
class FakeCalls implements StackCalls {
  log: Req[] = [];
  /** Ops that fail, with their message. */
  failing = new Map<Op, string>();
  #gates: Gate[] = [];

  hold(match: (r: Req) => boolean): () => void {
    let release!: () => void;
    const open = new Promise<void>((res) => (release = res));
    this.#gates.push({ match, open });
    return release;
  }

  async #enter(r: Req): Promise<void> {
    this.log.push(r);
    const i = this.#gates.findIndex((g) => g.match(r));
    if (i >= 0) {
      const [g] = this.#gates.splice(i, 1);
      await g!.open;
    }
    const msg = this.failing.get(r.op);
    if (msg) throw new Error(msg);
  }

  add(): Promise<Stack> {
    throw new Error("not used");
  }

  async check(name: string, body: StackEnabledCheckIn): Promise<StackEnabledCheck> {
    await this.#enter({ op: "check", name, body });
    if (body.app === "bad") throw new Error(`no app ${body.app}`);
    let disabled = body.disabled ?? (body.app === "web" ? ["worker.service"] : []);
    let declined = body.declined ?? [];
    const switched: string[] = [];
    const t = body.toggle;
    if (t?.service) {
      if (!t.on) {
        const off = t.service === "web.service" ? services : [t.service];
        for (const u of off) if (u !== t.service && !disabled.includes(u)) switched.push(u);
        disabled = [...new Set([...disabled, ...off])];
      } else {
        const on = t.service === "worker.service" ? services : [t.service];
        for (const u of on) if (u !== t.service && disabled.includes(u)) switched.push(u);
        disabled = disabled.filter((u) => !on.includes(u));
      }
    } else if (t?.grant) {
      declined = t.on ? declined.filter((k) => k !== t.grant) : [...new Set([...declined, t.grant])];
    }
    return {
      services: services.map((unit) => ({ unit, label: unit.replace(".service", ""), on: !disabled.includes(unit), locked: false, added: body.rev ? unit === "worker.service" : undefined })),
      grants: grants.map((g) => {
        const out: Grant = { ...g, on: !declined.includes(g.key) };
        if (!body.rev) {
          delete out.change;
          delete out.needs_approval;
        }
        return out;
      }),
      disabled,
      declined,
      switched,
      toggle_target: t?.service ?? t?.grant,
      missing_variables: [],
      variables_ready: name !== "needs-vars",
      blocker: name === "blocked" ? { disabled: ["web.service"] } : undefined,
      restart_needed: declined.includes("storage:DATA"),
    };
  }

  async approve(name: string, body: Schema<"StackApprove">): Promise<Stack> {
    await this.#enter({ op: "approve", name, body });
    return stackFixture(name, { disabled_services: body.disabled ?? [], declined_grants: body.declined ?? [] });
  }

  async start(name: string): Promise<unknown> {
    await this.#enter({ op: "start", name });
    return {};
  }

  async update(name: string): Promise<unknown> {
    await this.#enter({ op: "update", name });
    return {};
  }

  async setEnabled(name: string, body: Schema<"StackEnabledSet">): Promise<Stack> {
    await this.#enter({ op: "setEnabled", name, body });
    return stackFixture(name, { disabled_services: body.disabled ?? [], declined_grants: body.declined ?? [] });
  }

  async remove(name: string): Promise<unknown> {
    await this.#enter({ op: "remove", name });
    return {};
  }

  ops(): string[] {
    return this.log.map((r) => r.op);
  }
}

function setup() {
  const fake = new FakeCalls();
  const client = new QueryClient();
  const session = new CheckSession(fake, client);
  return { fake, client, session };
}

const flush = () => new Promise((r) => setTimeout(r, 0));

describe("CheckSession: the guard", () => {
  it("open checks the target and lands its answer", async () => {
    const { fake, session } = setup();
    const p = session.open({ name: "media", rev: "r2", app: "web" });
    expect(session.checking).toBe(true);
    expect(session.busy).toBe(true);
    expect(await p).toBe(true);
    expect(fake.log[0]).toEqual({ op: "check", name: "media", body: { rev: "r2", app: "web" } });
    expect(session.checking).toBe(false);
    expect(session.approving).toBe(true);
    expect(session.answer?.disabled).toEqual(["worker.service"]);
    expect(session.services.map((s) => s.on)).toEqual([true, false]);
    expect(session.addedServices.map((s) => s.unit)).toEqual(["worker.service"]);
  });

  it("drops a slower earlier answer", async () => {
    const { fake, session } = setup();
    const release = fake.hold((r) => r.op === "check" && (r.body as StackEnabledCheckIn).app === "web");
    const first = session.open({ name: "media", rev: "r2", app: "web" });
    const second = session.open({ name: "media", rev: "r2", app: null });
    expect(await second).toBe(true);
    expect(session.answer?.disabled).toEqual([]);
    release();
    expect(await first).toBe(false);
    expect(session.answer?.disabled).toEqual([]);
    expect(session.checking).toBe(false);
  });

  it("keeps checking true while the latest call is still out", async () => {
    const { fake, session } = setup();
    const release = fake.hold((r) => r.op === "check" && (r.body as StackEnabledCheckIn).app === "web");
    void session.open({ name: "media", rev: "r2" });
    const latest = session.open({ name: "media", rev: "r2", app: "web" });
    await flush();
    expect(session.checking).toBe(true);
    release();
    await latest;
    expect(session.checking).toBe(false);
  });

  it("lands an error only from the latest call", async () => {
    const { fake, session } = setup();
    const release = fake.hold((r) => r.op === "check" && (r.body as StackEnabledCheckIn).app === "bad");
    const stale = session.open({ name: "media", rev: "r2", app: "bad" });
    await session.open({ name: "media", rev: "r2" });
    release();
    expect(await stale).toBe(false);
    expect(session.error).toBe("");
    expect(session.answer).not.toBeNull();

    expect(await session.open({ name: "media", rev: "r2", app: "bad" })).toBe(false);
    expect(session.error).toBe("no app bad");
    expect(session.answer).toBeNull();
    expect(session.checking).toBe(false);
  });

  it("close drops an answer still on its way", async () => {
    const { fake, session } = setup();
    const release = fake.hold((r) => r.op === "check");
    const p = session.open({ name: "media", rev: "r2" });
    session.close();
    expect(session.checking).toBe(false);
    release();
    expect(await p).toBe(false);
    expect(session.target).toBeNull();
    expect(session.answer).toBeNull();
    expect(session.checking).toBe(false);
  });

  it("does nothing without a target", async () => {
    const { fake, session } = setup();
    await session.refresh();
    await session.toggle({ service: "web.service", on: false });
    expect(await session.approve("start")).toBe(false);
    expect(fake.log).toEqual([]);
  });
});

describe("CheckSession: approve mode", () => {
  it("toggle sends the proposal with the toggle and sets the cascade", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media", rev: "r2" });
    await session.toggle({ grant: "storage:DATA", on: false });
    expect(fake.log[1]!.body).toEqual({ rev: "r2", disabled: [], declined: [], toggle: { grant: "storage:DATA", on: false } });
    expect(session.cascade).toBeNull();
    expect(session.answer?.declined).toEqual(["storage:DATA"]);

    await session.toggle({ service: "web.service", on: false });
    expect(fake.log[2]!.body).toEqual({ rev: "r2", disabled: [], declined: ["storage:DATA"], toggle: { service: "web.service", on: false } });
    expect(session.cascade).toEqual({ target: "web", action: "disabled", affected: ["worker"] });
    expect(session.answer?.disabled).toEqual(["web.service", "worker.service"]);
    expect(session.pending).toBeNull();
    expect(fake.ops()).not.toContain("setEnabled");
  });

  it("shows only the grants the commit changes", async () => {
    const { session } = setup();
    await session.open({ name: "media", rev: "r2" });
    await session.toggle({ grant: "route:web", on: false });
    expect(session.grantRows).toEqual([
      { key: "route:web", kind: "route", subject: "web.home.example", fields: [{ name: "port", value: "8080" }], reason: undefined, mayFail: false, requiresRestart: false, change: "added", selectable: true, declined: true },
      { key: "storage:DATA", kind: "storage", subject: "DATA", fields: [{ name: "mount", value: "/data", old: "/old" }], reason: undefined, mayFail: true, requiresRestart: true, change: "changed", selectable: true, declined: false },
      { key: "egress:api", kind: "egress", subject: "api.example", fields: [], reason: undefined, mayFail: false, requiresRestart: false, change: "changed", selectable: false, declined: false },
      { key: "gpu", kind: "gpu", subject: "/dev/dri", fields: [], reason: undefined, mayFail: true, requiresRestart: false, change: "removed", selectable: false, declined: false },
    ]);
  });

  it("names the kinds a declined grant may keep from starting, removed ones aside", async () => {
    const { session } = setup();
    await session.open({ name: "media", rev: "r2" });
    await session.toggle({ grant: "gpu", on: false });
    expect(session.declinedMayFail).toEqual([]);
    await session.toggle({ grant: "storage:DATA", on: false });
    expect(session.declinedMayFail).toEqual(["storage"]);
  });

  it("refresh checks the proposal again", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media", rev: "r2", app: "web" });
    await session.refresh();
    expect(fake.log[1]!.body).toEqual({ rev: "r2", disabled: ["worker.service"], declined: [] });
  });

  it("ready follows variables and the blocker", async () => {
    const { session } = setup();
    expect(session.ready).toBe(false);
    await session.open({ name: "media", rev: "r2" });
    expect(session.ready).toBe(true);
    await session.open({ name: "needs-vars", rev: "r2" });
    expect(session.ready).toBe(false);
    await session.open({ name: "blocked", rev: "r2" });
    expect(session.ready).toBe(false);
  });

  it("approve writes the proposal, starts, and caches the stack", async () => {
    const { fake, client, session } = setup();
    await session.open({ name: "media", rev: "r2", app: "web" });
    await session.toggle({ grant: "route:web", on: false });
    expect(await session.approve("start")).toBe(true);
    expect(fake.log.slice(2)).toEqual([
      { op: "approve", name: "media", body: { rev: "r2", disabled: ["worker.service"], declined: ["route:web"] } },
      { op: "start", name: "media" },
    ]);
    expect(client.getQueryData<Stack>(keys.stack("media"))?.declined_grants).toEqual(["route:web"]);
    expect(session.writing).toBe(false);
    expect(session.error).toBe("");
  });

  it("approve then update updates", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media", rev: "r2" });
    expect(await session.approve("update")).toBe(true);
    expect(fake.ops()).toEqual(["check", "approve", "update"]);
  });

  it("approve without then only approves", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media", rev: "r2" });
    expect(await session.approve()).toBe(true);
    expect(fake.ops()).toEqual(["check", "approve"]);
  });

  it("approve reports a failed approval", async () => {
    const { fake, client, session } = setup();
    await session.open({ name: "media", rev: "r2" });
    fake.failing.set("approve", "rev moved");
    expect(await session.approve("start")).toBe(false);
    expect(session.error).toBe("rev moved");
    expect(session.writing).toBe(false);
    expect(fake.ops()).not.toContain("start");
    expect(client.getQueryData(keys.stack("media"))).toBeUndefined();
  });

  it("approve reports a failed start after the approval landed", async () => {
    const { fake, client, session } = setup();
    await session.open({ name: "media", rev: "r2" });
    fake.failing.set("start", "busy");
    expect(await session.approve("start")).toBe(false);
    expect(session.error).toBe("busy");
    expect(client.getQueryData(keys.stack("media"))).toBeDefined();
  });

  it("approve is refused in change mode", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    expect(await session.approve("start")).toBe(false);
    expect(fake.ops()).toEqual(["check"]);
  });
});

describe("CheckSession: change mode", () => {
  it("shows every grant with no change, all selectable", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    expect(fake.log[0]!.body).toEqual({});
    expect(session.approving).toBe(false);
    expect(session.grantRows.map((g) => [g.key, g.change, g.selectable, g.declined])).toEqual([
      ["route:web", undefined, true, false],
      ["storage:DATA", undefined, true, false],
      ["egress:api", undefined, true, false],
      ["gpu", undefined, true, false],
      ["port:80", undefined, true, false],
    ]);
  });

  it("a grant toggle that switches nothing else writes declined at once", async () => {
    const { fake, client, session } = setup();
    await session.open({ name: "media" });
    await session.toggle({ grant: "storage:DATA", on: false });
    expect(fake.log[1]).toEqual({ op: "check", name: "media", body: { toggle: { grant: "storage:DATA", on: false } } });
    expect(fake.log[2]).toEqual({ op: "setEnabled", name: "media", body: { declined: ["storage:DATA"] } });
    expect(session.answer?.declined).toEqual(["storage:DATA"]);
    expect(session.restartNeeded).toBe(true);
    expect(session.pending).toBeNull();
    expect(session.writing).toBe(false);
    expect(client.getQueryData<Stack>(keys.stack("media"))?.declined_grants).toEqual(["storage:DATA"]);
  });

  it("a service toggle that switches nothing else writes disabled at once", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    await session.toggle({ service: "worker.service", on: false });
    expect(fake.log[2]).toEqual({ op: "setEnabled", name: "media", body: { disabled: ["worker.service"] } });
    expect(session.restartNeeded).toBe(false);
    expect(session.cascade).toBeNull();
    expect(session.services.map((s) => s.on)).toEqual([true, false]);
  });

  it("a toggle that switches more waits; confirm writes", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    const before = session.answer;
    await session.toggle({ service: "web.service", on: false });
    expect(fake.ops()).toEqual(["check", "check"]);
    expect(session.answer).toBe(before);
    expect(session.cascade).toEqual({ target: "web", action: "disabled", affected: ["worker"] });
    expect(session.pending?.toggle).toEqual({ service: "web.service", on: false });
    expect(session.pending?.answer.disabled).toEqual(["web.service", "worker.service"]);
    await session.confirm();
    expect(fake.log[2]).toEqual({ op: "setEnabled", name: "media", body: { disabled: ["web.service", "worker.service"] } });
    expect(session.pending).toBeNull();
    expect(session.answer?.disabled).toEqual(["web.service", "worker.service"]);
  });

  it("confirm:true waits even when nothing else switches; cancel clears", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    await session.toggle({ grant: "route:web", on: false }, { confirm: true });
    expect(session.pending?.toggle).toEqual({ grant: "route:web", on: false });
    session.cancel();
    expect(session.pending).toBeNull();
    expect(session.error).toBe("");
    await session.confirm();
    expect(fake.ops()).toEqual(["check", "check"]);
    expect(session.answer?.declined).toEqual([]);
  });

  it("a failed write keeps the toggle pending and reports", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    await session.toggle({ service: "web.service", on: false });
    fake.failing.set("setEnabled", "denied");
    await session.confirm();
    expect(session.error).toBe("denied");
    expect(session.pending).not.toBeNull();
    expect(session.answer?.disabled).toEqual([]);
    expect(session.writing).toBe(false);
  });

  it("a write still on its way lands without clearing a newer pending toggle", async () => {
    const { fake, client, session } = setup();
    await session.open({ name: "media" });
    const release = fake.hold((r) => r.op === "setEnabled");
    const slow = session.toggle({ grant: "route:web", on: false });
    await flush();
    expect(session.writing).toBe(true);
    await session.toggle({ grant: "gpu", on: false }, { confirm: true });
    release();
    await slow;
    expect(session.answer?.declined).toEqual(["route:web"]);
    expect(session.pending?.toggle.grant).toBe("gpu");
    expect(client.getQueryData(keys.stack("media"))).toBeDefined();
    expect(session.writing).toBe(false);
  });

  it("refresh in change mode checks with no proposal", async () => {
    const { fake, session } = setup();
    await session.open({ name: "media" });
    await session.refresh();
    expect(fake.log[1]!.body).toEqual({});
  });

  it("open starts over", async () => {
    const { session } = setup();
    await session.open({ name: "media" });
    await session.toggle({ grant: "storage:DATA", on: false });
    await session.toggle({ service: "web.service", on: false });
    expect(session.restartNeeded).toBe(true);
    await session.open({ name: "media", rev: "r2" });
    expect(session.pending).toBeNull();
    expect(session.cascade).toBeNull();
    expect(session.restartNeeded).toBe(false);
  });
});
