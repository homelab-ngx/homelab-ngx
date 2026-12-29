<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ChevronDown, ChevronRight, Plus } from "@lucide/svelte";
  import { Popover } from "bits-ui";
  import { onDestroy, untrack } from "svelte";
  import { beforeNavigate, goto } from "$app/navigation";
  import { api, call, describe, ProblemError, type Draft, type DraftCheck, type Stack } from "#lib/api/client.ts";
  import { fetchAssistant, keys, markStale } from "#lib/api/queries.ts";
  import CodeEditor from "#lib/components/CodeEditor.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill, { type Tone } from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import { bufferOf, changesOf, MANIFEST, pathProblem, type Buffer } from "#lib/drafts.ts";
  import { manifestAssist, type SchemaNode } from "#lib/manifest-assist.ts";
  import { NixLanguageServer } from "#lib/lsp.svelte.ts";
  import { isNix } from "#lib/editor.ts";
  import { ago, shortRev } from "#lib/format.ts";
  import AssistantPanel from "./AssistantPanel.svelte";
  import DraftOutput from "./DraftOutput.svelte";
  import FileList, { pickTabs } from "./FileList.svelte";

  interface Props {
    /** The draft as saved; it changes on a save and while a build runs. */
    draft: Draft;
    /**
     * Shown as a stack's Source Code tab: the stack's page has the title and
     * the way back, so the editor drops its own header.
     */
    embedded?: boolean;
  }
  let { draft, embedded = false }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  const assistant = createQuery(() => ({ queryKey: keys.assistant, queryFn: fetchAssistant }));
  const assistantOn = $derived(!!assistant.data && assistant.data.provider !== "none");
  const schema = createQuery(() => ({
    queryKey: keys.manifestSchema,
    queryFn: async () => (await call(api.GET("/stacks-manifest-schema"))) as SchemaNode,
    staleTime: Infinity,
  }));
  const path = $derived({ params: { path: { name: draft.name } } });

  /** The unsaved copy of the files the editor works on, by path. */
  let buffer = $state<Buffer>(untrack(() => bufferOf(draft.files)));
  /** The file the editor shows. */
  let open = $state(MANIFEST);
  let message = $state("");
  let error = $state("");
  let working = $state<"" | "save" | "check" | "build" | "install" | "delete">("");
  let confirmDelete = $state(false);
  let confirmDiscard = $state(false);

  const ASSISTANT_KEY = "draft-assistant-open";
  function readAssistantOpen(): boolean {
    try {
      const saved = localStorage.getItem(ASSISTANT_KEY);
      if (saved !== null) return saved !== "0";
    } catch {
      // Private mode keeps the toggle for this visit only.
    }
    return false;
  }
  let assistantOpen = $state(readAssistantOpen());
  function toggleAssistant() {
    assistantOpen = !assistantOpen;
    try {
      localStorage.setItem(ASSISTANT_KEY, assistantOpen ? "1" : "0");
    } catch {
      // Private mode keeps the toggle for this visit only.
    }
  }

  let checkOpen = $state(true);
  let filesOpen = $state(untrack(() => draft.files.length > 4));
  let logModalOpen = $state(false);

  let pickerOpen = $state(false);
  let pickerQuery = $state("");

  let newFileOpen = $state(false);
  let newFilePath = $state("");
  const newFileProblem = $derived(newFilePath.trim() ? pathProblem(newFilePath.trim(), buffer) : "");

  /** The last check, with the files it read (as JSON) to tell when it is stale. */
  let checked = $state<{ result: DraftCheck; files: string } | null>(
    untrack(() => (draft.check?.saved && draft.check.rev === draft.rev ? { result: draft.check, files: JSON.stringify(bufferOf(draft.files)) } : null)),
  );

  /** What Save would send: the buffer against the saved files. */
  const changes = $derived(changesOf(draft.files, buffer));
  const changed = $derived(changes.map((c) => c.path));
  const dirty = $derived(changes.length > 0);
  const checkStale = $derived(!!checked && checked.files !== JSON.stringify(buffer));
  /** The build the operator cleared from the output; a newer one shows again. */
  let clearedBuild = $state<string | null>(null);
  const shownBuild = $derived(draft.build && draft.build.started_at !== clearedBuild ? draft.build : undefined);
  const buildStale = $derived(!!draft.build && (draft.build.rev !== draft.rev || dirty));
  const hasOutput = $derived(Boolean(checked?.result || shownBuild));
  const installedAs = $derived(draft.installed_as[0]);
  const buildRunning = $derived(draft.build?.result === "running");

  const filePaths = $derived(Object.keys(buffer).sort((a, b) => a.localeCompare(b)));
  const fileCount = $derived(filePaths.length);
  const tabs = $derived(pickTabs(filePaths, open, changed, 5));
  const filteredPickerFiles = $derived.by(() => {
    const q = pickerQuery.trim().toLowerCase();
    return q ? filePaths.filter((p) => p.toLowerCase().includes(q)) : filePaths;
  });

  const checkBuildStatus = $derived.by((): { tone: Tone; label: string } => {
    if (working === "check") return { tone: "running", label: "Checking…" };
    if (buildRunning || working === "build") return { tone: "running", label: "Building…" };
    if (checked && !checked.result.ok) return { tone: "bad", label: "Failed" };
    if (shownBuild?.result === "failed") return { tone: "bad", label: "Failed" };
    if (shownBuild?.result === "interrupted") return { tone: "warn", label: "Interrupted" };
    if (shownBuild?.result === "built" && !buildStale) return { tone: "ok", label: "Passed" };
    if (checked?.result.ok && !checkStale) return { tone: "ok", label: "Passed" };
    if ((checked && checkStale) || (shownBuild && buildStale)) return { tone: "idle", label: "Outdated" };
    return { tone: "idle", label: "Not checked" };
  });

  /** What Fix last error fixes: the check's problems and the failed build's error; "" for nothing. */
  const fixText = $derived(
    [
      ...(checked && !checked.result.ok ? checked.result.problems.map((p) => `${p.file}: ${p.message}`) : []),
      ...(draft.build?.result === "failed" ? [draft.build.error || "The last build failed."] : []),
    ].join("\n"),
  );

  function setDraft(d: Draft) {
    client.setQueryData(keys.draft(d.name), d);
    void markStale(client, "drafts");
  }

  async function act<T>(kind: typeof working, f: () => Promise<T>): Promise<T | undefined> {
    error = "";
    working = kind;
    try {
      return await f();
    } catch (err) {
      error = describe(err);
    } finally {
      working = "";
    }
  }

  async function save() {
    if (!dirty || working) return;
    const sent = changes;
    const d = await act("save", () =>
      call<Draft>(api.PUT("/drafts/{name}", { ...path, body: { changes: sent, message: message.trim() || undefined } })),
    );
    if (!d) return;
    // Save formats a valid homelab-stack.json on the server; sync unchanged
    // buffers so the editor shows the formatted file and clears dirty state.
    const saved = bufferOf(d.files);
    for (const c of sent) {
      if (!c.delete && buffer[c.path] === c.content && c.path in saved) {
        buffer[c.path] = saved[c.path]!;
      }
    }
    message = "";
    setDraft(d);
    // A stack installed from the draft now has the commit as an update.
    if (d.installed_as.length) void markStale(client, "stacks");
  }

  async function check() {
    const files = JSON.stringify(buffer);
    const c = await act("check", () =>
      call<DraftCheck>(api.POST("/drafts/{name}/check", { ...path, body: dirty ? { changes } : {} })),
    );
    if (c) {
      checked = { result: c, files };
      checkOpen = true;
    }
  }

  async function build() {
    const d = await act("build", () => call<Draft>(api.POST("/drafts/{name}/build", path)));
    if (d) {
      setDraft(d);
      checkOpen = true;
    }
  }

  /** Checks the saved files, adds the stack from the draft's repo and goes on to its grants. */
  async function install() {
    await act("install", async () => {
      try {
        const c = await call<DraftCheck>(api.POST("/drafts/{name}/check", { ...path, body: {} }));
        checked = { result: c, files: JSON.stringify(bufferOf(draft.files)) };
        if (!c.ok) {
          checkOpen = true;
          error = "Fix what the check found, save, then install.";
          return;
        }
      } catch (err) {
        // The check found no problem but could not read a file. Nix reads it at the stack's first build.
        if (!(err instanceof ProblemError && err.code === "draft_check_failed")) throw err;
      }
      let s: Stack;
      try {
        s = await call<Stack>(api.POST("/stacks", { body: { source: draft.source, name: draft.name } }));
      } catch (err) {
        if (err instanceof ProblemError && err.code === "stack_exists") {
          throw new Error(`A stack named ${draft.name} is already installed.`);
        }
        throw err;
      }
      await markStale(client);
      await goto(`/stacks/add?stack=${encodeURIComponent(s.name)}`);
    });
  }

  async function remove() {
    const ok = await act("delete", async () => {
      await call(api.DELETE("/drafts/{name}", path));
      return true;
    });
    if (!ok) return;
    buffer = bufferOf(draft.files); // nothing left to lose
    client.removeQueries({ queryKey: keys.draft(draft.name) });
    await markStale(client, "drafts");
    await goto("/stacks");
  }

  function discardChanges() {
    buffer = bufferOf(draft.files);
    message = "";
    error = "";
    confirmDiscard = false;
    if (!(open in buffer)) open = MANIFEST in buffer ? MANIFEST : (Object.keys(buffer)[0] ?? MANIFEST);
  }

  function clearOutput() {
    checked = null;
    clearedBuild = draft.build?.started_at ?? null;
    logModalOpen = false;
  }

  /** nixd for the Nix files, started the first time one is shown. */
  let nixLsp = $state<NixLanguageServer | null>(null);
  onDestroy(() => nixLsp?.close());
  const nixReady = $derived(nixLsp?.status === "ready");

  function show(p: string) {
    if (!(p in buffer)) return;
    open = p;
    pickerOpen = false;
    if (isNix(p) && !nixLsp) nixLsp = new NixLanguageServer(draft.name);
  }

  function rename(from: string, to: string) {
    buffer[to] = buffer[from] ?? null;
    delete buffer[from];
    if (open === from) show(to);
  }

  function deleteFile(p: string) {
    delete buffer[p];
    if (open === p) open = MANIFEST in buffer ? MANIFEST : (Object.keys(buffer)[0] ?? MANIFEST);
  }

  function applyAssistant(files: Buffer) {
    buffer = files;
    if (!(open in buffer)) open = MANIFEST in buffer ? MANIFEST : (Object.keys(buffer)[0] ?? MANIFEST);
  }

  function openNewFileModal() {
    const dir = open.includes("/") ? open.slice(0, open.lastIndexOf("/") + 1) : "";
    newFilePath = dir;
    newFileOpen = true;
  }

  function createNewFile(e: SubmitEvent) {
    e.preventDefault();
    const target = newFilePath.trim();
    if (!target || newFileProblem) return;
    buffer[target] = "";
    newFileOpen = false;
    newFilePath = "";
    show(target);
  }

  /** Language help per file: the manifest's schema and a Check of the text being typed; nixd for Nix files. */
  const extensionsFor = (p: string) =>
    isNix(p)
      ? nixLsp && nixReady
        ? [nixLsp.extension(p)]
        : []
      : p === MANIFEST
        ? [
            manifestAssist(
              () => schema.data,
              async (manifest) => {
                const files: Buffer = { ...$state.snapshot(buffer), [MANIFEST]: manifest };
                const c = await call<DraftCheck>(api.POST("/drafts/{name}/check", { ...path, body: { changes: changesOf(draft.files, files) } }));
                checked = { result: c, files: JSON.stringify(files) };
                return c.problems.filter((prob) => prob.file === MANIFEST).map((prob) => prob.message);
              },
            ),
          ]
        : [];

  let pendingNav = $state<string | null>(null);
  let allowLeave = false;

  beforeNavigate((nav) => {
    if (allowLeave || !dirty || working === "delete" || nav.type === "leave" || !nav.to) return;
    nav.cancel();
    pendingNav = `${nav.to.url.pathname}${nav.to.url.search}${nav.to.url.hash}`;
  });

  function confirmLeave() {
    const dest = pendingNav;
    pendingNav = null;
    if (!dest) return;
    allowLeave = true;
    void goto(dest).finally(() => {
      allowLeave = false;
    });
  }

  function keydown(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && e.key === "s") {
      e.preventDefault();
      void save();
    }
  }
</script>

<svelte:window
  onkeydown={keydown}
  onbeforeunload={(e) => {
    if (dirty) e.preventDefault();
  }}
/>

{#if embedded}
  <h1 class="sr-only">{draft.name} source code</h1>
{:else}
  <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
    <div class="min-w-0">
      <p class="text-xs text-muted"><a class="link" href="/stacks">Stacks</a> / Drafts /</p>
      <h1 class="mt-1 truncate text-2xl md:text-3xl font-semibold tracking-tight">{draft.name}</h1>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if installedAs}
        <a class="btn {dirty ? '' : 'btn-primary'}" href="/stacks/{installedAs}">Open Stack</a>
      {:else}
        <button
          type="button"
          class="btn {dirty ? '' : 'btn-primary'}"
          disabled={dirty || !!working}
          onclick={install}
          title={dirty ? "Save first." : undefined}
        >
          {working === "install" ? "Reading…" : "Install Stack"}
        </button>
      {/if}
      <RowMenu
        name={draft.name}
        vertical
        items={installedAs ? [] : [{ label: "Delete Draft", danger: true, onSelect: () => (confirmDelete = true) }]}
      />
    </div>
  </div>
{/if}

{#if error}
  <p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}

<div class="flex flex-col">
  <div class="flex flex-wrap items-end justify-between gap-x-3 gap-y-1.5">
    <div class="relative z-10 -mb-px flex min-w-0 flex-wrap items-end gap-1">
      <div role="tablist" aria-label="Open files" class="flex min-w-0 flex-wrap items-end gap-1">
        {#each tabs as p (p)}
          {@const active = open === p}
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
            {#if changed.includes(p)}
              <span class="shrink-0 text-accent" aria-hidden="true">•</span>
              <span class="sr-only">(unsaved)</span>
            {/if}
          </button>
        {/each}
      </div>

      <button
        type="button"
        class="mb-px inline-flex items-center justify-center rounded-t-lg border border-transparent px-2 py-1.5 text-xs text-muted hover:border-line/70 hover:bg-sunken/70 hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
        aria-label="New File"
        title="New File"
        onclick={openNewFileModal}
      >
        <Plus class="size-3.5" aria-hidden="true" />
      </button>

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
                    class="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left transition-colors {open === p
                      ? 'bg-accent-soft font-medium text-accent'
                      : 'text-fg hover:bg-sunken'}"
                  >
                    <span class="min-w-0 flex-1 truncate">{p}</span>
                    {#if changed.includes(p)}
                      <span class="shrink-0 text-accent" aria-hidden="true">•</span>
                    {/if}
                  </button>
                </li>
              {/each}
            </ul>
          </Popover.Content>
        </Popover.Portal>
      </Popover.Root>
    </div>

    <div class="flex flex-wrap items-center gap-3 pb-1.5 text-xs text-muted">
      <Pill tone="info">Draft</Pill>
      {#if nixLsp}
        <span title={nixLsp.status === "off" ? nixLsp.reason : undefined}>
          {nixLsp.status === "ready" ? "nixd ready" : nixLsp.status === "starting" ? "nixd starting" : "nixd off"}
        </span>
      {/if}
      {#if assistant.data && !assistantOn}
        <a class="link text-xs" href="/settings/system#assistant">Set Up Assistant</a>
      {/if}
    </div>
  </div>

  <div class="overflow-hidden rounded-b-lg rounded-tr-lg border border-line bg-surface">
    <div class="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_21rem]">
      <div class="min-w-0">
        <div class="h-[56vh] min-h-[26rem] xl:h-[calc(100dvh-19rem)] xl:min-h-[28rem]">
          {#if buffer[open] === null}
            <p class="p-4 text-muted">This file is binary or over 256 KB. It is kept unchanged.</p>
          {:else}
            <!-- Made again once nixd is ready, so the editor takes its extension. -->
            {#key `${open}:${isNix(open) && nixReady}`}
              <CodeEditor bare extensions={extensionsFor(open)} value={buffer[open] ?? ""} file={open} label={open} onChange={(v) => (buffer[open] = v)} />
            {/key}
          {/if}
        </div>
      </div>

      <aside
        aria-label="Draft tools"
        class="flex min-w-0 flex-col border-t border-line bg-surface xl:h-[calc(100dvh-19rem)] xl:min-h-[28rem] xl:overflow-y-auto xl:border-t-0 xl:border-l"
      >
        <section class="border-b border-line">
          <button
            type="button"
            class="flex w-full items-center justify-between gap-2 px-4 py-3 text-left font-semibold hover:bg-sunken/50 focus-visible:outline-2 focus-visible:outline-accent"
            aria-expanded={checkOpen}
            aria-controls="{id}-check"
            onclick={() => (checkOpen = !checkOpen)}
          >
            <span>Check &amp; Build</span>
            {#if checkOpen}
              <ChevronDown class="size-4 shrink-0 text-muted" aria-hidden="true" />
            {:else}
              <ChevronRight class="size-4 shrink-0 text-muted" aria-hidden="true" />
            {/if}
          </button>
          {#if checkOpen}
            <div id="{id}-check" class="flex flex-col gap-3 px-4 pb-4">
              <div class="flex items-center justify-between gap-2">
                <span class="text-xs text-muted">Status</span>
                <Pill tone={checkBuildStatus.tone}>{checkBuildStatus.label}</Pill>
              </div>
              <div class="grid grid-cols-2 gap-2">
                <button type="button" class="btn justify-center" disabled={!!working} onclick={check}>
                  {working === "check" ? "Checking…" : "Check Draft"}
                </button>
                <button
                  type="button"
                  class="btn justify-center"
                  disabled={dirty || !!working || buildRunning}
                  onclick={build}
                  title={dirty ? "Save first." : undefined}
                >
                  {buildRunning ? "Building…" : "Build Draft"}
                </button>
              </div>
              {#if dirty}
                <p class="text-xs text-muted">Save changes before building.</p>
              {/if}
              {#if hasOutput}
                <DraftOutput
                  mode="summary"
                  check={checked?.result}
                  {checkStale}
                  build={shownBuild}
                  {buildStale}
                  onShow={show}
                />
                <div class="flex items-center gap-2">
                  <button type="button" class="btn btn-sm" onclick={() => (logModalOpen = true)}>View Full Log</button>
                  <button type="button" class="link ml-auto text-xs text-muted" onclick={clearOutput}>Clear Output</button>
                </div>
              {/if}
            </div>
          {/if}
        </section>

        {#if assistantOn}
          <section class="border-b border-line">
            <button
              type="button"
              class="flex w-full items-center justify-between gap-2 px-4 py-3 text-left font-semibold hover:bg-sunken/50 focus-visible:outline-2 focus-visible:outline-accent"
              aria-expanded={assistantOpen}
              aria-controls="{id}-assistant"
              onclick={toggleAssistant}
            >
              <span>Assistant</span>
              <span class="flex min-w-0 items-center gap-2">
                {#if !assistantOpen}
                  <span class="truncate text-xs font-normal text-muted">{assistant.data!.model}</span>
                {/if}
                {#if assistantOpen}
                  <ChevronDown class="size-4 shrink-0 text-muted" aria-hidden="true" />
                {:else}
                  <ChevronRight class="size-4 shrink-0 text-muted" aria-hidden="true" />
                {/if}
              </span>
            </button>
            {#if assistantOpen}
              <div id="{id}-assistant" class="border-t border-line/60">
                <AssistantPanel
                  name={draft.name}
                  {buffer}
                  unsaved={changes}
                  {open}
                  {fixText}
                  model={assistant.data!.model}
                  onApply={applyAssistant}
                />
              </div>
            {/if}
          </section>
        {/if}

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
              <FileList
                {buffer}
                {open}
                {changed}
                embedded
                onOpen={show}
                onNew={(p) => {
                  buffer[p] = "";
                  show(p);
                }}
                onRename={rename}
                onDelete={deleteFile}
              />
            </div>
          {/if}
        </section>
      </aside>
    </div>
  </div>

  <div class="mt-3 flex flex-wrap items-center justify-between gap-3">
    <div class="flex flex-wrap items-center gap-2">
      <button type="button" class="btn btn-primary" disabled={!dirty || !!working} onclick={save} title="Ctrl+S">
        {working === "save" ? "Saving…" : "Save"}
      </button>
      <button type="button" class="btn" disabled={!dirty || !!working} onclick={() => (confirmDiscard = true)}>
        Discard Changes
      </button>
      {#if dirty}
        <input
          class="input w-full text-xs sm:w-56"
          bind:value={message}
          aria-label="Change Note"
          placeholder="What changed"
          maxlength="500"
        />
      {/if}
    </div>
    <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted tabular-nums">
      {#if dirty}<span class="font-medium text-accent">{changed.length} unsaved</span>{/if}
      <span>Saved {ago(draft.saved_at)}</span>
      <span>rev {shortRev(draft.rev)}</span>
    </div>
  </div>
</div>

<Modal
  open={newFileOpen}
  onOpenChange={(o) => {
    newFileOpen = o;
    if (!o) newFilePath = "";
  }}
  title="New File"
>
  <form id="{id}-new-file" class="flex flex-col gap-3" onsubmit={createNewFile}>
    <label class="flex flex-col gap-1">
      <span class="text-muted">File Path</span>
      <input
        class="input"
        autocomplete="off"
        spellcheck="false"
        maxlength="256"
        placeholder="modules/service.nix"
        bind:value={newFilePath}
        aria-invalid={!!newFileProblem}
      />
    </label>
    {#if newFileProblem}
      <p role="alert" class="text-xs text-bad">{newFileProblem}</p>
    {/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-new-file" class="btn btn-primary" disabled={!newFilePath.trim() || !!newFileProblem}>Create</button>
  {/snippet}
</Modal>

<Modal open={logModalOpen} onOpenChange={(o) => (logModalOpen = o)} title="Check and Build Log" wide>
  <DraftOutput
    mode="full"
    check={checked?.result}
    {checkStale}
    build={shownBuild}
    {buildStale}
    onShow={(p) => {
      show(p);
      logModalOpen = false;
    }}
    onClear={clearOutput}
  />
</Modal>

<Modal
  open={pendingNav !== null}
  onOpenChange={(o) => {
    if (!o) pendingNav = null;
  }}
  title="Leave Without Saving"
>
  <p class="text-muted">You are about to leave this draft. The unsaved changes are lost.</p>
  {#snippet actions()}
    <button type="button" class="btn btn-danger" onclick={confirmLeave}>Leave</button>
  {/snippet}
</Modal>

<Modal open={confirmDiscard} onOpenChange={(o) => (confirmDiscard = o)} title={`Discard Changes to "${draft.name}"`}>
  <p class="text-muted">The unsaved edits in {changed.length} {changed.length === 1 ? "file" : "files"} are discarded. The saved draft is kept.</p>
  {#snippet actions()}
    <button type="button" class="btn btn-danger" onclick={discardChanges}>Discard</button>
  {/snippet}
</Modal>

<Modal open={confirmDelete} onOpenChange={(o) => (confirmDelete = o)} title={`Delete Draft "${draft.name}"`}>
  <p class="text-muted">The draft and every saved version are deleted.</p>
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={!!working} onclick={remove}>Delete</button>
  {/snippet}
</Modal>
