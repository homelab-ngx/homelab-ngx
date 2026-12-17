<script lang="ts">
  import { page } from "$app/state";
  import { goto } from "$app/navigation";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ExternalLink } from "@lucide/svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import { markStale, poll, routesQuery } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import DomainCard from "#lib/components/host/DomainCard.svelte";
  import SigninCard from "#lib/components/host/SigninCard.svelte";
  import TunnelConnection from "#lib/components/host/TunnelConnection.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import {
    fetchHostSettings,
    fetchSigninStatus,
    fetchTunnelLogin,
    fetchTunnelStatus,
    hostKeys,
    routePill,
    tunnelPill,
    type HostSettings,
    type Login,
    type SigninStatus,
    type TunnelStatus,
  } from "#lib/host.ts";

  const client = useQueryClient();

  const settings = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
  }));
  const s = $derived(settings.data);
  const readOnly = $derived(s?.managed === "nixos");

  const statusQuery = createQuery(() => ({
    queryKey: hostKeys.tunnelStatus,
    queryFn: fetchTunnelStatus,
    enabled: Boolean(s),
    refetchInterval: (q: { state: { data?: TunnelStatus } }) => (q.state.data?.state === "starting" ? poll.live : poll.normal),
  }));

  const loginQuery = createQuery(() => ({
    queryKey: hostKeys.tunnelLogin,
    queryFn: async () => {
      const before = client.getQueryData<Login>(hostKeys.tunnelLogin)?.state;
      const l = await fetchTunnelLogin();
      if (before === "waiting" && l.state === "done") {
        await markStale(client, "tunnel");
      }
      return l;
    },
    refetchInterval: (q: { state: { data?: Login } }) => (q.state.data?.state === "waiting" ? poll.live : false),
    enabled: Boolean(s) && !readOnly,
  }));

  const routes = createQuery(() => routesQuery());
  const signinStatus = createQuery(() => ({
    queryKey: hostKeys.signinStatus,
    queryFn: fetchSigninStatus,
    refetchInterval: (q: { state: { data?: SigninStatus } }) =>
      q.state.data?.state === "starting" ? poll.live : poll.normal,
  }));

  let scrolledFor = "";
  $effect(() => {
    const hash = page.url.hash.slice(1);
    if (!hash || !s || scrolledFor === hash) return;
    const target = document.getElementById(hash);
    if (target) {
      scrolledFor = hash;
      target.scrollIntoView?.({ block: "start" });
    }
  });

  let tunnelPending = $state(false);
  let tunnelError = $state("");
  let confirmForget = $state(false);
  let copiedUrl = $state("");

  const st = $derived(statusQuery.data);
  const l = $derived(loginQuery.data);
  const tunnelHeaderPill = $derived(s ? tunnelPill(st, l, s.tunnel.enabled, s.tunnel.credentials_set, s.managed) : null);
  const publishedRoutes = $derived(st?.routes ?? []);
  const tunnelOn = $derived(Boolean(s?.tunnel.enabled && (readOnly || s?.tunnel.credentials_set)));
  const callbackUrls = $derived(s?.signin.callback_urls ?? []);

  function onHostSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "settings");
  }

  function onTunnelSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "tunnelStatus");
  }

  function onSigninSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "signin");
  }

  async function toggleEnabled(on: boolean) {
    if (!s || tunnelPending) return;
    tunnelPending = true;
    tunnelError = "";
    try {
      onTunnelSaved(await call<HostSettings>(api.PUT("/host-settings/tunnel", { body: { enabled: on } })));
    } catch (e) {
      tunnelError = describe(e);
    } finally {
      tunnelPending = false;
    }
  }

  async function connect() {
    tunnelPending = true;
    tunnelError = "";
    try {
      client.setQueryData(hostKeys.tunnelLogin, await call<Login>(api.POST("/host-settings/tunnel/login")));
    } catch (e) {
      tunnelError = describe(e);
    } finally {
      tunnelPending = false;
    }
  }

  async function cancelLogin() {
    tunnelPending = true;
    tunnelError = "";
    try {
      client.setQueryData(hostKeys.tunnelLogin, await call<Login>(api.POST("/host-settings/tunnel/login/cancel")));
    } catch (e) {
      tunnelError = describe(e);
    } finally {
      tunnelPending = false;
    }
  }

  async function restart() {
    tunnelPending = true;
    tunnelError = "";
    try {
      const next = await call<TunnelStatus>(api.POST("/host-settings/tunnel/restart"));
      client.setQueryData(hostKeys.tunnelStatus, next);
      void markStale(client, "settings");
    } catch (e) {
      tunnelError = describe(e);
    } finally {
      tunnelPending = false;
    }
  }

  async function forget() {
    tunnelPending = true;
    tunnelError = "";
    try {
      onTunnelSaved(await call<HostSettings>(api.POST("/host-settings/tunnel/forget")));
      confirmForget = false;
    } catch (e) {
      tunnelError = describe(e);
    } finally {
      tunnelPending = false;
    }
  }

  async function copyUrl(url: string) {
    if (navigator.clipboard) {
      await navigator.clipboard.writeText(url);
      copiedUrl = url;
      setTimeout(() => {
        if (copiedUrl === url) copiedUrl = "";
      }, 2000);
    }
  }

  const tunnelHeaderItems = $derived.by((): MenuItem[] => {
    if (!s || !s.tunnel.credentials_set) return [];
    const items: MenuItem[] = [];
    if (!readOnly) {
      items.push({
        label: "Restart Tunnel",
        disabled: tunnelPending || !s.tunnel.enabled,
        title: s.tunnel.enabled ? undefined : "Turn the tunnel on first.",
        onSelect: () => void restart(),
      });
    }
    items.push({ label: "View Logs", onSelect: () => void goto("/settings/logs?unit=homelab-cloudflared") });
    if (!readOnly) {
      items.push({ label: "Connect Again", disabled: tunnelPending, onSelect: () => void connect() });
      items.push({ label: "Forget Tunnel", danger: true, disabled: tunnelPending, onSelect: () => (confirmForget = true) });
    }
    return items;
  });
</script>

<SettingsHead title="Domains & Web" />

{#if settings.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
{:else if s}
  <AppliedStatus settings={s} />

  <div class="mt-6 divide-y divide-line">
    <section id="domains" class="scroll-mt-16 pb-8">
      {#key JSON.stringify(s.domain)}
        <DomainCard settings={s} {readOnly} onSaved={onHostSaved} />
      {/key}
    </section>

    <section id="tunnel" class="scroll-mt-16 py-8">
      <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-2">
        <div class="min-w-0">
          <h2 class="text-base font-semibold tracking-tight md:text-lg">Cloudflare Tunnel</h2>
          <p class="mt-1 text-xs text-muted">Publish selected proxy rules through Cloudflare without opening router ports.</p>
        </div>
        <div class="flex shrink-0 flex-wrap items-center gap-2">
          {#if tunnelHeaderPill}<Pill tone={tunnelHeaderPill.tone}>{tunnelHeaderPill.word}</Pill>{/if}
          <RowMenu vertical name="Cloudflare Tunnel" items={tunnelHeaderItems} />
        </div>
      </div>

      <div class="mt-4 space-y-4">
        <TunnelConnection
          tunnel={s.tunnel}
          managed={s.managed}
          status={st}
          login={l}
          {readOnly}
          pending={tunnelPending}
          error={tunnelError}
          onToggle={toggleEnabled}
          onConnect={connect}
          onCancel={cancelLogin}
        />

        {#if readOnly}
          <div>
            <h3 class="label">Published Routes</h3>
            {#if publishedRoutes.length === 0}
              <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No routes are published.</p>
            {:else}
              <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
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
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface p-4">
            <div>
              <h3 class="font-semibold">Published Proxy Rules</h3>
              <p class="mt-0.5 text-muted tabular-nums">
                {publishedRoutes.length === 0 ? "No proxy rules are published." : `${publishedRoutes.length} ${publishedRoutes.length === 1 ? "proxy rule" : "proxy rules"}`}
              </p>
            </div>
            <a class="btn" href="/settings/proxy-rules">Go to Proxy Rules</a>
          </div>
        {/if}
      </div>
    </section>

    <section id="signin" class="scroll-mt-16 pt-8">
      {#key JSON.stringify(s.signin)}
        <SigninCard
          settings={s}
          routes={routes.data ?? []}
          status={signinStatus.data}
          {readOnly}
          onSaved={onSigninSaved}
        />
      {/key}

      <div class="mt-5 rounded-lg border border-line bg-surface p-4">
        <h3 class="font-semibold">
          <Help label="Callback URLs">Register these redirect URLs in your OIDC provider client, one per domain with sign-in proxy rules.</Help>
        </h3>
        {#if callbackUrls.length > 0}
          <ul class="mt-3 divide-y divide-line">
            {#each callbackUrls as u (u)}
              <li class="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                <span class="min-w-0 truncate" title={u}>{u}</span>
                <button type="button" class="btn btn-sm" onclick={() => void copyUrl(u)}>
                  {copiedUrl === u ? "Copied" : "Copy"}
                </button>
              </li>
            {/each}
          </ul>
        {:else}
          <div class="mt-2 flex flex-wrap items-center justify-between gap-2 text-muted">
            <p>No proxy rules require sign-in yet.</p>
            <a class="link" href="/settings/proxy-rules">Go to Proxy Rules</a>
          </div>
        {/if}
      </div>

      {#if (signinStatus.data?.recent_errors?.length ?? 0) > 0}
        <div class="mt-4 rounded-lg border border-line bg-surface p-4">
          <h3 class="font-semibold">Recent Errors</h3>
          <pre class="mt-2 overflow-x-auto rounded-md bg-sunken p-3 font-mono text-xs text-bad">{signinStatus.data!.recent_errors.join("\n")}</pre>
        </div>
      {/if}
    </section>
  </div>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}

<Modal open={confirmForget} onOpenChange={(o) => (confirmForget = o)} title={s?.tunnel.name ? `Forget Tunnel "${s.tunnel.name}"` : "Forget Tunnel"}>
  <p>You are about to forget the tunnel. Its credentials are removed and it stops.</p>
  <p class="mt-2 text-muted">Published proxy rules stay in Proxy Rules.</p>
  <p class="mt-2 text-muted">The tunnel and its DNS records stay at Cloudflare until deleted there.</p>
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={tunnelPending} onclick={forget}>Forget</button>
  {/snippet}
</Modal>
