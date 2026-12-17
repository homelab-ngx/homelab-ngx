<script lang="ts">
  import { ExternalLink, Globe, KeyRound } from "@lucide/svelte";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { stamp } from "#lib/format.ts";
  import { loginMinutesLeft, routePill, shortTunnelId, type HostSettings, type Login, type TunnelStatus } from "#lib/host.ts";

  interface Props {
    tunnel: HostSettings["tunnel"];
    status: TunnelStatus | undefined;
    login: Login | undefined;
    readOnly: boolean;
    pending: boolean;
    error: string;
    onConnect: () => void;
    onCancel: () => void;
  }
  let { tunnel, status, login, readOnly, pending, error, onConnect, onCancel }: Props = $props();

  const waiting = $derived(!readOnly && login?.state === "waiting");
  const minsLeft = $derived(loginMinutesLeft(login?.expires_at));
  /** The live connection's counts, while the tunnel is up. */
  const live = $derived(
    !waiting && tunnel.enabled && (status?.state === "connected" || status?.state === "degraded") ? status : undefined,
  );
  /** cloudflared's own error while the tunnel is down. */
  const downError = $derived(!waiting && tunnel.enabled && status?.state === "down" ? (status.error ?? "") : "");
  const errors = $derived(status?.recent_errors ?? []);
  const publishedRoutes = $derived(status?.routes ?? []);
  const tunnelOn = $derived(Boolean(tunnel.enabled && (readOnly || tunnel.credentials_set)));
  const zone = $derived(tunnel.zone || status?.zone || "");
  const hasConnection = $derived(Boolean(tunnel.credentials_set || live || (readOnly && tunnel.enabled)));
  const notConnected = $derived(!waiting && !readOnly && !tunnel.credentials_set);
</script>

<div class="overflow-hidden rounded-lg border bg-surface {waiting && !hasConnection ? 'border-accent/40' : 'border-line'}">
  {#if waiting}
    <div role="status" class="flex flex-wrap items-center justify-between gap-3 bg-accent-soft px-4 py-3.5">
      <div class="min-w-0">
        <p class="font-medium text-fg">Waiting for approval at Cloudflare.</p>
        {#if minsLeft > 0}
          <p class="mt-0.5 text-xs text-muted">The link expires in {minsLeft} min.</p>
        {/if}
      </div>
      <div class="flex flex-wrap items-center gap-2">
        {#if login?.url}
          <a class="btn btn-primary" href={login.url} target="_blank" rel="noopener noreferrer">
            Approve at Cloudflare<ExternalLink class="size-3.5 shrink-0" aria-hidden="true" />
          </a>
        {/if}
        <button type="button" class="btn" disabled={pending} onclick={onCancel}>Cancel Login</button>
      </div>
    </div>
  {/if}

  {#if notConnected}
    <ol class="grid grid-cols-1 divide-y divide-line sm:grid-cols-3 sm:divide-x sm:divide-y-0">
      <li class="p-4">
        <KeyRound class="size-4 text-muted" aria-hidden="true" />
        <h3 class="mt-2 font-semibold">1. Sign in to Cloudflare</h3>
        <p class="mt-1 text-xs text-muted">Authorize this host in your Cloudflare account.</p>
      </li>
      <li class="p-4">
        <Globe class="size-4 text-muted" aria-hidden="true" />
        <h3 class="mt-2 font-semibold">2. Pick your domain zone</h3>
        <p class="mt-1 text-xs text-muted">Choose the zone Cloudflare will manage DNS records for.</p>
      </li>
      <li class="p-4">
        <ExternalLink class="size-4 text-muted" aria-hidden="true" />
        <h3 class="mt-2 font-semibold">3. Publish any Proxy Rule</h3>
        <p class="mt-1 text-xs text-muted">Turn on Publish on any proxy rule to expose it.</p>
      </li>
    </ol>

    {#if error || login?.state === "failed"}
      <div class="border-t border-line px-4 py-3">
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error || login?.error}</p>
      </div>
    {/if}

    <div class="flex flex-wrap items-center justify-between gap-3 border-t border-line px-4 py-3">
      <p class="text-xs text-muted">Creates a locally managed tunnel on this host.</p>
      <button type="button" class="btn btn-primary" disabled={pending} onclick={onConnect}>
        {pending ? "Starting…" : "Connect to Cloudflare"}
      </button>
    </div>
  {:else if readOnly && !hasConnection}
    <p class="px-4 py-3 text-muted">Cloudflare Tunnel is not configured.</p>
  {:else if hasConnection}
    <div class="space-y-3 p-4 {waiting ? 'border-t border-line' : ''}">
      {#if downError}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{downError}</p>
      {/if}
      {#if error || login?.state === "failed"}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error || login?.error}</p>
      {/if}

      <dl class="grid grid-cols-1 gap-x-8 gap-y-3 tabular-nums sm:grid-cols-2">
        {#if tunnel.name}
          <div class="min-w-0">
            <dt class="label">
              <Help label="Tunnel">Locally managed tunnel created at Cloudflare during login.</Help>
            </dt>
            <dd class="mt-0.5 truncate">{tunnel.name}</dd>
          </div>
        {/if}
        {#if zone}
          <div class="min-w-0">
            <dt class="label">Zone</dt>
            <dd class="mt-0.5 truncate">{zone}</dd>
          </div>
        {/if}
        {#if live}
          <div class="min-w-0">
            <dt class="label">Connections</dt>
            <dd class="mt-0.5">{live.connections} of {live.want}</dd>
          </div>
          {#if live.colos.length > 0}
            <div class="min-w-0">
              <dt class="label">
                <Help label="Data Centers">The Cloudflare data centers the host's connections end at.</Help>
              </dt>
              <dd class="mt-0.5 truncate">{live.colos.join(", ")}</dd>
            </div>
          {/if}
        {/if}
        {#if tunnel.credentials_set}
          <div class="min-w-0">
            <dt class="label">
              <Help label="DNS Records">CNAME records at Cloudflare are added by the host after login, or added by hand when credentials were pasted.</Help>
            </dt>
            <dd class="mt-0.5">{tunnel.dns_managed ? "Added by the host" : "Added by hand"}</dd>
          </div>
        {/if}
        {#if tunnel.tunnel_id}
          <div class="min-w-0">
            <dt class="label">Tunnel ID</dt>
            <dd class="mt-0.5 truncate" title={tunnel.tunnel_id}>{shortTunnelId(tunnel.tunnel_id)}</dd>
          </div>
        {/if}
        {#if status?.version}
          <div class="min-w-0">
            <dt class="label">Version</dt>
            <dd class="mt-0.5">{status.version}</dd>
          </div>
        {/if}
        {#if status?.started_at}
          <div class="min-w-0">
            <dt class="label">Up Since</dt>
            <dd class="mt-0.5">{stamp(status.started_at)}</dd>
          </div>
        {/if}
      </dl>
    </div>

    {#if readOnly}
      <div class="border-t border-line">
        <div class="px-4 py-2.5">
          <h3 class="label">Published Proxy Rules</h3>
        </div>
        {#if publishedRoutes.length === 0}
          <p class="border-t border-line px-4 py-3 text-muted">No proxy rules are published.</p>
        {:else}
          <div class="overflow-x-auto border-t border-line">
            <table class="w-full border-collapse text-left">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th class="label px-3 py-2">Host</th>
                  <th class="label px-3 py-2">State</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-line">
                {#each publishedRoutes as rs (rs.hostname)}
                  {@const pill = routePill(rs, tunnelOn)}
                  <tr>
                    <td class="px-3 py-2.5">
                      <a class="link inline-flex items-center gap-1" href="https://{rs.hostname}" target="_blank" rel="noopener noreferrer">
                        {rs.hostname}<ExternalLink class="size-3 shrink-0" aria-hidden="true" />
                      </a>
                    </td>
                    <td class="px-3 py-2.5">
                      <Pill tone={pill.tone}>{pill.word}</Pill>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </div>
    {:else}
      <div class="flex flex-wrap items-center justify-between gap-2 border-t border-line px-4 py-3">
        <div class="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
          <span class="font-medium">Published Proxy Rules</span>
          <span class="text-xs text-muted tabular-nums">
            {publishedRoutes.length === 0 ? "None published" : `${publishedRoutes.length} published`}
          </span>
        </div>
        <a class="btn btn-sm" href="/settings/proxy-rules">Manage Proxy Rules</a>
      </div>
    {/if}
  {/if}

  {#if errors.length > 0}
    <div class="border-t border-line px-4 py-3">
      <Disclosure label="Recent Errors" summary="{errors.length} {errors.length === 1 ? 'line' : 'lines'}">
        <pre class="max-h-48 overflow-auto rounded-md bg-sunken p-2 font-mono text-xs whitespace-pre-wrap break-words">{errors.join("\n")}</pre>
      </Disclosure>
    </div>
  {/if}
</div>
