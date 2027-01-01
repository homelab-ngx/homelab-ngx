<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ExternalLink, Play, RefreshCw, RotateCcw, Square, SquareTerminal } from "@lucide/svelte";
  import { setContext, type Snippet } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { busy, keys, markStale, routesQuery, stackQuery } from "#lib/api/queries.ts";
  import ForceUpdateDialog, { forceUpdateItems } from "#lib/components/ForceUpdateDialog.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RenameStack from "#lib/components/RenameStack.svelte";
  import ResetAppDataDialog from "#lib/components/ResetAppDataDialog.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import StackIconTip from "#lib/components/StackIconTip.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import UpdateChip from "#lib/components/UpdateChip.svelte";
  import { hostRouteLinks } from "#lib/routes.ts";
  import { openShellWindow } from "#lib/shell.ts";
  import { StackChecks } from "#lib/stackChecks.svelte.ts";
  import { routeLinks, setupUnfinished, stackMark, stackTitle, storageBlocked } from "#lib/stacks.ts";

  let { children }: { children: Snippet } = $props();

  const name = $derived(page.params.name ?? "");
  const client = useQueryClient();
  const stack = createQuery(() => stackQuery(name));
  const routes = createQuery(() => routesQuery());

  const base = $derived(`/stacks/${name}`);
  const normalizedPath = $derived(page.url.pathname.replace(/\/$/, "") || "/");
  const onOverview = $derived(normalizedPath === base);

  const tabs = $derived([
    { href: base, label: "Overview" },
    { href: `${base}/logs`, label: "Logs" },
    { href: `${base}/settings`, label: "Settings" },
    { href: `${base}/access`, label: "Network & Grants" },
    { href: `${base}/source`, label: "Source Code" },
  ]);
  /** Settings carries a warn mark while a value is missing. */
  const needsValues = $derived(stack.data ? !stack.data.variables_ready : false);
  const title = $derived(stack.data ? stackTitle(stack.data) : name);
  const updateBandShown = $derived(
    Boolean(onOverview && stack.data && stack.data.update_state !== "up_to_date" && stack.data.generation > 0 && !busy(stack.data)),
  );
  const links = $derived(
    stack.data
      ? routes.data !== undefined
        ? hostRouteLinks(routes.data, stack.data.name)
        : routeLinks(stack.data.approved, stack.data.declined_grants)
      : [],
  );
  const routesDim = $derived(stack.data ? !stack.data.running || stack.data.frozen : false);
  /** Active routes, non-route approved grants, stack links, and added outbound rules. */
  const accessCount = $derived.by(() => {
    const s = stack.data;
    if (!s) return 0;
    const declined = new Set(s.declined_grants ?? []);
    const grants = (s.approved?.grants ?? []).filter((g) => g.kind !== "route" && !declined.has(g.key)).length;
    return links.length + grants + (s.links?.length ?? 0) + (s.added_egress?.length ?? 0);
  });

  let actionError = $state<{ stack: string; message: string } | null>(null);
  const shownError = $derived(actionError?.stack === name ? actionError.message : "");
  let removeError = $state("");
  let removing = $state(false);
  let renaming = $state(false);
  let resetting = $state(false);
  /** The stack whose Force Update dialog is open. */
  let forcing = $state("");
  const checks = new StackChecks(client);
  const checking = $derived(checks.checking(name));
  const checkError = $derived(checks.error(name));

  const refresh = () => markStale(client);
  const path = () => ({ params: { path: { name } } });
  const op = (fn: () => Promise<Stack>) =>
    createMutation(() => ({
      mutationFn: fn,
      onMutate: () => (actionError = null),
      onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
      onError: (e: unknown) => (actionError = { stack: name, message: describe(e) }),
      onSettled: refresh,
    }));

  const start = op(() => call<Stack>(api.POST("/stacks/{name}/start", path())));
  const stop = op(() => call<Stack>(api.POST("/stacks/{name}/stop", path())));
  const restart = op(() => call<Stack>(api.POST("/stacks/{name}/restart", path())));
  const freeze = op(() => call<Stack>(api.POST("/stacks/{name}/freeze", path())));
  const thaw = op(() => call<Stack>(api.POST("/stacks/{name}/thaw", path())));
  const remove = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/stacks/{name}", path())),
    onMutate: () => (removeError = ""),
    onError: (e: unknown) => (removeError = describe(e)),
    onSuccess: async () => {
      removing = false;
      // Leave first: this layout's queries would ask for the stack that is gone.
      await goto("/stacks");
      client.removeQueries({ queryKey: keys.stack(name) });
      client.removeQueries({ queryKey: keys.updates(name) });
      await refresh();
    },
  }));

  let overviewBusy = $state.raw<() => boolean>(() => false);
  const layoutPending = $derived(
    start.isPending || stop.isPending || restart.isPending || freeze.isPending || thaw.isPending || remove.isPending,
  );
  const working = $derived(layoutPending || overviewBusy() || (stack.data ? busy(stack.data) : false));

  setContext("homelab:stack-detail", {
    get working() {
      return layoutPending;
    },
    bindOverviewBusy(fn: () => boolean) {
      overviewBusy = fn;
      return () => {
        if (overviewBusy === fn) overviewBusy = () => false;
      };
    },
  });

  /** Why Reset App Data is unavailable for s now. */
  function resetBlocked(s: Stack): string {
    if (working) return "The stack is busy.";
    if (s.frozen) return "Thaw the stack first.";
    if (s.app_data?.state !== "ready") return "The stack's app data is unavailable.";
    return "";
  }

  function resetTitle(s: Stack): string | undefined {
    const blocked = resetBlocked(s);
    if (blocked) return blocked;
    if (s.reset_app_data && s.reset_app_data.folders.length === 0) {
      return "No data folders declared. Browse Stack Directories instead.";
    }
    return undefined;
  }

  /** The header overflow menu: Freeze when running, Force Update, Rename, Reset App Data, and Remove last. */
  function menu(s: Stack) {
    return [
      ...(s.running && !s.frozen ? [{ label: "Freeze", disabled: working, onSelect: () => freeze.mutate() }] : []),
      ...forceUpdateItems(s, working, checking, () => (forcing = s.name)),
      { label: "Rename Stack", onSelect: () => (renaming = true) },
      ...(s.generation > 0 && !s.invalid && s.reset_app_data
        ? [
            {
              label: "Reset App Data",
              danger: true,
              disabled: working || s.frozen || s.app_data?.state !== "ready",
              title: resetTitle(s),
              onSelect: () => (resetting = true),
            },
          ]
        : []),
      {
        label: "Remove Stack",
        danger: true,
        disabled: working,
        onSelect: () => {
          removeError = "";
          removing = true;
        },
      },
    ];
  }

  /** The host directories a removal leaves alone: the path variables' values and the added folders. */
  function keptPaths(s: Stack): string[] {
    const chosen = s.variables.filter((v) => v.kind === "path" && v.value).map((v) => v.value!);
    const added = (s.folders ?? []).map((f) => f.path);
    return [...new Set([...chosen, ...added])];
  }

  let tabsEl = $state<HTMLDivElement | undefined>();
  $effect(() => {
    const currentPath = normalizedPath;
    if (!tabsEl || !currentPath) return;
    tabsEl.querySelector<HTMLElement>('a[aria-current="page"]')?.scrollIntoView?.({
      inline: "nearest",
      block: "nearest",
    });
  });
</script>

<p class="text-xs text-muted"><a class="link" href="/stacks">Stacks</a> /</p>

<header class="mt-2 flex flex-wrap items-start justify-between gap-3">
  <div class="flex min-w-0 items-start gap-3">
    {#if stack.data}
      <StackIconTip stack={stack.data} size="md" />
    {/if}
    <div class="min-w-0">
      <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
        <h1 id="stack-h" class="truncate text-2xl md:text-3xl leading-tight font-semibold tracking-tight">{title}</h1>
        {#if stack.data}
          {@const mark = stackMark(stack.data)}
          <Pill tone={mark.tone}>{mark.label}</Pill>
          {#if checks.upToDate(stack.data)}
            <span role="status" class="inline-flex"><Pill tone="ok">Up to date</Pill></span>
          {:else if !updateBandShown}
            <UpdateChip stack={stack.data} />
          {/if}
        {/if}
      </div>
      {#if stack.data && (links.length > 0 || (stack.data.app_versions?.length ?? 0) > 0)}
        <div class="mt-1.5 flex flex-wrap items-center gap-x-2.5 gap-y-1.5">
          {#if links.length > 0}
            <ul class="flex flex-wrap items-center gap-1.5" aria-label="Web routes">
              {#each links as l (l)}
                <li>
                  <a
                    href={l}
                    target="_blank"
                    rel="noreferrer"
                    class="inline-flex min-h-7 items-center gap-1.5 rounded-md border border-accent/35 bg-accent-soft px-2 py-0.5 text-xs font-medium text-accent transition-colors hover:border-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {routesDim
                      ? 'opacity-60'
                      : ''}"
                  >
                    <span>{l.slice(8)}</span><ExternalLink class="size-3 shrink-0" aria-hidden="true" />
                  </a>
                </li>
              {/each}
            </ul>
          {/if}
          {#if stack.data.app_versions?.length}
            <span class="text-xs text-muted tabular-nums">
              Runs {stack.data.app_versions.map((a) => `${a.name} ${a.version}`).join(", ")}
            </span>
          {/if}
        </div>
      {/if}
    </div>
  </div>

  {#if stack.data}
    {@const s = stack.data}
    <div class="flex flex-wrap items-center gap-2">
      {#if s.frozen}
        <button type="button" class="btn btn-primary" disabled={working} onclick={() => thaw.mutate()}>
          <Play class="size-3.5" aria-hidden="true" />Thaw
        </button>
        <button type="button" class="btn" disabled={working} onclick={() => stop.mutate()}>
          <Square class="size-3.5" aria-hidden="true" />Stop
        </button>
      {:else if s.running}
        <button type="button" class="btn" disabled={working} onclick={() => restart.mutate()}>
          <RotateCcw class="size-3.5" aria-hidden="true" />Restart
        </button>
        <button type="button" class="btn" disabled={working} onclick={() => stop.mutate()}>
          <Square class="size-3.5" aria-hidden="true" />Stop
        </button>
        <button type="button" class="btn" onclick={() => openShellWindow(name)}>
          <SquareTerminal class="size-3.5" aria-hidden="true" />Shell
        </button>
      {:else if setupUnfinished(s)}
        <a class="btn btn-primary" href="/stacks/add?stack={encodeURIComponent(s.name)}">Continue Setup</a>
        <button
          type="button"
          class="btn"
          disabled={working}
          onclick={() => {
            removeError = "";
            removing = true;
          }}
        >
          Remove
        </button>
      {:else}
        <button type="button" class="btn btn-primary" disabled={working || !s.approved || storageBlocked(s)} onclick={() => start.mutate()}>
          <Play class="size-3.5" aria-hidden="true" />Start
        </button>
      {/if}
      {#if !setupUnfinished(s)}
        <button
          type="button"
          class="btn min-w-46 justify-center"
          disabled={working || checking}
          title={working ? "The stack is busy." : undefined}
          onclick={() => void checks.check(name)}
        >
          <RefreshCw class="size-3.5 {checking ? 'motion-safe:animate-spin' : ''}" aria-hidden="true" />{checking ? "Checking…" : "Check for Updates"}
        </button>
      {/if}
      <RowMenu name={title} items={menu(s)} vertical />
    </div>
  {/if}
</header>

<!-- A stack's page is tabs, each its own address. -->
<nav aria-label="Stack" class="mt-4 border-b border-line">
  <div bind:this={tabsEl} class="tab-strip -mb-px flex min-w-0 items-stretch">
    {#each tabs as t (t.href)}
      {@const on = normalizedPath === t.href}
      <a
        href={t.href}
        aria-current={on ? "page" : undefined}
        class="flex shrink-0 items-center gap-1.5 border-b-2 px-2.5 py-2.5 font-medium whitespace-nowrap transition-colors first:pl-0 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent sm:px-3 sm:first:pl-0 {on
          ? 'border-accent text-accent'
          : 'border-transparent text-muted hover:text-fg'}"
      >
        <span>{t.label}</span>
        {#if t.label === "Settings" && needsValues}<StatusMark tone="warn" /><span class="sr-only">, needs values</span>{/if}
        {#if t.label === "Network & Grants" && accessCount > 0}
          <span class="rounded-full px-1.5 py-px text-xs tabular-nums {on ? 'bg-accent-soft text-accent' : 'bg-sunken text-muted'}">{accessCount}</span>
        {/if}
      </a>
    {/each}
  </div>
</nav>

{#if shownError}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{shownError}</p>
{/if}

{#if checkError}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">Could not check {title} for updates: {checkError}</p>
{/if}

<div class="mt-5">{@render children()}</div>

{#if stack.data}
  {@const s = stack.data}
  <Modal
    open={removing}
    onOpenChange={(o) => {
      removing = o;
      if (!o) removeError = "";
    }}
    title={`Remove Stack "${title}"`}
  >
    {@const kept = keptPaths(s)}
    <div class="space-y-3">
      <p>Deletes the stack's container, routes, firewall rules, versions and history.</p>
      {#if kept.length > 0}
        <div>
          <p>The data directory, stack variables and these host directories are retained:</p>
          <ul class="mt-1">{#each kept as p (p)}<li class="break-words">{p}</li>{/each}</ul>
        </div>
      {:else}
        <p>The data directory and stack variables are retained.</p>
      {/if}
      {#if s.running}<p class="text-warn">Stop the stack before removing it.</p>{/if}
      {#if removeError}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{removeError}</p>{/if}
    </div>
    {#snippet actions()}
      <button type="button" class="btn btn-danger" disabled={s.running || remove.isPending} onclick={() => remove.mutate()}>Remove</button>
    {/snippet}
  </Modal>

  {#if renaming}<RenameStack stack={s} onClose={() => (renaming = false)} />{/if}
  {#if forcing === s.name}<ForceUpdateDialog stack={s} onClose={() => (forcing = "")} />{/if}
  {#if resetting}<ResetAppDataDialog stack={s} onClose={() => (resetting = false)} />{/if}
{/if}
