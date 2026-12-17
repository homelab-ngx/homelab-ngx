<script lang="ts">
  import { poll } from "#lib/api/queries.ts";
  import { createQuery, keepPreviousData } from "@tanstack/svelte-query";
  import { describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { compareRows, fetchPowerProfiles, powerProfilesKey, type CompareRange } from "#lib/power-meter.ts";

  interface Props {
    /** Show only idle minutes; stored with the meter's settings. */
    idleOnly: boolean;
    /** Whether a meter is set up, so the wall column means something. */
    metered: boolean;
    onIdleOnly: (on: boolean) => Promise<unknown>;
  }
  let { idleOnly, metered, onIdleOnly }: Props = $props();
  const id = $props.id();
  let range = $state<CompareRange>("7d");
  let saving = $state(false);
  let error = $state("");

  const profiles = createQuery(() => ({
    queryKey: powerProfilesKey(range, idleOnly),
    queryFn: () => fetchPowerProfiles(range, idleOnly),
    refetchInterval: poll.slow,
    placeholderData: keepPreviousData,
  }));
  const rows = $derived(compareRows(profiles.data?.profiles ?? []));

  async function toggle(on: boolean) {
    saving = true;
    error = "";
    try {
      await onIdleOnly(on);
    } catch (err) {
      error = describe(err);
    } finally {
      saving = false;
    }
  }
</script>

<section id="compare" class="scroll-mt-16" aria-labelledby="{id}-h">
  <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-1">
    <div class="min-w-0">
      <h2 id="{id}-h" class="text-base font-semibold tracking-tight md:text-lg">
        <Help label="Compare">
          Average power under each profile, from the stored minutes. Idle only counts minutes with CPU usage under 5%, so a busy hour does not decide it.
        </Help>
      </h2>
      <p class="mt-1 text-xs text-muted">Average draw per profile</p>
    </div>
    <div class="flex flex-wrap items-center gap-3">
      <div class="inline-flex items-center gap-2">
        <Switch checked={idleOnly} label="Idle Only" disabled={saving} onChange={toggle} />
        <button
          type="button"
          tabindex={-1}
          disabled={saving}
          class="cursor-pointer disabled:cursor-not-allowed disabled:opacity-50"
          onclick={() => toggle(!idleOnly)}
        >
          Idle Only
        </button>
      </div>
      <select class="input w-auto" aria-label="Range" bind:value={range}>
        <option value="7d">7 days</option>
        <option value="30d">30 days</option>
      </select>
    </div>
  </div>
  {#if error}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
  {#if profiles.error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(profiles.error)}</p>
  {:else if rows.length}
    <div class="mt-3 overflow-x-auto rounded-lg border border-line bg-surface">
      <table class="w-full border-collapse text-left {profiles.isPlaceholderData ? 'opacity-60' : ''}">
        <thead>
          <tr class="border-b border-line bg-sunken">
            <th scope="col" class="label px-3 py-2">Profile</th>
            <th scope="col" class="label px-3 py-2 text-right">Time</th>
            {#if metered}<th scope="col" class="label px-3 py-2 text-right">Wall</th>{/if}
            <th scope="col" class="label px-3 py-2 text-right">CPU</th>
            <th scope="col" class="label px-3 py-2 text-right">Change from Balanced</th>
          </tr>
        </thead>
        <tbody>
          {#each rows as r (r.name)}
            <tr class="border-t border-line first:border-t-0">
              <td class="px-3 py-2">{r.name}</td>
              <td class="px-3 py-2 text-right tabular-nums">{r.time}</td>
              {#if metered}<td class="px-3 py-2 text-right tabular-nums">{r.wall}</td>{/if}
              <td class="px-3 py-2 text-right tabular-nums">{r.cpu}</td>
              <td class="px-3 py-2 text-right tabular-nums">{r.delta}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {:else if !profiles.isPending}
    <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No power readings are stored yet.</p>
  {/if}
</section>
