<script lang="ts">
  import { ExternalLink } from "@lucide/svelte";
  import { Tooltip as BitsTooltip } from "bits-ui";
  import type { Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Tooltip from "#lib/components/Tooltip.svelte";
  import { MANUAL_MOVE_DOCS_URL, appDataCandidates, suggestedAppDataPool } from "#lib/storage.ts";

  interface Props {
    appData: Schema<"AppDataStatus">;
    pools: Schema<"Pool">[];
    onSetup: () => void;
  }
  let { appData, pools, onSetup }: Props = $props();

  const isSet = $derived(Boolean(appData.path));
  const candidates = $derived(appDataCandidates(pools));
  const suggested = $derived(suggestedAppDataPool(pools, appData.suggested_pool_uuid));
  const statePill = $derived.by(() => {
    if (!isSet) return { tone: "warn" as const, label: "No snapshot support" };
    if (!appData.mounted) return { tone: "bad" as const, label: "Not mounted" };
    if (appData.read_only) return { tone: "bad" as const, label: "Read-only" };
    return null;
  });
</script>

<BitsTooltip.Provider delayDuration={250}>
<section class="overflow-hidden rounded-lg border border-line bg-surface" aria-label="App Data">
  <div class="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sunken px-3 py-2">
    <h2 class="font-semibold">
      <Help label="App Data">
        Where new stacks keep their state, one subvolume per stack. Backups snapshot each subvolume before reading it. Existing stacks stay where they are until moved by hand.
      </Help>
    </h2>
    {#if isSet}
      <span class="text-muted">{appData.path}</span>
    {/if}
    {#if statePill}
      <Pill tone={statePill.tone}>{statePill.label}</Pill>
    {:else}
      <Tooltip class="inline-flex items-center rounded-sm p-1 -m-1 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
        <span class="inline-flex items-center" role="img" aria-label="Snapshotted before backups">
          <StatusMark tone="ok" />
        </span>
        {#snippet content()}
          Snapshotted before backups
        {/snippet}
      </Tooltip>
    {/if}
    {#if isSet}
      <button type="button" class="btn btn-sm ml-auto" onclick={onSetup}>Change</button>
    {:else if suggested}
      <button type="button" class="btn btn-primary btn-sm ml-auto" onclick={onSetup}>Set Up</button>
    {/if}
  </div>

  <div class="grid gap-2 px-3 py-3">
    {#if isSet}
      <dl class="flex flex-wrap gap-x-6 gap-y-1 tabular-nums">
        <div class="flex gap-2">
          <dt class="text-muted">Array</dt>
          <dd>{appData.pool_label || appData.pool_uuid}</dd>
        </div>
        <div class="flex gap-2">
          <dt class="text-muted">Stacks</dt>
          <dd>{appData.stacks_on_app_data}</dd>
        </div>
      </dl>
      {#if !appData.mounted}
        <p class="text-bad">Array is not mounted. Stacks in this directory are waiting.</p>
      {:else if appData.read_only}
        <p class="text-bad">Array is read-only. Stacks in this directory are stopped.</p>
      {/if}
      {#if appData.stacks_on_system > 0}
        <p class="text-muted">
          {appData.stacks_on_system} {appData.stacks_on_system === 1 ? "stack is" : "stacks are"} on /var.
          <a class="link inline-flex items-center gap-1" href={MANUAL_MOVE_DOCS_URL} target="_blank" rel="noreferrer">
            Move by hand <ExternalLink class="size-3" aria-hidden="true" />
          </a>
        </p>
      {/if}
    {:else}
      <p>App data is on the system disk. Backups cannot snapshot it.</p>
      {#if appData.stacks_on_system > 0}
        <p class="text-muted">
          {appData.stacks_on_system} {appData.stacks_on_system === 1 ? "stack is" : "stacks are"} on /var.
          <a class="link inline-flex items-center gap-1" href={MANUAL_MOVE_DOCS_URL} target="_blank" rel="noreferrer">
            Move by hand <ExternalLink class="size-3" aria-hidden="true" />
          </a>
        </p>
      {/if}
      {#if candidates.length === 0}
        <p class="text-muted">Create or mount a Cache or Pool first.</p>
      {/if}
    {/if}
  </div>
</section>
</BitsTooltip.Provider>
