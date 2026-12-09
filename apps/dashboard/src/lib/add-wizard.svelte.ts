/**
 * The Add a stack wizard: its steps (Source, Services, Access, Configure),
 * which of them are skipped, Back and Next, and reusing the fetched stack
 * when the operator goes Back to Source and continues. The steps follow the
 * check session's answer; the session holds the choices and writes them.
 */
import type { QueryClient } from "@tanstack/svelte-query";
import type { Stack } from "#lib/api/client.ts";
import { keys, markStale } from "#lib/api/queries.ts";
import type { CheckSession, StackCalls } from "#lib/check-session.svelte.ts";

export type Step = 0 | 1 | 2 | 3;
export const STEPS = ["Source", "Services", "Access", "Configure"] as const;
export type StepStatus = "done" | "current" | "upcoming";

/** What was read last, so Back to Source and Next reuse it. */
interface Read {
  source: string;
  name: string;
}

/** What a stack's variables look like to the wizard; a change checks again. */
function varsSignature(s: Stack): string {
  return (
    JSON.stringify(s.variables.map((v) => [v.name, v.source])) +
    `:${s.variables_ready}:${s.variables_key_mismatch ?? false}:${s.variables_error ?? ""}`
  );
}

export class AddWizard {
  step = $state<Step>(0);
  /** Approved and started: the page follows the operation. */
  installing = $state(false);
  /** Reading a source or approving. */
  working = $state(false);

  #read: Read | null = null;
  /** The stack this wizard added itself, which Cancel removes. */
  #added: string | null = null;
  #varsSig = "";
  #session: CheckSession;
  #calls: StackCalls;
  #client: QueryClient;

  constructor(session: CheckSession, calls: StackCalls, client: QueryClient) {
    this.#session = session;
    this.#calls = calls;
    this.#client = client;
  }

  /** The stack being added, once read. */
  name = $derived(this.#sessionName());
  hasServicesStep = $derived(this.#servicesStep());
  hasAccessStep = $derived(this.#accessStep());

  #sessionName(): string | null {
    return this.#session.target?.name ?? null;
  }

  #servicesStep(): boolean {
    return (this.#session.answer?.services.length ?? 0) > 1;
  }

  #accessStep(): boolean {
    return this.#session.grantRows.length > 0;
  }

  /** The first step after Source for the session's answer. */
  #firstStep(): Step {
    if (this.hasServicesStep) return 1;
    if (this.hasAccessStep) return 2;
    return 3;
  }

  status(i: number): StepStatus {
    const skipped = (i === 1 && !this.hasServicesStep) || (i === 2 && !this.hasAccessStep);
    if (this.installing) return skipped ? "upcoming" : "done";
    if (i === this.step) return "current";
    if (i < this.step) return skipped ? "upcoming" : "done";
    return "upcoming";
  }

  back(): void {
    this.#session.error = "";
    if (this.step === 3) this.step = this.hasAccessStep ? 2 : this.hasServicesStep ? 1 : 0;
    else if (this.step === 2) this.step = this.hasServicesStep ? 1 : 0;
    else if (this.step === 1) this.step = 0;
  }

  next(): void {
    this.#session.error = "";
    if (this.step === 1) this.step = this.hasAccessStep ? 2 : 3;
    else if (this.step === 2) this.step = 3;
  }

  /**
   * Reads source under name (empty: the stack's own) and checks it with the
   * picked app. Going Back to Source and continuing with the same source and
   * name reuses the fetched stack; another app checks it again. Errors from
   * adding the stack are thrown for the page; a failed check is the session's.
   */
  async read(source: string, name: string, app: string | null): Promise<void> {
    const t = this.#session.target;
    const sameRead = this.#read?.source === source && this.#read.name === name;
    this.working = true;
    try {
      if (sameRead && t?.rev && this.#session.answer) {
        if ((t.app ?? null) === app) {
          this.step = this.#firstStep();
          return;
        }
        if (await this.#session.open({ name: t.name, rev: t.rev, app })) this.step = this.#firstStep();
        return;
      }
      const s = await this.#calls.add(source, name || undefined);
      this.#client.setQueryData(keys.stack(s.name), s);
      void markStale(this.#client, "stacks");
      this.#read = { source, name };
      this.#added = s.name;
      this.#varsSig = varsSignature(s);
      if (await this.#session.open({ name: s.name, rev: s.fetched.rev, app })) this.step = this.#firstStep();
    } finally {
      this.working = false;
    }
  }

  /**
   * Called with the stack whenever it loads: opens a stack the wizard did not
   * read itself (continued from a draft or the marketplace), and checks again
   * when its variables change on the Configure step.
   */
  seen(s: Stack): void {
    if (this.installing || this.#session.writing) return;
    const t = this.#session.target;
    const sig = varsSignature(s);
    if (t?.name !== s.name) {
      this.#varsSig = sig;
      this.#read = null;
      void this.#session.open({ name: s.name, rev: s.fetched.rev }).then((ok) => {
        if (ok && this.step === 0 && !this.installing) this.step = this.#firstStep();
      });
      return;
    }
    if (sig === this.#varsSig || !this.#session.answer) return;
    this.#varsSig = sig;
    void this.#session.refresh();
  }

  /**
   * The name the operator chose when source was read for app, so picking the
   * same app again continues with that stack; empty when none was chosen.
   */
  nameReadFor(source: string, app: string | null): string {
    const t = this.#session.target;
    if (!this.#read || this.#read.source !== source || !t || (t.app ?? null) !== app) return "";
    return this.#read.name;
  }

  /**
   * Leaves the wizard. A stack this wizard added, and did not install, is
   * removed; one it continued (a resume, a draft, the marketplace) stays.
   * A failed removal is thrown for the page.
   */
  async cancel(): Promise<void> {
    const name = this.#added;
    if (!name || name !== this.name || this.installing) return;
    this.working = true;
    try {
      await this.#calls.remove(name);
      this.#added = null;
      this.#client.removeQueries({ queryKey: keys.stack(name) });
      void markStale(this.#client, "stacks");
    } finally {
      this.working = false;
    }
  }

  /** Approves the proposal and starts the stack. */
  async install(): Promise<void> {
    this.working = true;
    try {
      if (await this.#session.approve("start")) this.installing = true;
    } finally {
      this.working = false;
    }
  }
}
