<script lang="ts">
  import { useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { stackTitle, stackTitles } from "#lib/stacks.ts";
  import { idleReasonText } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";
  import Pill from "./Pill.svelte";

  interface Props {
    stack: Stack;
    /** All installed stacks, for the picker and peer titles. */
    stacks: Pick<Stack, "name" | "label">[];
  }
  let { stack, stacks }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();

  const titleOf = $derived(stackTitles(stacks));
  const links = $derived(stack.links ?? []);
  const linkedTargets = $derived(new Set(links.map((l) => l.target)));
  const available = $derived(
    stacks
      .filter((s) => s.name !== stack.name && !linkedTargets.has(s.name))
      .sort((a, b) => stackTitle(a).localeCompare(stackTitle(b))),
  );

  let selected = $state("");
  let twoWay = $state(false);
  let pending = $state(false);
  let error = $state("");
  let note = $state("");

  function directionLabel(dir: Schema<"StackLink">["direction"]): string {
    if (dir === "two_way") return "Two-way ↔";
    if (dir === "inbound") return "Inbound ←";
    return "Outbound →";
  }

  async function allow(target: string, isTwoWay: boolean, message: string) {
    pending = true;
    error = "";
    note = "";
    try {
      const updated = await call<Stack>(
        api.POST("/stacks/{name}/links", {
          params: { path: { name: stack.name } },
          body: { target, two_way: isTwoWay },
        }),
      );
      client.setQueryData(keys.stack(stack.name), updated);
      note = message;
      void markStale(client, "stacks");
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  async function removeLink(target: string) {
    if (pending) return;
    pending = true;
    error = "";
    note = "";
    try {
      const updated = await call<Stack>(
        api.DELETE("/stacks/{name}/links/{target}", {
          params: { path: { name: stack.name, target } },
        }),
      );
      client.setQueryData(keys.stack(stack.name), updated);
      note = `Removed the link to ${titleOf(target)}.`;
      void markStale(client, "stacks");
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  function onSubmit(e: SubmitEvent) {
    e.preventDefault();
    const target = selected;
    if (!target || pending) return;
    const isTwoWay = twoWay;
    selected = "";
    void allow(target, isTwoWay, isTwoWay ? `Allowed two-way access with ${titleOf(target)}.` : `Allowed access to ${titleOf(target)}.`);
  }
</script>

<section id="links" class="card" aria-labelledby="{id}-h">
  <h2 id="{id}-h" class="font-semibold">
    <Help label="Other Stacks">
      Stack-to-stack access, one-way or two-way, by installed name, on every port the target's firewall opens. Changes reload both firewalls now.
    </Help>
  </h2>

  {#if links.length > 0}
    <table class="mt-2 w-full border-collapse text-left max-sm:block">
      <thead class="max-sm:hidden">
        <tr class="border-y border-line bg-sunken">
          <th scope="col" class="label px-3 py-2">Stack</th>
          <th scope="col" class="label px-3 py-2">Direction</th>
          <th scope="col" class="label px-3 py-2">Address</th>
          <th scope="col" class="label px-3 py-2">State</th>
          <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody class="max-sm:block max-sm:divide-y max-sm:divide-line">
        {#each links as l (l.target)}
          {@const label = titleOf(l.target)}
          <tr class="border-b border-line last:border-0 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:items-center max-sm:gap-x-3 max-sm:gap-y-1 max-sm:border-0 max-sm:py-2">
            <td class="min-w-0 px-3 py-2 align-middle max-sm:p-0">
              <a class="link font-medium" href="/stacks/{l.target}/access">{label}</a>
              {#if label !== l.target}<span class="ml-1.5 text-xs text-muted">{l.target}</span>{/if}
            </td>
            <td class="px-3 py-2 align-middle whitespace-nowrap max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0">
              <span class="label sm:hidden">Direction</span>
              <span>{directionLabel(l.direction)}</span>
            </td>
            <td class="px-3 py-2 align-middle max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0">
              <span class="label sm:hidden">Address</span>
              <span class={l.address ? "" : "text-muted"}>{l.address || "–"}</span>
            </td>
            <td class="px-3 py-2 align-middle max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-center max-sm:gap-x-3 max-sm:p-0">
              <span class="label sm:hidden">State</span>
              <span class="inline-flex flex-wrap items-baseline gap-x-1.5">
                <Pill tone={l.idle ? "idle" : "ok"}>{l.idle ? "idle" : "allowed"}</Pill>
                {#if l.idle && idleReasonText(l.idle_reason_code)}<span class="text-xs text-muted">{idleReasonText(l.idle_reason_code)}</span>{/if}
              </span>
            </td>
            <td class="px-3 py-2 text-right align-middle whitespace-nowrap max-sm:col-start-2 max-sm:row-start-1 max-sm:p-0">
              {#if l.direction !== "two_way"}
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={pending}
                  aria-label="Make {label} two-way"
                  onclick={() => void allow(l.target, true, `Allowed two-way access with ${label}.`)}
                >
                  Make Two-Way
                </button>
              {/if}
              <button type="button" class="btn btn-sm" disabled={pending} aria-label="Remove {label}" onclick={() => void removeLink(l.target)}>
                Remove Link
              </button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {:else}
    <p class="py-2 text-muted">No links to other stacks.</p>
  {/if}

  <form class="flex flex-wrap items-center gap-2 border-t border-line pt-3" onsubmit={onSubmit}>
    <select
      class="input w-auto min-w-0 flex-1 basis-44"
      aria-label="Other stack"
      disabled={pending || available.length === 0}
      bind:value={selected}
    >
      <option value="" disabled>{available.length === 0 ? "No other stacks available" : "Choose a stack…"}</option>
      {#each available as s (s.name)}
        <option value={s.name} title={s.name}>{stackTitle(s)}</option>
      {/each}
    </select>
    <span class="flex" role="group" aria-label="Direction">
      {#each [{ two: false, word: "One-Way →" }, { two: true, word: "Two-Way ↔" }] as opt, i (opt.word)}
        <button
          type="button"
          class="btn aria-pressed:z-10 aria-pressed:border-accent aria-pressed:bg-accent-soft aria-pressed:text-accent {i ? '-ml-px rounded-l-none' : 'rounded-r-none'}"
          aria-pressed={twoWay === opt.two}
          disabled={pending}
          onclick={() => (twoWay = opt.two)}
        >
          {opt.word}
        </button>
      {/each}
    </span>
    <button type="submit" class="btn" disabled={pending || !selected}>
      {pending ? "Saving…" : "Allow"}
    </button>
  </form>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if note}
    <p role="status" class="mt-2 text-muted">{note}</p>
  {/if}
</section>
