<script lang="ts">
  import { useQueryClient } from "@tanstack/svelte-query";
  import { ChevronDown, ChevronRight, ExternalLink } from "@lucide/svelte";
  import { Popover } from "bits-ui";
  import { untrack } from "svelte";
  import { api, call, describe, type Draft, type Schema, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import CodeEditor from "#lib/components/CodeEditor.svelte";
  import ForkStack from "#lib/components/ForkStack.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { bufferOf, MANIFEST } from "#lib/drafts.ts";
  import { shortRev } from "#lib/format.ts";
  import { stackTitle } from "#lib/stacks.ts";
  import FileList, { pickTabs } from "./FileList.svelte";

  type StackFiles = Schema<"StackFiles">;

  interface Props {
    stack: Stack;
    /** The files of the commit the stack runs, or of the fetched one before any is approved. */
    files: StackFiles;
  }
  let { stack, files }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();

  const buffer = $derived(bufferOf(files.files));
  const filePaths = $derived(Object.keys(buffer).sort((a, b) => a.localeCompare(b)));
  const fileCount = $derived(filePaths.length);

  let open = $state(MANIFEST);
  const activeFile = $derived(open in buffer ? open : (filePaths[0] ?? MANIFEST));
  const tabs = $derived(pickTabs(filePaths, activeFile, [], 5));

  let sourceOpen = $state(true);
  let filesOpen = $state(untrack(() => files.files.length > 4));
  let pickerOpen = $state(false);
  let pickerQuery = $state("");
  const filteredPickerFiles = $derived.by(() => {
    const q = pickerQuery.trim().toLowerCase();
    return q ? filePaths.filter((p) => p.toLowerCase().includes(q)) : filePaths;
  });

  let error = $state("");
  let working = $state(false);
  let confirming = $state(false);
  let copying = $state(false);

  const src = $derived(stack.source_parts);
  const title = $derived(stackTitle(stack));
  /** Why it cannot be forked here, or undefined: a draft holds a whole repo, so a stack in a folder of one is forked by hand. */
  const unforkable = $derived(!stack.approved ? "Approve the stack first." : src.folder ? "Fork a directory's stack by hand." : undefined);

  function show(p: string) {
    if (!(p in buffer)) return;
    open = p;
    pickerOpen = false;
  }

  /** Moves the stack onto an editable draft on this host, so Source Code opens it editable. */
  async function fork() {
    error = "";
    working = true;
    try {
      const d = await call<Draft>(api.POST("/stacks/{name}/fork", { params: { path: { name: stack.name } } }));
      client.setQueryData(keys.draft(d.name), d);
      confirming = false;
      await markStale(client);
    } catch (e) {
      error = describe(e);
    } finally {
      working = false;
    }
  }
</script>

<h1 class="sr-only">{title} source code</h1>

{#if error && !confirming}
  <p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}

<div class="flex flex-col">
  <div class="flex flex-wrap items-end justify-between gap-x-3 gap-y-1.5">
    <div class="relative z-10 -mb-px flex min-w-0 flex-wrap items-end gap-1">
      <div role="tablist" aria-label="Open files" class="flex min-w-0 flex-wrap items-end gap-1">
        {#each tabs as p (p)}
          {@const active = activeFile === p}
          <button
            type="button"
            role="tab"
            aria-selected={active}
            title={p}
            onclick={() => show(p)}
            class="flex max-w-44 items-center gap-1.5 rounded-t-lg border px-3 py-1.5 text-xs font-medium transition-colors focus-visible:outline-2 focus-visible:outline-accent sm:max-w-48 {active
              ? 'border-line border-b-surface bg-surface text-accent'
              : 'border-transparent bg-transparent text-muted hover:border-line/70 hover:bg-sunken/70 hover:text-fg'}"
          >
            <span class="truncate">{p}</span>
          </button>
        {/each}
      </div>

      <Popover.Root
        bind:open={pickerOpen}
        onOpenChange={(o) => {
          if (!o) pickerQuery = "";
        }}
      >
        <Popover.Trigger
          type="button"
          class="mb-1 ml-1 inline-flex shrink-0 items-center gap-1 rounded-md border border-line bg-surface px-2 py-1 text-xs font-medium text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
        >
          <span>Files ({fileCount})</span>
          <ChevronDown class="size-3.5" aria-hidden="true" />
        </Popover.Trigger>
        <Popover.Portal>
          <Popover.Content
            align="start"
            sideOffset={6}
            class="z-50 flex w-72 max-w-[calc(100vw-2rem)] flex-col gap-1.5 rounded-md border border-line bg-surface p-2 shadow-lg"
          >
            <input
              type="search"
              class="input py-1 text-xs"
              placeholder="Filter files…"
              aria-label="Filter files"
              bind:value={pickerQuery}
              onkeydown={(e) => {
                if (e.key === "Enter" && filteredPickerFiles.length > 0) {
                  e.preventDefault();
                  show(filteredPickerFiles[0]!);
                }
              }}
            />
            <ul class="max-h-64 overflow-y-auto py-0.5 text-xs">
              {#if filteredPickerFiles.length === 0}
                <li class="px-2 py-1.5 text-muted">No matching files.</li>
              {/if}
              {#each filteredPickerFiles as p (p)}
                <li>
                  <button
                    type="button"
                    title={p}
                    onclick={() => show(p)}
                    class="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left transition-colors {activeFile === p
                      ? 'bg-accent-soft font-medium text-accent'
                      : 'text-fg hover:bg-sunken'}"
                  >
                    <span class="min-w-0 flex-1 truncate">{p}</span>
                  </button>
                </li>
              {/each}
            </ul>
          </Popover.Content>
        </Popover.Portal>
      </Popover.Root>
    </div>

    <div class="flex flex-wrap items-center gap-3 pb-1.5 text-xs text-muted">
      <Pill tone="idle">Read only</Pill>
    </div>
  </div>

  <div class="overflow-hidden rounded-b-lg rounded-tr-lg border border-line bg-surface">
    <div class="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_21rem]">
      <div class="min-w-0">
        <div class="h-[56vh] min-h-[26rem] xl:h-[calc(100dvh-19rem)] xl:min-h-[28rem]">
          {#if buffer[activeFile] === null}
            <p class="p-4 text-muted">This file is binary or over 256 KB and is not shown.</p>
          {:else}
            {#key activeFile}
              <CodeEditor bare readonly value={buffer[activeFile] ?? ""} file={activeFile} label={activeFile} />
            {/key}
          {/if}
        </div>
      </div>

      <aside
        aria-label="Source tools"
        class="flex min-w-0 flex-col border-t border-line bg-surface xl:h-[calc(100dvh-19rem)] xl:min-h-[28rem] xl:overflow-y-auto xl:border-t-0 xl:border-l"
      >
        <section class="border-b border-line">
          <button
            type="button"
            class="flex w-full items-center justify-between gap-2 px-4 py-3 text-left font-semibold hover:bg-sunken/50 focus-visible:outline-2 focus-visible:outline-accent"
            aria-expanded={sourceOpen}
            aria-controls="{id}-source"
            onclick={() => (sourceOpen = !sourceOpen)}
          >
            <span>Source</span>
            {#if sourceOpen}
              <ChevronDown class="size-4 shrink-0 text-muted" aria-hidden="true" />
            {:else}
              <ChevronRight class="size-4 shrink-0 text-muted" aria-hidden="true" />
            {/if}
          </button>
          {#if sourceOpen}
            <div id="{id}-source" class="flex flex-col gap-3 px-4 pb-4">
              <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs">
                <dt class="text-muted">Source</dt>
                <dd class="min-w-0 truncate text-right">
                  {#if src.web_url}
                    <a class="link" href={src.web_url} target="_blank" rel="noreferrer">{src.name}</a>
                  {:else}
                    {src.name}
                  {/if}
                </dd>
                {#if src.branch}
                  <dt class="text-muted">Branch</dt>
                  <dd class="min-w-0 truncate text-right">{src.branch}</dd>
                {/if}
                {#if src.folder}
                  <dt class="text-muted">Directory</dt>
                  <dd class="min-w-0 truncate text-right">{src.folder}</dd>
                {/if}
                <dt class="text-muted">Commit</dt>
                <dd class="text-right tabular-nums">{shortRev(files.rev)}</dd>
              </dl>

              <p class="text-xs text-muted">Forking creates an editable draft on this host and stops upstream updates.</p>

              {#if unforkable}
                <p class="text-xs text-muted">{unforkable}</p>
              {/if}

              <div class="flex flex-col gap-2">
                <button
                  type="button"
                  class="btn btn-primary w-full justify-center"
                  disabled={working || !!unforkable}
                  title={unforkable}
                  onclick={() => {
                    error = "";
                    confirming = true;
                  }}
                >
                  Fork Stack
                </button>
                <button
                  type="button"
                  class="btn w-full justify-center"
                  disabled={working || !!unforkable}
                  title={unforkable}
                  onclick={() => (copying = true)}
                >
                  Copy to New Draft
                </button>
              </div>
            </div>
          {/if}
        </section>

        <section class="border-b border-line">
          <button
            type="button"
            class="flex w-full items-center justify-between gap-2 px-4 py-3 text-left font-semibold hover:bg-sunken/50 focus-visible:outline-2 focus-visible:outline-accent"
            aria-expanded={filesOpen}
            aria-controls="{id}-files"
            onclick={() => (filesOpen = !filesOpen)}
          >
            <span>All Files ({fileCount})</span>
            {#if filesOpen}
              <ChevronDown class="size-4 shrink-0 text-muted" aria-hidden="true" />
            {:else}
              <ChevronRight class="size-4 shrink-0 text-muted" aria-hidden="true" />
            {/if}
          </button>
          {#if filesOpen}
            <div id="{id}-files" class="flex max-h-72 flex-col overflow-hidden border-t border-line/60 pb-1">
              <FileList {buffer} open={activeFile} changed={[]} readonly embedded onOpen={show} />
            </div>
          {/if}
        </section>
      </aside>
    </div>
  </div>

  <div class="mt-3 flex flex-wrap items-center justify-between gap-3 text-xs text-muted">
    <p class="tabular-nums">Read-only snapshot from commit {shortRev(files.rev)}.</p>
    {#if src.web_url}
      <a class="link inline-flex items-center gap-1" href={src.web_url} target="_blank" rel="noreferrer">
        View Repository<ExternalLink class="size-3" aria-hidden="true" />
      </a>
    {/if}
  </div>
</div>

<Modal
  open={confirming}
  onOpenChange={(o) => (confirming = o)}
  title={`Fork Stack "${title}"`}
  description="It runs from its own draft on this host, editable here, without upstream updates."
>
  <p class="text-muted">Starts from {shortRev(stack.approved?.rev ?? files.rev)}, without the repo's history.</p>
  {#if error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-primary" disabled={working || !!unforkable} title={unforkable} onclick={fork}>
      {working ? "Forking…" : "Fork"}
    </button>
  {/snippet}
</Modal>

{#if copying}<ForkStack {stack} onClose={() => (copying = false)} />{/if}
