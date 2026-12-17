<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { fetchStacks, keys, markStale, poll } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import AddDiskDialog from "#lib/components/storage/AddDiskDialog.svelte";
  import AppDataBox from "#lib/components/storage/AppDataBox.svelte";
  import AppDataDialog from "#lib/components/storage/AppDataDialog.svelte";
  import CreatePoolDialog from "#lib/components/storage/CreatePoolDialog.svelte";
  import DeleteSubvolumeDialog from "#lib/components/storage/DeleteSubvolumeDialog.svelte";
  import DeletePoolDialog from "#lib/components/storage/DeletePoolDialog.svelte";
  import ImportDialog from "#lib/components/storage/ImportDialog.svelte";
  import PartitionsBox from "#lib/components/storage/PartitionsBox.svelte";
  import PoolBox from "#lib/components/storage/PoolBox.svelte";
  import RemoveDiskDialog from "#lib/components/storage/RemoveDiskDialog.svelte";
  import RenameArrayDialog from "#lib/components/storage/RenameArrayDialog.svelte";
  import SubvolumeProfileDialog from "#lib/components/storage/SubvolumeProfileDialog.svelte";
  import SubvolumesBox from "#lib/components/storage/SubvolumesBox.svelte";
  import UnassignedBox from "#lib/components/storage/UnassignedBox.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import SystemDisk from "#lib/components/SystemDisk.svelte";
  import { stackTitles } from "#lib/stacks.ts";
  import { byRole, disksSummary, folderGroups, foldersOf, roleNoun, running, usedBy } from "#lib/storage.ts";
  import { setAdvanced, storageView } from "#lib/storageView.svelte.ts";

  type Pool = Schema<"Pool">;
  type Disk = Schema<"Disk">;
  type Partition = Schema<"Partition">;
  type Subvolume = Schema<"Subvolume">;
  type Found = Schema<"Found">;
  type StorageStatus = Schema<"StorageStatus">;

  const client = useQueryClient();
  const storage = createQuery(() => ({
    queryKey: keys.storage,
    queryFn: () => call<StorageStatus>(api.GET("/storage")),
    // A disk that is leaving an array is followed closely.
    refetchInterval: (q) => (q.state.data?.pools.some((p) => running(p.operation)) ? poll.live : poll.normal),
  }));
  const stacks = createQuery(() => ({ queryKey: keys.stacks, queryFn: fetchStacks }));
  const title = $derived(stackTitles(stacks.data));

  const pools = $derived(storage.data?.pools ?? []);
  const grouped = $derived(byRole(pools));
  const found = $derived(storage.data?.found ?? []);
  const subvolumes = $derived(storage.data?.subvolumes ?? []);
  const spare = $derived(storage.data?.unassigned ?? []);
  // A partition is a file system that is not bcachefs, for copying files only: with Advanced
  // on, the mounted ones are listed under the subvolumes, the others with the spare disks.
  const partitions = $derived(storage.data?.partitions ?? []);
  const mountedParts = $derived(partitions.filter((p) => p.state === "mounted"));
  const spareParts = $derived(partitions.filter((p) => p.state !== "mounted"));
  const allDisks = $derived([...pools.flatMap((p) => p.disks), ...spare]);
  const disks = $derived(disksSummary(allDisks));
  const groups = $derived(folderGroups(pools, subvolumes));
  const advanced = $derived(storageView.advanced);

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
  <span class="flex flex-wrap items-center gap-3 pt-1">
    <a class="btn" href="/settings/storage">Storage Settings</a>
    {#if spare.length > 0}
      <button type="button" class="btn btn-primary" onclick={() => (dialog = { kind: "create" })}>Create Cache or Pool</button>
    {/if}
    <span class="flex items-center gap-2">
      <span aria-hidden="true">Advanced</span>
      <Switch checked={advanced} label="Advanced" onChange={setAdvanced} />
    </span>
  </span>
</div>

{#if error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}
{#if storage.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(storage.error)}</p>
{/if}

<div class="mt-5 grid gap-5">
  {#if storage.data && pools.length === 0}
    <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">
      No Cache or Pool configured. <a class="link" href="/storage/browse">Browse Stack Directories</a>
    </p>
  {/if}

  {#snippet arrays(heading: string, list: Pool[])}
    {#if list.length > 0}
      <section class="grid gap-3" aria-label={heading}>
        <h2 class="font-semibold">{heading}</h2>
        {#each list as p (p.uuid)}
          <PoolBox
            pool={p}
            folders={foldersOf(p, subvolumes)}
            {advanced}
            busy={op.isPending}
            mounting={mounting === p.uuid}
            appDataPath={p.uuid === storage.data?.app_data.pool_uuid ? storage.data.app_data.path : undefined}
            onMount={() => mount(p)}
            onRename={() => (dialog = { kind: "rename", pool: p })}
            onAutoMount={(on) => autoMount(p, on)}
            onAddDisk={() => (dialog = { kind: "add", pool: p })}
            onRemoveDisk={(d) => (dialog = { kind: "remove", pool: p, disk: d })}
            onUnmount={() => askUnmount(p)}
            onDelete={() => (dialog = { kind: "delete", pool: p })}
            onEndRemoval={() => endRemoval(p)}
          />
        {/each}
      </section>
    {/if}
  {/snippet}
  {@render arrays("Cache Arrays", grouped.caches)}
  {@render arrays("Pool Arrays", grouped.pools)}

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

  <!-- App Data is an Advanced card, except while it is not set up: the Overview links here for that. -->
  {#if storage.data && (advanced || !storage.data.app_data.path)}
    <AppDataBox appData={storage.data.app_data} {pools} onSetup={() => (dialog = { kind: "appdata" })} />
  {/if}

  {#if advanced && mountedParts.length > 0}
    <PartitionsBox partitions={mountedParts} stacks={stacks.data ?? []} busy={op.isPending} onAutoMount={partitionAutoMount} onUnmount={askUnmountPartition} />
  {/if}

  {#if storage.data && (advanced || found.length > 0)}
    <UnassignedBox
      {found}
      disks={spare}
      partitions={spareParts}
      {advanced}
      busy={op.isPending}
      {mounting}
      onImport={(f) => (dialog = { kind: "import", found: f })}
      onErase={(f) => (dialog = { kind: "create", initial: f.disks.map((d) => d.path) })}
      onMount={mountPartition}
    />
  {/if}

  <SystemDisk />
</div>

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
