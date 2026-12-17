<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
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
<fieldset class="grid gap-3" {disabled}>
  <legend class="mb-1 text-muted">IPv4 Mode</legend>
  <div class="flex flex-wrap gap-2">
    <label
      class="flex items-center gap-2 rounded-md border px-3 py-2 {disabled
        ? 'cursor-not-allowed opacity-60'
        : 'cursor-pointer'} {value.mode === 'dhcp' ? 'border-accent bg-accent-soft' : 'border-line bg-surface'}"
    >
      <input type="radio" class="accent-accent" name="{id}-mode" value="dhcp" bind:group={value.mode} />
      <span>DHCP</span>
    </label>
    <label
      class="flex items-center gap-2 rounded-md border px-3 py-2 {disabled
        ? 'cursor-not-allowed opacity-60'
        : 'cursor-pointer'} {value.mode === 'static' ? 'border-accent bg-accent-soft' : 'border-line bg-surface'}"
    >
      <input type="radio" class="accent-accent" name="{id}-mode" value="static" bind:group={value.mode} />
      <span>Static</span>
    </label>
  </div>
  {#if value.mode === "static"}
    <div class="grid max-w-2xl gap-3 sm:grid-cols-3">
      <div class="grid gap-1">
        <label for="{id}-addr" class="text-muted">Address</label>
        <input id="{id}-addr" class="input" autocomplete="off" placeholder="192.168.1.20/24" bind:value={value.address} />
      </div>
      <div class="grid gap-1">
        <label for="{id}-gw" class="text-muted">Gateway</label>
        <input id="{id}-gw" class="input" autocomplete="off" placeholder="192.168.1.1" bind:value={value.gateway} />
      </div>
      <div class="grid gap-1">
        <label for="{id}-dns" class="text-muted">DNS</label>
        <input
          id="{id}-dns"
          class="input"
          autocomplete="off"
          placeholder="192.168.1.1"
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
      </div>
    </div>
  {/if}
</fieldset>
