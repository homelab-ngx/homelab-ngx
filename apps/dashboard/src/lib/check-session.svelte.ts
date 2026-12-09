/**
 * The check session: one proposed choice of a stack's services and grants,
 * wherever the operator makes one (Add a stack, the review of an update, the
 * stack page's Services and Access). It holds the daemon's latest answer
 * behind one latest-wins guard, the toggles with what switches along, the
 * grant rows, the errors and the write. Pages render it; the daemon's check
 * owns every rule.
 *
 * Two modes, set by the target:
 * - approve a revision (target.rev set): toggles stay a proposal until
 *   approve() writes them with the approval (and starts or updates);
 * - change what runs (no rev): a toggle applies at once, after a
 *   confirmation when more than the one thing switches (or when asked to).
 */
import { getContext, setContext } from "svelte";
import type { QueryClient } from "@tanstack/svelte-query";
import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
import { keys, markStale } from "#lib/api/queries.ts";
import type { GrantRow } from "#lib/components/GrantsTable.svelte";
import { mayFailKinds, serviceToggleCascade, type ServiceCascade } from "#lib/stack-wizard.ts";

export type StackEnabledCheck = Schema<"StackEnabledCheck">;
export type StackEnabledCheckIn = Schema<"StackEnabledCheckIn">;
export type StackEnabledToggle = Schema<"StackEnabledToggle">;

/** The daemon calls the session and the Add wizard make. Tests pass typed fakes. */
export interface StackCalls {
  /** Reads a source and adds the stack (POST /stacks). */
  add(source: string, name?: string): Promise<Stack>;
  check(name: string, body: StackEnabledCheckIn): Promise<StackEnabledCheck>;
  approve(name: string, body: Schema<"StackApprove">): Promise<Stack>;
  start(name: string): Promise<unknown>;
  update(name: string): Promise<unknown>;
  setEnabled(name: string, body: Schema<"StackEnabledSet">): Promise<Stack>;
  /** Forgets a stopped stack (DELETE /stacks/{name}). */
  remove(name: string): Promise<unknown>;
}

const path = (name: string) => ({ params: { path: { name } } });

/** The real adapter: the api client. */
export const apiCalls: StackCalls = {
  add: (source, name) => call<Stack>(api.POST("/stacks", { body: { source, name: name || undefined } })),
  check: (name, body) => call<StackEnabledCheck>(api.POST("/stacks/{name}/enabled/check", { ...path(name), body })),
  approve: (name, body) => call<Stack>(api.POST("/stacks/{name}/approve", { ...path(name), body })),
  start: (name) => call(api.POST("/stacks/{name}/start", path(name))),
  update: (name) => call(api.POST("/stacks/{name}/update", path(name))),
  setEnabled: (name, body) => call<Stack>(api.PUT("/stacks/{name}/enabled", { ...path(name), body })),
  remove: (name) => call(api.DELETE("/stacks/{name}", path(name))),
};

const CALLS = Symbol("stack-calls");

/** Sets the calls for this component and its children (tests set fakes). */
export function setStackCalls(calls: StackCalls): void {
  setContext(CALLS, calls);
}

/** The calls set by a parent, else the api client. */
export function stackCalls(): StackCalls {
  return getContext<StackCalls | undefined>(CALLS) ?? apiCalls;
}

/** What the session checks: a stack, and the fetched commit when approving one. */
export interface CheckTarget {
  name: string;
  /** The fetched commit to approve; absent changes what runs now. */
  rev?: string;
  /** The app picked in the marketplace; the first answer preselects around it. */
  app?: string | null;
}

/** A toggle in change mode that waits for the operator to confirm. */
export interface PendingToggle {
  toggle: StackEnabledToggle;
  /** The daemon's answer with the toggle applied: what the write would set. */
  answer: StackEnabledCheck;
}

export class CheckSession {
  target = $state<CheckTarget | null>(null);
  /** The daemon's latest answer for the target. */
  answer = $state<StackEnabledCheck | null>(null);
  checking = $state(false);
  writing = $state(false);
  error = $state("");
  /** The services the last service toggle switched along with it. */
  cascade = $state<ServiceCascade | null>(null);
  /** Change mode: a toggle waiting for confirm() or cancel(). */
  pending = $state<PendingToggle | null>(null);
  /** Change mode: the last applied change takes effect at the next restart. */
  restartNeeded = $state(false);

  /** The latest check; an older answer is dropped. */
  #seq = 0;
  /** The latest write, guarded apart so a check never strands writing. */
  #writes = 0;
  #calls: StackCalls;
  #client: QueryClient;

  constructor(calls: StackCalls, client: QueryClient) {
    this.#calls = calls;
    this.#client = client;
  }

  /** True when approving a fetched commit; false when changing what runs. */
  approving = $derived(Boolean(this.target?.rev));
  services = $derived(this.answer?.services ?? []);
  /** Services the fetched commit adds against what is approved. */
  addedServices = $derived(this.services.filter((s) => s.added));
  /** The grant rows to show: in approve mode what the commit changes, else every grant. */
  grantRows = $derived.by<GrantRow[]>(() => {
    const approving = this.approving;
    return (this.answer?.grants ?? [])
      .filter((g) => !approving || g.change)
      .map((g) => ({
        key: g.key,
        kind: g.kind,
        subject: g.subject,
        fields: g.fields ?? [],
        reason: g.reason,
        mayFail: Boolean(g.may_fail),
        requiresRestart: Boolean(g.needs_restart),
        change: approving ? g.change : undefined,
        selectable: approving ? g.change !== "removed" && Boolean(g.needs_approval) : true,
        declined: !g.on,
      }));
  });
  /** Kinds of declined grants among the rows whose absence may keep the stack from starting. */
  declinedMayFail = $derived(
    mayFailKinds(
      this.grantRows.filter((r) => r.declined && r.change !== "removed").map((r) => ({ kind: r.kind, may_fail: r.mayFail })),
    ),
  );
  /** Approve mode: the answer allows approving (variables set, nothing blocks). */
  ready = $derived(Boolean(this.answer && this.answer.variables_ready && !this.answer.blocker));
  busy = $derived(this.checking || this.writing);

  /** Starts over on target and checks it. Resolves true when its answer is the latest. */
  open(target: CheckTarget): Promise<boolean> {
    this.target = target;
    this.answer = null;
    this.cascade = null;
    this.pending = null;
    this.restartNeeded = false;
    const body: StackEnabledCheckIn = {};
    if (target.rev) body.rev = target.rev;
    if (target.app) body.app = target.app;
    return this.#check(body).then((res) => res !== null);
  }

  /** Forgets the target; an answer still on its way is dropped. */
  close(): void {
    this.#seq++;
    this.#writes++;
    this.target = null;
    this.answer = null;
    this.checking = false;
    this.writing = false;
    this.error = "";
    this.cascade = null;
    this.pending = null;
    this.restartNeeded = false;
  }

  /** Checks the current proposal again, e.g. after its variables changed. */
  async refresh(): Promise<void> {
    if (!this.target) return;
    const body: StackEnabledCheckIn = this.target.rev ? { ...this.#proposal() } : {};
    await this.#check(body);
  }

  /**
   * Switches one service or grant. Approve mode: the answer becomes the new
   * proposal. Change mode: applies at once, or waits in pending when more
   * than the one thing switches or confirm is set.
   */
  async toggle(toggle: StackEnabledToggle, opts: { confirm?: boolean } = {}): Promise<void> {
    if (!this.target) return;
    this.pending = null;
    const approving = this.approving;
    const body: StackEnabledCheckIn = approving ? { ...this.#proposal(), toggle } : { toggle };
    const res = await this.#check(body, !approving);
    if (!res) return;
    const name = this.target.name;
    this.cascade = toggle.service
      ? serviceToggleCascade(res.services, res.toggle_target ?? toggle.service, toggle.on, res.switched, name)
      : null;
    if (approving) return;
    if (opts.confirm || (toggle.service && res.switched.length > 0)) {
      this.pending = { toggle, answer: res };
      return;
    }
    await this.#apply(toggle, res);
  }

  /** Change mode: applies the pending toggle. */
  async confirm(): Promise<void> {
    const p = this.pending;
    if (!p) return;
    await this.#apply(p.toggle, p.answer);
  }

  cancel(): void {
    this.pending = null;
    this.error = "";
  }

  /**
   * Approve mode: approves the fetched commit with the proposal, then starts
   * the stack or updates it. Resolves true once written.
   */
  async approve(then?: "start" | "update"): Promise<boolean> {
    const t = this.target;
    const a = this.answer;
    if (!t?.rev || !a) return false;
    const seq = ++this.#writes;
    this.writing = true;
    this.error = "";
    try {
      const s = await this.#calls.approve(t.name, { rev: t.rev, disabled: a.disabled, declined: a.declined });
      if (seq === this.#writes) this.#client.setQueryData(keys.stack(t.name), s);
      if (then === "start") await this.#calls.start(t.name);
      else if (then === "update") await this.#calls.update(t.name);
      return seq === this.#writes;
    } catch (err) {
      if (seq === this.#writes) this.error = describe(err);
      return false;
    } finally {
      if (seq === this.#writes) this.writing = false;
      void markStale(this.#client);
    }
  }

  #proposal(): StackEnabledCheckIn {
    const a = this.answer;
    const body: StackEnabledCheckIn = { rev: this.target?.rev };
    if (a) {
      body.disabled = a.disabled;
      body.declined = a.declined;
    } else if (this.target?.app) {
      body.app = this.target.app;
    }
    return body;
  }

  /** The one guard: only the latest call's answer or error lands. keep leaves answer for a toggle that waits. */
  async #check(body: StackEnabledCheckIn, keep = false): Promise<StackEnabledCheck | null> {
    const t = this.target;
    if (!t) return null;
    const seq = ++this.#seq;
    this.checking = true;
    this.error = "";
    try {
      const res = await this.#calls.check(t.name, body);
      if (seq !== this.#seq) return null;
      if (!keep) this.answer = res;
      return res;
    } catch (err) {
      if (seq === this.#seq) this.error = describe(err);
      return null;
    } finally {
      if (seq === this.#seq) this.checking = false;
    }
  }

  async #apply(toggle: StackEnabledToggle, res: StackEnabledCheck): Promise<void> {
    const t = this.target;
    if (!t) return;
    const seq = ++this.#writes;
    this.writing = true;
    this.error = "";
    try {
      const body = toggle.service ? { disabled: res.disabled } : { declined: res.declined };
      const s = await this.#calls.setEnabled(t.name, body);
      if (seq !== this.#writes) return;
      this.#client.setQueryData(keys.stack(t.name), s);
      this.answer = res;
      if (this.pending?.answer === res) this.pending = null;
      this.restartNeeded = res.restart_needed;
    } catch (err) {
      if (seq === this.#writes) this.error = describe(err);
    } finally {
      if (seq === this.#writes) this.writing = false;
      void markStale(this.#client, "stacks");
    }
  }
}
