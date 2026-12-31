<script lang="ts">
  import { ExternalLink } from "@lucide/svelte";
  import { Tooltip as BitsTooltip } from "bits-ui";
  import type { Schema } from "#lib/api/client.ts";
  import Pill from "#lib/components/Pill.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Tooltip from "#lib/components/Tooltip.svelte";
  import { MANUAL_MOVE_DOCS_URL, appDataCandidates, suggestedAppDataPool } from "#lib/storage.ts";

  interface Props {
    class?: string;
    appData: Schema<"AppDataStatus">;
    pools: Schema<"Pool">[];
    onSetup: () => void;
  }
  let { class: className = "", appData, pools, onSetup }: Props = $props();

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
  <SettingsSection
    anchor="app-data"
    title="App Data"
    help="Where new stacks keep their state, one subvolume per stack. Backups snapshot each subvolume before reading it. Existing stacks stay where they are until moved by hand."
    class={className}
  >
    {#snippet status()}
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
    {/snippet}
    {#snippet actions()}
      {#if isSet}
        <button type="button" class="btn" onclick={onSetup}>Change</button>
      {:else if suggested}
        <button type="button" class="btn btn-primary" onclick={onSetup}>Set Up</button>
      {/if}
    {/snippet}

    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <SettingsRow label="Location" description={isSet ? appData.path : "On the system disk"} />
      {#if isSet}
        <SettingsRow label="Array">
          {#snippet control()}
            <span>{appData.pool_label || appData.pool_uuid}</span>
          {/snippet}
        </SettingsRow>
        <SettingsRow label="Stacks">
          {#snippet control()}
            <span class="tabular-nums">{appData.stacks_on_app_data}</span>
          {/snippet}
        </SettingsRow>
      {/if}
    </div>

    {#if isSet && !appData.mounted}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">Array is not mounted. Stacks in this directory are waiting.</p>
    {:else if isSet && appData.read_only}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">Array is read-only. Stacks in this directory are stopped.</p>
    {/if}

    {#if !isSet}
      <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3">App data is on the system disk. Backups cannot snapshot it.</p>
    {/if}

    {#if appData.stacks_on_system > 0}
      <p class="mt-3 text-xs text-muted">
        {appData.stacks_on_system} {appData.stacks_on_system === 1 ? "stack is" : "stacks are"} on /var.
        <a class="link inline-flex items-center gap-1" href={MANUAL_MOVE_DOCS_URL} target="_blank" rel="noreferrer">
          Move by hand <ExternalLink class="size-3" aria-hidden="true" />
        </a>
      </p>
    {/if}

    {#if !isSet && candidates.length === 0}
      <p class="mt-3 text-muted">Create or mount a Cache or Pool first.</p>
    {/if}
  </SettingsSection>
</BitsTooltip.Provider>
