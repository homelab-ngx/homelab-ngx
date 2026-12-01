<script lang="ts">
  import { useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { stackTitle, stackTitles } from "#lib/stacks.ts";
  import Help from "./Help.svelte";
  import Pill, { type Tone } from "./Pill.svelte";

  interface Props {
    stack: Stack;
    /** All installed stacks, for the link picker and peer titles. */
    stacks: Pick<Stack, "name" | "label">[];
  }
  let { stack, stacks }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();

  const titleOf = $derived(stackTitles(stacks));
  const links = $derived(stack.links ?? []);
  const reachableFrom = $derived(stack.network?.reachable_from ?? []);
  const linkedTargets = $derived(new Set(links.map((l) => l.target)));
  const available = $derived(
    stacks
      .filter((s) => s.name !== stack.name && !linkedTargets.has(s.name))
      .sort((a, b) => stackTitle(a).localeCompare(stackTitle(b))),
  );
  const unreadable = $derived(Boolean(stack.variables_error));

  let selected = $state("");
  let pending = $state(false);
  let error = $state("");
  let note = $state("");

  function peerState(p: { running: boolean; frozen?: boolean }): { tone: Tone; word: string } {
    if (!p.running) return { tone: "idle", word: "stopped" };
    if (p.frozen) return { tone: "info", word: "frozen" };
    return { tone: "ok", word: "running" };
  }

  async function save(targets: string[], message: string) {
    pending = true;
    error = "";
    note = "";
    try {
      const updated = await call<Stack>(
        api.PUT("/stacks/{name}/links", {
          params: { path: { name: stack.name } },
          body: { links: targets },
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

  function addLink(e: SubmitEvent) {
    e.preventDefault();
    const target = selected;
    if (!target || unreadable || pending) return;
    selected = "";
    void save([...links.map((l) => l.target), target], `Linked to ${titleOf(target)}.`);
  }

  function removeLink(target: string) {
    if (unreadable || pending) return;
    void save(
      links.filter((l) => l.target !== target).map((l) => l.target),
      `Removed link to ${titleOf(target)}.`,
    );
  }
</script>

<section id="links" class="card mt-4" aria-labelledby="{id}-h">
  <h2 id="{id}-h" class="font-semibold">
    <Help label="Links">
      One-way stack-to-stack access, by installed name, on every port the target's own firewall opens. Changes reload both firewalls live.
    </Help>
  </h2>

  <h3 class="label -mx-4 mt-3 border-y border-line bg-sunken px-4 py-1.5">Links to</h3>
  {#if links.length > 0}
    <ul class="divide-y divide-line">
      {#each links as l (l.target)}
        {@const st = peerState(l)}
        {@const label = titleOf(l.target)}
        <li class="flex flex-wrap items-center gap-x-3 gap-y-1.5 py-2">
          <span class="min-w-0 flex-1">
            <a class="link font-medium" href="/stacks/{l.target}/access">{label}</a>
            {#if label !== l.target}
              <span class="ml-1.5 text-xs text-muted">{l.target}</span>
            {/if}
            {#if l.address || (l.idle && l.idle_reason)}
              <span class="block text-xs text-muted">
                {[l.address, l.idle && l.idle_reason ? `Idle: ${l.idle_reason}` : ""].filter(Boolean).join(" · ")}
              </span>
            {/if}
          </span>
          <Pill tone={st.tone}>{st.word}</Pill>
          <button
            type="button"
            class="btn btn-sm"
            disabled={pending || unreadable}
            aria-label="Remove link to {label}"
            onclick={() => removeLink(l.target)}
          >
            Remove
          </button>
        </li>
      {/each}
    </ul>
  {:else}
    <p class="py-2 text-muted">None</p>
  {/if}

  <form class="flex flex-wrap items-center gap-2 border-t border-line pt-3" onsubmit={addLink}>
    <select
      class="input w-auto min-w-0 flex-1 basis-48"
      aria-label="Stack to link to"
      disabled={pending || unreadable || available.length === 0}
      bind:value={selected}
    >
      <option value="" disabled>{available.length === 0 ? "No other stacks available" : "Choose a stack…"}</option>
      {#each available as s (s.name)}
        <option value={s.name}>{stackTitle(s)}{s.label && s.label !== s.name ? ` (${s.name})` : ""}</option>
      {/each}
    </select>
    <button type="submit" class="btn" disabled={pending || unreadable || !selected}>
      {pending ? "Saving…" : "Add link"}
    </button>
  </form>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if note}
    <p role="status" class="mt-2 text-muted">{note}</p>
  {/if}

  <h3 id="reachable-from" class="label -mx-4 mt-4 border-y border-line bg-sunken px-4 py-1.5">Reachable from</h3>
  {#if reachableFrom.length > 0}
    <ul class="divide-y divide-line">
      {#each reachableFrom as peer (peer.stack)}
        {@const st = peerState(peer)}
        {@const label = titleOf(peer.stack)}
        <li class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2">
          <span class="min-w-0 flex-1">
            <a class="link font-medium" href="/stacks/{peer.stack}/access">{label}</a>
            {#if label !== peer.stack}
              <span class="ml-1.5 text-xs text-muted">{peer.stack}</span>
            {/if}
            {#if peer.address}
              <span class="block text-xs text-muted">{peer.address}</span>
            {/if}
          </span>
          <Pill tone={st.tone}>{st.word}</Pill>
        </li>
      {/each}
    </ul>
  {:else}
    <p class="py-2 text-muted">None</p>
  {/if}
</section>
