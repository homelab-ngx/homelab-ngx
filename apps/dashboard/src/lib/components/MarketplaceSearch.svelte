<script lang="ts">
  import { createQuery, keepPreviousData } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { describe, type Marketplace, type MarketplaceSearchStack } from "#lib/api/client.ts";
  import { fetchMarketplaces, keys, searchMarketplaces } from "#lib/api/queries.ts";
  import {
    githubRepoHref,
    marketplaceIcon,
    marketplaceServiceLabel,
    marketplaceSourceLabel,
    marketplaceStackState,
    shownServices,
    upstreamHost,
  } from "#lib/marketplace.ts";
  import Help from "./Help.svelte";
  import Pill from "./Pill.svelte";
  import RowMenu, { type MenuItem } from "./RowMenu.svelte";
  import StackIcon from "./StackIcon.svelte";
  import StatusMark from "./StatusMark.svelte";

  interface Props {
    /** Current search input value, owned by the page so Back preserves it. */
    query: string;
    onQueryChange: (q: string) => void;
    /** True while an Add or Continue action is in flight. */
    working: boolean;
    /** Source currently being read by Add, if any. */
    addingSource: string | null;
    onAdd: (stack: MarketplaceSearchStack) => void;
    onContinue: (stackName: string, source: string) => void;
    onAddAnotherName: (stack: MarketplaceSearchStack) => void;
    onOpenMarketplaces: () => void;
  }

  let {
    query,
    onQueryChange,
    working,
    addingSource,
    onAdd,
    onContinue,
    onAddAnotherName,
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

  function rowMenuItems(st: MarketplaceSearchStack): MenuItem[] {
    const items: MenuItem[] = [];
    const repoUrl = githubRepoHref(st.source);
    if (repoUrl) {
      items.push({
        label: "Open repository",
        onSelect: () => {
          window.open(repoUrl, "_blank", "noopener,noreferrer");
        },
      });
    }
    if (st.readable) {
      items.push({
        label: "Add under another name",
        disabled: working,
        onSelect: () => onAddAnotherName(st),
      });
    }
    return items;
  }
</script>

<div class="mt-4 flex flex-wrap items-center gap-2">
  <input
    class="input min-w-0 flex-1"
    type="search"
    value={query}
    oninput={(e) => onQueryChange(e.currentTarget.value)}
    placeholder="Search services"
    aria-label="Search"
    autocomplete="off"
    spellcheck="false"
  />
  <button type="button" class="btn" onclick={onOpenMarketplaces}>Marketplaces</button>
</div>

{#if neverFetchedFailed.length > 0}
  <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">
    {neverFetchedFailed.map((m) => m.name).join(", ")} could not be fetched.
    <button
      type="button"
      class="ml-1 underline hover:no-underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      onclick={onOpenMarketplaces}
    >
      Marketplaces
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
      No stack has a service matching “{debounced}”.
    {:else if marketplaces.isSuccess && mpList.length === 0}
      No marketplaces. Add one under Marketplaces.
    {:else}
      No stacks yet. A marketplace lists them once it is fetched.
    {/if}
  </p>
{:else}
  <div class="relative mt-3 overflow-x-auto rounded-lg border border-line bg-surface">
    <table class="w-full border-collapse text-left">
      <thead>
        <tr class="border-b border-line bg-sunken">
          <th scope="col" class="label px-3 py-2">Name</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Description</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Services</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Source</th>
          <th scope="col" class="label px-3 py-2">State</th>
          <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each results as st (st.source)}
          {@const state = marketplaceStackState(st)}
          {@const svcInfo = shownServices(st, hasQuery)}
          {@const allLabels = st.services.map(marketplaceServiceLabel).join(" · ")}
          <tr class="border-b border-line last:border-0">
            <td class="px-3 py-2 whitespace-nowrap">
              <span class="inline-flex items-center gap-2">
                <StackIcon src={marketplaceIcon(st.icon)} name={st.name} size="sm" />
                <span class="font-semibold">{st.name}</span>
              </span>
            </td>
            <td class="max-w-44 truncate px-3 py-2 text-muted max-md:hidden lg:max-w-52" title={st.description || undefined}>
              {st.description ?? ""}
            </td>
            <td
              class="max-w-36 truncate px-3 py-2 text-muted max-md:hidden lg:max-w-40"
              title={!hasQuery && allLabels ? allLabels : undefined}
            >
              {#if hasQuery}
                {svcInfo.hiddenCount > 0 ? `${svcInfo.hiddenCount} more` : ""}
              {:else}
                {allLabels}
              {/if}
            </td>
            <td
              class="max-w-40 truncate px-3 py-2 text-muted max-md:hidden lg:max-w-48"
              title={marketplaceSourceLabel(st.source)}
            >
              {marketplaceSourceLabel(st.source)}
            </td>
            <td class="min-w-32 px-3 py-2">
              {#if state === "available"}
                <Pill tone="idle">available</Pill>
              {:else if state === "added"}
                <Pill tone="info">added</Pill>
              {:else if state === "installed"}
                <Pill tone="ok">installed</Pill>
              {:else}
                <span class="inline-flex flex-wrap items-center gap-x-1.5 gap-y-1 text-sm font-normal lowercase">
                  <StatusMark tone="warn" />
                  <Help label="needs update" class="whitespace-nowrap">Needs a newer homelab-ngx. Update the host to add it.</Help>
                </span>
              {/if}
            </td>
            <td class="px-3 py-2 text-right whitespace-nowrap">
              <span class="inline-flex items-center gap-1.5">
                {#if state === "available"}
                  <button type="button" class="btn btn-sm" disabled={working} onclick={() => onAdd(st)}>
                    {addingSource === st.source ? "Reading…" : "Add"}
                  </button>
                {:else if state === "added" && st.installed}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={working}
                    onclick={() => onContinue(st.installed!.name, st.source)}
                  >
                    Continue
                  </button>
                {:else if state === "installed"}
                  <button
                    type="button"
                    class="btn btn-sm max-sm:hidden"
                    disabled={working}
                    onclick={() => onAddAnotherName(st)}
                  >
                    Add under another name
                  </button>
                {/if}
                <RowMenu name={st.name} items={rowMenuItems(st)} />
              </span>
            </td>
          </tr>
          {#if hasQuery}
            {#each svcInfo.shown as svc (svc.unit)}
              {@const svcLabel = marketplaceServiceLabel(svc)}
              {@const host = upstreamHost(svc.upstream)}
              <tr class="border-b border-line bg-sunken last:border-0">
                <td class="py-1.5 pr-3 pl-10 max-md:pl-8">
                  <span class="flex min-w-0 items-center gap-2">
                    <StackIcon src={marketplaceIcon(svc.icon)} name={svcLabel} size="sm" />
                    <span class="min-w-0 truncate">{svcLabel}</span>
                  </span>
                  {#if svc.description}
                    <span class="mt-0.5 block max-w-56 truncate pl-7 text-xs text-muted md:hidden" title={svc.description}>
                      {svc.description}
                    </span>
                  {/if}
                </td>
                <td class="max-w-44 truncate px-3 py-1.5 text-muted max-md:hidden lg:max-w-52" title={svc.description || undefined}>
                  {svc.description ?? ""}
                </td>
                <td class="px-3 py-1.5 max-md:hidden"></td>
                <td class="px-3 py-1.5 whitespace-nowrap max-md:hidden">
                  {#if host && svc.upstream}
                    <a
                      href={svc.upstream}
                      target="_blank"
                      rel="noopener noreferrer nofollow"
                      class="inline-flex items-center gap-1 rounded border border-line bg-surface px-1.5 text-xs whitespace-nowrap text-fg hover:border-accent hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                    >
                      {host} <span aria-hidden="true">↗</span>
                    </a>
                  {/if}
                </td>
                <td class="px-3 py-1.5"></td>
                <td class="px-3 py-1.5"></td>
              </tr>
            {/each}
          {/if}
        {/each}
      </tbody>
    </table>
  </div>
{/if}
