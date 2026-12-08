<script lang="ts">
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { stamp } from "#lib/format.ts";
  import { loginMinutesLeft, shortTunnelId, tunnelPill, type HostSettings, type Login, type TunnelStatus } from "#lib/host.ts";

  interface Props {
    tunnel: HostSettings["tunnel"];
    managed: HostSettings["managed"];
    status: TunnelStatus | undefined;
    login: Login | undefined;
    readOnly: boolean;
    pending: boolean;
    error: string;
    onToggle: (on: boolean) => void;
    onConnect: () => void;
    onCancel: () => void;
  }
  let { tunnel, managed, status, login, readOnly, pending, error, onToggle, onConnect, onCancel }: Props = $props();

  const pill = $derived(tunnelPill(status, login, tunnel.enabled, tunnel.credentials_set, managed));
  const waiting = $derived(login?.state === "waiting");
  const minsLeft = $derived(loginMinutesLeft(login?.expires_at));
  const notConnected = $derived(!waiting && managed === "image" && !tunnel.credentials_set);
  /** The live connection's counts, while the tunnel is up. */
  const live = $derived(
    !waiting && tunnel.enabled && (status?.state === "connected" || status?.state === "degraded") ? status : undefined,
  );
  /** cloudflared's own error while the tunnel is down. */
  const downError = $derived(!waiting && tunnel.enabled && status?.state === "down" ? (status.error ?? "") : "");
  const errors = $derived(status?.recent_errors ?? []);
</script>

<section class="rounded-lg border border-line bg-surface p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h2 class="text-sm font-semibold">Connection</h2>
    {#if tunnel.credentials_set && !readOnly}
      <div class="flex items-center gap-2">
        <Switch checked={tunnel.enabled} label="Cloudflare Tunnel" disabled={pending} onChange={onToggle} />
        <span class="text-xs text-muted">{tunnel.enabled ? "on" : "off"}</span>
      </div>
    {/if}
  </div>

  <div class="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1">
    <Pill tone={pill.tone}>{pill.word}</Pill>
    {#if waiting}
      <span class="text-muted">Waiting for approval at Cloudflare.</span>
    {:else if notConnected}
      <span class="text-muted">The host is not connected to Cloudflare.</span>
    {:else if downError}
      <span class="text-muted">{downError}</span>
    {/if}
  </div>

  {#if !readOnly && waiting}
    <div class="mt-3 flex flex-wrap items-center gap-2">
      {#if login?.url}
        <a class="btn btn-primary" href={login.url} target="_blank" rel="noopener noreferrer">Approve at Cloudflare</a>
      {/if}
      <button type="button" class="btn" disabled={pending} onclick={onCancel}>Cancel Login</button>
      {#if minsLeft > 0}<span class="text-muted">The link expires in {minsLeft} min.</span>{/if}
    </div>
  {:else if !readOnly && !tunnel.credentials_set}
    <div class="mt-3">
      <button type="button" class="btn btn-primary" disabled={pending} onclick={onConnect}>
        {pending ? "Starting…" : "Connect to Cloudflare"}
      </button>
    </div>
  {/if}

  {#if tunnel.credentials_set || live}
    <dl class="mt-3 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
      {#if live}
        <dt class="text-muted">Connections</dt>
        <dd>{live.connections} of {live.want}</dd>
        {#if live.colos.length > 0}
          <dt class="text-muted">
            <Help label="Data Centers">The Cloudflare data centers the host's connections end at.</Help>
          </dt>
          <dd class="truncate">{live.colos.join(", ")}</dd>
        {/if}
      {/if}
      {#if tunnel.credentials_set}
        {#if tunnel.name}
          <dt class="text-muted">
            <Help label="Tunnel">Locally managed tunnel created at Cloudflare during login.</Help>
          </dt>
          <dd class="truncate">{tunnel.name}</dd>
        {/if}
        {#if tunnel.tunnel_id}
          <dt class="text-muted">Tunnel ID</dt>
          <dd class="truncate" title={tunnel.tunnel_id}>{shortTunnelId(tunnel.tunnel_id)}</dd>
        {/if}
        {#if tunnel.zone}
          <dt class="text-muted">Zone</dt>
          <dd class="truncate">{tunnel.zone}</dd>
        {/if}
        <dt class="text-muted">
          <Help label="DNS Records">CNAME records at Cloudflare are added by the host after login, or added by hand when credentials were pasted.</Help>
        </dt>
        <dd>{tunnel.dns_managed ? "Added by the host" : "Added by hand"}</dd>
        {#if status?.version}
          <dt class="text-muted">Version</dt>
          <dd>{status.version}</dd>
        {/if}
        {#if status?.started_at}
          <dt class="text-muted">Up Since</dt>
          <dd>{stamp(status.started_at)}</dd>
        {/if}
      {/if}
    </dl>
  {/if}

  {#if error || login?.state === "failed"}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error || login?.error}</p>
  {/if}

  {#if errors.length > 0}
    <Disclosure label="Recent Errors" summary="{errors.length} {errors.length === 1 ? 'line' : 'lines'}" class="mt-3">
      <pre class="max-h-48 overflow-auto rounded-md bg-sunken p-2 font-mono text-xs whitespace-pre-wrap break-words">{errors.join("\n")}</pre>
    </Disclosure>
  {/if}
</section>
