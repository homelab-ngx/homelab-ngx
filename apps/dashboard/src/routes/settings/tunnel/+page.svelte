<script lang="ts">
  import { markStale, poll } from "#lib/api/queries.ts";
  import { goto } from "$app/navigation";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ExternalLink } from "@lucide/svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import TunnelConnection from "#lib/components/host/TunnelConnection.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import {
    fetchHostSettings,
    fetchTunnelLogin,
    fetchTunnelStatus,
    hostKeys,
    routePill,
    tunnelPill,
    type HostSettings,
    type Login,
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

  let pending = $state(false);
  let error = $state("");
  let confirmForget = $state(false);

  const st = $derived(statusQuery.data);
  const l = $derived(loginQuery.data);
  const headerPill = $derived(s ? tunnelPill(st, l, s.tunnel.enabled, s.tunnel.credentials_set, s.managed) : null);
  const publishedRoutes = $derived(st?.routes ?? []);
  const tunnelOn = $derived(Boolean(s?.tunnel.enabled && (readOnly || s?.tunnel.credentials_set)));

  function onSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "tunnelStatus");
  }

  async function toggleEnabled(on: boolean) {
    if (!s || pending) return;
    pending = true;
    error = "";
    try {
      onSaved(await call<HostSettings>(api.PUT("/host-settings/tunnel", { body: { enabled: on } })));
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  async function connect() {
    pending = true;
    error = "";
    try {
      client.setQueryData(hostKeys.tunnelLogin, await call<Login>(api.POST("/host-settings/tunnel/login")));
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  async function cancelLogin() {
    pending = true;
    error = "";
    try {
      client.setQueryData(hostKeys.tunnelLogin, await call<Login>(api.POST("/host-settings/tunnel/login/cancel")));
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  async function restart() {
    pending = true;
    error = "";
    try {
      const next = await call<TunnelStatus>(api.POST("/host-settings/tunnel/restart"));
      client.setQueryData(hostKeys.tunnelStatus, next);
      void markStale(client, "settings");
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  async function forget() {
    pending = true;
    error = "";
    try {
      onSaved(await call<HostSettings>(api.POST("/host-settings/tunnel/forget")));
      confirmForget = false;
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  const headerItems = $derived.by((): MenuItem[] => {
    if (!s || !s.tunnel.credentials_set) return [];
    const items: MenuItem[] = [];
    if (!readOnly) {
      items.push({
        label: "Restart Tunnel",
        disabled: pending || !s.tunnel.enabled,
        title: s.tunnel.enabled ? undefined : "Turn the tunnel on first.",
        onSelect: () => void restart(),
      });
    }
    items.push({ label: "View Logs", onSelect: () => void goto("/settings/logs?unit=homelab-cloudflared") });
    if (!readOnly) {
      items.push({ label: "Connect Again", disabled: pending, onSelect: () => void connect() });
      items.push({ label: "Forget Tunnel…", danger: true, disabled: pending, onSelect: () => (confirmForget = true) });
    }
    return items;
  });
</script>

<SettingsHead title="Cloudflare Tunnel">
  {#snippet help()}
    Publishes chosen routes on the internet over an outbound connection to Cloudflare, with no open ports at home.
  {/snippet}
  {#snippet status()}
    {#if headerPill}<Pill tone={headerPill.tone}>{headerPill.word}</Pill>{/if}
  {/snippet}
  {#snippet actions()}
    <RowMenu vertical name="Cloudflare Tunnel" items={headerItems} />
  {/snippet}
</SettingsHead>

{#if settings.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
{:else if s}
  <AppliedStatus settings={s} />
  <div class="mt-5 max-w-4xl space-y-6">
    <TunnelConnection
      tunnel={s.tunnel}
      managed={s.managed}
      status={st}
      login={l}
      {readOnly}
      {pending}
      {error}
      onToggle={toggleEnabled}
      onConnect={connect}
      onCancel={cancelLogin}
    />

    {#if readOnly}
      <section>
        <h2 class="label">Published Routes</h2>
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
      </section>
    {:else}
      <section class="rounded-lg border border-line bg-surface p-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 class="text-sm font-semibold">Published Routes</h2>
            <p class="mt-0.5 text-muted tabular-nums">
              {publishedRoutes.length === 0 ? "No routes are published." : `${publishedRoutes.length} ${publishedRoutes.length === 1 ? "route" : "routes"}`}
            </p>
          </div>
          <a class="btn" href="/routes">Go to Routes</a>
        </div>
      </section>
    {/if}
  </div>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}

<Modal open={confirmForget} onOpenChange={(o) => (confirmForget = o)} title={s?.tunnel.name ? `Forget Tunnel "${s.tunnel.name}"` : "Forget Tunnel"}>
  <p>You are about to forget the tunnel. Its credentials are removed and it stops.</p>
  <p class="mt-2 text-muted">Published routes stay on Routes.</p>
  <p class="mt-2 text-muted">The tunnel and its DNS records stay at Cloudflare until deleted there.</p>
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={pending} onclick={forget}>Forget</button>
  {/snippet}
</Modal>
