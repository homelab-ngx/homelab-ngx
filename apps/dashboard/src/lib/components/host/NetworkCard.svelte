<script lang="ts">
    import { untrack } from "svelte";
  import { api, call, type Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import { changed, joinList, splitList, type HostSettings } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";
  import Ipv4Fields from "./Ipv4Fields.svelte";

  interface Props {
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();
  const storedIPv4 = (): Schema<"IPv4"> => ({ dns: [], ...settings.network.ipv4, mode: settings.network.ipv4?.mode ?? "dhcp" });
  let lan = $state(untrack(() => joinList(settings.network.lan)));
  let ipv4 = $state(untrack(storedIPv4));
  /** The wired network's subnet, offered while no LAN is set. */
  const wiredSubnet = $derived(settings.wired.flatMap((w) => w.subnets ?? [])[0] ?? "");
</script>

<HostCard
  flat
  title="LAN"
  subtitle="The host's address on the home network."
  {readOnly}
  dirty={changed(splitList(lan), settings.network.lan) || changed(ipv4, storedIPv4())}
  apply={async () => onSaved(await call(api.PUT("/host-settings/network", { body: { lan: splitList(lan), ipv4 } })))}
  reset={() => {
    lan = joinList(settings.network.lan);
    ipv4 = storedIPv4();
  }}
>
  <div class="grid gap-4">
    <Ipv4Fields bind:value={ipv4} disabled={readOnly} />
    <div class="grid gap-1">
      <label for="{id}-lan" class="text-muted">LAN Subnets</label>
      <input id="{id}-lan" class="input" autocomplete="off" placeholder="192.168.1.0/24" bind:value={lan} />
      {#if !lan.trim()}
        <p class="flex flex-wrap items-center gap-2 text-muted">
          Port grants from the LAN open nothing until the LAN subnets are set.
          {#if wiredSubnet && !readOnly}
            <button type="button" class="btn btn-sm" onclick={() => (lan = wiredSubnet)}>Use {wiredSubnet}</button>
          {/if}
        </p>
      {/if}
    </div>
    {#if settings.wired.length > 0}
      <div class="grid gap-1">
        <div class="text-muted">
          <Help label="MAC Addresses">A powered-off host starts on a Wake-on-LAN packet sent to this address, where its firmware allows it.</Help>
        </div>
        <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
          {#each settings.wired as nic (nic.name)}
            <dt class="text-muted">{nic.name}</dt>
            <dd>{nic.mac}</dd>
          {/each}
        </dl>
      </div>
    {/if}
  </div>
</HostCard>
