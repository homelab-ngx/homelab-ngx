<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { hostKeys, type HostSettings } from "#lib/host.ts";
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
  let keyboard = $state(untrack(() => settings.console.keyboard ?? ""));

  const layouts = createQuery(() => ({
    queryKey: hostKeys.keyboardLayouts,
    queryFn: () => call(api.GET("/host-settings/keyboard-layouts")),
    staleTime: Infinity,
  }));
</script>

<HostCard
  flat
  {anchor}
  class={className}
  title="Console"
  subtitle="The keyboard plugged into the host."
  {readOnly}
  dirty={keyboard !== (settings.console.keyboard ?? "")}
  apply={async () => onSaved(await call(api.PUT("/host-settings/console", { body: { keyboard } })))}
  reset={() => (keyboard = settings.console.keyboard ?? "")}
>
  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow label="Keyboard Layout" for="{id}-kb" description="Used at the host's console.">
      {#snippet control()}
        <select id="{id}-kb" class="input w-56 max-w-full" bind:value={keyboard}>
          <option value="">English (US)</option>
          {#each layouts.data?.layouts ?? [] as l (l.name)}
            {#if l.name !== "us"}<option value={l.name}>{l.description}</option>{/if}
          {/each}
          {#if keyboard && !layouts.data}<option value={keyboard}>{keyboard}</option>{/if}
        </select>
      {/snippet}
    </SettingsRow>
  </div>
</HostCard>
