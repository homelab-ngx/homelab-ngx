<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, type Schema } from "#lib/api/client.ts";
  import HostCard from "#lib/components/host/HostCard.svelte";
  import { TIME_LIMITS, timeLimitLabel } from "#lib/backups.ts";

  type BackupSettings = Schema<"BackupSettings">;
  interface Props {
    settings: BackupSettings;
    onSaved: (s: BackupSettings) => void;
  }
  let { settings, onSaved }: Props = $props();
  const id = $props.id();

  // A draft of the saved settings; the page mounts the card afresh after an Apply.
  let priority = $state(untrack(() => settings.priority));
  let warn = $state(untrack(() => settings.warn_uncovered));
  let hours = $state(untrack(() => settings.time_limit_hours));
  const dirty = $derived(priority !== settings.priority || warn !== settings.warn_uncovered || hours !== settings.time_limit_hours);
  const limits = $derived(TIME_LIMITS.includes(settings.time_limit_hours) ? TIME_LIMITS : [...TIME_LIMITS, settings.time_limit_hours]);

  const PRIORITIES: { value: BackupSettings["priority"]; label: string; hint: string }[] = [
    { value: "low", label: "Low", hint: "Stacks first" },
    { value: "normal", label: "Normal", hint: "Shared evenly" },
  ];
</script>

<HostCard
  subtitle="Shared by every backup. Priority and time limit apply from the next run."
  readOnly={false}
  {dirty}
  apply={async () =>
    onSaved(await call(api.PUT("/backup-settings", { body: { priority, warn_uncovered: warn, time_limit_hours: hours } })))}
  reset={() => {
    priority = settings.priority;
    warn = settings.warn_uncovered;
    hours = settings.time_limit_hours;
  }}
>
  <div class="grid gap-4">
    <fieldset class="grid gap-1">
      <legend class="mb-1 text-muted">Priority</legend>
      <div class="flex flex-wrap gap-2">
        {#each PRIORITIES as p (p.value)}
          <label class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-1.5 {priority === p.value ? 'border-accent bg-accent-soft' : 'border-line'}">
            <input type="radio" class="mt-0.5 accent-accent" name="{id}-priority" value={p.value} bind:group={priority} />
            <span>{p.label} <span class="block text-xs text-muted">{p.hint}</span></span>
          </label>
        {/each}
      </div>
      <p class="text-xs text-muted">How hard a run competes with the stacks for CPU and disk.</p>
    </fieldset>
    <div class="grid gap-1">
      <label for="{id}-limit" class="text-muted">Time Limit</label>
      <select id="{id}-limit" class="input w-full sm:w-56" bind:value={hours}>
        {#each limits as h (h)}<option value={h}>{timeLimitLabel(h)}</option>{/each}
      </select>
      <p class="text-xs text-muted">A run still going after this is stopped.</p>
    </div>
    <label class="flex cursor-pointer items-start gap-2">
      <input type="checkbox" class="mt-1 accent-accent" bind:checked={warn} />
      <span>
        Warn about directories not backed up
        <span class="block text-xs text-muted">Recommended stack directories that no backup includes.</span>
      </span>
    </label>
  </div>
</HostCard>
