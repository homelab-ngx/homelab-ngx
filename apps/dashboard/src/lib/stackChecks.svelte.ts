import type { QueryClient } from "@tanstack/svelte-query";
import { SvelteMap } from "svelte/reactivity";
import { api, call, describe, type Stack } from "./api/client.ts";
import { busy, keys, markStale } from "./api/queries.ts";

type Check = { state: "checking" } | { state: "done"; found: boolean } | { state: "failed"; error: string };

/** The update checks of single stacks the user asked for on this page, by stack name. */
export class StackChecks {
  #checks = new SvelteMap<string, Check>();
  #client: QueryClient;

  constructor(client: QueryClient) {
    this.#client = client;
  }

  checking(name: string): boolean {
    return this.#checks.get(name)?.state === "checking";
  }

  /** The last check of the stack found nothing new. */
  upToDate(s: Stack): boolean {
    const check = this.#checks.get(s.name);
    return check?.state === "done" && !check.found && s.generation > 0 && s.update_state === "up_to_date" && !busy(s);
  }

  /** Why the last check of the stack failed, or "". */
  error(name: string): string {
    const check = this.#checks.get(name);
    return check?.state === "failed" ? check.error : "";
  }

  /** Reads the stack's source now; an update it finds shows as any other. */
  async check(name: string): Promise<void> {
    if (this.checking(name)) return;
    this.#checks.set(name, { state: "checking" });
    try {
      const s = await call<Stack>(api.POST("/stacks/{name}/fetch", { params: { path: { name } } }));
      this.#client.setQueryData(keys.stack(name), s);
      this.#client.setQueryData<Stack[]>(keys.stacks, (all) => all?.map((x) => (x.name === name ? s : x)));
      this.#checks.set(name, { state: "done", found: s.update_state !== "up_to_date" });
    } catch (e) {
      this.#checks.set(name, { state: "failed", error: describe(e) });
    }
    await markStale(this.#client, "stacks");
  }
}
