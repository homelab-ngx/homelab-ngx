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

  // Empty NTP servers use the image's default, the Arch pool.
  const preset = $derived.by(() => {
    if (splitList(ntp).length === 0) return "Arch Pool";
    return TIME_SERVERS.find((s) => presetActive(s.servers))?.label ?? "custom";
  });

  function choosePreset(label: string) {
    const chosen = TIME_SERVERS.find((s) => s.label === label);
    if (chosen) ntp = joinList(chosen.servers);
  }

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

  const FORMATS: { value: Clock; label: string }[] = [
    { value: "24h", label: "24-Hour" },
    { value: "12h", label: "12-Hour" },
  ];
</script>

<HostCard
  flat
  title="Clock"
  subtitle="How times are shown, and where the host gets the time."
  {readOnly}
  dirty={format !== saved || changed(splitList(ntp), settings.time.ntp ?? [])}
  apply={async () => onSaved(await call(api.PUT("/host-settings/time", { body: { clock: format, ntp: splitList(ntp) } })))}
  reset={() => {
    format = saved;
    ntp = joinList(settings.time.ntp);
  }}
>
  {#snippet banner()}
    <div class="rounded-lg border border-line bg-surface">
      <div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-4">
        <div class="min-w-0">
          <p class="font-medium">Time Sync</p>
          <p class="text-xs text-muted">Sync the host clock with a network time server.</p>
          {#if sync.server || sync.last_sync}
            <dl class="mt-1 flex flex-wrap items-baseline gap-x-4 gap-y-1 text-xs">
              {#if sync.server}
                <div class="flex items-baseline gap-1.5">
                  <dt class="text-muted">Current Server</dt>
                  <dd class="tabular-nums">{sync.server}</dd>
                </div>
              {/if}
              {#if sync.last_sync}
                <div class="flex items-baseline gap-1.5">
                  <dt class="text-muted">Last Sync</dt>
                  <dd class="tabular-nums">{stamp(sync.last_sync)}</dd>
                </div>
              {/if}
            </dl>
          {/if}
          {#if !sync.can_sync}<p class="mt-1 text-xs text-muted">Time sync is unavailable on this host.</p>{/if}
        </div>
        <div class="flex shrink-0 flex-wrap items-center gap-3">
          {#if busy}<Pill tone="running">Syncing</Pill>
          {:else if sync.failed}<Pill tone="bad">Sync failed</Pill>
          {:else}<Pill tone={sync.synced ? "ok" : "warn"}>{sync.synced ? "Synced" : "Not synced"}</Pill>{/if}
          <button
            type="button"
            class="btn"
            disabled={busy || !sync.can_sync}
            title={!sync.can_sync ? "Time sync is unavailable on this host." : busy ? "Sync in progress." : undefined}
            onclick={syncNow}
          >
            {#if busy}<LoaderCircle class="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" aria-hidden="true" />{/if}
            {busy ? "Syncing…" : "Sync Now"}
          </button>
        </div>
      </div>
    </div>
    {#if syncError}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{syncError}</p>
    {/if}
  {/snippet}

  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-4">
      <div class="min-w-0">
        <p id="{id}-format-label" class="font-medium">Time Format</p>
        <p class="text-xs text-muted">How times are shown across the dashboard.</p>
      </div>
      <div class="flex shrink-0 overflow-hidden rounded-md border border-line" role="radiogroup" aria-labelledby="{id}-format-label">
        {#each FORMATS as f (f.value)}
          <label
            class="border-line px-3 py-1.5 font-medium transition-colors not-first:border-l not-first:border-line has-[input:focus-visible]:outline-2 has-[input:focus-visible]:-outline-offset-2 has-[input:focus-visible]:outline-accent {readOnly
              ? 'cursor-not-allowed opacity-50'
              : 'cursor-pointer hover:bg-sunken'} {format === f.value ? 'bg-accent-soft text-accent' : ''}"
          >
            <input
              type="radio"
              class="sr-only"
              name="{id}-format"
              value={f.value}
              disabled={readOnly}
              bind:group={format}
            />
            {f.label}
          </label>
        {/each}
      </div>
    </div>

    <div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-4">
      <div class="min-w-0">
        <label for="{id}-preset" class="block font-medium">Server Preset</label>
        <p class="text-xs text-muted">Choose a public time server to fill the NTP Servers field.</p>
      </div>
      <select
        id="{id}-preset"
        class="input w-full sm:w-56"
        disabled={readOnly}
        value={preset}
        onchange={(e) => choosePreset(e.currentTarget.value)}
      >
        {#each TIME_SERVERS as s (s.label)}
          <option value={s.label}>{s.label}{s.note ? ` (${s.note})` : ""}</option>
        {/each}
        {#if preset === "custom"}<option value="custom">Custom</option>{/if}
      </select>
    </div>

    <div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-4">
      <div class="min-w-0">
        <label for="{id}-ntp" class="block font-medium">NTP Servers</label>
        <p class="text-xs text-muted">Separate servers with commas, or leave empty for the Arch pool.</p>
      </div>
      <input id="{id}-ntp" class="input w-full sm:w-96" autocomplete="off" placeholder="Arch's pool" disabled={readOnly} bind:value={ntp} />
    </div>
  </div>
</HostCard>
