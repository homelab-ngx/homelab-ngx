<script lang="ts">
  import { poll } from "#lib/api/queries.ts";
  import { createQuery, keepPreviousData } from "@tanstack/svelte-query";
  import { describe } from "#lib/api/client.ts";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { compareRows, fetchPowerProfiles, powerProfilesKey, type CompareRange } from "#lib/power-meter.ts";

  interface Props {
    anchor?: string;
    class?: string;
    /** Show only idle minutes; stored with the meter's settings. */
    idleOnly: boolean;
    /** Whether a meter is set up, so the wall column means something. */
    metered: boolean;
    onIdleOnly: (on: boolean) => Promise<unknown>;
  }
  let { anchor = "compare", class: className = "", idleOnly, metered, onIdleOnly }: Props = $props();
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

<SettingsSection
  anchor={anchor}
  title="Compare"
  help="Average power under each profile, from the stored minutes. Idle only counts minutes with CPU usage under 5%, so a busy hour does not decide it."
  description="Average draw per profile"
  class={className}
>
  <div class="mb-4 divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow label="Idle Only" description="Count only minutes with CPU usage under 5%.">
      {#snippet control()}
        <Switch checked={idleOnly} label="Idle Only" disabled={saving} onChange={toggle} />
      {/snippet}
    </SettingsRow>
    <SettingsRow label="Range" for="{id}-range">
      {#snippet control()}
        <select id="{id}-range" class="input w-32" bind:value={range}>
          <option value="7d">7 days</option>
          <option value="30d">30 days</option>
        </select>
      {/snippet}
    </SettingsRow>
  </div>
  {#if error}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
  {#if profiles.error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(profiles.error)}</p>
  {:else if rows.length}
    <div class="mt-3 overflow-x-auto rounded-lg border border-line bg-surface">
      <table class="w-full min-w-[34rem] border-collapse text-left {profiles.isPlaceholderData ? 'opacity-60' : ''}">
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
            <tr class="border-t border-line first:border-t-0 whitespace-nowrap">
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
</SettingsSection>
