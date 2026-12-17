<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ExternalLink, Plus } from "@lucide/svelte";
  import { page } from "$app/state";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { busy, markStale, poll, routesQuery, stacksQuery } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import RouteForm from "#lib/components/routes/RouteForm.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import {
    fetchHostSettings,
    fetchTunnelStatus,
    hostKeys,
    routePill,
    type RouteStatus,
    type TunnelStatus,
  } from "#lib/host.ts";
  import {
    canPublishOnDomain,
    publishToggleBlocked,
    routeChangeNeedsRestart,
    routeStackChoices,
    signinToggleBlocked,
    type HostRoute,
  } from "#lib/routes.ts";
  import { stackTitle } from "#lib/stacks.ts";

  const client = useQueryClient();
  const routes = createQuery(() => routesQuery());
  const stacks = createQuery(() => stacksQuery());
  const settings = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
  }));
  const tunnelStatus = createQuery(() => ({
    queryKey: hostKeys.tunnelStatus,
    queryFn: fetchTunnelStatus,
    enabled: Boolean(settings.data?.tunnel.credentials_set || settings.data?.tunnel.enabled),
    refetchInterval: (q: { state: { data?: TunnelStatus } }) => (q.state.data?.state === "starting" ? poll.live : poll.normal),
  }));

  const readOnly = $derived(settings.data?.managed === "nixos");
  const domains = $derived(settings.data?.domain ?? { dashboard_label: "", domains: [] });
  const tunnel = $derived(settings.data?.tunnel);
  const signin = $derived(settings.data?.signin);
  const tunnelOn = $derived(Boolean(tunnel?.enabled && (readOnly || tunnel?.credentials_set)));
  const stackFilter = $derived(page.url.searchParams.get("stack")?.trim() ?? "");

  const allRoutes = $derived(routes.data ?? []);
  const shown = $derived(stackFilter ? allRoutes.filter((r) => r.stack === stackFilter) : allRoutes);
  const manualRoutes = $derived(
    shown.filter((r) => r.suggestion !== "suggested" && r.suggestion !== "removed"),
  );
  const stackRoutes = $derived(
    shown.filter((r) => r.suggestion === "suggested" || r.suggestion === "removed"),
  );
  const hasRemovedStackRoute = $derived(stackRoutes.some((r) => r.suggestion === "removed"));
  const showPublishColumn = $derived(Boolean(tunnel?.credentials_set) || shown.some((r) => r.publish));
  const signinEnabled = $derived(Boolean(signin?.enabled));
  const hasAnySigninRoute = $derived(
    shown.some((r) => r.require_signin || Boolean(signin?.provider_route_id && signin.provider_route_id === r.id)),
  );
  const showSigninColumn = $derived(signinEnabled || hasAnySigninRoute);
  const stackByName = $derived(new Map((stacks.data ?? []).map((s) => [s.name, s])));
  const stackTitleByName = $derived(new Map((stacks.data ?? []).map((s) => [s.name, stackTitle(s)])));
  const choices = $derived(routeStackChoices(stacks.data));

  const tunnelByHost = $derived(
    new Map<string, RouteStatus>((tunnelStatus.data?.routes ?? []).map((rs) => [rs.hostname.toLowerCase(), rs])),
  );
  const openCount = $derived(
    tunnelOn
      ? shown.filter((r) => r.publish && routePill(tunnelByHost.get(r.host.toLowerCase()), tunnelOn).word === "Open").length
      : 0,
  );

  const noDomains = $derived(Boolean(settings.data) && domains.domains.length === 0);
  const addBlockedReason = $derived.by(() => {
    if (readOnly) return "Managed by NixOS.";
    if (domains.domains.length === 0) return "Add a domain in Domains first.";
    if (choices.length === 0) return "No installed stack opens a route port.";
    return "";
  });

  let formOpen = $state(false);
  let editing = $state<HostRoute | null>(null);
  let removeTarget = $state<HostRoute | null>(null);
  let removing = $state(false);
  let busyId = $state<number | null>(null);
  let checkingHost = $state("");
  let error = $state("");
  let changedStacks = $state<string[]>([]);
  let restartedStacks = $state<Record<string, boolean>>({});
  let restartingStack = $state("");

  const restartNotices = $derived(
    changedStacks
      .map((name) => ({ name, stack: stackByName.get(name) }))
      .filter((entry): entry is { name: string; stack: Stack } => {
        if (stackFilter && entry.name !== stackFilter) return false;
        if (!entry.stack) return false;
        if (restartedStacks[entry.name]) return busy(entry.stack) || entry.stack.restart_needed;
        return entry.stack.running;
      }),
  );

  function noteRestart(prev: HostRoute, next: HostRoute | null) {
    if (!routeChangeNeedsRestart(prev, next, stackByName.get(prev.stack))) return;
    if (!changedStacks.includes(prev.stack)) changedStacks.push(prev.stack);
    delete restartedStacks[prev.stack];
  }

  function openAdd() {
    editing = null;
    formOpen = true;
  }

  function openEdit(r: HostRoute) {
    editing = r;
    formOpen = true;
  }

  function onSaved(saved: HostRoute) {
    if (editing) noteRestart(editing, saved);
    void markStale(client, "routes");
  }

  async function updatePublish(r: HostRoute, nextPublish: boolean, nextPublic: boolean) {
    if (busyId !== null) return;
    busyId = r.id;
    error = "";
    try {
      await call<HostRoute>(
        api.PUT("/routes/{id}", {
          params: { path: { id: r.id } },
          body: {
            label: r.label,
            domain: r.domain,
            port: r.port,
            ...(r.max_body ? { max_body: r.max_body } : {}),
            publish: nextPublish,
            ...(nextPublish && nextPublic ? { public: true } : {}),
            ...(nextPublish && r.tunnel_path ? { tunnel_path: r.tunnel_path } : {}),
            require_signin: r.require_signin,
            ...(r.require_signin && r.signin_bypass ? { signin_bypass: r.signin_bypass } : {}),
          },
        }),
      );
      void markStale(client, "routes");
    } catch (err) {
      error = describe(err);
    } finally {
      busyId = null;
    }
  }

  async function updateSignin(r: HostRoute, nextSignin: boolean) {
    if (busyId !== null) return;
    busyId = r.id;
    error = "";
    try {
      await call<HostRoute>(
        api.PUT("/routes/{id}", {
          params: { path: { id: r.id } },
          body: {
            label: r.label,
            domain: r.domain,
            port: r.port,
            ...(r.max_body ? { max_body: r.max_body } : {}),
            publish: r.publish,
            ...(r.publish && r.public ? { public: true } : {}),
            ...(r.publish && r.tunnel_path ? { tunnel_path: r.tunnel_path } : {}),
            require_signin: nextSignin,
            ...(nextSignin && r.signin_bypass ? { signin_bypass: r.signin_bypass } : {}),
          },
        }),
      );
      void markStale(client, "routes");
    } catch (err) {
      error = describe(err);
    } finally {
      busyId = null;
    }
  }

  async function recheckRoute(hostname: string) {
    if (checkingHost) return;
    checkingHost = hostname;
    error = "";
    try {
      const next = await call<TunnelStatus>(
        api.POST("/host-settings/tunnel/routes/{hostname}/check", { params: { path: { hostname } } }),
      );
      client.setQueryData(hostKeys.tunnelStatus, next);
      void markStale(client, "settings");
    } catch (err) {
      error = describe(err);
    } finally {
      checkingHost = "";
    }
  }

  async function confirmRemove() {
    if (!removeTarget || removing) return;
    const target = removeTarget;
    removing = true;
    error = "";
    try {
      await call(api.DELETE("/routes/{id}", { params: { path: { id: target.id } } }));
      noteRestart(target, null);
      removeTarget = null;
      void markStale(client, "routes");
    } catch (err) {
      error = describe(err);
    } finally {
      removing = false;
    }
  }

  async function restartStack(name: string) {
    if (restartingStack) return;
    restartingStack = name;
    error = "";
    try {
      await call<Stack>(api.POST("/stacks/{name}/restart", { params: { path: { name } } }));
      restartedStacks[name] = true;
      void markStale(client, "stacks");
    } catch (err) {
      error = describe(err);
    } finally {
      restartingStack = "";
    }
  }

  function rowItems(r: HostRoute): MenuItem[] {
    if (readOnly) return [];
    const items: MenuItem[] = [{ label: "Edit Proxy Rule", onSelect: () => openEdit(r) }];
    if (r.publish) {
      const tPill = routePill(tunnelByHost.get(r.host.toLowerCase()), tunnelOn);
      if (r.public) {
        items.push({
          label: "Unmark Public",
          disabled: busyId !== null,
          onSelect: () => void updatePublish(r, true, false),
        });
      } else if (tPill.word === "Open") {
        items.push({
          label: busyId === r.id ? "Saving…" : "Mark Public",
          disabled: busyId !== null,
          onSelect: () => void updatePublish(r, true, true),
        });
      }
      items.push({
        label: checkingHost === r.host ? "Checking…" : "Check Again",
        disabled: !tunnelOn || checkingHost === r.host,
        title: tunnelOn ? undefined : "Turn the tunnel on first.",
        onSelect: () => void recheckRoute(r.host),
      });
    }
    items.push({ label: "Remove Proxy Rule", danger: true, separatorBefore: true, onSelect: () => (removeTarget = r) });
    return items;
  }
</script>

<SettingsHead title="Proxy Rules">
  {#snippet actions()}
    {#if !readOnly}
      <button
        type="button"
        class="btn btn-primary"
        disabled={Boolean(addBlockedReason)}
        title={addBlockedReason || undefined}
        onclick={openAdd}
      >
        <Plus class="size-4 shrink-0" aria-hidden="true" />
        <span>Add Proxy Rule</span>
      </button>
    {/if}
  {/snippet}
</SettingsHead>

<p class="mt-1 text-muted tabular-nums">
  {shown.length} {shown.length === 1 ? "proxy rule" : "proxy rules"}
  {#if stackFilter}
    · {stackTitleByName.get(stackFilter) ?? stackFilter}
    <a class="link ml-2" href="/settings/proxy-rules">Show All</a>
  {/if}
</p>

{#if !readOnly && settings.data && addBlockedReason}
  <p class="mt-2 text-xs text-muted">
    {#if noDomains}
      Add a domain in <a class="link" href="/settings/domain">Domains</a> before adding proxy rules.
    {:else}
      {addBlockedReason}
    {/if}
  </p>
{/if}

{#if readOnly}
  <p class="mt-4 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
    This host is managed by NixOS. Proxy rules are read-only here.
  </p>
{/if}

{#if error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}

{#if openCount > 0}
  <p role="status" class="mt-4 rounded-md bg-warn-soft px-3 py-2 text-warn">
    {openCount} {openCount === 1 ? "proxy rule answers" : "proxy rules answer"} without Cloudflare Access. Add Access at Cloudflare, or mark {openCount === 1 ? "it" : "them"} public.
  </p>
{/if}

{#each restartNotices as { name, stack: s } (name)}
  {@const restarting = restartingStack === name || busy(s)}
  <div role="status" class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
    <p>
      Restart <a class="underline" href="/stacks/{name}">{stackTitle(s)}</a> so its apps use the new address.
    </p>
    <button
      type="button"
      class="btn btn-sm"
      disabled={restarting || s.frozen}
      onclick={() => restartStack(name)}
    >
      {restarting ? "Restarting…" : "Restart"}
    </button>
  </div>
{/each}

{#snippet routesTable(rows: HostRoute[], showSource: boolean)}
  <div class="overflow-x-auto rounded-lg border border-line bg-surface">
    <table class="w-full border-collapse text-left md:min-w-[760px]">
      <thead>
        <tr class="border-b border-line bg-sunken">
          <th scope="col" class="label px-3 py-2">Host</th>
          <th scope="col" class="label px-3 py-2 max-sm:hidden">Stack</th>
          <th scope="col" class="label px-3 py-2 max-sm:hidden">Port</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Body Limit</th>
          {#if showSource}<th scope="col" class="label px-3 py-2 max-sm:hidden">Source</th>{/if}
          {#if showPublishColumn}
            <th scope="col" class="label px-3 py-2 max-sm:hidden">
              <Help label="Publish">
                Published through the Cloudflare tunnel. Protected: behind Cloudflare Access. Public: open on purpose. Open: reachable without Access.
              </Help>
            </th>
          {/if}
          {#if showSigninColumn}
            <th scope="col" class="label px-3 py-2 max-sm:hidden">
              <Help label="Sign-in">Requires sign-in through the host OIDC gate before visitors reach this proxy rule.</Help>
            </th>
          {/if}
          <th scope="col" class="label px-3 py-2">State</th>
          {#if !readOnly}<th scope="col" class="label w-10 px-3 py-2"><span class="sr-only">Actions</span></th>{/if}
        </tr>
      </thead>
      <tbody class="divide-y divide-line">
        {#each rows as r (r.id)}
          {@const title = stackTitleByName.get(r.stack) ?? r.stack}
          {@const rs = tunnelByHost.get(r.host.toLowerCase())}
          {@const tPill = r.publish ? routePill(rs, tunnelOn) : null}
          {@const eligible = canPublishOnDomain(r.domain, tunnel)}
          {@const pubBlocked = publishToggleBlocked(r, tunnel)}
          {@const siBlocked = signinToggleBlocked(r, signin)}
          {@const isProvider = Boolean(signin?.provider_route_id && signin.provider_route_id === r.id)}
          <tr>
            <td class="px-3 py-2.5">
              <a
                href="https://{r.host}"
                target="_blank"
                rel="noreferrer"
                class="link inline-flex items-center gap-1.5 font-medium"
              >
                <span>{r.host}</span>
                <ExternalLink class="size-3.5 shrink-0" aria-hidden="true" />
              </a>
              <dl class="mt-1 grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-xs text-muted sm:hidden">
                <dt>Stack</dt>
                <dd><a class="link" href="/stacks/{r.stack}">{title}</a></dd>
                <dt>Port</dt>
                <dd class="tabular-nums">{r.port}</dd>
                {#if showSource && r.suggestion === "removed"}
                  <dt>Source</dt>
                  <dd><Pill tone="warn">No longer suggested</Pill></dd>
                {/if}
                {#if r.publish && tPill}
                  <dt>Publish</dt>
                  <dd><Pill tone={tPill.tone}>{tPill.word}</Pill></dd>
                {/if}
                {#if r.require_signin}
                  <dt>Sign-in</dt>
                  <dd><Pill tone="ok">Required</Pill></dd>
                {:else if isProvider}
                  <dt>Sign-in</dt>
                  <dd><Pill tone="info">Provider</Pill></dd>
                {/if}
              </dl>
            </td>
            <td class="px-3 py-2.5 max-sm:hidden">
              <a
                href="/stacks/{r.stack}"
                class="inline-flex items-center rounded border border-line bg-sunken px-1.5 text-xs text-fg transition-colors hover:border-accent hover:text-accent"
              >
                {title}
              </a>
            </td>
            <td class="px-3 py-2.5 tabular-nums max-sm:hidden">{r.port}</td>
            <td class="px-3 py-2.5 tabular-nums text-muted max-md:hidden">{r.max_body || "–"}</td>
            {#if showSource}
              <td class="px-3 py-2.5 max-sm:hidden">
                {#if r.suggestion === "removed"}
                  <Pill tone="warn">No longer suggested</Pill>
                {:else}
                  <span class="text-muted">Suggested</span>
                {/if}
              </td>
            {/if}
            {#if showPublishColumn}
              <td class="px-3 py-2.5 max-sm:hidden">
                {#if (!readOnly && (eligible || r.publish)) || r.publish}
                  <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                    {#if !readOnly && (eligible || r.publish)}
                      <Switch
                        checked={r.publish}
                        label="Publish {r.host}"
                        disabled={busyId !== null || Boolean(pubBlocked)}
                        title={pubBlocked || undefined}
                        onChange={(on) => void updatePublish(r, on, on ? r.public : false)}
                      />
                    {/if}
                    {#if tPill}
                      <Pill tone={tPill.tone}>{tPill.word}</Pill>
                    {/if}
                  </div>
                  {#if r.publish && rs?.dns === "failed" && rs.dns_error}
                    <div class="mt-0.5 text-xs text-bad">{rs.dns_error}</div>
                  {/if}
                {:else}
                  <span class="text-muted" title={tunnel?.zone ? `Not in ${tunnel.zone}` : undefined}>–</span>
                {/if}
              </td>
            {/if}
            {#if showSigninColumn}
              <td class="px-3 py-2.5 max-sm:hidden">
                <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                  {#if !readOnly}
                    <Switch
                      checked={r.require_signin}
                      label="Require sign-in for {r.host}"
                      disabled={busyId !== null || Boolean(siBlocked)}
                      title={siBlocked || undefined}
                      onChange={(on) => void updateSignin(r, on)}
                    />
                  {:else if r.require_signin}
                    <Pill tone="ok">Required</Pill>
                  {:else}
                    <span class="text-muted">–</span>
                  {/if}
                  {#if isProvider}
                    <Pill tone="info">Provider</Pill>
                  {/if}
                </div>
              </td>
            {/if}
            <td class="px-3 py-2.5">
              <Pill tone={r.serving ? "ok" : "idle"}>{r.serving ? "Serving" : "Stopped"}</Pill>
            </td>
            {#if !readOnly}
              <td class="px-3 py-2.5 text-right">
                <RowMenu name={r.host} items={rowItems(r)} />
              </td>
            {/if}
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/snippet}

{#if routes.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(routes.error)}</p>
{:else if routes.data}
  <section class="mt-6" aria-labelledby="custom-rules-h">
    <div>
      <h2 id="custom-rules-h" class="text-base font-semibold tracking-tight md:text-lg">Custom Proxy Rules</h2>
      <p class="mt-0.5 text-xs text-muted">Proxy rules you added on this host.</p>
    </div>
    {#if manualRoutes.length > 0}
      <div class="mt-3">
        {@render routesTable(manualRoutes, false)}
      </div>
    {:else}
      <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
        {stackFilter ? "No custom proxy rules target this stack." : "No custom proxy rules."}
      </p>
    {/if}
  </section>

  <section class="mt-8 border-t border-line pt-6" aria-labelledby="stack-rules-h">
    <div>
      <h2 id="stack-rules-h" class="text-base font-semibold tracking-tight md:text-lg">Stack Proxy Rules</h2>
      <p class="mt-0.5 text-xs text-muted">Proxy rules created from installed stack manifests.</p>
    </div>
    {#if stackRoutes.length > 0}
      <div class="mt-3">
        {@render routesTable(stackRoutes, hasRemovedStackRoute)}
      </div>
    {:else}
      <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
        {stackFilter ? "No stack proxy rules target this stack." : "No stack proxy rules."}
      </p>
    {/if}
  </section>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}

{#if formOpen}
  <RouteForm
    open={formOpen}
    onOpenChange={(o) => (formOpen = o)}
    route={editing}
    routes={allRoutes}
    domain={domains}
    {tunnel}
    {signin}
    stacks={stacks.data}
    defaultStack={stackFilter}
    {onSaved}
  />
{/if}

<Modal
  open={removeTarget !== null}
  onOpenChange={(o) => !o && (removeTarget = null)}
  title={removeTarget ? `Remove Proxy Rule "${removeTarget.host}"` : "Remove Proxy Rule"}
>
  {#if removeTarget}
    <p>You are about to remove the proxy rule "{removeTarget.host}".</p>
    {#if removeTarget.suggestion === "suggested"}
      <p class="mt-2 text-muted">This declines the stack's suggested route grant.</p>
    {/if}
  {/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={removing} onclick={confirmRemove}>
      {removing ? "Removing…" : "Remove Proxy Rule"}
    </button>
  {/snippet}
</Modal>
