<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Marketplace } from "#lib/api/client.ts";
  import { fetchMarketplaces, keys, markStale } from "#lib/api/queries.ts";
  import { ago, stamp } from "#lib/format.ts";
  import { marketplaceAddSource } from "#lib/marketplace.ts";
  import Help from "./Help.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";
  import RowMenu from "./RowMenu.svelte";

  interface Props {
    open: boolean;
    onOpenChange: (open: boolean) => void;
  }

  let { open, onOpenChange }: Props = $props();

  const client = useQueryClient();

  let addInput = $state("");
  /** Source waiting on the confirm step before POST /marketplaces. */
  let pendingAdd = $state<string | null>(null);
  /** Marketplace waiting on the remove confirm step. */
  let pendingRemove = $state<Marketplace | null>(null);
  let listError = $state("");
  let addError = $state("");
  let removeError = $state("");
  let adding = $state(false);
  let removing = $state(false);
  let refreshing = $state<number[]>([]);

  const marketplaces = createQuery(() => ({
    queryKey: keys.marketplaces,
    queryFn: fetchMarketplaces,
    enabled: open,
  }));

  const rows = $derived<Marketplace[]>(marketplaces.data ?? []);
  const parsedAdd = $derived(marketplaceAddSource(addInput));
  const addHint = $derived(
    addInput.trim() && !parsedAdd ? "Not a git URL. Use https://github.com/owner/repo or git@host:path" : "",
  );
  const view = $derived<"list" | "add" | "remove">(pendingAdd ? "add" : pendingRemove ? "remove" : "list");
  const isRefreshing = $derived(refreshing.length > 0);
  const busy = $derived(adding || removing || isRefreshing);

  function errorWord(code: string | undefined): string {
    switch (code) {
      case "invalid_index":
        return "invalid index";
      case "no_index":
        return "no index";
      case "fetch_failed":
        return "fetch failed";
      default:
        return code ? code.replaceAll("_", " ") : "";
    }
  }

  function handleOpenChange(next: boolean) {
    if (!next) {
      pendingAdd = null;
      pendingRemove = null;
      listError = "";
      addError = "";
      removeError = "";
    }
    onOpenChange(next);
  }

  function startAdd(e: SubmitEvent) {
    e.preventDefault();
    if (!parsedAdd || busy) return;
    addError = "";
    pendingAdd = parsedAdd;
  }

  async function confirmAdd() {
    if (!pendingAdd || adding) return;
    addError = "";
    adding = true;
    try {
      await call<Marketplace>(api.POST("/marketplaces", { body: { source: pendingAdd } }));
      await markStale(client, "marketplaces");
      pendingAdd = null;
      addInput = "";
    } catch (err) {
      addError = describe(err);
    } finally {
      adding = false;
    }
  }

  async function refreshOne(id: number) {
    if (refreshing.includes(id)) return;
    listError = "";
    refreshing = [...refreshing, id];
    try {
      await call<Marketplace>(api.POST("/marketplaces/{id}/refresh", { params: { path: { id } } }));
      await markStale(client, "marketplaces");
    } catch (err) {
      listError = describe(err);
    } finally {
      refreshing = refreshing.filter((x) => x !== id);
    }
  }

  async function refreshAll() {
    if (rows.length === 0 || busy) return;
    listError = "";
    const ids = rows.map((m) => m.id);
    refreshing = [...ids];
    const errors: string[] = [];
    for (const id of ids) {
      try {
        await call<Marketplace>(api.POST("/marketplaces/{id}/refresh", { params: { path: { id } } }));
      } catch (err) {
        errors.push(describe(err));
      } finally {
        refreshing = refreshing.filter((x) => x !== id);
      }
    }
    if (errors.length > 0) listError = errors[0]!;
    await markStale(client, "marketplaces");
  }

  async function confirmRemove() {
    if (!pendingRemove || removing) return;
    removeError = "";
    removing = true;
    try {
      await call(api.DELETE("/marketplaces/{id}", { params: { path: { id: pendingRemove.id } } }));
      await markStale(client, "marketplaces");
      pendingRemove = null;
    } catch (err) {
      removeError = describe(err);
    } finally {
      removing = false;
    }
  }

  const title = $derived(
    view === "add"
      ? "Add marketplace"
      : view === "remove" && pendingRemove
        ? `Remove ${pendingRemove.name}?`
        : "Marketplaces",
  );
</script>

<Modal {open} onOpenChange={handleOpenChange} {title} wide={view === "list"}>
  {#snippet headerActions()}
    {#if view === "list"}
      <button type="button" class="btn btn-sm" disabled={rows.length === 0 || busy} onclick={() => void refreshAll()}>
        {isRefreshing ? "Refreshing…" : "Refresh all"}
      </button>
    {/if}
  {/snippet}

  {#if view === "list"}
    {#if listError}
      <p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{listError}</p>
    {/if}
    {#if marketplaces.isError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(marketplaces.error)}</p>
    {:else if marketplaces.isPending && !marketplaces.data}
      <p class="text-muted">Loading…</p>
    {:else if rows.length === 0}
      <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No marketplaces added.</p>
    {:else}
      <div class="relative overflow-x-auto rounded-lg border border-line bg-surface">
        <table class="w-full border-collapse text-left tabular-nums">
          <thead>
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-2">State</th>
              <th scope="col" class="label px-3 py-2">Name</th>
              <th scope="col" class="label px-3 py-2 text-right">Stacks</th>
              <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">
                <Help label="Skipped">Entries this host could not read.</Help>
              </th>
              <th scope="col" class="label px-3 py-2 max-sm:hidden">Updated</th>
              <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {#each rows as m (m.id)}
              {@const rowRefreshing = refreshing.includes(m.id)}
              <tr class="border-b border-line last:border-0">
                <td class="px-3 py-2">
                  {#if rowRefreshing}
                    <Pill tone="info">refreshing</Pill>
                  {:else if m.state === "fetched"}
                    <Pill tone="ok">fetched</Pill>
                  {:else if m.state === "failed"}
                    <Pill tone="bad">failed</Pill>
                    {#if m.error}
                      <span class="block text-xs text-muted">{errorWord(m.error)}</span>
                    {/if}
                  {:else}
                    <Pill tone="idle">pending</Pill>
                  {/if}
                </td>
                <td class="px-3 py-2 font-semibold">{m.name}</td>
                <td class="px-3 py-2 text-right">{m.stacks}</td>
                <td class="px-3 py-2 text-right max-sm:hidden {m.skipped === 0 ? 'text-muted' : ''}">{m.skipped}</td>
                <td class="px-3 py-2 whitespace-nowrap text-muted max-sm:hidden" title={stamp(m.fetched_at)}>
                  {m.fetched_at ? ago(m.fetched_at) : "–"}
                </td>
                <td class="px-3 py-2 text-right">
                  <RowMenu
                    name={m.name}
                    items={[
                      {
                        label: "Refresh",
                        disabled: busy,
                        onSelect: () => void refreshOne(m.id),
                      },
                      {
                        label: "Remove…",
                        danger: true,
                        disabled: busy,
                        onSelect: () => {
                          removeError = "";
                          pendingRemove = m;
                        },
                      },
                    ]}
                  />
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}

    <form class="mt-4 flex flex-col gap-1" onsubmit={startAdd}>
      <span class="label">
        <Help label="Add a marketplace">
          A git repository with a homelab-marketplace.json index. Its listings point at stack repos; each stack still
          asks for approval when added.
        </Help>
      </span>
      <div class="flex gap-2">
        <input
          class="input min-w-0 flex-1"
          bind:value={addInput}
          placeholder="https://github.com/owner/repo"
          aria-label="Marketplace URL"
          autocomplete="off"
          spellcheck="false"
        />
        <button type="submit" class="btn" disabled={!parsedAdd || busy}>Add</button>
      </div>
      {#if addHint}
        <p class="text-xs text-warn">{addHint}</p>
      {/if}
    </form>
  {:else if view === "add" && pendingAdd}
    <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
      <dt class="label self-center">Source</dt>
      <dd class="min-w-0 truncate" title={pendingAdd}>{pendingAdd}</dd>
    </dl>
    <p class="mt-3 rounded-md bg-warn-soft px-3 py-2 text-warn">
      Listings are not reviewed by homelab-ngx. Each stack still asks for approval when added.
    </p>
    {#if addError}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{addError}</p>
    {/if}
  {:else if view === "remove" && pendingRemove}
    <p>Its stacks leave search. Installed stacks stay and keep updating from their own repos.</p>
    {#if removeError}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{removeError}</p>
    {/if}
  {/if}

  {#snippet actions()}
    {#if view === "add"}
      <button
        type="button"
        class="btn"
        disabled={adding}
        onclick={() => {
          pendingAdd = null;
          addError = "";
        }}
      >
        Back
      </button>
      <button type="button" class="btn btn-primary" disabled={adding} onclick={() => void confirmAdd()}>
        {adding ? "Adding…" : "Add marketplace"}
      </button>
    {:else if view === "remove"}
      <button
        type="button"
        class="btn"
        disabled={removing}
        onclick={() => {
          pendingRemove = null;
          removeError = "";
        }}
      >
        Back
      </button>
      <button type="button" class="btn btn-danger" disabled={removing} onclick={() => void confirmRemove()}>
        {removing ? "Removing…" : "Remove"}
      </button>
    {/if}
  {/snippet}
</Modal>
