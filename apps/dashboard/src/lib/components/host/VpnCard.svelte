<script lang="ts">
  import { Plus } from "@lucide/svelte";
  import { untrack } from "svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { ago } from "#lib/format.ts";
  import { changed, ddnsName, lanAddress, peerConfig, primaryDomain, vpnPort, type AddedDevice, type HostSettings, type Peer } from "#lib/host.ts";
  import DeviceConfig from "./DeviceConfig.svelte";
  import HostCard from "./HostCard.svelte";

  interface Props {
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();
  const w = $derived(settings.wireguard);
  const stored = () => {
    const wg = settings.wireguard;
    return {
      enabled: wg.enabled,
      listen_port: wg.listen_port ?? 0,
      address: wg.address ?? "",
      endpoint: wg.endpoint ?? "",
      peers: wg.peers.map((p) => ({ ...p })),
      ddns: { enabled: settings.ddns.enabled, name: settings.ddns.name ?? "" },
    };
  };
  let draft = $state(untrack(stored));
  const dirty = $derived(changed(draft, stored()));
  const problem = $derived(draft.enabled && !draft.address.trim() ? "Give the host's VPN address, such as 10.10.0.1/24." : "");
  const showConfig = $derived(draft.enabled || w.enabled || draft.peers.length > 0);

  const port = $derived(vpnPort({ listen_port: Number(draft.listen_port) || 0 }));
  const lan = $derived(lanAddress(settings));
  const record = $derived(ddnsName(settings, settings.ddns.name ?? ""));
  const endpoint = $derived(settings.ddns.enabled ? (record ? `${record}:${vpnPort(w)}` : "") : w.endpoint);
  const ddnsStatus = $derived(settings.ddns.status);
  const primary = $derived(primaryDomain(settings.domain));
  const canDDNS = $derived(!!primary?.name && !!primary.dns_provider && primary.dns_credentials_set);

  /** Why a device cannot be added yet, or "". */
  const addBlocked = $derived(
    !w.enabled || !w.public_key
      ? draft.enabled
        ? "Apply the changes first."
        : "Turn the VPN on and apply first."
      : dirty
        ? "Apply the changes first."
        : !endpoint
          ? settings.ddns.enabled
            ? "Set a primary domain first."
            : "Set the endpoint first."
          : "",
  );

  async function apply() {
    const s = stored();
    let next: HostSettings | undefined;
    const { ddns, ...vpn } = draft;
    const { ddns: storedDDNS, ...storedVPN } = s;
    if (changed(vpn, storedVPN)) next = await call(api.PUT("/host-settings/wireguard", { body: { ...vpn, listen_port: Number(vpn.listen_port) || 0 } }));
    if (changed(ddns, storedDDNS)) next = await call(api.PUT("/host-settings/ddns", { body: ddns }));
    if (next) onSaved(next);
  }

  let lookingUp = $state(false);
  let lookupError = $state("");
  async function usePublicAddress() {
    lookingUp = true;
    lookupError = "";
    try {
      const a = await call(api.GET("/host-settings/wireguard/public-address"));
      draft.endpoint = `${a.ip}:${port}`;
    } catch (e) {
      lookupError = describe(e);
    } finally {
      lookingUp = false;
    }
  }

  let hostKeyCopied = $state(false);
  let hostKeyTimer: ReturnType<typeof setTimeout> | undefined;
  $effect(() => () => clearTimeout(hostKeyTimer));

  async function copyHostKey() {
    if (!w.public_key || !navigator.clipboard) return;
    await navigator.clipboard.writeText(w.public_key);
    hostKeyCopied = true;
    clearTimeout(hostKeyTimer);
    hostKeyTimer = setTimeout(() => (hostKeyCopied = false), 2000);
  }

  // Adding a device: a name, then its config once. The new settings are
  // shown when the dialog closes: they remount this card.
  let adding = $state(false);
  let deviceName = $state("");
  let added = $state<AddedDevice | null>(null);
  let addError = $state("");
  let addPending = $state(false);

  async function addDevice(e: SubmitEvent) {
    e.preventDefault();
    addPending = true;
    addError = "";
    try {
      added = await call<AddedDevice>(api.POST("/host-settings/wireguard/peers", { body: { name: deviceName.trim() } }));
    } catch (err) {
      addError = describe(err);
    } finally {
      addPending = false;
    }
  }
  function closeAdd() {
    adding = false;
    if (added) onSaved(added.settings);
    added = null;
    deviceName = "";
    addError = "";
  }

  // Adding a peer by an existing public key into the draft list.
  let addingManual = $state(false);
  let manualName = $state("");
  let manualPublicKey = $state("");
  let manualAddress = $state("");
  const canAddManual = $derived(Boolean(manualName.trim() && manualPublicKey.trim() && manualAddress.trim()));

  function openManualPeer() {
    manualName = "";
    manualPublicKey = "";
    manualAddress = "";
    addingManual = true;
  }

  function addManualPeer(e: SubmitEvent) {
    e.preventDefault();
    if (!canAddManual) return;
    draft.peers.push({
      name: manualName.trim(),
      public_key: manualPublicKey.trim(),
      address: manualAddress.trim(),
    });
    addingManual = false;
  }

  let shown = $state<Peer | null>(null);
</script>

<HostCard
  flat
  title="WireGuard VPN"
  subtitle="A VPN server for devices away from home."
  {readOnly}
  {dirty}
  {problem}
  {apply}
  reset={() => (draft = stored())}
>
  {#snippet status()}<Pill tone={w.enabled ? "ok" : "idle"}>{w.enabled ? "On" : "Off"}</Pill>{/snippet}

  <div class="flex items-center justify-between gap-4 rounded-lg border border-line bg-surface px-4 py-3">
    <div class="min-w-0">
      <p class="font-medium">Enable WireGuard VPN</p>
      <p class="mt-0.5 text-xs text-muted">Run a WireGuard server on this host.</p>
    </div>
    <Switch checked={draft.enabled} label="Enable WireGuard VPN" disabled={readOnly} onChange={(v) => (draft.enabled = v)} />
  </div>

  {#if !showConfig}
    <p class="text-xs text-muted">Turn on WireGuard to set up the VPN subnet, endpoint, and devices.</p>
  {:else}
    <div class="space-y-4 rounded-lg border border-line bg-surface p-4">
      <h3 class="font-semibold">Server &amp; Endpoint</h3>

      <div class="grid max-w-xl gap-3 sm:grid-cols-2">
        <div class="grid gap-1">
          <div class="text-muted">
            <Help label="VPN Subnet">The host's address and the VPN's subnet. Devices get the free addresses after it.</Help>
          </div>
          <input
            id="{id}-addr"
            class="input max-w-xs"
            aria-label="VPN Subnet"
            autocomplete="off"
            placeholder="10.10.0.1/24"
            bind:value={draft.address}
          />
        </div>
        <div class="grid gap-1">
          <label for="{id}-port" class="text-muted">Listen Port</label>
          <input
            id="{id}-port"
            class="input w-32 tabular-nums"
            type="number"
            min="0"
            max="65535"
            placeholder="51820"
            bind:value={draft.listen_port}
          />
        </div>
      </div>

      {#if !draft.ddns.enabled}
        <div class="grid max-w-xl gap-1">
          <div class="text-muted">
            <Help label="Public Endpoint">
              Enter a hostname or IP address with a port. Device configs use this endpoint. Detect IP checks your public IPv4 address with Cloudflare.
            </Help>
          </div>
          <div class="flex items-center gap-2">
            <input
              id="{id}-ep"
              class="input min-w-0 flex-1"
              aria-label="Public Endpoint"
              autocomplete="off"
              placeholder={`vpn.example.com:${port}`}
              bind:value={draft.endpoint}
            />
            {#if !readOnly}
              <button type="button" class="btn shrink-0" disabled={lookingUp} onclick={usePublicAddress}>
                {lookingUp ? "Detecting…" : "Detect IP"}
              </button>
            {/if}
          </div>
          {#if lookupError}
            <p role="alert" class="mt-1 rounded-md bg-bad-soft px-3 py-2 text-bad">{lookupError}</p>
          {/if}
        </div>
      {/if}

      <div class="grid gap-2.5 border-t border-line pt-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="text-muted">
            <Help label="Router Port Forwarding">
              The host's own firewall lets the VPN's port in. The home router forwards it from the internet to the host; without that, devices away from home do not reach it.
            </Help>
          </div>
          <span class="tabular-nums">
            {#if lan}Forward UDP {port} to {lan}{:else}Forward UDP {port} on your router{/if}
          </span>
        </div>
        {#if w.public_key}
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="text-muted">Host Public Key</span>
            <div class="flex min-w-0 items-center gap-2">
              <span class="max-w-xs truncate" title={w.public_key}>{w.public_key}</span>
              <button type="button" class="btn btn-sm shrink-0" onclick={copyHostKey}>
                {hostKeyCopied ? "Copied" : "Copy"}
              </button>
            </div>
          </div>
        {/if}
      </div>
    </div>

    <div class="space-y-3 rounded-lg border border-line bg-surface p-4">
      <div class="flex items-center justify-between gap-4">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <Help label="Dynamic DNS" class="font-semibold">
              Keeps a name pointed at the home's public address, which can change, by writing it at the domain's DNS provider every time it does. It checks every 5 minutes with Cloudflare. Needs the domain's provider and credentials (Domain).
            </Help>
          </div>
          <p class="mt-0.5 text-xs text-muted">Use the Dynamic DNS name and listen port in device configs.</p>
        </div>
        <Switch
          checked={draft.ddns.enabled}
          label="Dynamic DNS"
          disabled={readOnly || (!canDDNS && !draft.ddns.enabled)}
          title={!canDDNS && !draft.ddns.enabled ? "Requires a primary domain with DNS provider credentials." : undefined}
          onChange={(v) => (draft.ddns.enabled = v)}
        />
      </div>

      {#if !canDDNS && !draft.ddns.enabled}
        <p class="text-xs text-muted">
          Requires a primary domain with DNS provider credentials in
          <a class="link" href="/settings/domain">Domains</a>.
        </p>
      {/if}

      {#if draft.ddns.enabled}
        <div class="space-y-3 border-t border-line pt-3">
          {#if primary?.dns_provider !== "duckdns"}
            <div class="flex flex-wrap items-center gap-2">
              <label for="{id}-ddns-name" class="text-muted">Subdomain</label>
              <div class="flex items-center gap-1">
                <input
                  id="{id}-ddns-name"
                  class="input w-36"
                  aria-label="Dynamic DNS Name"
                  autocomplete="off"
                  placeholder="vpn"
                  bind:value={draft.ddns.name}
                />
                {#if primary?.name}<span class="text-muted">.{primary.name}</span>{/if}
              </div>
            </div>
          {:else if primary?.name}
            <p class="text-xs text-muted">Updates {primary.name}.</p>
          {/if}

          {#if settings.ddns.enabled && ddnsStatus?.error}
            <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{ddnsStatus.error}</p>
          {:else if settings.ddns.enabled && ddnsStatus}
            <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 text-xs">
              <span class="truncate">{ddnsStatus.record} → {ddnsStatus.ips.join(", ")}</span>
              {#if ddnsStatus.at}
                <span class="text-muted tabular-nums">Checked {ago(ddnsStatus.at)}</span>
              {/if}
            </div>
          {/if}
        </div>
      {/if}
    </div>

    <div class="space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="font-semibold">Devices</h3>
        {#if !readOnly}
          <div class="flex flex-wrap items-center gap-2">
            <button type="button" class="btn btn-primary btn-sm" disabled={!!addBlocked} title={addBlocked} onclick={() => (adding = true)}>
              <Plus class="size-3.5 shrink-0" aria-hidden="true" />
              <span>Add Device</span>
            </button>
            <button type="button" class="btn btn-sm" onclick={openManualPeer}>Add by Public Key</button>
          </div>
        {/if}
      </div>

      {#if !readOnly && addBlocked}
        <p class="text-xs text-muted">{addBlocked}</p>
      {/if}

      {#if draft.peers.length === 0}
        <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No devices configured.</p>
      {:else}
        <div class="overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full border-collapse text-left">
            <thead>
              <tr class="border-b border-line bg-sunken">
                <th scope="col" class="label px-3 py-2">Device</th>
                <th scope="col" class="label px-3 py-2">Address</th>
                <th scope="col" class="label px-3 py-2 max-sm:hidden">Public Key</th>
                {#if w.public_key || !readOnly}
                  <th scope="col" class="px-3 py-2 text-right"><span class="sr-only">Actions</span></th>
                {/if}
              </tr>
            </thead>
            <tbody class="divide-y divide-line">
              {#each draft.peers as p, i (`${p.public_key}:${p.address}:${i}`)}
                <tr>
                  <td class="px-3 py-2.5 font-medium">{p.name || "Unnamed"}</td>
                  <td class="px-3 py-2.5 whitespace-nowrap tabular-nums">{p.address}</td>
                  <td class="max-w-xs truncate px-3 py-2.5 text-muted max-sm:hidden" title={p.public_key}>{p.public_key}</td>
                  {#if w.public_key || !readOnly}
                    <td class="px-3 py-2.5 text-right">
                      <div class="inline-flex items-center justify-end gap-2">
                        {#if w.public_key}
                          <button type="button" class="btn btn-sm" onclick={() => (shown = p)}>View Config</button>
                        {/if}
                        {#if !readOnly}
                          <RowMenu
                            name={p.name || p.address || `Device ${i + 1}`}
                            items={[{ label: "Remove Device", danger: true, onSelect: () => draft.peers.splice(i, 1) }]}
                          />
                        {/if}
                      </div>
                    </td>
                  {/if}
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </div>
  {/if}
</HostCard>

{#if shown}
  <Modal open={true} onOpenChange={(o) => !o && (shown = null)} title="Config for {shown.name || shown.address}" description="The device's own private key goes in the PrivateKey line.">
    <pre class="overflow-x-auto rounded-md border border-line bg-sunken p-3 font-mono text-xs">{peerConfig({ ...w, endpoint }, shown)}</pre>
  </Modal>
{/if}

<Modal
  open={adding}
  onOpenChange={(o) => !o && closeAdd()}
  title={added ? `Config for ${deviceName.trim()}` : "Add Device"}
  description={added ? "This config is shown once. The host keeps no copy of the private key." : undefined}
  closeLabel={added ? "Close" : "Cancel"}
>
  {#if added}
    <DeviceConfig config={added.config} name={`${settings.host.hostname || "homelab"}-${deviceName.trim()}`} />
  {:else}
    <form id="{id}-add" class="grid gap-1" onsubmit={addDevice}>
      <label for="{id}-device" class="text-muted">Name</label>
      <input id="{id}-device" class="input" autocomplete="off" placeholder="phone" maxlength="64" bind:value={deviceName} />
      {#if addError}<p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{addError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    {#if !added}<button type="submit" form="{id}-add" class="btn btn-primary" disabled={addPending || !deviceName.trim()}>{addPending ? "Adding…" : "Add Device"}</button>{/if}
  {/snippet}
</Modal>

<Modal
  open={addingManual}
  onOpenChange={(o) => (addingManual = o)}
  title="Add Device by Public Key"
  description="Add a device whose keypair was generated elsewhere."
>
  <form id="{id}-manual" class="grid gap-3" onsubmit={addManualPeer}>
    <div class="grid gap-1">
      <label for="{id}-manual-name" class="text-muted">Name</label>
      <input id="{id}-manual-name" class="input" autocomplete="off" placeholder="laptop" maxlength="64" bind:value={manualName} />
    </div>
    <div class="grid gap-1">
      <label for="{id}-manual-key" class="text-muted">Public Key</label>
      <input id="{id}-manual-key" class="input" autocomplete="off" placeholder="base64 public key" bind:value={manualPublicKey} />
    </div>
    <div class="grid gap-1">
      <label for="{id}-manual-addr" class="text-muted">Address</label>
      <input id="{id}-manual-addr" class="input" autocomplete="off" placeholder="10.10.0.2/32" bind:value={manualAddress} />
    </div>
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-manual" class="btn btn-primary" disabled={!canAddManual}>Add</button>
  {/snippet}
</Modal>
