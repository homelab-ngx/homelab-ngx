<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { page } from "$app/state";
  import { describe } from "#lib/api/client.ts";
  import { fetchDraft, fetchDrafts, fetchStackFiles, keys, poll, stackQuery } from "#lib/api/queries.ts";
  import DraftEditor from "#lib/components/drafts/DraftEditor.svelte";
  import StackSource from "#lib/components/drafts/StackSource.svelte";
  import { building, type Buffer } from "#lib/drafts.ts";
  import { shortRev } from "#lib/format.ts";
  import { stackTitle } from "#lib/stacks.ts";

  const name = $derived(page.params.name ?? "");
  const stack = createQuery(() => stackQuery(name));

  /** A stack that runs from a draft is edited here; any other is read from its commit. */
  const draftName = $derived(stack.data?.draft ?? null);
  const draft = createQuery(() => ({
    queryKey: keys.draft(draftName ?? ""),
    queryFn: () => fetchDraft(draftName!),
    enabled: draftName !== null,
    refetchInterval: (q) => (building(q.state.data) ? poll.live : false),
  }));
  /** Drafts forked from this stack. */
  const drafts = createQuery(() => ({ queryKey: keys.drafts, queryFn: fetchDrafts, enabled: !!stack.data }));
  const forks = $derived((drafts.data ?? []).filter((d) => stack.data && d.forked_from === stack.data.source));
  const rev = $derived(stack.data?.approved?.rev ?? stack.data?.fetched?.rev ?? "");
  const files = createQuery(() => ({
    queryKey: keys.stackFiles(name, rev),
    queryFn: () => fetchStackFiles(name),
    enabled: !!stack.data && draftName === null && rev !== "",
    staleTime: Infinity,
  }));

  /** Edits a fork did not save: the draft's editor starts from them. */
  let carried = $state<{ buffer: Buffer; error: string } | null>(null);
  const hasMeta = $derived(Boolean(draft.data?.forked_from_parts || forks.length > 0 || stack.data?.source_dirty));
</script>

<svelte:head><title>Source Code · {stack.data ? stackTitle(stack.data) : name} · Homelab-ngx</title></svelte:head>

{#snippet maybeLink(href: string | undefined, text: string)}
  {#if href}<a class="link" {href} target="_blank" rel="noreferrer">{text}</a>{:else}{text}{/if}
{/snippet}

{#if stack.error}
  <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stack.error)}</p>
{:else}
  {#if hasMeta}
    <div class="mb-3 flex flex-wrap items-center gap-x-4 gap-y-1 rounded-lg border border-line bg-surface px-4 py-2 text-xs">
      {#if draft.data?.forked_from_parts}
        <span>
          <span class="text-muted">Forked From</span>
          {@render maybeLink(draft.data.forked_from_parts.web_url, draft.data.forked_from_parts.name)}
        </span>
        {#if draft.data.forked_rev}
          <span><span class="text-muted">Commit</span> {shortRev(draft.data.forked_rev)}</span>
        {/if}
      {/if}
      {#if forks.length > 0}
        <span class="flex flex-wrap items-center gap-1.5">
          <span class="text-muted">Copies</span>
          {#each forks as f (f.name)}<a class="link" href="/stacks/drafts/{f.name}">{f.name}</a>{/each}
        </span>
      {/if}
      {#if stack.data?.source_dirty}
        <span class="text-warn">Uncommitted changes in the directory are not installed.</span>
      {/if}
    </div>
  {/if}
  {#if draftName}
    {#if draft.error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(draft.error)}</p>
    {:else if draft.data}
      <!-- The editor keeps its own unsaved copy of the files, made once per draft. -->
      {#key draftName}
        <DraftEditor draft={draft.data} embedded initial={carried?.buffer} initialError={carried?.error} />
      {/key}
    {:else}
      <p class="text-muted">Loading…</p>
    {/if}
  {:else if files.error}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(files.error)}</p>
  {:else if stack.data && files.data}
    {#key rev}
      <StackSource stack={stack.data} files={files.data} onUnsaved={(buffer, error) => (carried = { buffer, error })} />
    {/key}
  {:else if stack.data && rev === ""}
    <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">The source has not been fetched yet.</p>
  {:else}
    <p class="text-muted">Loading…</p>
  {/if}
{/if}
