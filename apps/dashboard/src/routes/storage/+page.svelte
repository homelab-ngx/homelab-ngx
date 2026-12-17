<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { fetchStacks, keys, markStale, poll } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import AddDiskDialog from "#lib/components/storage/AddDiskDialog.svelte";
  import AppDataBox from "#lib/components/storage/AppDataBox.svelte";
  import AppDataDialog from "#lib/components/storage/AppDataDialog.svelte";
  import CreatePoolDialog from "#lib/components/storage/CreatePoolDialog.svelte";
  import DeletePoolDialog from "#lib/components/storage/DeletePoolDialog.svelte";
  import DeleteSubvolumeDialog from "#lib/components/storage/DeleteSubvolumeDialog.svelte";
  import ImportDialog from "#lib/components/storage/ImportDialog.svelte";
  import PartitionsBox from "#lib/components/storage/PartitionsBox.svelte";
  import PhysicalDisksBox from "#lib/components/storage/PhysicalDisksBox.svelte";
  import PoolBox from "#lib/components/storage/PoolBox.svelte";
  import RemoveDiskDialog from "#lib/components/storage/RemoveDiskDialog.svelte";
  import RenameArrayDialog from "#lib/components/storage/RenameArrayDialog.svelte";
  import StorageSettingsCard from "#lib/components/storage/StorageSettingsCard.svelte";
  import SubvolumeProfileDialog from "#lib/components/storage/SubvolumeProfileDialog.svelte";
  import SubvolumesBox from "#lib/components/storage/SubvolumesBox.svelte";
  import UnassignedBox from "#lib/components/storage/UnassignedBox.svelte";
  import SystemDisk from "#lib/components/SystemDisk.svelte";
  import { stackTitles } from "#lib/stacks.ts";
  import { byRole, disksSummary, folderGroups, foldersOf, roleNoun, running, suggestedAppDataPool, usedBy } from "#lib/storage.ts";

  type Pool = Schema<"Pool">;
  type Disk = Schema<"Disk">;
  type Partition = Schema<"Partition">;
  type Subvolume = Schema<"Subvolume">;
  type Found = Schema<"Found">;
  type StorageStatus = Schema<"StorageStatus">;
  type StorageSettings = Schema<"StorageSettings">;

  type Tab = "arrays" | "disks" | "settings";
  const TABS: readonly Tab[] = ["arrays", "disks", "settings"];
  function parseTab(raw: string | null): Tab {
    return raw === "disks" || raw === "settings" ? raw : "arrays";
  }

  const activeTab = $derived<Tab>(parseTab(page.url.searchParams.get("tab")));
  let tabButtons = $state<Record<Tab, HTMLButtonElement | null>>({ arrays: null, disks: null, settings: null });

  function selectTab(next: Tab) {
    const params = new URLSearchParams(page.url.search);
    if (next === "arrays") params.delete("tab");
    else params.set("tab", next);
    const qs = params.toString();
    void goto(qs ? `/storage?${qs}` : "/storage", { replace: true, reset: false });
  }

  function onTabKeydown(e: KeyboardEvent) {
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight" && e.key !== "Home" && e.key !== "End") return;
    e.preventDefault();
    const i = TABS.indexOf(activeTab);
    const next: Tab =
      e.key === "Home"
        ? TABS[0]!
        : e.key === "End"
          ? TABS[TABS.length - 1]!
          : TABS[(i + (e.key === "ArrowRight" ? 1 : TABS.length - 1)) % TABS.length]!;
    selectTab(next);
    tabButtons[next]?.focus();
  }

  const client = useQueryClient();
  const storage = createQuery(() => ({
    queryKey: keys.storage,
    queryFn: () => call<StorageStatus>(api.GET("/storage")),
    // A disk that is leaving an array is followed closely.
    refetchInterval: (q) => (q.state.data?.pools.some((p) => running(p.operation)) ? poll.live : poll.normal),
  }));
  const stacks = createQuery(() => ({ queryKey: keys.stacks, queryFn: fetchStacks }));
  const storageSettings = createQuery(() => ({
    queryKey: keys.storageSettings,
    queryFn: () => call<StorageSettings>(api.GET("/storage-settings")),
    enabled: activeTab === "settings",
  }));
  function onSavedStorageSettings(next: StorageSettings) {
    client.setQueryData(keys.storageSettings, next);
    void markStale(client, "storageSettings");
  }

  const title = $derived(stackTitles(stacks.data));

  const pools = $derived(storage.data?.pools ?? []);
  const grouped = $derived(byRole(pools));
  const orderedPools = $derived([...grouped.caches, ...grouped.pools]);
  const found = $derived(storage.data?.found ?? []);
  const subvolumes = $derived(storage.data?.subvolumes ?? []);
  const spare = $derived(storage.data?.unassigned ?? []);
  const partitions = $derived(storage.data?.partitions ?? []);
  const mountedParts = $derived(partitions.filter((p) => p.state === "mounted"));
  const spareParts = $derived(partitions.filter((p) => p.state !== "mounted"));
  const allDisks = $derived([...pools.flatMap((p) => p.disks), ...spare]);
  const disks = $derived(disksSummary(allDisks));
  const groups = $derived(folderGroups(orderedPools, subvolumes));
  const appDataSuggested = $derived(storage.data ? suggestedAppDataPool(pools, storage.data.app_data.suggested_pool_uuid) : null);

  /** The header's summary: the disk count, then their health when it is known. */
  const status = $derived.by(() => {
    if (storage.isPending) return "Reading disks…";
    const n = allDisks.length;
    const count = `${n} disk${n === 1 ? "" : "s"}`;
    const health =
      disks.failing > 0
        ? `${disks.failing} failing`
        : disks.worn > 0
          ? `${disks.worn} with bad sectors`
          : disks.allChecked
            ? "all healthy"
            : "";
    return health ? `${count} · ${health}` : count;
  });

  let error = $state("");
  let confirm = $state<{ title: string; body: string; label: string; run: () => Promise<unknown> } | null>(null);
  let newSubvolume = $state<Pool | null>(null);
  /** The open array dialog. Each one runs its own request. */
  let dialog = $state<
    | { kind: "appdata" }
    | { kind: "create"; initial?: string[] }
    | { kind: "rename"; pool: Pool }
    | { kind: "import"; found: Found }
    | { kind: "add"; pool: Pool }
    | { kind: "remove"; pool: Pool; disk: Disk }
    | { kind: "delete"; pool: Pool }
    | { kind: "deleteSubvolume"; path: string }
    | { kind: "profile"; pool: Pool; subvolume: Subvolume }
    | null
  >(null);
  /** Stops a removal, or clears one that ended. */
  const endRemoval = (p: Pool) =>
    op.mutate(() => call(api.DELETE("/storage/pools/{uuid}/operation", { params: { path: { uuid: p.uuid } } })));
  let name = $state("");

  /** Runs one storage action; every action reads the pools again. */
  const op = createMutation(() => ({
    mutationFn: (run: () => Promise<unknown>) => run(),
    onMutate: () => (error = ""),
    onSuccess: () => {
      confirm = null;
      newSubvolume = null;
      name = "";
    },
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));
  const measure = createMutation(() => ({
    mutationFn: (paths: string[]) => call(api.POST("/storage/subvolume-usage", { body: { paths } })),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));

  /** The array or partition whose Mount is running, by uuid: its button says so. */
  let mounting = $state("");
  /** Mounts an array by UUID at its mount path. */
  const mount = (p: Pool) => {
    mounting = p.uuid;
    op.mutate(() => call(api.POST("/storage/mount", { body: { uuid: p.uuid } })));
  };
  const mountPartition = (p: Partition, as: string, readOnly: boolean) => {
    mounting = p.uuid;
    op.mutate(() =>
      call(
        api.POST("/storage/partitions/{uuid}/mount", {
          params: { path: { uuid: p.uuid } },
          body: { name: as || undefined, read_only: readOnly || undefined },
        }),
      ),
    );
  };
  const partitionAutoMount = (p: Partition, on: boolean) =>
    op.mutate(() => call(api.PATCH("/storage/partitions/{uuid}", { params: { path: { uuid: p.uuid } }, body: { auto_mount: on } })));
  const askUnmountPartition = (p: Partition) =>
    (confirm = {
      title: `Unmount Partition "${p.mount_name}"`,
      body: `${p.mountdir} will be unmounted. Existing files will be retained. Stop stacks using it first.`,
      label: "Unmount",
      run: () => call(api.POST("/storage/partitions/{uuid}/unmount", { params: { path: { uuid: p.uuid } } })),
    });
  const autoMount = (p: Pool, on: boolean) =>
    op.mutate(() => call(api.PATCH("/storage/pools/{uuid}", { params: { path: { uuid: p.uuid } }, body: { auto_mount: on } })));
  const askUnmount = (p: Pool) =>
    (confirm = {
      title: `Unmount ${roleNoun(p.role)} "${p.label}"`,
      body: `${p.mountdir} will be unmounted. Existing files will be retained. Stop stacks using it first.`,
      label: "Unmount",
      run: () => call(api.POST("/storage/unmount", { body: { mountpoint: p.mountdir } })),
    });
  function create(e: SubmitEvent) {
    e.preventDefault();
    const p = newSubvolume;
    if (!p) return;
    const path = `${p.mountdir}/${name.trim().replace(/^\/+/, "")}`;
    op.mutate(() => call(api.POST("/storage/subvolume", { body: { path } })));
  }

  const toneText = { ok: "text-muted", warn: "text-warn", bad: "text-bad", info: "text-muted", running: "text-muted", idle: "text-muted" } as const;
</script>

<svelte:head><title>Storage · Homelab-ngx</title></svelte:head>

<div class="flex flex-wrap items-start justify-between gap-3">
  <div>
    <h1 class="text-2xl md:text-3xl font-semibold tracking-tight">Storage</h1>
    <p class="mt-0.5 {toneText[disks.tone]}">{status}</p>
  </div>
  {#if spare.length > 0 && (pools.length > 0 || activeTab !== "arrays")}
    <span class="flex flex-wrap items-center gap-3 pt-1">
      <button type="button" class="btn btn-primary" onclick={() => (dialog = { kind: "create" })}>Create Cache or Pool</button>
    </span>
  {/if}
</div>

<div role="tablist" aria-label="Storage" class="mt-4 flex items-center gap-5 overflow-x-auto border-b border-line">
  <button
    bind:this={tabButtons.arrays}
    id="tab-arrays"
    type="button"
    role="tab"
    tabindex={activeTab === "arrays" ? 0 : -1}
    aria-selected={activeTab === "arrays"}
    aria-controls="panel-arrays"
    onclick={() => selectTab("arrays")}
    onkeydown={onTabKeydown}
    class="-mb-px inline-flex items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'arrays'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Arrays & Subvolumes</span>
  </button>
  <button
    bind:this={tabButtons.disks}
    id="tab-disks"
    type="button"
    role="tab"
    tabindex={activeTab === "disks" ? 0 : -1}
    aria-selected={activeTab === "disks"}
    aria-controls="panel-disks"
    onclick={() => selectTab("disks")}
    onkeydown={onTabKeydown}
    class="-mb-px inline-flex items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'disks'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Disks & Drives</span>
    {#if allDisks.length > 0}
      <span
        class="rounded-full px-1.5 py-0.5 text-xs tabular-nums {activeTab === 'disks'
          ? 'bg-accent-soft text-accent'
          : 'bg-sunken text-muted'}"
      >
        {allDisks.length}
      </span>
    {/if}
  </button>
  <button
    bind:this={tabButtons.settings}
    id="tab-settings"
    type="button"
    role="tab"
    tabindex={activeTab === "settings" ? 0 : -1}
    aria-selected={activeTab === "settings"}
    aria-controls="panel-settings"
    onclick={() => selectTab("settings")}
    onkeydown={onTabKeydown}
    class="-mb-px inline-flex items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'settings'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Settings</span>
  </button>
</div>

{#if error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}
{#if storage.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(storage.error)}</p>
{/if}

{#if activeTab === "arrays"}
  <div id="panel-arrays" role="tabpanel" aria-labelledby="tab-arrays" class="mt-5 grid gap-5">
    {#if storage.data && pools.length === 0}
      <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line bg-surface px-4 py-3">
        <p class="text-muted">
          No Cache or Pool configured. <a class="link" href="/storage/browse">Browse Stack Directories</a>
        </p>
        {#if spare.length > 0}
          <button type="button" class="btn btn-primary" onclick={() => (dialog = { kind: "create" })}>Create Cache or Pool</button>
        {/if}
      </div>
    {/if}

    {#if found.length > 0}
      <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line bg-surface px-4 py-3">
        <div class="flex flex-wrap items-center gap-2.5">
          <Pill tone="info">{found.length} unimported {found.length === 1 ? "array" : "arrays"}</Pill>
          <span class="text-muted">Existing bcachefs storage found on attached disks.</span>
        </div>
        <button type="button" class="btn btn-sm" onclick={() => selectTab("disks")}>Review Disks</button>
      </div>
    {/if}

    {#if storage.data && !storage.data.app_data.path}
      <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line bg-surface px-4 py-3">
        <div class="flex flex-wrap items-center gap-2.5">
          <Pill tone="warn">No snapshot support</Pill>
          <span class="text-muted">App data is on the system disk. Backups cannot snapshot it.</span>
        </div>
        {#if appDataSuggested}
          <button type="button" class="btn btn-sm" onclick={() => (dialog = { kind: "appdata" })}>Set Up App Data</button>
        {:else}
          <button type="button" class="btn btn-sm" onclick={() => selectTab("settings")}>Open Storage Settings</button>
        {/if}
      </div>
    {/if}

    {#if orderedPools.length > 0}
      <section aria-label="Arrays" class="grid grid-cols-1 gap-4 xl:grid-cols-2">
        {#each orderedPools as p (p.uuid)}
          <PoolBox
            pool={p}
            folders={foldersOf(p, subvolumes)}
            busy={op.isPending}
            mounting={mounting === p.uuid}
            appDataPath={p.uuid === storage.data?.app_data.pool_uuid ? storage.data.app_data.path : undefined}
            onMount={() => mount(p)}
            onRename={() => (dialog = { kind: "rename", pool: p })}
            onAutoMount={(on) => autoMount(p, on)}
            onAddDisk={() => (dialog = { kind: "add", pool: p })}
            onUnmount={() => askUnmount(p)}
            onDelete={() => (dialog = { kind: "delete", pool: p })}
            onEndRemoval={() => endRemoval(p)}
            onViewDisks={() => selectTab("disks")}
          />
        {/each}
      </section>
    {/if}

    {#if groups.length > 0}
      <SubvolumesBox
        {groups}
        stacks={stacks.data ?? []}
        busy={op.isPending}
        measuring={measure.isPending}
        onMeasure={() => measure.mutate(groups.flatMap((g) => g.folders.map((f) => f.path)))}
        onNew={(p) => (newSubvolume = p)}
        onProfile={(pool, subvolume) => (dialog = { kind: "profile", pool, subvolume })}
        onDelete={(path) => (dialog = { kind: "deleteSubvolume", path })}
      />
    {/if}

    <SystemDisk />
  </div>
{:else if activeTab === "disks"}
  <div id="panel-disks" role="tabpanel" aria-labelledby="tab-disks" class="mt-5 grid gap-5">
    <PhysicalDisksBox
      pools={orderedPools}
      {spare}
      busy={op.isPending}
      onRemoveDisk={(pool, disk) => (dialog = { kind: "remove", pool, disk })}
      onEndRemoval={endRemoval}
      onCreateFromDisk={(path) => (dialog = { kind: "create", initial: [path] })}
    />

    {#if storage.data && (found.length > 0 || spareParts.length > 0)}
      <UnassignedBox
        {found}
        partitions={spareParts}
        busy={op.isPending}
        {mounting}
        onImport={(f) => (dialog = { kind: "import", found: f })}
        onErase={(f) => (dialog = { kind: "create", initial: f.disks.map((d) => d.path) })}
        onMount={mountPartition}
      />
    {/if}

    {#if mountedParts.length > 0}
      <PartitionsBox partitions={mountedParts} stacks={stacks.data ?? []} busy={op.isPending} onAutoMount={partitionAutoMount} onUnmount={askUnmountPartition} />
    {/if}
  </div>
{:else}
  <div id="panel-settings" role="tabpanel" aria-labelledby="tab-settings" class="mx-auto mt-5 w-full max-w-4xl">
    <div class="divide-y divide-line">
      {#if storage.data}
        <div class="pb-6">
          <AppDataBox appData={storage.data.app_data} {pools} onSetup={() => (dialog = { kind: "appdata" })} />
        </div>
      {/if}
      <div class={storage.data ? "pt-6" : ""}>
        {#if storageSettings.error}
          <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(storageSettings.error)}</p>
        {:else if storageSettings.data}
          {#key JSON.stringify(storageSettings.data)}
            <StorageSettingsCard settings={storageSettings.data} onSaved={onSavedStorageSettings} />
          {/key}
        {:else}
          <p class="text-muted">Loading…</p>
        {/if}
      </div>
    </div>
  </div>
{/if}

{#if newSubvolume}
  {@const p = newSubvolume}
  <Modal
    open={true}
    onOpenChange={(o) => !o && (newSubvolume = null)}
    title="New Subvolume on {p.mountdir}"
  >
    <form id="new-subvolume" class="grid gap-1.5" onsubmit={create}>
      <div class="text-muted">
        <Help label="Name">
          A directory the Cache or Pool keeps as its own unit, with its own size and snapshots. Moving files between subvolumes copies them, and
          hard links cannot cross: keep downloads and the library they link to in one.
        </Help>
      </div>
      <div class="flex items-center gap-1.5">
        <span class="text-muted">{p.mountdir}/</span>
        <input id="subvolume-name" class="input min-w-0 flex-1" autocomplete="off" aria-label="Subvolume name" bind:value={name} />
      </div>
      {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
    </form>
    {#snippet actions()}
      <button type="submit" form="new-subvolume" class="btn btn-primary" disabled={op.isPending || !name.trim()}>Create Subvolume</button>
    {/snippet}
  </Modal>
{/if}

{#if dialog?.kind === "appdata" && storage.data}
  <AppDataDialog appData={storage.data.app_data} {pools} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "create"}
  <CreatePoolDialog {spare} {pools} initial={dialog.initial} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "rename"}
  <RenameArrayDialog pool={dialog.pool} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "import"}
  <ImportDialog found={dialog.found} {pools} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "add"}
  <AddDiskDialog pool={dialog.pool} {spare} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "remove"}
  <RemoveDiskDialog pool={dialog.pool} disk={dialog.disk} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "delete"}
  <DeletePoolDialog pool={dialog.pool} users={usedBy(dialog.pool.mountdir || dialog.pool.mount_path, stacks.data ?? []).map(title)} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "deleteSubvolume"}
  <DeleteSubvolumeDialog path={dialog.path} onClose={() => (dialog = null)} />
{:else if dialog?.kind === "profile"}
  <SubvolumeProfileDialog pool={dialog.pool} subvolume={dialog.subvolume} onClose={() => (dialog = null)} />
{/if}

{#if confirm}
  {@const c = confirm}
  <Modal open={true} onOpenChange={(o) => !o && (confirm = null)} title={c.title} description={c.body}>
    {#if error}<p class="text-bad">{error}</p>{/if}
    {#snippet actions()}
      <button type="button" class="btn btn-danger" disabled={op.isPending} onclick={() => op.mutate(c.run)}>{c.label}</button>
    {/snippet}
  </Modal>
{/if}
