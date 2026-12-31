<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import SegmentedControl from "#lib/components/settings/SegmentedControl.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { joinList, splitList } from "#lib/host.ts";

  type IPv4 = Schema<"IPv4">;

  interface Props {
    /** The setting being edited; the fields change it in place. */
    value: IPv4;
    disabled?: boolean;
  }
  let { value = $bindable(), disabled = false }: Props = $props();
  const id = $props.id();
  // Keep raw text while typing so trailing commas survive until blur or reset.
  let rawDns = $state<string | null>(null);
  const dnsText = $derived(
    rawDns !== null && JSON.stringify(splitList(rawDns)) === JSON.stringify(value.dns ?? [])
      ? rawDns
      : joinList(value.dns ?? []),
  );
</script>

<!-- DHCP or a static IPv4 address for the wired interfaces. -->
<SettingsRow label="IPv4 Mode" description="Static sets the address, gateway, and DNS by hand.">
  {#snippet control()}
    <SegmentedControl
      label="IPv4 Mode"
      value={value.mode}
      {disabled}
      options={[
        { value: "dhcp", label: "DHCP" },
        { value: "static", label: "Static" },
      ]}
      onChange={(v) => (value.mode = v as IPv4["mode"])}
    />
  {/snippet}
</SettingsRow>
{#if value.mode === "static"}
  <SettingsRow label="Address" for="{id}-addr">
    {#snippet control()}
      <input id="{id}-addr" class="input w-56 max-w-full" autocomplete="off" placeholder="192.168.1.20/24" disabled={disabled} bind:value={value.address} />
    {/snippet}
  </SettingsRow>
  <SettingsRow label="Gateway" for="{id}-gw">
    {#snippet control()}
      <input id="{id}-gw" class="input w-56 max-w-full" autocomplete="off" placeholder="192.168.1.1" disabled={disabled} bind:value={value.gateway} />
    {/snippet}
  </SettingsRow>
  <SettingsRow label="DNS" for="{id}-dns" description="Separate servers with commas.">
    {#snippet control()}
      <input
        id="{id}-dns"
        class="input w-72 max-w-full"
        autocomplete="off"
        placeholder="192.168.1.1"
        disabled={disabled}
        value={dnsText}
        oninput={(e) => {
          rawDns = e.currentTarget.value;
          value.dns = splitList(e.currentTarget.value);
        }}
        onchange={(e) => {
          value.dns = splitList(e.currentTarget.value);
          rawDns = null;
        }}
      />
    {/snippet}
  </SettingsRow>
{/if}
