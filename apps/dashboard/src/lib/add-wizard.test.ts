import { QueryClient } from "@tanstack/svelte-query";
import { describe, expect, it } from "vitest";
import type { Schema, Stack } from "#lib/api/client.ts";
import { keys } from "#lib/api/queries.ts";
import { AddWizard } from "#lib/add-wizard.svelte.ts";
import { CheckSession, type StackCalls, type StackEnabledCheck, type StackEnabledCheckIn } from "#lib/check-session.svelte.ts";

type Grant = Schema<"StackGrantVerdict">;
interface Req {
  op: string;
  name: string;
  body?: unknown;
}

/** Each stack's services and grant changes, by name. */
const shapes: Record<string, { services: string[]; grants: Grant[] }> = {
  // Two services and a grant that needs approval: every step.
  media: {
    services: ["web.service", "worker.service"],
    grants: [{ key: "route:web", kind: "route", subject: "web.home.example", fields: [], on: true, change: "added", needs_approval: true }],
  },
  // One service, no grant changes: Configure straight after Source.
  solo: { services: ["app.service"], grants: [{ key: "port:80", kind: "port", subject: "80", fields: [], on: true }] },
  // One service with a grant change: Access next.
  guarded: { services: ["app.service"], grants: [{ key: "gpu", kind: "gpu", subject: "/dev/dri", fields: [], on: true, change: "added", needs_approval: true }] },
  // Two services and no grants: Services, then Configure.
  duo: { services: ["a.service", "b.service"], grants: [] },
};

function stackFixture(name: string, over: Partial<Stack> = {}): Stack {
  return {
    name,
    label: name,
    address: "",
    source: `github:example/${name}`,
    source_parts: { name, owner: "example", local: false },
    source_dirty: false,
    created_at: "",
    fetched: { at: "", rev: `rev-${name}`, url: "", manifest: { name, version: "1.0", health: { units: [] } } },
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
    update_state: "needs_approval",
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

/** Answers from the request: the stack's name is the source's last part unless one is given. */
class FakeCalls implements StackCalls {
  log: Req[] = [];
  /** An op that fails. */
  failing = "";
  #gates: { match: (r: Req) => boolean; open: Promise<void> }[] = [];

  hold(match: (r: Req) => boolean): () => void {
    let release!: () => void;
    const open = new Promise<void>((res) => (release = res));
    this.#gates.push({ match, open });
    return release;
  }

  async #enter(r: Req): Promise<void> {
    this.log.push(r);
    const i = this.#gates.findIndex((g) => g.match(r));
    if (i >= 0) await this.#gates.splice(i, 1)[0]!.open;
    if (r.op === this.failing) throw new Error(`${r.op} failed`);
  }

  async add(source: string, name?: string): Promise<Stack> {
    await this.#enter({ op: "add", name: name ?? "", body: { source } });
    if (source.endsWith("/missing")) throw new Error("no such repository");
    return stackFixture(name ?? source.split("/").pop()!);
  }

  async check(name: string, body: StackEnabledCheckIn): Promise<StackEnabledCheck> {
    await this.#enter({ op: "check", name, body });
    const shape = shapes[name]!;
    const disabled = body.disabled ?? (body.app ? shape.services.filter((u) => u !== `${body.app}.service`) : []);
    const declined = body.declined ?? [];
    return {
      services: shape.services.map((unit) => ({ unit, on: !disabled.includes(unit), locked: false })),
      grants: shape.grants.map((g) => ({ ...g, on: !declined.includes(g.key) })),
      disabled,
      declined,
      switched: [],
      missing_variables: [],
      variables_ready: true,
      restart_needed: false,
    };
  }

  async approve(name: string, body: Schema<"StackApprove">): Promise<Stack> {
    await this.#enter({ op: "approve", name, body });
    return stackFixture(name);
  }

  async start(name: string): Promise<unknown> {
    await this.#enter({ op: "start", name });
    return {};
  }

  async update(name: string): Promise<unknown> {
    await this.#enter({ op: "update", name });
    return {};
  }

  async setEnabled(name: string): Promise<Stack> {
    await this.#enter({ op: "setEnabled", name });
    return stackFixture(name);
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
  const wizard = new AddWizard(session, fake, client);
  return { fake, client, session, wizard };
}

const flush = () => new Promise((r) => setTimeout(r, 0));
const statuses = (w: AddWizard) => [0, 1, 2, 3].map((i) => w.status(i));

describe("AddWizard: steps", () => {
  it("goes to Services first when there is more than one service", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/media", "", null);
    expect(wizard.step).toBe(1);
    expect(wizard.hasServicesStep).toBe(true);
    expect(wizard.hasAccessStep).toBe(true);
  });

  it("skips Services with one service", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/guarded", "", null);
    expect(wizard.step).toBe(2);
  });

  it("skips Services and Access with one service and no grant changes", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/solo", "", null);
    expect(wizard.hasAccessStep).toBe(false);
    expect(wizard.step).toBe(3);
  });

  it("back and next walk every step when none is skipped", async () => {
    const { wizard, session } = setup();
    await wizard.read("github:example/media", "", null);
    session.error = "stale";
    wizard.next();
    expect(wizard.step).toBe(2);
    expect(session.error).toBe("");
    wizard.next();
    expect(wizard.step).toBe(3);
    wizard.next();
    expect(wizard.step).toBe(3);
    wizard.back();
    expect(wizard.step).toBe(2);
    wizard.back();
    expect(wizard.step).toBe(1);
    wizard.back();
    expect(wizard.step).toBe(0);
    wizard.back();
    expect(wizard.step).toBe(0);
    wizard.next();
    expect(wizard.step).toBe(0);
  });

  it("back and next skip Access when no grant changes", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/duo", "", null);
    expect(wizard.step).toBe(1);
    wizard.next();
    expect(wizard.step).toBe(3);
    wizard.back();
    expect(wizard.step).toBe(1);
  });

  it("back skips Services and Access to Source", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/guarded", "", null);
    wizard.next();
    expect(wizard.step).toBe(3);
    wizard.back();
    expect(wizard.step).toBe(2);
    wizard.back();
    expect(wizard.step).toBe(0);

    const solo = setup().wizard;
    await solo.read("github:example/solo", "", null);
    solo.back();
    expect(solo.step).toBe(0);
  });

  it("status marks done, current, upcoming and skipped steps", async () => {
    const { wizard } = setup();
    expect(statuses(wizard)).toEqual(["current", "upcoming", "upcoming", "upcoming"]);
    await wizard.read("github:example/guarded", "", null);
    expect(statuses(wizard)).toEqual(["done", "upcoming", "current", "upcoming"]);
    wizard.next();
    expect(statuses(wizard)).toEqual(["done", "upcoming", "done", "current"]);
  });

  it("status marks every step done while installing, skipped ones upcoming", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/guarded", "", null);
    wizard.next();
    await wizard.install();
    expect(wizard.installing).toBe(true);
    expect(statuses(wizard)).toEqual(["done", "upcoming", "done", "done"]);
  });
});

describe("AddWizard: reading a source", () => {
  it("adds the stack, caches it, then checks the fetched commit with the app", async () => {
    const { fake, client, session, wizard } = setup();
    const p = wizard.read("github:example/media", "", "web");
    expect(wizard.working).toBe(true);
    await p;
    expect(wizard.working).toBe(false);
    expect(fake.log).toEqual([
      { op: "add", name: "", body: { source: "github:example/media" } },
      { op: "check", name: "media", body: { rev: "rev-media", app: "web" } },
    ]);
    expect(client.getQueryData<Stack>(keys.stack("media"))?.name).toBe("media");
    expect(session.target).toEqual({ name: "media", rev: "rev-media", app: "web" });
    expect(wizard.name).toBe("media");
  });

  it("passes a given name to add", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/whatever", "duo", null);
    expect(fake.log[0]).toEqual({ op: "add", name: "duo", body: { source: "github:example/whatever" } });
    expect(wizard.name).toBe("duo");
  });

  it("reuses the fetched stack on Back to Source with the same source, name and app", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/media", "", "web");
    wizard.back();
    expect(wizard.step).toBe(0);
    await wizard.read("github:example/media", "", "web");
    expect(fake.ops()).toEqual(["add", "check"]);
    expect(wizard.step).toBe(1);
  });

  it("checks again with another app, without adding again", async () => {
    const { fake, session, wizard } = setup();
    await wizard.read("github:example/media", "", "web");
    wizard.back();
    await wizard.read("github:example/media", "", "worker");
    expect(fake.ops()).toEqual(["add", "check", "check"]);
    expect(fake.log[2]).toEqual({ op: "check", name: "media", body: { rev: "rev-media", app: "worker" } });
    expect(session.answer?.disabled).toEqual(["web.service"]);
    expect(wizard.step).toBe(1);

    wizard.back();
    await wizard.read("github:example/media", "", null);
    expect(fake.log[3]).toEqual({ op: "check", name: "media", body: { rev: "rev-media" } });
  });

  it("adds again when the source or name changes", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/media", "", null);
    await wizard.read("github:example/solo", "", null);
    await wizard.read("github:example/solo", "duo", null);
    expect(fake.ops()).toEqual(["add", "check", "add", "check", "add", "check"]);
    expect(wizard.name).toBe("duo");
  });

  it("throws an add error for the page and stays on Source", async () => {
    const { wizard, session } = setup();
    await expect(wizard.read("github:example/missing", "", null)).rejects.toThrow("no such repository");
    expect(wizard.step).toBe(0);
    expect(wizard.working).toBe(false);
    expect(session.target).toBeNull();
  });
});

describe("AddWizard: cancel", () => {
  it("removes the stack it added and drops it from the cache", async () => {
    const { fake, client, wizard } = setup();
    await wizard.read("github:example/media", "", null);
    await wizard.cancel();
    expect(fake.log.at(-1)).toEqual({ op: "remove", name: "media" });
    expect(client.getQueryData(keys.stack("media"))).toBeUndefined();
    expect(wizard.working).toBe(false);
  });

  it("leaves a stack it continued and did not add", async () => {
    const { fake, wizard } = setup();
    wizard.seen(stackFixture("media"));
    await flush();
    await wizard.cancel();
    expect(fake.ops()).not.toContain("remove");
  });

  it("leaves a stack it installed", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/solo", "", null);
    await wizard.install();
    await wizard.cancel();
    expect(fake.ops()).not.toContain("remove");
  });

  it("throws a failed removal for the page", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/solo", "", null);
    fake.failing = "remove";
    await expect(wizard.cancel()).rejects.toThrow("remove failed");
    expect(wizard.working).toBe(false);
  });
});

describe("AddWizard: a stack it did not read", () => {
  it("seen opens the stack and moves past Source", async () => {
    const { fake, session, wizard } = setup();
    wizard.seen(stackFixture("media"));
    await flush();
    expect(fake.log).toEqual([{ op: "check", name: "media", body: { rev: "rev-media" } }]);
    expect(session.target?.name).toBe("media");
    expect(wizard.step).toBe(1);
  });

  it("seen again with the same variables does nothing", async () => {
    const { fake, wizard } = setup();
    wizard.seen(stackFixture("solo"));
    await flush();
    wizard.seen(stackFixture("solo"));
    await flush();
    expect(fake.ops()).toEqual(["check"]);
    expect(wizard.step).toBe(3);
  });

  it("seen checks again when the variables change", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/solo", "", null);
    const v: Schema<"StackVariable"> = { name: "TOKEN", kind: "secret", description: "", declared: true, in_env: true, required: true, secret: true, set: true, source: "stored" };
    wizard.seen(stackFixture("solo", { variables: [v] }));
    await flush();
    expect(fake.ops()).toEqual(["add", "check", "check"]);
    expect(fake.log[2]!.body).toEqual({ rev: "rev-solo", disabled: [], declined: [] });
    wizard.seen(stackFixture("solo", { variables: [v] }));
    wizard.seen(stackFixture("solo", { variables: [v], variables_ready: false }));
    await flush();
    expect(fake.ops()).toEqual(["add", "check", "check", "check"]);
  });

  it("seen keeps the step when the operator has moved on", async () => {
    const { fake, wizard } = setup();
    const release = fake.hold((r) => r.op === "check");
    wizard.seen(stackFixture("media"));
    wizard.step = 3;
    release();
    await flush();
    expect(wizard.step).toBe(3);
  });

  it("seen does nothing while installing", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/solo", "", null);
    await wizard.install();
    wizard.seen(stackFixture("media"));
    await flush();
    expect(fake.ops()).toEqual(["add", "check", "approve", "start"]);
  });

  it("nameReadFor gives the name chosen for the same source and app, else empty", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/media", "media2", "web");
    expect(wizard.nameReadFor("github:example/media", "web")).toBe("media2");
    expect(wizard.nameReadFor("github:example/media", "worker")).toBe("");
    expect(wizard.nameReadFor("github:example/other", "web")).toBe("");
  });

  it("nameReadFor is empty when the stack's own name was used", async () => {
    const { wizard } = setup();
    await wizard.read("github:example/media", "", "web");
    expect(wizard.nameReadFor("github:example/media", "web")).toBe("");
  });
});

describe("AddWizard: install", () => {
  it("approves the proposal with start and sets installing", async () => {
    const { fake, wizard } = setup();
    await wizard.read("github:example/media", "", "web");
    const p = wizard.install();
    expect(wizard.working).toBe(true);
    await p;
    expect(fake.log.slice(2)).toEqual([
      { op: "approve", name: "media", body: { rev: "rev-media", disabled: ["worker.service"], declined: [] } },
      { op: "start", name: "media" },
    ]);
    expect(wizard.installing).toBe(true);
    expect(wizard.working).toBe(false);
  });

  it("stays put when the approval fails", async () => {
    const { fake, session, wizard } = setup();
    await wizard.read("github:example/solo", "", null);
    fake.failing = "approve";
    await wizard.install();
    expect(wizard.installing).toBe(false);
    expect(wizard.working).toBe(false);
    expect(session.error).toBe("approve failed");
    expect(fake.ops()).toEqual(["add", "check", "approve"]);
  });
});
