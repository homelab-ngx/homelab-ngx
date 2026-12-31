<script lang="ts">
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import HostCard from "#lib/components/host/HostCard.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { appliedState, PROFILES, sameDrivers, TUNABLES, tunableRow, wiredDrivers, type PowerProfile, type PowerProfileStatus, type TunableRow } from "#lib/power-profile.ts";

  const PROFILE_NOTE: Record<PowerProfile, string> = {
    "power-saver": "Links & USB sleep",
    balanced: "Safe savings",
    performance: "Full speed",
  };

  function tunableValue(r: TunableRow): string {
    if (r.unsupported) return "–";
    if (r.refused > 0) return `${r.refused}/${r.files} refused${r.detail ? `: ${r.detail}` : ""}`;
    return r.value || r.detail || "as booted";
  }

  interface Props {
    anchor?: string;
    class?: string;
    current: PowerProfileStatus;
    onSaved: (s: PowerProfileStatus) => void;
  }
  let { anchor, class: className = "", current, onSaved }: Props = $props();
  const id = $props.id();
  // A draft of the stored choice; the page remounts the card after an Apply.
  let profile = $state(untrack(() => current.profile));
  let governor = $state(untrack(() => current.governor));
  let wiredSleep = $state(untrack(() => [...current.wired_sleep]));
  const drivers = $derived(wiredDrivers(current.wired));
  const applied = $derived(appliedState(current));
  const refused = $derived(current.tunables.filter((t) => t.refused > 0).length);
  const set = $derived(current.tunables.filter((t) => t.state === "set").length);
</script>

<HostCard
  flat
  {anchor}
  class={className}
  title="Power Profile"
  subtitle="How far the host goes to save power."
  help="Power saver turns on PCIe link sleep on every link and autosuspend on every USB device; some USB sticks drop out under it. A wired network card sleeps only when its driver is ticked under Wired Cards: some drop received packets while asleep, counted as missed. Balanced keeps the safe savings. Performance holds the CPU at full speed."
  readOnly={current.read_only}
  dirty={profile !== current.profile || governor !== current.governor || !sameDrivers(wiredSleep, current.wired_sleep)}
  apply={async () => onSaved(await call(api.PUT("/system/power-profile", { body: { profile, governor, wired_sleep: wiredSleep } })))}
  reset={() => {
    profile = current.profile;
    governor = current.governor;
    wiredSleep = [...current.wired_sleep];
  }}
>
  {#snippet status()}<Pill tone={applied.tone}>{applied.word}</Pill>{/snippet}
  <fieldset class="grid gap-1">
    <legend class="sr-only">Profile</legend>
    <div class="flex flex-wrap gap-2">
      {#each PROFILES as p (p.value)}
        <label class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-1.5 {profile === p.value ? 'border-accent bg-accent-soft' : 'border-line bg-surface'}">
          <input type="radio" class="mt-0.5 accent-accent" name="{id}-profile" value={p.value} bind:group={profile} />
          <span>{p.label} <span class="block text-xs text-muted">{PROFILE_NOTE[p.value]}</span></span>
        </label>
      {/each}
    </div>
  </fieldset>
  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    {#if current.governors.length}
      <SettingsRow label="CPU Governor" for="{id}-gov" description="Leave empty to use the profile's choice.">
        {#snippet control()}
          <select id="{id}-gov" class="input w-56 max-w-full" bind:value={governor}>
            <option value="">The profile's</option>
            {#each current.governors as g (g)}<option value={g}>{g}</option>{/each}
          </select>
        {/snippet}
      </SettingsRow>
    {/if}
    {#if drivers.length}
      <SettingsRow label="Wired Cards" description="Sleeping wired cards may miss incoming packets.">
        {#snippet control()}
          <div class="grid gap-1.5">
            {#each drivers as d (d.driver)}
              <label class="flex cursor-pointer items-baseline gap-2.5">
                <input type="checkbox" class="accent-accent" value={d.driver} bind:group={wiredSleep} />
                <span>{d.driver} <span class="text-xs text-muted">{d.cards}</span></span>
              </label>
            {/each}
          </div>
        {/snippet}
      </SettingsRow>
    {/if}
  </div>
  {#if current.tunables.length}
    <Disclosure label="Tunables" summary={refused ? `${set} set, ${refused} refused` : `${set} set`}>
      <ul class="mt-2 divide-y divide-line">
        {#each current.tunables as t (t.name)}
          {@const row = tunableRow(t)}
          {@const val = tunableValue(row)}
          <li class="grid grid-cols-[minmax(0,10rem)_6rem_minmax(0,1fr)] items-baseline gap-x-3 py-1.5 first:pt-0 last:pb-0 max-sm:grid-cols-[minmax(0,1fr)_auto]">
            <span>{TUNABLES[t.name]}</span>
            <Pill tone={row.tone}>{row.word}</Pill>
            <span class="truncate text-muted max-sm:col-span-2" title={val}>{val}</span>
          </li>
        {/each}
      </ul>
    </Disclosure>
  {/if}
</HostCard>
