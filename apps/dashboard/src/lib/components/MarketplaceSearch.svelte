<script lang="ts">
  import { createQuery, keepPreviousData } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { describe, type Marketplace, type MarketplaceSearchApp } from "#lib/api/client.ts";
  import { fetchMarketplaces, keys, searchMarketplaces } from "#lib/api/queries.ts";
  import { marketplaceAppKey, marketplaceIcon, upstreamHost } from "#lib/marketplace.ts";
  import Help from "./Help.svelte";
  import Pill from "./Pill.svelte";
  import RowMenu, { type MenuItem } from "./RowMenu.svelte";
  import StackIcon from "./StackIcon.svelte";
  import StatusMark from "./StatusMark.svelte";

  interface Props {
    /** Current search input value, owned by the page so Back preserves it. */
    query: string;
    onQueryChange: (q: string) => void;
    /** True while an Add is in flight. */
    working: boolean;
    /** Row key currently being read by Add, if any. */
    addingKey: string | null;
    onAdd: (app: MarketplaceSearchApp) => void;
    onOpenMarketplaces: () => void;
  }

  let {
    query,
    onQueryChange,
    working,
    addingKey,
    onAdd,
    onOpenMarketplaces,
  }: Props = $props();

  let debounced = $state(untrack(() => query.trim()));
  $effect(() => {
    const trimmed = query.trim();
    if (trimmed === debounced) return;
    const t = setTimeout(() => {
      debounced = trimmed;
    }, 150);
    return () => clearTimeout(t);
  });

  const marketplaces = createQuery(() => ({
    queryKey: keys.marketplaces,
    queryFn: fetchMarketplaces,
  }));

  const search = createQuery(() => ({
    queryKey: keys.marketplaceSearch(debounced),
    queryFn: () => searchMarketplaces(debounced),
    placeholderData: keepPreviousData,
  }));

  const hasQuery = $derived(debounced !== "");
  const results = $derived(search.data ?? []);
  const mpList = $derived<Marketplace[]>(marketplaces.data ?? []);
  const neverFetchedFailed = $derived(mpList.filter((m) => m.state === "failed" && !m.fetched_at));

  type Problem = NonNullable<MarketplaceSearchApp["problem"]>;

  /** The state word for a stack that cannot be added, and its help. */
  const problems: Record<Problem, { word: string; help: string }> = {
    manifest_too_new: { word: "needs newer host", help: "Needs a newer homelab-ngx. Update the host to add it." },
    invalid_manifest: { word: "invalid manifest", help: "Its homelab-stack.json fails this host's checks." },
    no_manifest: { word: "no manifest", help: "The repository has no homelab-stack.json." },
    fetch_failed: { word: "fetch failed", help: "The repository could not be read." },
  };

  function rowMenuItems(app: MarketplaceSearchApp): MenuItem[] {
    const items: MenuItem[] = [];
    if (upstreamHost(app.upstream) && app.upstream) {
      const url = app.upstream;
      items.push({
        label: "Open Website",
        onSelect: () => {
          window.open(url, "_blank", "noopener,noreferrer");
        },
      });
    }
    const repoUrl = app.source_parts.web_url;
    if (repoUrl) {
      items.push({
        label: "Open Repository",
        onSelect: () => {
          window.open(repoUrl, "_blank", "noopener,noreferrer");
        },
      });
    }
    return items;
  }
</script>

<!-- What the daemon says of the stack on this host: the marketplace features
     it, it cannot be added and why, or how many stacks have its repo. -->
{#snippet stateBadge(app: MarketplaceSearchApp)}
  <span class="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
    {#if app.featured}
      <Pill tone="info">Featured</Pill>
    {/if}
    {#if app.problem}
      {@const p = problems[app.problem]}
      <span class="inline-flex flex-wrap items-center gap-x-1.5 gap-y-1 text-sm font-normal lowercase">
        <StatusMark tone="warn" />
        <Help label={p.word} title={app.problem_detail} class="whitespace-nowrap">
          {p.help}
          {#if app.problem_detail}
            <span class="mt-1 block">{app.problem_detail}</span>
          {/if}
        </Help>
      </span>
    {:else if app.installed > 0}
      <Pill tone="ok">Installed{app.installed > 1 ? ` (${app.installed})` : ""}</Pill>
    {/if}
  </span>
{/snippet}

<div class="mt-4 flex flex-wrap items-center gap-2">
  <input
    class="input min-w-0 flex-1"
    type="search"
    value={query}
    oninput={(e) => onQueryChange(e.currentTarget.value)}
    placeholder="Search apps"
    aria-label="Search Apps"
    autocomplete="off"
    spellcheck="false"
  />
  <button type="button" class="btn" onclick={onOpenMarketplaces}>Manage Marketplaces</button>
</div>

{#if neverFetchedFailed.length > 0}
  <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">
    {neverFetchedFailed.map((m) => m.name).join(", ")} could not be fetched.
    <button
      type="button"
      class="ml-1 underline hover:no-underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      onclick={onOpenMarketplaces}
    >
      Manage Marketplaces
    </button>
  </p>
{/if}

{#if search.isError}
  <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(search.error)}</p>
{:else if search.isPending && !search.data}
  <p class="mt-3 text-muted">Loading…</p>
{:else if results.length === 0}
  <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
    {#if hasQuery}
      No app matches “{debounced}”.
    {:else if marketplaces.isSuccess && mpList.length === 0}
      No marketplaces are added. Add one under Manage Marketplaces.
    {:else}
      No apps are listed. A marketplace lists its apps once it is fetched.
    {/if}
  </p>
{:else}
  <div class="relative mt-3 overflow-x-auto rounded-lg border border-line bg-surface">
    <table class="w-full border-collapse text-left">
      <thead>
        <tr class="border-b border-line bg-sunken">
          <th scope="col" class="label px-3 py-2">App</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Description</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Source</th>
          <th scope="col" class="label px-3 py-2 max-sm:hidden">State</th>
          <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each results as app (marketplaceAppKey(app))}
          {@const key = marketplaceAppKey(app)}
          {@const repoUrl = app.source_parts.web_url}
          {@const source = app.source_parts.folder ? `${app.source_parts.name} · ${app.source_parts.folder}` : app.source_parts.name}
          <tr class="border-b border-line last:border-0">
            <td class="max-w-44 px-3 py-2 max-sm:w-full max-sm:max-w-0">
              <span class="flex min-w-0 items-center gap-2">
                <StackIcon src={marketplaceIcon(app.icon)} name={app.label} size="sm" />
                <span class="min-w-0 flex-1">
                  <span class="block truncate font-semibold" title={app.label}>{app.label}</span>
                  {#if app.stack_apps > 1}
                    <span class="block truncate text-xs text-muted">
                      Stack
                      {#if repoUrl}
                        <a
                          href={repoUrl}
                          target="_blank"
                          rel="noopener noreferrer nofollow"
                          class="rounded text-muted underline decoration-line underline-offset-2 hover:text-accent hover:decoration-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                        >{app.stack}</a>
                      {:else}
                        {app.stack}
                      {/if}
                    </span>
                  {/if}
                  {#if app.description}
                    <span class="mt-0.5 block truncate text-xs text-muted md:hidden" title={app.description}>
                      {app.description}
                    </span>
                  {/if}
                  <span class="mt-1 block sm:hidden">
                    {@render stateBadge(app)}
                  </span>
                </span>
              </span>
            </td>
            <td class="max-w-52 truncate px-3 py-2 text-muted max-md:hidden lg:max-w-72" title={app.description || undefined}>
              {app.description}
            </td>
            <td class="max-w-36 truncate px-3 py-2 text-muted max-md:hidden lg:max-w-44" title={source}>
              {source}
            </td>
            <td class="px-3 py-2 whitespace-nowrap max-sm:hidden">
              {@render stateBadge(app)}
            </td>
            <td class="px-3 py-2 text-right whitespace-nowrap">
              <span class="inline-flex items-center gap-1.5">
                {#if !app.problem}
                  <button type="button" class="btn btn-sm" disabled={working} onclick={() => onAdd(app)}>
                    {addingKey === key ? "Reading…" : "Add"}
                  </button>
                {/if}
                <RowMenu name={app.label} items={rowMenuItems(app)} />
              </span>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}
