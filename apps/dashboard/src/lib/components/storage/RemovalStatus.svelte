<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import { bytes } from "#lib/format.ts";
  import { removal, running } from "#lib/storage.ts";

  interface Props {
    operation: NonNullable<Schema<"Pool">["operation"]>;
    busy: boolean;
    track?: "bg-sunken" | "bg-surface";
    onEnd: () => void;
  }
  let { operation, busy, track = "bg-sunken", onEnd }: Props = $props();

  const r = $derived(removal(operation));
  const active = $derived(running(operation));
  const phaseWord = { moving: "Moving files", removing: "Removing", erasing: "Erasing", done: "Removed", failed: "Failed" } as const;
</script>

<div role="status">
  <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
    <dl class="flex flex-wrap gap-x-4 gap-y-0.5 tabular-nums">
      <div class="flex gap-1.5">
        <dt class="text-muted">Removing Disk</dt>
        <dd>{r.disk}</dd>
      </div>
      <div class="flex gap-1.5">
        <dt class="text-muted">State</dt>
        <dd class={operation.phase === "failed" ? "text-bad" : ""}>{phaseWord[r.phase]}</dd>
      </div>
      {#if r.phase === "moving"}
        <div class="flex gap-1.5">
          <dt class="text-muted">Moved</dt>
          <dd class="whitespace-nowrap">{bytes(r.moved)} of {bytes(r.total)} · {r.percent}%</dd>
        </div>
      {/if}
    </dl>
    {#if active}
      <div
        class="h-1.5 min-w-40 flex-1 overflow-hidden rounded-full {track}"
        role="progressbar"
        aria-valuemin="0"
        aria-valuemax="100"
        aria-valuenow={r.percent}
        aria-label="Data moved off the disk"
      >
        <div class="h-full rounded-full bg-accent transition-[width] duration-700" style:width="{r.percent}%"></div>
      </div>
    {:else}
      <span class="flex-1"></span>
    {/if}
    <button type="button" class="btn btn-sm" disabled={busy || (active && operation.phase !== "moving")} onclick={onEnd}>
      {active ? "Stop Removal" : "Dismiss"}
    </button>
  </div>
  {#if !active && operation.error}<p class="mt-1 text-sm text-muted [overflow-wrap:anywhere]">{operation.error}</p>{/if}
</div>
