<script lang="ts">
  import { LoaderCircle } from "@lucide/svelte";
  import { untrack } from "svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import type { Clock } from "#lib/clock.svelte.ts";
  import Pill from "#lib/components/Pill.svelte";
  import { stamp } from "#lib/format.ts";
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
  let syncPending = $state(false);
  let syncError = $state("");
  const busy = $derived(syncPending || Boolean(sync.syncing));
  const presetActive = (servers: readonly string[]) => splitList(ntp).join(" ") === servers.join(" ");

  const TIME_SERVERS: { label: string; servers: string[]; note?: string }[] = [
    { label: "Arch Pool", servers: ["0.arch.pool.ntp.org", "1.arch.pool.ntp.org", "2.arch.pool.ntp.org", "3.arch.pool.ntp.org"], note: "Default" },
    { label: "NTP Pool", servers: ["0.pool.ntp.org", "1.pool.ntp.org", "2.pool.ntp.org", "3.pool.ntp.org"] },
    { label: "Sweden", servers: ["se.pool.ntp.org"] },
    { label: "Europe", servers: ["europe.pool.ntp.org"] },
    { label: "Cloudflare", servers: ["time.cloudflare.com"] },
    { label: "Google", servers: ["time.google.com"] },
    { label: "Ubuntu", servers: ["ntp.ubuntu.com"] },
  ];

  async function syncNow() {
    if (busy || !sync.can_sync) return;
    syncPending = true;
    syncError = "";
    try {
      onSaved(await call<HostSettings>(api.POST("/host-settings/time/sync")));
    } catch (err) {
      syncError = describe(err);
    } finally {
      syncPending = false;
    }
  }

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
  {#snippet status()}
    {#if busy}<Pill tone="running">Syncing</Pill>
    {:else if sync.failed}<Pill tone="bad">Sync failed</Pill>
    {:else}<Pill tone={sync.synced ? "ok" : "warn"}>{sync.synced ? "Synced" : "Not synced"}</Pill>{/if}
  {/snippet}
  {#snippet headerActions()}
    <button
      type="button"
      class="btn btn-sm"
      disabled={busy || !sync.can_sync}
      title={!sync.can_sync ? "Time sync is unavailable on this host." : busy ? "Sync in progress." : undefined}
      onclick={syncNow}
    >
      {#if busy}<LoaderCircle class="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" aria-hidden="true" />{/if}
      {busy ? "Syncing…" : "Sync Now"}
    </button>
  {/snippet}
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
      {#if sync.last_sync}<p class="text-xs text-muted">Last sync: {stamp(sync.last_sync)}</p>{/if}
    </div>
    <fieldset class="grid gap-1.5">
      <legend class="text-muted">Well-Known Servers</legend>
      <div class="flex flex-wrap gap-2">
        {#each TIME_SERVERS as s (s.label)}
          <button
            type="button"
            class="btn btn-sm aria-pressed:border-accent aria-pressed:bg-accent-soft aria-pressed:text-accent"
            aria-pressed={presetActive(s.servers)}
            title={s.servers.join(", ")}
            onclick={() => (ntp = joinList(s.servers))}
          >
            {s.label}{" "}{#if s.note}<span class="text-muted">{s.note}</span>{/if}
          </button>
        {/each}
      </div>
    </fieldset>
    {#if !sync.can_sync}<p class="text-xs text-muted">Time sync is unavailable on this host.</p>{/if}
    {#if syncError}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{syncError}</p>{/if}
  </div>
</HostCard>
