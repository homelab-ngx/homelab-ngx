<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe } from "#lib/api/client.ts";
  import { markStale, pollWhile } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { bytes, stamp } from "#lib/format.ts";
  import {
    backupKeys,
    FOLDER_KIND_LABEL,
    shortRev,
    type BrowseSnapshotDetail,
    type InstalledRestoreJob,
    type InstalledRestorePlan,
    type InstalledRestoreRequest,
  } from "#lib/backups.ts";

  interface Props {
    open: boolean;
    destinationId: number;
    snapshot: BrowseSnapshotDetail;
    plan: InstalledRestorePlan;
    onClose: () => void;
  }

  let { open, destinationId, snapshot, plan, onClose }: Props = $props();

  const client = useQueryClient();

  let restoreSettings = $state(false);
  let restoreVersion = $state(false);
  let skipped = $state<Record<string, boolean>>({});
  let targets = $state<Record<string, string>>({});
  let error = $state("");
  let jobId = $state("");

  // Reset form state whenever the dialog opens for a snapshot.
  $effect(() => {
    if (open) {
      restoreSettings = false;
      restoreVersion = false;
      skipped = {};
      const next: Record<string, string> = {};
      for (const f of plan.folders) {
        next[f.key] = f.default_target;
      }
      targets = next;
      error = "";
      jobId = "";
    }
  });

  const jobQuery = createQuery(() => ({
    queryKey: backupKeys.installedRestore(jobId),
    queryFn: () =>
      call<InstalledRestoreJob>(
        api.GET("/backup-restores/installed/{job}", { params: { path: { job: jobId } } }),
      ),
    enabled: !!jobId,
    refetchInterval: pollWhile((j: InstalledRestoreJob) => j.status === "running", false),
  }));

  let settledJob = $state("");
  $effect(() => {
    const j = jobQuery.data;
    if (j && j.status !== "running" && settledJob !== j.id) {
      settledJob = j.id;
      void markStale(client, "stacks");
    }
  });

  const start = createMutation(() => ({
    mutationFn: () => {
      const folders = plan.folders.map((f) => ({
        key: f.key,
        skip: Boolean(skipped[f.key]),
        target: f.kind === "path_variable" ? (targets[f.key] ?? f.default_target).trim() : undefined,
      }));
      const body: InstalledRestoreRequest = {
        snapshot: snapshot.id,
        stack: plan.stack,
        restore_settings: restoreSettings,
        restore_version: restoreVersion,
        folders,
      };
      return call<InstalledRestoreJob>(
        api.POST("/backup-destinations/{id}/restore-installed", {
          params: { path: { id: destinationId } },
          body,
        }),
      );
    },
    onMutate: () => (error = ""),
    onSuccess: (j: InstalledRestoreJob) => {
      jobId = j.id;
      client.setQueryData(backupKeys.installedRestore(j.id), j);
    },
    onError: (e: unknown) => (error = describe(e)),
  }));

  const cancel = createMutation(() => ({
    mutationFn: () =>
      call<InstalledRestoreJob>(
        api.POST("/backup-restores/installed/{job}/cancel", { params: { path: { job: jobId } } }),
      ),
    onSuccess: (j: InstalledRestoreJob) => {
      client.setQueryData(backupKeys.installedRestore(j.id), j);
    },
    onError: (e: unknown) => (error = describe(e)),
  }));

  const job = $derived(jobQuery.data ?? null);
  const running = $derived(start.isPending || job?.status === "running");

  const missingArrayFolder = $derived(
    plan.folders.find(
      (f) =>
        f.kind === "path_variable" &&
        !skipped[f.key] &&
        f.target_missing_array &&
        (targets[f.key] ?? f.default_target).trim() === f.default_target,
    ) ?? null,
  );

  const blocker = $derived.by(() => {
    if (plan.newer_format) {
      return plan.core_version
        ? `Update this server to core ${plan.core_version} or later first.`
        : "Update this server before restoring this snapshot.";
    }
    if (plan.has_previous_copy) {
      return "Remove or swap back the previous copy before restoring again.";
    }
    if (plan.newer_commit && !restoreVersion) {
      return "This snapshot is from a newer stack commit. Tick Restore Version to continue.";
    }
    if (missingArrayFolder) {
      return `Change the target for ${missingArrayFolder.label || missingArrayFolder.key} or skip it.`;
    }
    return "";
  });

  function handleOpenChange(next: boolean) {
    if (!next && !running) {
      onClose();
    }
  }
</script>

<Modal
  {open}
  onOpenChange={handleOpenChange}
  wide
  title={`Restore Stack "${snapshot.label || plan.stack}"`}
>
  <div class="space-y-4">
    <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)_auto_minmax(0,1fr)]">
      <dt class="text-muted">Stack</dt>
      <dd>{plan.stack}</dd>
      <dt class="text-muted">Snapshot</dt>
      <dd>{stamp(snapshot.time)}</dd>
      <dt class="text-muted">Installed Version</dt>
      <dd title={plan.installed_commit}>{shortRev(plan.installed_commit ?? "")}</dd>
      <dt class="text-muted">Backup Version</dt>
      <dd title={plan.snapshot_commit}>{shortRev(plan.snapshot_commit ?? "")}</dd>
      {#if plan.state_dir}
        <dt class="text-muted">State Folder</dt>
        <dd class="truncate sm:col-span-3" title={plan.state_dir}>{plan.state_dir}</dd>
      {/if}
    </dl>

    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {/if}

    {#if job}
      <div role="status" class="rounded-lg border border-line bg-sunken px-4 py-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="font-semibold">{job.phase || "Restoring"}</span>
          {#if job.status === "running"}
            <Pill tone="info">running</Pill>
          {:else if job.status === "success"}
            <Pill tone="ok">restored</Pill>
          {:else if job.status === "cancelled"}
            <Pill tone="warn">cancelled</Pill>
          {:else}
            <Pill tone="bad">failed</Pill>
          {/if}
        </div>
        {#if job.error}
          <p class="mt-2 text-bad">{job.error}</p>
        {/if}
        {#if job.status === "success"}
          <p class="mt-2 text-muted">
            Previous copy kept beside the stack.
            <a class="link" href="/stacks/{encodeURIComponent(plan.stack)}">Go to Stack</a>
          </p>
        {/if}
      </div>
    {:else}
      {#if plan.has_previous_copy}
        <p role="alert" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          A previous copy already exists for this stack.
          <a class="underline" href="/stacks/{encodeURIComponent(plan.stack)}">Go to Stack</a>
        </p>
      {/if}

      <fieldset class="space-y-2">
        <legend class="font-semibold">Options</legend>
        <label class="flex items-start gap-2.5">
          <input type="checkbox" class="mt-0.5 accent-accent" bind:checked={restoreSettings} />
          <span>
            <Help label="Restore Settings">
              Replace this stack's variables, links, added folders and outbound access from the backup.
            </Help>
          </span>
        </label>
        <label class="flex items-start gap-2.5">
          <input type="checkbox" class="mt-0.5 accent-accent" bind:checked={restoreVersion} />
          <span>
            <Help label="Restore Version">
              Build and run the backup's stack commit and nixpkgs revision instead of the installed one.
            </Help>
          </span>
        </label>
      </fieldset>

      <section aria-labelledby="restore-folders-h">
        <h3 id="restore-folders-h" class="font-semibold">Folders</h3>
        {#if plan.folders.length === 0}
          <p class="mt-2 text-muted">No data folders in this snapshot.</p>
        {:else}
          <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label w-px px-3 py-2">Include</th>
                  <th scope="col" class="label px-3 py-2">Folder</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Kind</th>
                  <th scope="col" class="label px-3 py-2">Target</th>
                  <th scope="col" class="label px-3 py-2">Size</th>
                </tr>
              </thead>
              <tbody>
                {#each plan.folders as f (f.key)}
                  {@const isSkipped = Boolean(skipped[f.key])}
                  <tr class="border-b border-line align-top last:border-0 {isSkipped ? 'opacity-60' : ''}">
                    <td class="px-3 py-2.5">
                      <input
                        type="checkbox"
                        class="accent-accent"
                        aria-label={`Include ${f.label || f.key}`}
                        checked={!isSkipped}
                        onchange={(e) => {
                          skipped[f.key] = !e.currentTarget.checked;
                        }}
                      />
                    </td>
                    <td class="px-3 py-2.5">
                      <span class="font-semibold">{f.label || f.key}</span>
                      {#if f.label && f.label !== f.key}
                        <div class="text-xs text-muted">{f.key}</div>
                      {/if}
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-sm:hidden">
                      {FOLDER_KIND_LABEL[f.kind] ?? (f.kind || "–")}
                    </td>
                    <td class="px-3 py-2.5">
                      {#if f.kind === "path_variable"}
                        <input
                          type="text"
                          class="input w-full"
                          aria-label={`Target for ${f.label || f.key}`}
                          disabled={isSkipped}
                          value={targets[f.key] ?? f.default_target}
                          oninput={(e) => {
                            targets[f.key] = e.currentTarget.value;
                          }}
                        />
                        {#if f.target_missing_array && !isSkipped && (targets[f.key] ?? f.default_target).trim() === f.default_target}
                          <p class="mt-1 text-xs text-warn">Target array is not mounted.</p>
                        {/if}
                      {:else}
                        <span class="block max-w-xs truncate text-muted" title={f.default_target}>
                          {f.default_target || "–"}
                        </span>
                      {/if}
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap tabular-nums">{bytes(f.size)}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </section>

      <p class="text-muted">
        {#if plan.autostart}
          The old state stays as {plan.stack}.old until removed.
        {:else}
          Start at Boot is off; the stack stays stopped.
        {/if}
      </p>

      {#if blocker}
        <p role="alert" class="text-xs text-warn">{blocker}</p>
      {/if}
    {/if}
  </div>

  {#snippet actions()}
    {#if job && job.status === "running"}
      <button type="button" class="btn btn-danger" disabled={cancel.isPending} onclick={() => cancel.mutate()}>
        Cancel Restore
      </button>
    {:else if !job}
      <button
        type="button"
        class="btn btn-primary"
        disabled={Boolean(blocker) || start.isPending}
        title={blocker || undefined}
        onclick={() => start.mutate()}
      >
        Restore Stack
      </button>
    {/if}
  {/snippet}
</Modal>
