<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, type Schema } from "#lib/api/client.ts";
  import HostCard from "#lib/components/host/HostCard.svelte";
  import { CHECK_INTERVALS, ERROR_HOLDS, hoursLabel } from "#lib/storage.ts";

  type StorageSettings = Schema<"StorageSettings">;
  interface Props {
    title?: string;
    settings: StorageSettings;
    onSaved: (s: StorageSettings) => void;
  }
  let { title = "Storage Settings", settings, onSaved }: Props = $props();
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
  <div class="grid gap-4">
    <div class="grid gap-1">
      <label for="{id}-every" class="text-muted">Health Check</label>
      <select id="{id}-every" class="input w-full sm:w-56" bind:value={every}>
        {#each intervals as h (h)}<option value={h}>Every {hoursLabel(h)}</option>{/each}
      </select>
      <p class="text-xs text-muted">Fill, missing disks and error counts. A mount change is seen at once.</p>
    </div>
    <div class="grid gap-1">
      <label for="{id}-hold" class="text-muted">Error Warnings</label>
      <select id="{id}-hold" class="input w-full sm:w-56" bind:value={hold}>
        {#each holds as h (h)}<option value={h}>{hoursLabel(h)}</option>{/each}
      </select>
      <p class="text-xs text-muted">How long a warning about new disk errors stays open.</p>
    </div>
  </div>
</HostCard>
