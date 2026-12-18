<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { FileCode, Layers, LayoutGrid, ListTree, Package, Play, Rows3, Search, ShieldCheck } from "@lucide/svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import { busy, fetchDrafts, keys, markStale, routesQuery, servicesQuery, stacksQuery } from "#lib/api/queries.ts";
  import BackupStacksDialog from "#lib/components/BackupStacksDialog.svelte";
  import RestoreStacksDialog from "#lib/components/RestoreStacksDialog.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import StackGrid from "#lib/components/StackGrid.svelte";
  import StacksTable from "#lib/components/StacksTable.svelte";
  import { ago, dateTime } from "#lib/format.ts";
  import { isStoppedStack, servicesOf, shortName } from "#lib/stacks.ts";
  import { setHideStopped, setStacksView, stacksView } from "#lib/stacksView.svelte.ts";

  let backingUp = $state(false);
  let restoring = $state(false);

  type Tab = "installed" | "drafts";
  let activeTab = $state<Tab>("installed");
  let installedTab = $state<HTMLButtonElement | null>(null);
  let draftsTab = $state<HTMLButtonElement | null>(null);

  function onTabKeydown(e: KeyboardEvent) {
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight" && e.key !== "Home" && e.key !== "End") return;
    e.preventDefault();
    const next: Tab =
      e.key === "Home" ? "installed" : e.key === "End" ? "drafts" : activeTab === "installed" ? "drafts" : "installed";
    activeTab = next;
    (next === "installed" ? installedTab : draftsTab)?.focus();
  }

  const client = useQueryClient();
  const stacks = createQuery(() => stacksQuery());
  const services = createQuery(() => servicesQuery(client));
  const routes = createQuery(() => routesQuery());
  const drafts = createQuery(() => ({ queryKey: keys.drafts, queryFn: fetchDrafts }));
  /** Stacks being written in the dashboard that are not installed yet. */
  const unfinished = $derived((drafts.data ?? []).filter((d) => d.installed_as.length === 0));

  const list = $derived(stacks.data ?? []);
  const anyBusy = $derived(list.some(busy));
  const waitingStacks = $derived(list.filter((s) => !s.running && s.app_data?.state === "waiting"));
  const readOnlyStacks = $derived(list.filter((s) => !s.running && s.app_data?.state === "read_only"));

  const summary = $derived.by(() => {
    const svcs = (services.data ?? []).filter((s) => s.stack);
    const down = list.reduce((n, s) => n + s.health.failed.length, 0);
    const updatesReady = list.filter((s) => s.generation > 0 && s.update_state === "commits_available").length;
    const needsApproval = list.filter((s) => s.generation > 0 && s.update_state === "needs_approval").length;
    return [
      `${list.length} stack${list.length === 1 ? "" : "s"}`,
      `${svcs.length} service${svcs.length === 1 ? "" : "s"}`,
      down > 0 ? `${down} service${down === 1 ? "" : "s"} down` : "",
      updatesReady > 0 ? `${updatesReady} update${updatesReady === 1 ? "" : "s"} ready` : "",
      needsApproval > 0 ? `${needsApproval} stack${needsApproval === 1 ? " needs" : "s need"} approval` : "",
    ].filter(Boolean);
  });

  /** Stacks whose update needs no approval and can go now. */
  const ready = $derived(list.filter((s) => s.generation > 0 && s.update_state === "commits_available" && s.variables_ready && !busy(s)).length);

  let query = $state("");
  /** A stack matches by its name, its label or one of its services, honoring Hide Stopped Stacks. */
  const shown = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return list.filter((s) => {
      if (stacksView.hideStopped && isStoppedStack(s)) return false;
      if (!q) return true;
      return [s.name, s.label ?? "", ...servicesOf(services.data, s.name).map((u) => shortName(s.name, u.name))].some((t) =>
        t.toLowerCase().includes(q),
      );
    });
  });

  let error = $state("");
  const refresh = () => markStale(client);
  const check = createMutation(() => ({
    mutationFn: () => call(api.POST("/stacks-check")),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = `Check for Updates: ${describe(e)}`),
    onSettled: refresh,
  }));
  const updateAll = createMutation(() => ({
    mutationFn: () => call(api.POST("/stacks-update")),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = `Update: ${describe(e)}`),
    onSettled: refresh,
  }));

  const menu = $derived<MenuItem[]>([
    {
      label: "Backup Stacks",
      onSelect: (): void => {
        backingUp = true;
      },
    },
    {
      label: "Restore Stacks",
      disabled: anyBusy,
      title: anyBusy ? "A stack is busy." : undefined,
      onSelect: (): void => {
        restoring = true;
      },
    },
    {
      label: "Hide Stopped Stacks",
      checked: stacksView.hideStopped,
      separatorBefore: true,
      onSelect: (): void => {
        setHideStopped(!stacksView.hideStopped);
      },
    },
  ]);
</script>

<svelte:head><title>Stacks · Homelab-ngx</title></svelte:head>

<div class="grid grid-cols-[1fr_auto] items-start gap-x-3 gap-y-0.5 sm:items-end">
  <h1 class="text-2xl md:text-3xl font-semibold tracking-tight">Stacks</h1>
  {#if list.length > 0}
    <div class="flex shrink-0 items-center gap-2 sm:row-span-2">
      <button type="button" class="btn" disabled={check.isPending} onclick={() => check.mutate()}>
        {check.isPending ? "Checking…" : "Check for Updates"}
      </button>
      <a class="btn btn-primary" href="/stacks/add">Add Stack</a>
    </div>
    <ul class="col-span-2 flex flex-wrap gap-x-4 text-muted sm:col-span-1" aria-label="Summary">
      {#each summary as fact (fact)}<li>{fact}</li>{/each}
    </ul>
  {:else}
    <p class="col-span-2 text-muted">Service stacks managed on this host.</p>
  {/if}
</div>

<div class="mt-4 border-b border-line">
  <div role="tablist" aria-label="Stacks" class="tab-strip -mb-px flex min-w-0 items-center gap-5">
  <button
    bind:this={installedTab}
    id="tab-installed"
    type="button"
    role="tab"
    aria-selected={activeTab === "installed"}
    aria-controls="panel-installed"
    onclick={() => (activeTab = "installed")}
    onkeydown={onTabKeydown}
    class="inline-flex shrink-0 items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'installed'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Installed</span>
    {#if list.length > 0}
      <span
        class="rounded-full px-1.5 py-0.5 text-xs tabular-nums {activeTab === 'installed'
          ? 'bg-accent-soft text-accent'
          : 'bg-sunken text-muted'}"
      >
        {list.length}
      </span>
    {/if}
  </button>
  <button
    bind:this={draftsTab}
    id="tab-drafts"
    type="button"
    role="tab"
    aria-selected={activeTab === "drafts"}
    aria-controls="panel-drafts"
    onclick={() => (activeTab = "drafts")}
    onkeydown={onTabKeydown}
    class="inline-flex shrink-0 items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'drafts'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Drafts</span>
    {#if unfinished.length > 0}
      <span
        class="rounded-full px-1.5 py-0.5 text-xs tabular-nums {activeTab === 'drafts'
          ? 'bg-accent-soft text-accent'
          : 'bg-sunken text-muted'}"
      >
        {unfinished.length}
      </span>
    {/if}
  </button>
  </div>
</div>

{#if activeTab === "installed"}
  <div id="panel-installed" role="tabpanel" aria-labelledby="tab-installed">
    {#if ready > 0}
      <div
        role="status"
        class="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-accent/40 bg-accent-soft px-4 py-2.5"
      >
        <p class="font-medium text-fg">
          {ready} {ready === 1 ? "stack update is ready." : "stack updates are ready."}
        </p>
        <button
          type="button"
          class="btn btn-primary btn-sm"
          disabled={updateAll.isPending || anyBusy}
          title={anyBusy ? "A stack is busy." : undefined}
          onclick={() => updateAll.mutate()}
        >
          Update {ready} {ready === 1 ? "Stack" : "Stacks"}
        </button>
      </div>
    {/if}

    {#if stacks.data && list.length > 0}
      <div class="mt-4 flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:gap-x-3">
        <label class="relative flex min-w-0 items-center sm:max-w-md sm:flex-1">
          <Search class="pointer-events-none absolute left-2.5 size-4 text-muted" aria-hidden="true" />
          <input
            type="search"
            class="input h-9 py-0 pl-8"
            placeholder="Search stacks or services"
            aria-label="Search stacks or services"
            bind:value={query}
          />
        </label>
        <div class="flex shrink-0 items-center justify-between gap-2 sm:ml-auto sm:justify-end">
          <div role="group" aria-label="Stacks View" class="inline-flex h-9 shrink-0 overflow-hidden rounded-md border border-line">
            <button
              type="button"
              aria-pressed={stacksView.view === "minimal"}
              onclick={() => setStacksView("minimal")}
              class="btn h-full gap-1 rounded-none border-0 px-2 py-0 sm:gap-1.5 sm:px-3 focus-visible:-outline-offset-2 {stacksView.view === 'minimal' ? 'bg-accent-soft text-accent hover:bg-accent-soft' : ''}"
            >
              <LayoutGrid class="size-3.5 shrink-0" aria-hidden="true" /><span>Minimal</span>
            </button>
            <button
              type="button"
              aria-pressed={stacksView.view === "detailed"}
              onclick={() => setStacksView("detailed")}
              class="btn h-full gap-1 rounded-none border-y-0 border-r-0 px-2 py-0 sm:gap-1.5 sm:px-3 focus-visible:-outline-offset-2 {stacksView.view === 'detailed' ? 'bg-accent-soft text-accent hover:bg-accent-soft' : ''}"
            >
              <Rows3 class="size-3.5 shrink-0" aria-hidden="true" /><span>Detailed</span>
            </button>
            <button
              type="button"
              aria-pressed={stacksView.view === "grid"}
              onclick={() => setStacksView("grid")}
              class="btn h-full gap-1 rounded-none border-y-0 border-r-0 px-2 py-0 sm:gap-1.5 sm:px-3 focus-visible:-outline-offset-2 {stacksView.view === 'grid' ? 'bg-accent-soft text-accent hover:bg-accent-soft' : ''}"
            >
              <ListTree class="size-3.5 shrink-0" aria-hidden="true" /><span>Grid</span>
            </button>
          </div>
          <RowMenu name="Stacks" items={menu} vertical />
        </div>
      </div>
    {/if}

    {#if error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {/if}
    {#if waitingStacks.length > 0}
      {@const arrayName = waitingStacks[0]?.app_data?.array || "storage"}
      <p role="alert" class="mt-4 rounded-md bg-warn-soft px-3 py-2 text-warn">
        {waitingStacks.length} {waitingStacks.length === 1 ? "stack is" : "stacks are"} waiting for {arrayName}.
        <a class="underline" href="/storage">Go to Storage</a>
      </p>
    {/if}
    {#if readOnlyStacks.length > 0}
      {@const arrayName = readOnlyStacks[0]?.app_data?.array || "storage"}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">
        {readOnlyStacks.length} {readOnlyStacks.length === 1 ? "stack stopped" : "stacks stopped"}: {arrayName} is read-only.
        <a class="underline" href="/storage">Go to Storage</a>
      </p>
    {/if}

    <div class="mt-4">
      {#if stacks.error}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stacks.error)}</p>
      {:else if stacks.data && list.length === 0}
        <div class="flex flex-col items-center px-2 py-10 text-center sm:py-14">
          <Layers class="size-7 text-muted" aria-hidden="true" />
          <h2 class="mt-3 text-lg font-semibold">Add your first Stack</h2>
          <p class="mt-1 text-muted">Run self-hosted apps in isolated containers on this host.</p>
          <ol
            class="mt-6 grid w-full max-w-3xl grid-cols-1 divide-y divide-line overflow-hidden rounded-lg border border-line bg-surface text-left sm:grid-cols-3 sm:divide-x sm:divide-y-0"
          >
            <li class="p-4 sm:p-5">
              <Package class="size-4 text-muted" aria-hidden="true" />
              <h3 class="mt-2.5 font-semibold">1. Pick a stack</h3>
              <p class="mt-1 text-muted">Search the marketplace for an app or enter a stack repository source.</p>
            </li>
            <li class="p-4 sm:p-5">
              <ShieldCheck class="size-4 text-muted" aria-hidden="true" />
              <h3 class="mt-2.5 font-semibold">2. Review grants</h3>
              <p class="mt-1 text-muted">Approve storage paths, routes, and outbound access before installing.</p>
            </li>
            <li class="p-4 sm:p-5">
              <Play class="size-4 text-muted" aria-hidden="true" />
              <h3 class="mt-2.5 font-semibold">3. Build and run</h3>
              <p class="mt-1 text-muted">The host builds the container, wires routes, and monitors its services.</p>
            </li>
          </ol>
          <div class="mt-6 flex flex-wrap items-center justify-center gap-3">
            <a class="btn btn-primary" href="/stacks/add">Add Stack</a>
            <button type="button" class="link cursor-pointer px-2 py-1 font-medium" onclick={() => (restoring = true)}>
              Restore Stacks
            </button>
          </div>
        </div>
      {:else if stacks.data && shown.length === 0}
        {#if !query.trim() && stacksView.hideStopped}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
            <p>All stacks are stopped.</p>
            <button type="button" class="btn btn-sm" onclick={() => setHideStopped(false)}>Show Stopped Stacks</button>
          </div>
        {:else}
          <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No stack matches the search.</p>
        {/if}
      {:else if stacks.data}
        {#if stacksView.view === "grid"}
          <StacksTable stacks={shown} services={services.data ?? []} routes={routes.data} />
        {:else}
          <StackGrid stacks={shown} services={services.data ?? []} routes={routes.data} view={stacksView.view} />
        {/if}
      {:else}
        <p class="text-muted">Loading…</p>
      {/if}
    </div>
  </div>
{:else}
  <div id="panel-drafts" role="tabpanel" aria-labelledby="tab-drafts" class="mt-4">
    {#if drafts.error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(drafts.error)}</p>
    {:else if !drafts.data}
      <p class="text-muted">Loading…</p>
    {:else if unfinished.length === 0}
      <div class="flex flex-col items-center rounded-lg border border-line bg-surface px-4 py-10 text-center">
        <FileCode class="size-6 text-muted" aria-hidden="true" />
        <h2 class="mt-3 font-semibold">No drafts in progress</h2>
        <p class="mt-1 text-muted">Write a stack in the editor or fork an installed stack.</p>
        <div class="mt-4">
          <a class="btn {list.length === 0 ? 'btn-primary' : ''}" href="/stacks/add">Create Draft</a>
        </div>
      </div>
    {:else}
      <div class="overflow-hidden rounded-lg border border-line bg-surface">
        <ul class="divide-y divide-line">
          {#each unfinished as d (d.name)}
            <li class="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
              <div class="min-w-0">
                <a class="link font-semibold" href="/stacks/drafts/{encodeURIComponent(d.name)}">{d.name}</a>
                {#if d.forked_from}
                  <p class="mt-0.5 truncate text-xs text-muted" title={d.forked_from}>Forked from {d.forked_from}</p>
                {/if}
              </div>
              <div class="flex shrink-0 items-center gap-3">
                <span class="text-xs text-muted" title={d.saved_at ? dateTime(d.saved_at) : undefined}>Saved {ago(d.saved_at)}</span>
                <a class="btn btn-sm" href="/stacks/drafts/{encodeURIComponent(d.name)}">Open</a>
              </div>
            </li>
          {/each}
        </ul>
      </div>
      <div class="mt-4">
        <a class="btn {list.length === 0 ? 'btn-primary' : ''}" href="/stacks/add">Create Draft</a>
      </div>
    {/if}
  </div>
{/if}

{#if backingUp}<BackupStacksDialog onClose={() => (backingUp = false)} />{/if}
{#if restoring}<RestoreStacksDialog onClose={() => (restoring = false)} />{/if}
