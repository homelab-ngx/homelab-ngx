<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { LayoutGrid, ListTree, Rows3, Search } from "@lucide/svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import { busy, fetchDrafts, keys, markStale, routesQuery, servicesQuery, stacksQuery } from "#lib/api/queries.ts";
  import BackupStacksDialog from "#lib/components/BackupStacksDialog.svelte";
  import Help from "#lib/components/Help.svelte";
  import RestoreStacksDialog from "#lib/components/RestoreStacksDialog.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import StackGrid from "#lib/components/StackGrid.svelte";
  import StacksTable from "#lib/components/StacksTable.svelte";
  import { ago } from "#lib/format.ts";
  import { isStoppedStack, servicesOf, shortName } from "#lib/stacks.ts";
  import { setHideStopped, setStacksView, stacksView } from "#lib/stacksView.svelte.ts";

  let backingUp = $state(false);
  let restoring = $state(false);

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
      label: check.isPending ? "Checking…" : "Check for Updates",
      disabled: check.isPending,
      onSelect: (): void => {
        check.mutate();
      },
    },
    {
      label: ready > 0 ? `Update ${ready} Stack${ready === 1 ? "" : "s"}` : "Update Stacks",
      disabled: ready === 0 || updateAll.isPending || anyBusy,
      title: ready === 0 ? "No approved updates are ready." : anyBusy ? "A stack is busy." : undefined,
      onSelect: (): void => {
        updateAll.mutate();
      },
    },
    {
      label: "Backup Stacks…",
      separatorBefore: true,
      onSelect: (): void => {
        backingUp = true;
      },
    },
    {
      label: "Restore Stacks…",
      disabled: anyBusy,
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
  <h1 class="text-xl font-semibold">
    <Help label="Stacks">
      Each stack runs its services in an isolated system. Updates that change grants or routes wait for approval on the stack's page; ready updates run together from the actions menu.
    </Help>
  </h1>
  <a class="btn btn-primary shrink-0 sm:row-span-2" href="/stacks/add">Add Stack</a>
  <ul class="col-span-2 flex flex-wrap gap-x-4 text-muted sm:col-span-1" aria-label="Summary">
    {#each summary as fact (fact)}<li>{fact}</li>{/each}
  </ul>
</div>

{#if stacks.data && list.length > 0}
  <div class="mt-4 flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:gap-x-3">
    <label class="relative flex min-w-0 items-center sm:flex-[1_1_18rem]">
      <Search class="pointer-events-none absolute left-2.5 size-4 text-muted" aria-hidden="true" />
      <input
        type="search"
        class="input h-9 py-0 pl-8"
        placeholder="Search stacks or services"
        aria-label="Search stacks or services"
        bind:value={query}
      />
    </label>
    <div class="flex items-center gap-2 sm:contents">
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
      <div class="ml-auto flex shrink-0 items-center gap-1.5 sm:gap-2">
        <RowMenu name="Stacks" items={menu} vertical />
      </div>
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

{#if unfinished.length}
  <section aria-labelledby="drafts-h" class="mt-4 rounded-lg border border-dashed border-line px-3 py-2">
    <h2 id="drafts-h" class="label">Drafts</h2>
    <ul class="mt-1 flex flex-wrap gap-x-4 gap-y-1">
      {#each unfinished as d (d.name)}
        <li>
          <a class="link" href="/stacks/drafts/{d.name}">{d.name}</a>
          <span class="text-xs text-muted">Saved {ago(d.saved_at)}</span>
        </li>
      {/each}
    </ul>
  </section>
{/if}

<div class="mt-4">
  {#if stacks.error}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stacks.error)}</p>
  {:else if stacks.data && stacks.data.length === 0}
    <div class="card text-center">
      <p>No stacks are installed.</p>
      <div class="mt-3 flex justify-center gap-2">
        <a class="btn btn-primary" href="/stacks/add">Add Stack</a>
        <button type="button" class="btn" onclick={() => (restoring = true)}>Restore Stacks</button>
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
  {#if backingUp}<BackupStacksDialog onClose={() => (backingUp = false)} />{/if}
  {#if restoring}<RestoreStacksDialog onClose={() => (restoring = false)} />{/if}
</div>
