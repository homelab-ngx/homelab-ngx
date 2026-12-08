<script lang="ts">
  import { slide } from "svelte/transition";
  import { prefersReducedMotion } from "svelte/motion";
  import Pill from "#lib/components/Pill.svelte";
  import { clock } from "#lib/power.ts";
  import type { Bar, Row } from "#lib/steps.ts";

  interface Props {
    rows: Row[];
    /** Force stop the stack a row names; rows with `force` offer it. */
    onforce?: (stack: string) => void;
    /** The stack being force stopped now. */
    forcing?: string;
  }
  let { rows, onforce, forcing }: Props = $props();

  const fill: Record<Exclude<Bar, "run">, string> = {
    empty: "w-0 bg-accent",
    full: "w-full bg-ok",
    warn: "w-full bg-warn",
    bad: "w-full bg-bad",
    unknown: "w-full bg-line",
  };
</script>

<ul class="divide-y divide-line">
  {#each rows as r (r.key)}
    <li class="flex min-h-9 items-center gap-3 py-1.5" title={r.detail} in:slide={{ duration: prefersReducedMotion.current ? 0 : 220 }}>
      <div class={["min-w-0 flex-1", r.indent && "pl-4 text-sm"]}>
        <p class="truncate">{r.name}{#if r.version}<span class="ml-2 text-muted tabular-nums">{r.version}</span>{/if}</p>
        {#if r.wait}
          <p class="truncate text-xs text-muted tabular-nums" title={r.wait.unit}>
            Waiting for {r.wait.description ?? r.wait.unit} · {r.wait.killIn > 0 ? `killed in ${clock(r.wait.killIn)}` : "killing"}
          </p>
        {/if}
      </div>
      {#if r.force && onforce}
        <button type="button" class="btn btn-sm btn-danger shrink-0" disabled={forcing === r.force} onclick={() => onforce(r.force!)}>Force Stop</button>
      {/if}
      <span class="relative h-1 w-16 shrink-0 overflow-hidden rounded-full bg-sunken sm:w-24" aria-hidden="true">
        {#if r.bar === "run"}
          <span class="absolute inset-y-0 w-2/5 rounded-full bg-accent motion-safe:animate-run motion-reduce:left-0 motion-reduce:w-full motion-reduce:opacity-50"></span>
        {:else}
          <span class="block h-full rounded-full transition-[width] duration-500 ease-out motion-reduce:transition-none {fill[r.bar]}"></span>
        {/if}
      </span>
      <span class="w-24 shrink-0"><Pill tone={r.tone}>{r.word}</Pill></span>
    </li>
  {/each}
</ul>
