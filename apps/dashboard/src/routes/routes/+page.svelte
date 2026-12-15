<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ExternalLink, Plus } from "@lucide/svelte";
  import { page } from "$app/state";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { busy, markStale, routesQuery, stacksQuery } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import RouteForm from "#lib/components/routes/RouteForm.svelte";
  import { fetchHostSettings, hostKeys } from "#lib/host.ts";
  import { routeChangeNeedsRestart, routeStackChoices, type HostRoute } from "#lib/routes.ts";
  import { stackTitle } from "#lib/stacks.ts";

  const client = useQueryClient();
  const routes = createQuery(() => routesQuery());
  const stacks = createQuery(() => stacksQuery());
  const settings = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
  }));

  const readOnly = $derived(settings.data?.managed === "nixos");
  const domains = $derived(settings.data?.domain ?? { dashboard_label: "", domains: [] });
  const stackFilter = $derived(page.url.searchParams.get("stack")?.trim() ?? "");

  const allRoutes = $derived(routes.data ?? []);
  const shown = $derived(stackFilter ? allRoutes.filter((r) => r.stack === stackFilter) : allRoutes);
  const stackByName = $derived(new Map((stacks.data ?? []).map((s) => [s.name, s])));
  const stackTitleByName = $derived(new Map((stacks.data ?? []).map((s) => [s.name, stackTitle(s)])));
  const choices = $derived(routeStackChoices(stacks.data));

  const addBlockedReason = $derived.by(() => {
    if (readOnly) return "Managed by NixOS.";
    if (domains.domains.length === 0) return "Add a domain in Settings first.";
    if (choices.length === 0) return "No installed stack opens a route port.";
    return "";
  });

  let formOpen = $state(false);
  let editing = $state<HostRoute | null>(null);
  let removeTarget = $state<HostRoute | null>(null);
  let removing = $state(false);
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
    return [
      { label: "Edit Route", onSelect: () => openEdit(r) },
      { label: "Remove Route…", danger: true, separatorBefore: true, onSelect: () => (removeTarget = r) },
    ];
  }
</script>

<svelte:head><title>Routes · Homelab-ngx</title></svelte:head>

<div class="flex flex-wrap items-start justify-between gap-3">
  <div>
    <h1 class="text-xl leading-7 font-semibold">
      <Help label="Routes">
        Reverse proxy names served by Caddy across your domains. Stacks suggest routes on approval; your edits always take precedence.
      </Help>
    </h1>
    <p class="mt-0.5 text-muted tabular-nums">
      {shown.length} {shown.length === 1 ? "route" : "routes"}
      {#if stackFilter}
        · {stackTitleByName.get(stackFilter) ?? stackFilter}
        <a class="link ml-2" href="/routes">Show All</a>
      {/if}
    </p>
  </div>
  {#if !readOnly}
    <button
      type="button"
      class="btn btn-primary"
      disabled={Boolean(addBlockedReason)}
      title={addBlockedReason || undefined}
      onclick={openAdd}
    >
      <Plus class="size-4 shrink-0" aria-hidden="true" />
      <span>Add Route</span>
    </button>
  {/if}
</div>

{#if readOnly}
  <p class="mt-4 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
    This host is managed by NixOS. Routes are read-only here.
  </p>
{/if}

{#if error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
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

<div class="mt-4">
  {#if routes.error}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(routes.error)}</p>
  {:else if routes.data && shown.length === 0}
    <div class="card text-center">
      <p>{stackFilter ? "No routes target this stack." : "No routes are configured."}</p>
      {#if !readOnly && !addBlockedReason}
        <div class="mt-3 flex justify-center">
          <button type="button" class="btn btn-primary" onclick={openAdd}>Add Route</button>
        </div>
      {:else if !readOnly && domains.domains.length === 0}
        <div class="mt-3 flex justify-center">
          <a class="btn" href="/settings/domain">Set Up Domain</a>
        </div>
      {/if}
    </div>
  {:else if routes.data}
    <div class="overflow-x-auto rounded-lg border border-line bg-surface">
      <table class="w-full border-collapse text-left md:min-w-[760px]">
        <thead>
          <tr class="border-b border-line bg-sunken">
            <th class="label px-3 py-2">Host</th>
            <th class="label px-3 py-2 max-sm:hidden">Stack</th>
            <th class="label px-3 py-2 max-sm:hidden">Port</th>
            <th class="label px-3 py-2 max-md:hidden">Body Limit</th>
            <th class="label px-3 py-2 max-md:hidden">Source</th>
            <th class="label px-3 py-2">State</th>
            {#if !readOnly}<th class="label w-10 px-3 py-2"><span class="sr-only">Actions</span></th>{/if}
          </tr>
        </thead>
        <tbody class="divide-y divide-line">
          {#each shown as r (r.id)}
            {@const title = stackTitleByName.get(r.stack) ?? r.stack}
            <tr>
              <td class="px-3 py-2.5">
                <a
                  href="https://{r.host}"
                  target="_blank"
                  rel="noreferrer"
                  class="link inline-flex items-center gap-1.5 font-medium {r.serving ? '' : 'opacity-60'}"
                >
                  <span>{r.host}</span>
                  <ExternalLink class="size-3.5 shrink-0" aria-hidden="true" />
                </a>
                <dl class="mt-1 grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-xs text-muted sm:hidden">
                  <dt>Stack</dt>
                  <dd><a class="link" href="/stacks/{r.stack}">{title}</a></dd>
                  <dt>Port</dt>
                  <dd class="tabular-nums">{r.port}</dd>
                  {#if r.suggestion === "removed"}
                    <dt>Source</dt>
                    <dd><Pill tone="warn">no longer suggested</Pill></dd>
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
              <td class="px-3 py-2.5 max-md:hidden">
                {#if r.suggestion === "removed"}
                  <Pill tone="warn">no longer suggested</Pill>
                {:else if r.suggestion === "suggested"}
                  <span class="text-muted">Suggested</span>
                {:else}
                  <span class="text-muted">Added</span>
                {/if}
              </td>
              <td class="px-3 py-2.5">
                <Pill tone={r.serving ? "ok" : "idle"}>{r.serving ? "serving" : "stopped"}</Pill>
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
  {:else}
    <p class="text-muted">Loading…</p>
  {/if}
</div>

{#if formOpen}
  <RouteForm
    open={formOpen}
    onOpenChange={(o) => (formOpen = o)}
    route={editing}
    routes={allRoutes}
    domain={domains}
    stacks={stacks.data}
    defaultStack={stackFilter}
    {onSaved}
  />
{/if}

<Modal
  open={removeTarget !== null}
  onOpenChange={(o) => !o && (removeTarget = null)}
  title={removeTarget ? `Remove Route "${removeTarget.host}"` : "Remove Route"}
>
  {#if removeTarget}
    <p>You are about to remove the route "{removeTarget.host}".</p>
    {#if removeTarget.suggestion === "suggested"}
      <p class="mt-2 text-muted">This declines the stack's suggested route grant.</p>
    {/if}
  {/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={removing} onclick={confirmRemove}>
      {removing ? "Removing…" : "Remove Route"}
    </button>
  {/snippet}
</Modal>
