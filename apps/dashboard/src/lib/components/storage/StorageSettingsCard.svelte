<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, type Schema } from "#lib/api/client.ts";
  import HostCard from "#lib/components/host/HostCard.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { CHECK_INTERVALS, ERROR_HOLDS, hoursLabel } from "#lib/storage.ts";

  type StorageSettings = Schema<"StorageSettings">;
  interface Props {
    anchor?: string;
    class?: string;
    title?: string;
    settings: StorageSettings;
    onSaved: (s: StorageSettings) => void;
  }
  let { anchor, class: className = "", title = "Storage Settings", settings, onSaved }: Props = $props();
  const id = $props.id();

  // A draft of the saved settings; the page mounts the card afresh after an Apply.
  let every = $state(untrack(() => settings.check_every_hours));
  let hold = $state(untrack(() => settings.error_hold_hours));
  const dirty = $derived(every !== settings.check_every_hours || hold !== settings.error_hold_hours);
  const withSaved = (list: number[], v: number) => (list.includes(v) ? list : [...list, v].sort((a, b) => a - b));
  const intervals = $derived(withSaved(CHECK_INTERVALS, settings.check_every_hours));
  const holds = $derived(withSaved(ERROR_HOLDS, settings.error_hold_hours));
</script>

<HostCard
  flat
  {anchor}
  class={className}
  {title}
  subtitle="How the host watches its Caches and Pools. Applies at once."
  readOnly={false}
  {dirty}
  apply={async () => onSaved(await call(api.PUT("/storage-settings", { body: { check_every_hours: every, error_hold_hours: hold } })))}
  reset={() => {
    every = settings.check_every_hours;
    hold = settings.error_hold_hours;
  }}
>
  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow
      label="Health Check"
      for="{id}-every"
      description="Fill, missing disks and error counts. A mount change is seen at once."
    >
      {#snippet control()}
        <select id="{id}-every" class="input w-56 max-w-full" bind:value={every}>
          {#each intervals as h (h)}<option value={h}>Every {hoursLabel(h)}</option>{/each}
        </select>
      {/snippet}
    </SettingsRow>
    <SettingsRow
      label="Error Warnings"
      for="{id}-hold"
      description="How long a warning about new disk errors stays open."
    >
      {#snippet control()}
        <select id="{id}-hold" class="input w-56 max-w-full" bind:value={hold}>
          {#each holds as h (h)}<option value={h}>{hoursLabel(h)}</option>{/each}
        </select>
      {/snippet}
    </SettingsRow>
  </div>
</HostCard>
