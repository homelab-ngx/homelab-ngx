<script lang="ts">
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import type { Clock } from "#lib/clock.svelte.ts";
  import Pill from "#lib/components/Pill.svelte";
  import { changed, joinList, splitList, type HostSettings } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";

  interface Props {
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();
  const saved = $derived<Clock>(settings.time.clock);
  let format = $state<Clock>(untrack(() => saved));
  let ntp = $state(untrack(() => joinList(settings.time.ntp)));
  const sync = $derived(settings.time_sync);

  // Each choice shows a quarter to four in its own form.
  const sample = (hourCycle: "h12" | "h23") => new Date(2000, 0, 1, 15, 45).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit", hourCycle });
  const FORMATS: { value: Clock; label: string; example: string }[] = [
    { value: "24h", label: "24-Hour", example: sample("h23") },
    { value: "12h", label: "12-Hour", example: sample("h12") },
  ];
</script>

<HostCard
  flat
  title="Clock"
  subtitle="How times read, and where the host gets the time."
  {readOnly}
  dirty={format !== saved || changed(splitList(ntp), settings.time.ntp ?? [])}
  apply={async () => onSaved(await call(api.PUT("/host-settings/time", { body: { clock: format, ntp: splitList(ntp) } })))}
  reset={() => {
    format = saved;
    ntp = joinList(settings.time.ntp);
  }}
>
  {#snippet status()}<Pill tone={sync.synced ? "ok" : "warn"}>{sync.synced ? "Synced" : "Not synced"}</Pill>{/snippet}
  <div class="grid gap-4">
    <fieldset class="grid gap-1.5">
      <legend class="text-muted">Format</legend>
      <div class="grid max-w-xs grid-cols-2 gap-2">
        {#each FORMATS as f (f.value)}
          <label
            class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-2 transition-colors {format === f.value
              ? 'border-accent bg-accent-soft'
              : 'border-line bg-surface hover:bg-sunken'}"
          >
            <input type="radio" class="mt-0.5 accent-accent" name="{id}-format" value={f.value} bind:group={format} />
            <span class="min-w-0">
              <span class="block font-medium">{f.label}</span>
              <span class="block text-xs tabular-nums text-muted">{f.example}</span>
            </span>
          </label>
        {/each}
      </div>
    </fieldset>
    <div class="grid max-w-md gap-1">
      <div class="flex items-baseline gap-1.5">
        <label for="{id}-ntp" class="text-muted">NTP Servers</label>
        <span class="text-xs text-muted">(optional)</span>
      </div>
      <input id="{id}-ntp" class="input" autocomplete="off" placeholder="Arch's pool" bind:value={ntp} />
      {#if sync.server}<p class="text-xs text-muted">Current server: {sync.server}</p>{/if}
    </div>
  </div>
</HostCard>
