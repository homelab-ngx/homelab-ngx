<script lang="ts">
  import { Plus } from "@lucide/svelte";
  import { useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { stackTitle, stackTitles } from "#lib/stacks.ts";
  import { idleReasonText } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";
  import Modal from "./Modal.svelte";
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

  let adding = $state(false);
  let selected = $state("");
  let twoWay = $state(false);
  let pending = $state(false);
  let error = $state("");
  let modalError = $state("");
  let note = $state("");

  function openAdd() {
    selected = "";
    twoWay = false;
    modalError = "";
    adding = true;
  }

  function directionLabel(dir: Schema<"StackLink">["direction"]): string {
    if (dir === "two_way") return "Two-way ↔";
    if (dir === "inbound") return "Inbound ←";
    return "Outbound →";
  }

  async function allow(target: string, isTwoWay: boolean, message: string, fromModal = false) {
    pending = true;
    note = "";
    if (fromModal) modalError = "";
    else error = "";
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
      if (fromModal) {
        selected = "";
        twoWay = false;
        adding = false;
      }
    } catch (e) {
      if (fromModal) modalError = describe(e);
      else error = describe(e);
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
    void allow(
      target,
      isTwoWay,
      isTwoWay ? `Allowed two-way access with ${titleOf(target)}.` : `Allowed access to ${titleOf(target)}.`,
      true,
    );
  }
</script>

<section id="links" class="border-t border-line pt-6 scroll-mt-16" aria-labelledby="{id}-h">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 id="{id}-h" class="text-base md:text-lg font-semibold tracking-tight">
        <Help label="Stack Links">
          Stack-to-stack access, one-way or two-way, by installed name, on every port the target's firewall opens. Changes reload both firewalls now.
        </Help>
      </h2>
      <p class="mt-0.5 text-muted">Direct firewall access to or from other stacks.</p>
    </div>
    <button
      type="button"
      class="btn btn-sm shrink-0"
      disabled={pending || available.length === 0}
      title={available.length === 0 ? "No other stacks available." : undefined}
      onclick={openAdd}
    >
      <Plus class="size-3.5 shrink-0" aria-hidden="true" />
      <span>Add Link</span>
    </button>
  </div>

  {#if links.length > 0}
    <div class="mt-3 overflow-hidden rounded-lg border border-line bg-surface">
      <div class="overflow-x-auto">
        <table class="w-full border-collapse text-left max-sm:block">
          <thead class="max-sm:hidden">
            <tr class="border-b border-line bg-sunken">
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
              <tr class="border-b border-line last:border-0 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:items-center max-sm:gap-x-3 max-sm:gap-y-1 max-sm:border-0 max-sm:px-3 max-sm:py-2.5">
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
                    <Pill tone={l.idle ? "idle" : "ok"}>{l.idle ? "Idle" : "Active"}</Pill>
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
      </div>
    </div>
  {:else}
    <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No links to other stacks.</p>
  {/if}

  {#if error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if note}
    <p role="status" class="mt-3 text-muted">{note}</p>
  {/if}
</section>

<Modal
  open={adding}
  onOpenChange={(o) => {
    if (!o && pending) return;
    adding = o;
    if (!o) modalError = "";
  }}
  title="Add Stack Link"
>
  <form id="{id}-form" class="grid gap-4" onsubmit={onSubmit}>
    <div class="grid gap-1">
      <label for="{id}-target" class="text-muted">Other Stack</label>
      <select
        id="{id}-target"
        class="input"
        disabled={pending || available.length === 0}
        bind:value={selected}
      >
        <option value="" disabled>{available.length === 0 ? "No other stacks available" : "Choose a stack…"}</option>
        {#each available as s (s.name)}
          <option value={s.name} title={s.name}>{stackTitle(s)}</option>
        {/each}
      </select>
    </div>

    <fieldset class="grid gap-2">
      <legend class="mb-1 text-muted">Direction</legend>
      <div class="flex" role="group" aria-label="Direction">
        {#each [{ two: false, word: "One-Way →" }, { two: true, word: "Two-Way ↔" }] as opt, i (opt.word)}
          <button
            type="button"
            class="btn flex-1 justify-center aria-pressed:z-10 aria-pressed:border-accent aria-pressed:bg-accent-soft aria-pressed:text-accent {i ? '-ml-px rounded-l-none' : 'rounded-r-none'}"
            aria-pressed={twoWay === opt.two}
            disabled={pending}
            onclick={() => (twoWay = opt.two)}
          >
            {opt.word}
          </button>
        {/each}
      </div>
    </fieldset>

    {#if modalError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{modalError}</p>
    {/if}
  </form>

  {#snippet actions()}
    <button
      type="submit"
      form="{id}-form"
      class="btn btn-primary"
      disabled={pending || !selected}
      title={!selected ? "Choose a stack first." : undefined}
    >
      {pending ? "Saving…" : "Allow"}
    </button>
  {/snippet}
</Modal>
