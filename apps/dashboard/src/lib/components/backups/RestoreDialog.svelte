<script lang="ts">
  import { api, call, describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { bytes, stamp } from "#lib/format.ts";
  import {
    shortRev,
    type Destination,
    type RestoreFolderOverride,
    type RestoreOperation,
    type RestorePlan,
    type RestorePlanFolder,
    type RestorePlanStack,
    type RestoreStackRequest,
  } from "#lib/backups.ts";

  interface Props {
    destination: Destination;
    initialServerId?: string;
    initialStacks?: { stack: string; snapshot_id?: string }[];
    onStarted: (op: RestoreOperation) => void;
    onClose: () => void;
  }
  let { destination, initialServerId = "", initialStacks, onStarted, onClose }: Props = $props();

  const formId = $props.id();
  const servers = $derived(destination.summary?.servers ?? []);

  let serverId = $state("");
  let plan = $state<RestorePlan | null>(null);
  let loading = $state(false);
  let submitting = $state(false);
  let error = $state("");

  /** Per-stack editable selection, installed-restore toggles, and per-folder target/skip draft keyed by `${stack}::${key}`. */
  let selectedStacks = $state<Record<string, boolean>>({});
  let restoreSettings = $state<Record<string, boolean>>({});
  let restoreVersion = $state<Record<string, boolean>>({});
  let folderTargets = $state<Record<string, string>>({});
  let folderSkips = $state<Record<string, boolean>>({});

  const fKey = (stack: string, key: string) => `${stack}::${key}`;

  function initDrafts(p: RestorePlan) {
    const nextSel: Record<string, boolean> = {};
    const nextSettings: Record<string, boolean> = {};
    const nextVersion: Record<string, boolean> = {};
    const nextTargets: Record<string, string> = {};
    const nextSkips: Record<string, boolean> = {};
    for (const st of p.stacks) {
      nextSel[st.stack] = st.error_code === "";
      nextSettings[st.stack] = false;
      nextVersion[st.stack] = false;
      for (const f of st.folders) {
        const k = fKey(st.stack, f.key);
        nextTargets[k] = f.default_target;
        nextSkips[k] = false;
      }
    }
    selectedStacks = nextSel;
    restoreSettings = nextSettings;
    restoreVersion = nextVersion;
    folderTargets = nextTargets;
    folderSkips = nextSkips;
  }

  async function loadPlan(chosenServer: string, stacks?: { stack: string; snapshot_id?: string }[]) {
    loading = true;
    error = "";
    plan = null;
    try {
      const body =
        stacks && stacks.length > 0
          ? { server_id: chosenServer, stacks }
          : { server_id: chosenServer, all_stacks: true };
      const res = await call<RestorePlan>(
        api.POST("/backup-destinations/{id}/restore-plan", {
          params: { path: { id: destination.id } },
          body,
        }),
      );
      plan = res;
      if (res.server_id && !chosenServer) {
        serverId = res.server_id;
      }
      initDrafts(res);
    } catch (e) {
      error = describe(e);
    } finally {
      loading = false;
    }
  }

  let initialized = false;
  $effect(() => {
    if (initialized) return;
    initialized = true;
    const startServer = initialServerId || servers[0]?.server_id || "";
    serverId = startServer;
    void loadPlan(startServer, initialStacks);
  });

  function onServerChange(next: string) {
    serverId = next;
    void loadPlan(next);
  }

  const restorableStacks = $derived((plan?.stacks ?? []).filter((s) => s.error_code === ""));
  const chosenStacks = $derived(restorableStacks.filter((s) => selectedStacks[s.stack]));
  const chosenInstalled = $derived(chosenStacks.filter((s) => s.installed));

  function folderNeedsFix(stack: RestorePlanStack, f: RestorePlanFolder): boolean {
    const k = fKey(stack.stack, f.key);
    if (folderSkips[k]) return false;
    if (stack.installed && f.kind !== "path_variable") return false;
    const target = (folderTargets[k] ?? "").trim();
    if (!target || !target.startsWith("/") || target === "/") return true;
    if (f.missing_array && target === f.default_target) return true;
    return false;
  }

  const blockedReason = $derived.by(() => {
    if (loading) return "Reading backup snapshots…";
    if (!plan) return "";
    if (restorableStacks.length === 0) return "No restorable stacks are available in this backup.";
    if (chosenStacks.length === 0) return "Select at least one stack to restore.";
    for (const st of chosenStacks) {
      if (st.installed && st.newer_commit && !restoreVersion[st.stack]) {
        return `Select Restore Version for ${st.stack} (snapshot is from a newer commit).`;
      }
      for (const f of st.folders) {
        if (folderNeedsFix(st, f)) {
          return f.missing_array
            ? `Change the target or skip ${f.label} in ${st.stack}.`
            : `Enter an absolute path or skip ${f.label} in ${st.stack}.`;
        }
      }
    }
    return "";
  });

  function selectAll() {
    for (const st of restorableStacks) selectedStacks[st.stack] = true;
  }

  function clearAll() {
    for (const st of restorableStacks) selectedStacks[st.stack] = false;
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!plan || blockedReason || submitting) return;
    submitting = true;
    error = "";
    try {
      const stacksReq: RestoreStackRequest[] = chosenStacks.map((st) => {
        const folders: RestoreFolderOverride[] = [];
        for (const f of st.folders) {
          const k = fKey(st.stack, f.key);
          const skip = !!folderSkips[k];
          const editable = !st.installed || f.kind === "path_variable";
          const target = editable ? (folderTargets[k] ?? "").trim() : "";
          if (skip || (target && target !== f.default_target)) {
            folders.push({ key: f.key, target: target || undefined, skip });
          }
        }
        const req: RestoreStackRequest = {
          stack: st.stack,
          snapshot_id: st.snapshot_id,
          folders: folders.length > 0 ? folders : undefined,
        };
        if (st.installed) {
          if (restoreSettings[st.stack]) req.restore_settings = true;
          if (restoreVersion[st.stack]) req.restore_version = true;
        }
        return req;
      });
      const op = await call<RestoreOperation>(
        api.POST("/backup-destinations/{id}/restore", {
          params: { path: { id: destination.id } },
          body: { server_id: plan.server_id || serverId, stacks: stacksReq },
        }),
      );
      onStarted(op);
    } catch (err) {
      error = describe(err);
    } finally {
      submitting = false;
    }
  }

  const submitLabel = $derived(
    chosenStacks.length === 1 ? "Restore 1 Stack" : `Restore ${chosenStacks.length} Stacks`,
  );
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && !submitting && onClose()}
  title={`Restore from "${destination.name}"`}
  wide={true}
>
  <form id={formId} onsubmit={submit} class="grid gap-4">
    {#if servers.length > 1 && (!initialStacks || initialStacks.length === 0)}
      <div class="grid gap-1">
        <label class="text-muted" for="{formId}-server">Server</label>
        <select
          id="{formId}-server"
          class="input max-w-sm"
          value={serverId}
          disabled={loading || submitting}
          onchange={(e) => onServerChange((e.currentTarget as HTMLSelectElement).value)}
        >
          {#each servers as srv (srv.server_id)}
            <option value={srv.server_id}>
              {srv.server_name} ({srv.stacks} stack{srv.stacks === 1 ? "" : "s"})
            </option>
          {/each}
        </select>
      </div>
    {/if}

    {#if loading}
      <p class="text-muted">Inspecting snapshots…</p>
    {:else if plan}
      {#if chosenInstalled.length > 0}
        <p role="status" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          {#if chosenInstalled.length === 1}
            Restoring replaces the current data of 1 installed stack ({chosenInstalled[0]!.stack}). The previous copy is kept as {chosenInstalled[0]!.stack}.old.
          {:else}
            Restoring replaces the current data of {chosenInstalled.length} installed stacks. Each previous copy is kept as &lt;stack&gt;.old.
          {/if}
        </p>
      {/if}
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="text-xs text-muted">
          <Help label="Directory Targets">
            State directories go to the default app-data array (or a fresh copy beside an installed stack). Path-variable directories return to their path unless changed or skipped.
          </Help>
        </div>
        {#if restorableStacks.length > 1}
          <div class="flex gap-2">
            <button type="button" class="btn btn-sm" onclick={selectAll}>Select All</button>
            <button type="button" class="btn btn-sm" onclick={clearAll}>Clear Selection</button>
          </div>
        {/if}
      </div>

      {#if plan.arrays.length > 0}
        <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs">
          <dt class="text-muted">Mounted Arrays</dt>
          <dd>{plan.arrays.join(", ")}</dd>
        </dl>
      {/if}

      <div class="grid gap-3">
        {#each plan.stacks as st (st.stack)}
          {@const blocked = st.error_code !== ""}
          {@const checked = !!selectedStacks[st.stack]}
          <div class="rounded-lg border border-line bg-surface p-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <label class="flex items-center gap-2 font-semibold">
                <input
                  type="checkbox"
                  class="accent-accent"
                  disabled={blocked || submitting}
                  bind:checked={selectedStacks[st.stack]}
                />
                <span>{st.stack}</span>
              </label>
              <div class="flex flex-wrap items-center gap-3 text-xs text-muted tabular-nums">
                {#if st.short_id}
                  <span title={st.snapshot_id}>Snapshot {st.short_id}</span>
                {/if}
                {#if st.taken_at}
                  <span>{stamp(st.taken_at)}</span>
                {/if}
                {#if st.core_version}
                  <span>Live Extension {st.core_version}</span>
                {/if}
                {#if st.error_code === "update_required"}
                  <Pill tone="bad">Update required</Pill>
                {:else if st.error_code === "previous_copy_exists"}
                  <Pill tone="warn">Previous copy</Pill>
                {:else if st.error_code === "already_installed"}
                  <Pill tone="warn">Installed</Pill>
                {:else if st.error_code}
                  <Pill tone="bad">Unavailable</Pill>
                {:else if st.installed}
                  <Pill tone="info">Installed</Pill>
                {:else}
                  <Pill tone="ok">Ready</Pill>
                {/if}
              </div>
            </div>

            {#if st.error}
              <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-1.5 text-xs text-bad">
                {st.error}
                {#if st.error_code === "previous_copy_exists"}
                  <a class="ml-1 underline" href="/stacks/{encodeURIComponent(st.stack)}">Go to Stack</a>
                {/if}
              </p>
            {:else if checked}
              {#if st.installed}
                <dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-xs sm:grid-cols-[auto_minmax(0,1fr)_auto_minmax(0,1fr)]">
                  <dt class="text-muted">Installed Version</dt>
                  <dd title={st.installed_commit}>{shortRev(st.installed_commit ?? "")}</dd>
                  <dt class="text-muted">Backup Version</dt>
                  <dd title={st.commit}>{shortRev(st.commit ?? "")}</dd>
                  {#if st.state_dir}
                    <dt class="text-muted">State Directory</dt>
                    <dd class="truncate sm:col-span-3" title={st.state_dir}>{st.state_dir}</dd>
                  {/if}
                </dl>

                <fieldset class="mt-3 space-y-1.5 text-xs">
                  <legend class="font-semibold">Options</legend>
                  <label class="flex items-start gap-2">
                    <input
                      type="checkbox"
                      class="mt-0.5 accent-accent"
                      aria-label="Restore Settings for {st.stack}"
                      disabled={submitting}
                      bind:checked={restoreSettings[st.stack]}
                    />
                    <span>
                      <Help label="Restore Settings">
                        Replace this stack's variables, links, added directories and outbound access from the backup.
                      </Help>
                    </span>
                  </label>
                  <label class="flex items-start gap-2">
                    <input
                      type="checkbox"
                      class="mt-0.5 accent-accent"
                      aria-label="Restore Version for {st.stack}"
                      disabled={submitting}
                      bind:checked={restoreVersion[st.stack]}
                    />
                    <span>
                      <Help label="Restore Version">
                        Build and run the backup's stack commit and nixpkgs revision instead of the installed one.
                      </Help>
                    </span>
                  </label>
                </fieldset>
              {/if}

              {#if st.folders.length > 0}
                <div class="mt-3 overflow-x-auto rounded-md border border-line">
                  <table class="w-full border-collapse text-left text-xs">
                    <thead>
                      <tr class="border-b border-line bg-sunken">
                        <th scope="col" class="label px-2.5 py-1.5">Restore</th>
                        <th scope="col" class="label px-2.5 py-1.5">Directory</th>
                        <th scope="col" class="label px-2.5 py-1.5">Size</th>
                        <th scope="col" class="label px-2.5 py-1.5">Target</th>
                      </tr>
                    </thead>
                    <tbody>
                      {#each st.folders as f (f.key)}
                        {@const k = fKey(st.stack, f.key)}
                        {@const skipped = !!folderSkips[k]}
                        {@const needsFix = folderNeedsFix(st, f)}
                        {@const targetEditable = !st.installed || f.kind === "path_variable"}
                        <tr class="border-b border-line align-top last:border-0">
                          <td class="w-px px-2.5 py-2 whitespace-nowrap">
                            <input
                              type="checkbox"
                              class="accent-accent"
                              aria-label="Restore {f.label} for {st.stack}"
                              checked={!skipped}
                              disabled={submitting}
                              onchange={(e) => (folderSkips[k] = !(e.currentTarget as HTMLInputElement).checked)}
                            />
                          </td>
                          <td class="px-2.5 py-2 whitespace-nowrap">
                            <div class="font-medium">{f.label || f.key}</div>
                            <div class="text-muted">{f.kind === "path_variable" ? f.variable || f.key : "State"}</div>
                          </td>
                          <td class="px-2.5 py-2 whitespace-nowrap tabular-nums">
                            {bytes(f.size_bytes)}
                          </td>
                          <td class="px-2.5 py-2">
                            {#if targetEditable}
                              <input
                                type="text"
                                class="input w-full {needsFix ? 'border-warn' : ''}"
                                aria-label="Target path for {f.label} in {st.stack}"
                                disabled={skipped || submitting}
                                bind:value={folderTargets[k]}
                              />
                            {:else}
                              <span class="block max-w-xs truncate text-muted" title={f.default_target}>
                                {f.default_target || "–"}
                              </span>
                            {/if}
                            {#if skipped}
                              <div class="mt-1 text-muted">Skipped</div>
                            {:else if f.missing_array && folderTargets[k]?.trim() === f.default_target}
                              <div class="mt-1 text-warn">Array {f.missing_array_path} is not mounted. Change the target or skip.</div>
                            {/if}
                          </td>
                        </tr>
                      {/each}
                    </tbody>
                  </table>
                </div>
              {:else}
                <p class="mt-2 text-xs text-muted">No data directories in this snapshot.</p>
              {/if}

              {#if st.installed}
                <p class="mt-2 text-xs text-muted">
                  Previous copy stays as {st.stack}.old until deleted.
                  {#if !st.autostart}
                    Autostart is disabled; {st.stack} stays stopped.
                  {/if}
                </p>
              {/if}
            {/if}
          </div>
        {/each}
      </div>
    {/if}

    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {/if}
    {#if blockedReason && !loading}
      <p class="text-xs text-muted">{blockedReason}</p>
    {/if}
  </form>

  {#snippet actions()}
    <button
      type="submit"
      form={formId}
      class="btn btn-primary"
      disabled={!!blockedReason || submitting || !plan}
      title={blockedReason}
    >
      {submitting ? "Starting…" : submitLabel}
    </button>
  {/snippet}
</Modal>
