<script lang="ts">
  import Pill from "#lib/components/Pill.svelte";
  import { bytes, duration } from "#lib/format.ts";
  import {
    RESTORE_ITEM_STATE,
    RESTORE_PHASE_LABEL,
    RESTORE_STATE,
    type RestoreOperation,
  } from "#lib/backups.ts";

  interface Props {
    operation: RestoreOperation;
    cancelling?: boolean;
    onCancel: (id: number) => void;
    onDismiss?: () => void;
  }
  let { operation, cancelling = false, onCancel, onDismiss }: Props = $props();

  const overall = $derived(RESTORE_STATE[operation.result]);
  const running = $derived(operation.result === "running");
</script>

<section class="card mt-4" aria-label="Backup restore">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-2.5">
      <h2 class="font-semibold">Restore from {operation.destination_name}</h2>
      <Pill tone={overall.tone}>{overall.label}</Pill>
      <span class="text-xs text-muted tabular-nums">
        {duration(operation.started_at, operation.finished_at)}
      </span>
    </div>
    <div class="flex items-center gap-2">
      {#if running}
        <button
          type="button"
          class="btn btn-sm"
          disabled={cancelling}
          onclick={() => onCancel(operation.id)}
        >
          Stop Restore…
        </button>
      {:else if onDismiss}
        <button type="button" class="btn btn-sm" onclick={onDismiss}>Dismiss</button>
      {/if}
    </div>
  </div>

  {#if operation.error && operation.result !== "cancelled"}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-xs text-bad">{operation.error}</p>
  {/if}

  <div class="mt-3 overflow-x-auto rounded-lg border border-line">
    <table class="w-full border-collapse text-left">
      <thead>
        <tr class="border-b border-line bg-sunken">
          <th scope="col" class="label px-3 py-2">Stack</th>
          <th scope="col" class="label px-3 py-2">State</th>
          <th scope="col" class="label px-3 py-2">Stage</th>
          <th scope="col" class="label px-3 py-2 max-sm:hidden">Snapshot</th>
        </tr>
      </thead>
      <tbody>
        {#each operation.stacks as st (st.stack)}
          {@const state = RESTORE_ITEM_STATE[st.result]}
          {@const prog = st.progress}
          {@const pct = prog && prog.bytes_total > 0 ? Math.min(100, Math.round((prog.bytes_done / prog.bytes_total) * 100)) : null}
          <tr class="border-b border-line align-top last:border-0">
            <td class="px-3 py-2 font-medium">
              {#if st.result === "success"}
                <a class="link" href="/stacks/{st.stack}">{st.stack}</a>
              {:else}
                {st.stack}
              {/if}
            </td>
            <td class="px-3 py-2 whitespace-nowrap">
              <Pill tone={state.tone}>{state.label}</Pill>
            </td>
            <td class="px-3 py-2">
              <div>{RESTORE_PHASE_LABEL[st.phase]}</div>
              {#if st.result === "running" && prog}
                <div class="mt-1.5 max-w-xs" role="status">
                  <div
                    class="h-1.5 w-full overflow-hidden rounded-full bg-sunken"
                    role="progressbar"
                    aria-valuenow={pct ?? undefined}
                    aria-valuemin={0}
                    aria-valuemax={100}
                  >
                    {#if pct !== null}
                      <div class="h-full rounded-full bg-accent transition-[width]" style="width: {pct}%"></div>
                    {:else}
                      <div class="h-full w-1/4 animate-pulse rounded-full bg-accent"></div>
                    {/if}
                  </div>
                  <div class="mt-1 text-xs text-muted tabular-nums">
                    {prog.folder}
                    {#if prog.bytes_total > 0}
                      · {bytes(prog.bytes_done)} of {bytes(prog.bytes_total)}
                    {:else if prog.bytes_done > 0}
                      · {bytes(prog.bytes_done)}
                    {/if}
                  </div>
                </div>
              {/if}
              {#if st.error && st.result === "failure"}
                <div class="mt-1 text-xs break-words text-bad">{st.error}</div>
              {/if}
            </td>
            <td class="px-3 py-2 text-xs text-muted whitespace-nowrap max-sm:hidden" title={st.snapshot_id}>
              {st.snapshot_id ? st.snapshot_id.slice(0, 8) : "–"}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>
