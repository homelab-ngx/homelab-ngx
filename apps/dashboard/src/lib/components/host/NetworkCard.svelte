<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, type Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { changed, joinList, splitList, type HostSettings } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";
  import Ipv4Fields from "./Ipv4Fields.svelte";

  interface Props {
    anchor?: string;
    class?: string;
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { anchor, class: className = "", settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();
  const storedIPv4 = (): Schema<"IPv4"> => ({ dns: [], ...settings.network.ipv4, mode: settings.network.ipv4?.mode ?? "dhcp" });
  let lan = $state(untrack(() => joinList(settings.network.lan)));
  let ipv4 = $state(untrack(storedIPv4));
  /** The wired network's subnet, offered while no LAN is set. */
  const wiredSubnet = $derived(settings.wired.flatMap((w) => w.subnets ?? [])[0] ?? "");

  let copiedNic = $state("");
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  async function copyMac(name: string, mac: string) {
    try {
      if (navigator.clipboard) await navigator.clipboard.writeText(mac);
      copiedNic = name;
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        if (copiedNic === name) copiedNic = "";
      }, 2000);
    } catch {
      copiedNic = "";
    }
  }

  $effect(() => () => clearTimeout(copyTimer));
</script>

<HostCard
  flat
  {anchor}
  class={className}
  title="LAN Address"
  subtitle="The host's address on the home network."
  {readOnly}
  dirty={changed(splitList(lan), settings.network.lan) || changed(ipv4, storedIPv4())}
  apply={async () => onSaved(await call(api.PUT("/host-settings/network", { body: { lan: splitList(lan), ipv4 } })))}
  reset={() => {
    lan = joinList(settings.network.lan);
    ipv4 = storedIPv4();
  }}
>
  {#snippet banner()}
    {#if settings.wired.length > 0}
      <div class="rounded-lg border border-line bg-surface">
        <div class="label border-b border-line px-4 py-2.5">
          <Help label={settings.wired.length === 1 ? "Wired Interface" : "Wired Interfaces"}>
            Detected ethernet interface. A powered-off host starts on a Wake-on-LAN packet sent to its MAC address, where firmware allows it.
          </Help>
        </div>
        <div class="divide-y divide-line">
          {#each settings.wired as nic (nic.name)}
            {@const addressText = (nic.addresses ?? []).join(", ")}
            {@const subnetText = (nic.subnets ?? []).join(", ")}
            <SettingsRow label={nic.name}>
              {#snippet detail()}
                <dl class="flex flex-wrap items-baseline gap-x-4 gap-y-1 text-xs">
                  {#if addressText}
                    <div class="flex items-baseline gap-1.5">
                      <dt class="text-muted">Address</dt>
                      <dd class="tabular-nums">{addressText}</dd>
                    </div>
                  {/if}
                  {#if subnetText}
                    <div class="flex items-baseline gap-1.5">
                      <dt class="text-muted">Subnet</dt>
                      <dd class="tabular-nums">{subnetText}</dd>
                    </div>
                  {/if}
                  {#if nic.mac}
                    <div class="flex items-baseline gap-1.5">
                      <dt class="text-muted">MAC</dt>
                      <dd class="tabular-nums">{nic.mac}</dd>
                    </div>
                  {/if}
                </dl>
              {/snippet}
              {#snippet control()}
                {#if nic.mac}
                  <button
                    type="button"
                    class="btn btn-sm shrink-0"
                    title="Copy MAC address"
                    onclick={() => copyMac(nic.name, nic.mac!)}
                  >
                    {copiedNic === nic.name ? "Copied" : "Copy"}
                  </button>
                {/if}
              {/snippet}
            </SettingsRow>
          {/each}
        </div>
      </div>
    {/if}
  {/snippet}

  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <Ipv4Fields bind:value={ipv4} disabled={readOnly} />
    <SettingsRow label="LAN Subnets" for="{id}-lan" description="Local networks allowed to reach host ports.">
      {#snippet control()}
        <input id="{id}-lan" class="input w-72 max-w-full" autocomplete="off" placeholder="192.168.1.0/24" bind:value={lan} />
      {/snippet}
    </SettingsRow>
  </div>
  {#if !lan.trim()}
    <div role="status" class="flex flex-wrap items-center justify-between gap-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      <p>LAN port grants stay idle until LAN subnets are set.</p>
      {#if wiredSubnet && !readOnly}
        <button type="button" class="btn btn-sm" onclick={() => (lan = wiredSubnet)}>Use {wiredSubnet}</button>
      {/if}
    </div>
  {/if}
</HostCard>
