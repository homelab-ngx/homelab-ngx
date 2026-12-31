<script lang="ts">
  import { page } from "$app/state";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe } from "#lib/api/client.ts";
  import { markStale, poll } from "#lib/api/queries.ts";
  import MemoryCard from "#lib/components/memory-profile/MemoryCard.svelte";
  import CompareCard from "#lib/components/power-profile/CompareCard.svelte";
  import IdleCard from "#lib/components/power-profile/IdleCard.svelte";
  import MeterCard from "#lib/components/power-profile/MeterCard.svelte";
  import ProfileCard from "#lib/components/power-profile/ProfileCard.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import { fetchMemoryProfile, memoryProfileKey, type MemoryProfileStatus } from "#lib/memory-profile.ts";
  import { fetchPowerMeter, powerMeterKey, type PowerMeter } from "#lib/power-meter.ts";
  import { fetchPowerProfile, powerProfileKey, type PowerProfileStatus } from "#lib/power-profile.ts";

  const client = useQueryClient();

  // The idle figures cover the last minute; reading them again each minute keeps up.
  const profileStatus = createQuery(() => ({ queryKey: powerProfileKey, queryFn: fetchPowerProfile, refetchInterval: poll.slow }));
  const ps = $derived(profileStatus.data);
  const profileSaved = (next: PowerProfileStatus) => {
    client.setQueryData(powerProfileKey, next);
    // A new profile starts new minutes in the comparison.
    void markStale(client, "powerProfile");
  };

  // Spare memory and zram move slowly; the slow poll keeps the figures current.
  const memoryStatus = createQuery(() => ({ queryKey: memoryProfileKey, queryFn: fetchMemoryProfile, refetchInterval: poll.slow }));
  const ms = $derived(memoryStatus.data);
  const memorySaved = (next: MemoryProfileStatus) => client.setQueryData(memoryProfileKey, next);

  // The plug reports every few seconds; its reading is live enough at 5 s.
  const meter = createQuery(() => ({ queryKey: powerMeterKey, queryFn: fetchPowerMeter, refetchInterval: poll.live }));
  const m = $derived(meter.data);
  const meterSaved = (next: PowerMeter) => client.setQueryData(powerMeterKey, next);
  async function idleOnly(on: boolean) {
    if (!m) return;
    meterSaved(await call<PowerMeter>(api.PUT("/system/power-meter", { body: { url: m.url, entity: m.entity, idle_only: on } })));
  }

  let scrolledFor = "";
  $effect(() => {
    const hash = page.url.hash.slice(1);
    if (!hash || (!ps && !ms && !m) || scrolledFor === hash) return;
    const target = document.getElementById(hash);
    if (target) {
      scrolledFor = hash;
      target.scrollIntoView?.({ block: "start" });
    }
  });
</script>

<SettingsHead title="Performance" />

<div class="mt-6 divide-y divide-line">
  {#if profileStatus.error}
    <SettingsSection anchor="profile" title="Power Profile" description="How far the host goes to save power." class="scroll-mt-16 py-8 first:pt-0">
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(profileStatus.error)}</p>
    </SettingsSection>
  {:else if ps}
    <!-- Keyed by the stored choice: an Apply mounts the card afresh on the new values. -->
    {#key `${ps.profile} ${ps.governor}`}
      <ProfileCard anchor="profile" class="scroll-mt-16 py-8 first:pt-0" current={ps} onSaved={profileSaved} />
    {/key}
  {:else}
    <SettingsSection anchor="profile" title="Power Profile" description="How far the host goes to save power." class="scroll-mt-16 py-8 first:pt-0">
      <p class="text-muted">Loading…</p>
    </SettingsSection>
  {/if}

  {#if memoryStatus.error}
    <SettingsSection anchor="memory" title="Memory Profile" description="How much spare RAM the host lends to caches." class="scroll-mt-16 py-8">
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(memoryStatus.error)}</p>
    </SettingsSection>
  {:else if ms}
    <!-- Keyed by the stored choice: an Apply mounts the card afresh on the new value. -->
    {#key ms.profile}
      <MemoryCard anchor="memory" class="scroll-mt-16 py-8" current={ms} onSaved={memorySaved} />
    {/key}
  {:else}
    <SettingsSection anchor="memory" title="Memory Profile" description="How much spare RAM the host lends to caches." class="scroll-mt-16 py-8">
      <p class="text-muted">Loading…</p>
    </SettingsSection>
  {/if}

  {#if ps}
    <IdleCard class="scroll-mt-16 py-8" current={ps} wall={m?.watts ?? null} />
  {/if}

  {#if meter.error}
    <SettingsSection anchor="meter" title="Power Meter" description="A smart plug in Home Assistant." class="scroll-mt-16 py-8 last:pb-0">
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(meter.error)}</p>
    </SettingsSection>
  {:else if m}
    <CompareCard class="scroll-mt-16 py-8" idleOnly={m.idle_only} metered={m.state !== "off"} onIdleOnly={idleOnly} />
    <MeterCard class="scroll-mt-16 py-8 last:pb-0" current={m} onSaved={meterSaved} />
  {/if}
</div>
