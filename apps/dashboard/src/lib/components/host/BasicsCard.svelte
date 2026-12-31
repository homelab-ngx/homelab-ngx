<script lang="ts">
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { changed, type HostSettings } from "#lib/host.ts";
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
  const stored = () => ({ ...settings.host });
  let draft = $state(untrack(stored));
  const zones = Intl.supportedValuesOf("timeZone");
</script>

<HostCard
  flat
  {anchor}
  class={className}
  title="Host Identity"
  subtitle="Its name on the network, and its time zone."
  {readOnly}
  dirty={changed(draft, stored())}
  apply={async () => onSaved(await call(api.PUT("/host-settings/host", { body: draft })))}
  reset={() => (draft = stored())}
>
  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow label="Name" for="{id}-name" description="The host's name on the local network.">
      {#snippet control()}
        <input id="{id}-name" class="input w-56 max-w-full" autocomplete="off" placeholder="homelab" bind:value={draft.hostname} />
      {/snippet}
    </SettingsRow>
    <SettingsRow label="Time Zone" for="{id}-tz" description="Used for schedules, logs, and every time shown.">
      {#snippet control()}
        <input
          id="{id}-tz"
          class="input w-56 max-w-full"
          autocomplete="off"
          placeholder="UTC"
          list="{id}-zones"
          bind:value={draft.timezone}
        />
        <datalist id="{id}-zones">
          {#each zones as z (z)}<option value={z}></option>{/each}
        </datalist>
      {/snippet}
    </SettingsRow>
  </div>
</HostCard>
