<script lang="ts">
  import { LoaderCircle } from "@lucide/svelte";
  import { untrack } from "svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import type { Clock } from "#lib/clock.svelte.ts";
  import Pill from "#lib/components/Pill.svelte";
  import SegmentedControl from "#lib/components/settings/SegmentedControl.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { stamp } from "#lib/format.ts";
  import { changed, joinList, splitList, type HostSettings } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";

  interface Props {
    anchor?: string;
    class?: string;
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { anchor, class: className = "", settings, readOnly, onSaved }: Props = $props();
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
  {anchor}
  class={className}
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
    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <SettingsRow label="Time Sync" description="Sync the host clock with a network time server.">
        {#snippet detail()}
          {#if sync.server || sync.last_sync}
            <dl class="flex flex-wrap items-baseline gap-x-4 gap-y-1 text-xs">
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
        {/snippet}
        {#snippet control()}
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
        {/snippet}
      </SettingsRow>
    </div>
    {#if syncError}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{syncError}</p>
    {/if}
  {/snippet}

  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow label="Time Format" description="How times are shown across the dashboard.">
      {#snippet control()}
        <SegmentedControl
          label="Time Format"
          options={FORMATS}
          value={format}
          disabled={readOnly}
          onChange={(v) => (format = v as Clock)}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow label="Server Preset" for="{id}-preset" description="Choose a public time server to fill the NTP Servers field.">
      {#snippet control()}
        <select
          id="{id}-preset"
          class="input w-56 max-w-full"
          disabled={readOnly}
          value={preset}
          onchange={(e) => choosePreset(e.currentTarget.value)}
        >
          {#each TIME_SERVERS as s (s.label)}
            <option value={s.label}>{s.label}{s.note ? ` (${s.note})` : ""}</option>
          {/each}
          {#if preset === "custom"}<option value="custom">Custom</option>{/if}
        </select>
      {/snippet}
    </SettingsRow>

    <SettingsRow label="NTP Servers" for="{id}-ntp" description="Separate servers with commas, or leave empty for the Arch pool.">
      {#snippet control()}
        <input id="{id}-ntp" class="input w-72 max-w-full" autocomplete="off" placeholder="Arch's pool" disabled={readOnly} bind:value={ntp} />
      {/snippet}
    </SettingsRow>
  </div>
</HostCard>
