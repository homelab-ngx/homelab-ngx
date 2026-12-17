<script lang="ts">
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import HostCard from "#lib/components/host/HostCard.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { bytes } from "#lib/format.ts";
  import {
    cacheProtection,
    MEMORY_PROFILES,
    MEMORY_TUNABLES,
    memoryApplied,
    memoryTunableState,
    zramRatio,
    type MemoryProfile,
    type MemoryProfileStatus,
  } from "#lib/memory-profile.ts";

  const PROFILE_NOTE: Record<MemoryProfile, string> = {
    off: "Kernel defaults",
    balanced: "Compressed swap",
    generous: "Warmer caches",
  };
  const PROTECTION: Record<ReturnType<typeof cacheProtection>, string> = {
    on: "active",
    backed_off: "backed off",
    off: "off",
  };

  interface Props {
    current: MemoryProfileStatus;
    onSaved: (s: MemoryProfileStatus) => void;
  }
  let { current, onSaved }: Props = $props();
  const id = $props.id();
  // A draft of the stored choice; the page remounts the card after an Apply.
  let profile = $state(untrack(() => current.profile));
  const applied = $derived(memoryApplied(current));
  const ratio = $derived(zramRatio(current.zram));
  const protection = $derived(cacheProtection(current));
  const set = $derived(current.tunables.filter((t) => t.state === "set").length);
  const refused = $derived(current.tunables.filter((t) => t.state === "refused").length);
</script>

<HostCard
  flat
  title="Memory Profile"
  subtitle="How much spare RAM the host lends to caches."
  help="Balanced compresses idle memory in RAM (zram), keeps backups and builds from pushing the stacks' cache out, and stops them first when memory runs short. Generous also warms caches after a start. Minimal changes nothing."
  readOnly={current.read_only}
  dirty={profile !== current.profile}
  apply={async () => onSaved(await call(api.PUT("/system/memory-profile", { body: { profile } })))}
  reset={() => (profile = current.profile)}
>
  {#snippet status()}<Pill tone={applied.tone}>{applied.word}</Pill>{/snippet}
  <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 rounded-lg border border-line bg-surface px-4 py-3 sm:flex sm:flex-wrap sm:gap-x-6">
    <div class="contents sm:block">
      <dt class="text-muted sm:text-xs">
        <Help label="Spare Memory">RAM less what the host needs at a busy moment over the last 7 days, and a reserve of a quarter of RAM, at least 2 GB.</Help>
      </dt>
      <dd class="tabular-nums">{bytes(current.spare.spare)}</dd>
    </div>
    <div class="contents sm:block">
      <dt class="text-muted sm:text-xs">Compressed Swap</dt>
      <dd class="tabular-nums">
        {#if current.zram.active}
          {bytes(current.zram.stored)}
          {#if ratio !== null}<span class="text-muted">{ratio.toFixed(1)}×</span>{/if}
        {:else}
          off
        {/if}
      </dd>
    </div>
    <div class="contents sm:block">
      <dt class="text-muted sm:text-xs">Cache Protection</dt>
      <dd>{PROTECTION[protection]}</dd>
    </div>
  </dl>
  <fieldset class="grid gap-1">
    <legend class="sr-only">Memory Profile</legend>
    <div class="flex flex-wrap gap-2">
      {#each MEMORY_PROFILES as p (p.value)}
        <label class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-1.5 {profile === p.value ? 'border-accent bg-accent-soft' : 'border-line bg-surface'}">
          <input type="radio" class="mt-0.5 accent-accent" name="{id}-memory" value={p.value} bind:group={profile} />
          <span>{p.label} <span class="block text-xs text-muted">{PROFILE_NOTE[p.value]}</span></span>
        </label>
      {/each}
    </div>
  </fieldset>
  {#if current.tunables.length}
    <Disclosure label="Details" summary={refused ? `${set} set, ${refused} refused` : `${set} set`}>
      <ul class="mt-2 grid gap-1">
        {#each current.tunables as t (t.name)}
          {@const st = memoryTunableState(t)}
          {@const val = t.detail || t.value || "as booted"}
          <li class="grid grid-cols-[minmax(0,10rem)_6rem_minmax(0,1fr)] items-baseline gap-x-3 max-sm:grid-cols-[minmax(0,1fr)_auto]">
            <span>{MEMORY_TUNABLES[t.name]}</span>
            <Pill tone={st.tone}>{st.word}</Pill>
            <span class="truncate text-muted max-sm:col-span-2" title={val}>{val}</span>
          </li>
        {/each}
      </ul>
    </Disclosure>
  {/if}
</HostCard>
