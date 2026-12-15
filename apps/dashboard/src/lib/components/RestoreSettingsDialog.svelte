<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill, { type Tone } from "#lib/components/Pill.svelte";
  import { stamp } from "#lib/format.ts";
  import {
    SERVER_SECTION_LABEL,
    type BrowseServerSection,
    type BrowseSnapshotDetail,
    type ServerSettingsRestore,
  } from "#lib/backups.ts";

  interface Props {
    open: boolean;
    destinationId: number;
    snapshot: BrowseSnapshotDetail;
    onClose: () => void;
  }

  let { open, destinationId, snapshot, onClose }: Props = $props();

  const client = useQueryClient();

  /** Sections left out of the restore; every section is picked at first. */
  let skipped = $state<Record<string, boolean>>({});
  let error = $state("");
  let result = $state<ServerSettingsRestore | null>(null);

  function reset() {
    skipped = {};
    error = "";
    result = null;
  }

  const picked = $derived(snapshot.sections.filter((s) => !skipped[s.kind]).map((s) => s.kind));

  const restore = createMutation(() => ({
    mutationFn: () =>
      call<ServerSettingsRestore>(
        api.POST("/backup-destinations/{id}/restore-settings", {
          params: { path: { id: destinationId } },
          body: { snapshot: snapshot.id, sections: picked },
        }),
      ),
    onMutate: () => (error = ""),
    onSuccess: (r: ServerSettingsRestore) => {
      result = r;
      void markStale(client);
    },
    onError: (e: unknown) => (error = describe(e)),
  }));

  const blocker = $derived.by(() => {
    if (snapshot.newer_format) {
      return snapshot.core_version
        ? `Update this server to Live Extension ${snapshot.core_version} or later first.`
        : "Update this server before restoring this snapshot.";
    }
    if (picked.length === 0) return "Select at least one section.";
    return "";
  });

  const RESULT_TONE: Record<ServerSettingsRestore["result"], Tone> = {
    restored: "ok",
    partial: "warn",
    missing: "idle",
    failed: "bad",
  };

  const RESULT_LABEL: Record<ServerSettingsRestore["result"], string> = {
    restored: "Restored",
    partial: "Partially completed",
    missing: "Missing",
    failed: "Failed",
  };

  const ARRAY_OUTCOME: Record<string, string> = {
    relabelled: "Renamed",
    imported: "Imported",
    not_found: "Not found",
    failed: "Failed",
  };

  function sectionLabel(kind: BrowseServerSection["kind"]): string {
    return SERVER_SECTION_LABEL[kind] ?? kind;
  }

  function handleOpenChange(next: boolean) {
    if (!next && !restore.isPending) {
      reset();
      onClose();
    }
  }
</script>

<Modal {open} onOpenChange={handleOpenChange} wide title={`Restore Server Settings from "${snapshot.server_name}"`}>
  <div class="space-y-4">
    <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)_auto_minmax(0,1fr)]">
      <dt class="text-muted">Server</dt>
      <dd class="truncate" title={snapshot.server_id}>{snapshot.server_name}</dd>
      <dt class="text-muted">Snapshot</dt>
      <dd>{stamp(snapshot.time)}</dd>
      <dt class="text-muted">Live Extension Version</dt>
      <dd>{snapshot.core_version || "–"}</dd>
    </dl>

    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {/if}

    {#if result}
      <div class="overflow-x-auto rounded-lg border border-line bg-surface" role="status">
        <table class="w-full border-collapse text-left">
          <thead>
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-2">Section</th>
              <th scope="col" class="label px-3 py-2">Result</th>
              <th scope="col" class="label px-3 py-2">Items</th>
            </tr>
          </thead>
          <tbody>
            {#each result.sections as sec (sec.kind)}
              <tr class="border-b border-line align-top last:border-0">
                <td class="px-3 py-2.5">
                  <span class="font-semibold">{sectionLabel(sec.kind)}</span>
                  {#if sec.error}
                    <p class="mt-1 text-bad">{sec.error}</p>
                  {/if}
                  {#if sec.kept.length > 0}
                    <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs">
                      <dt class="text-muted">Kept</dt>
                      <dd>{sec.kept.join(", ")}</dd>
                    </dl>
                  {/if}
                  {#if sec.arrays.length > 0}
                    <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
                      {#each sec.arrays as a (a.uuid)}
                        <dt class="truncate" title={a.uuid}>{a.label || a.uuid}</dt>
                        <dd class={a.outcome === "failed" ? "text-bad" : "text-muted"} title={a.error || undefined}>
                          {ARRAY_OUTCOME[a.outcome] ?? a.outcome}
                        </dd>
                      {/each}
                    </dl>
                  {/if}
                </td>
                <td class="px-3 py-2.5 whitespace-nowrap"><Pill tone={RESULT_TONE[sec.result]}>{RESULT_LABEL[sec.result]}</Pill></td>
                <td class="px-3 py-2.5 tabular-nums">{sec.count}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <fieldset>
        <legend class="font-semibold">
          <Help label="Sections">
            Each picked section replaces what is on this server. Restored destinations keep their recovery kit
            confirmed. The network address stays as it is. Restore settings before stacks: deploy keys let a stack
            from a private repository install.
          </Help>
        </legend>
        <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full border-collapse text-left">
            <thead>
              <tr class="border-b border-line bg-sunken">
                <th scope="col" class="label w-px px-3 py-2">Include</th>
                <th scope="col" class="label px-3 py-2">Section</th>
                <th scope="col" class="label px-3 py-2">Items</th>
              </tr>
            </thead>
            <tbody>
              {#each snapshot.sections as sec (sec.kind)}
                <tr class="border-b border-line last:border-0">
                  <td class="px-3 py-2.5">
                    <input
                      type="checkbox"
                      class="accent-accent"
                      aria-label={`Include ${sectionLabel(sec.kind)}`}
                      checked={!skipped[sec.kind]}
                      onchange={(e) => {
                        skipped[sec.kind] = !e.currentTarget.checked;
                      }}
                    />
                  </td>
                  <td class="px-3 py-2.5">{sectionLabel(sec.kind)}</td>
                  <td class="px-3 py-2.5 tabular-nums">{sec.count}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </fieldset>

      <p>Selected sections on this server will be replaced. Unselected sections and the network address remain unchanged.</p>

      {#if blocker}
        <p role="alert" class="text-xs text-warn">{blocker}</p>
      {/if}
    {/if}
  </div>

  {#snippet actions()}
    {#if !result}
      <button
        type="button"
        class="btn btn-primary"
        disabled={Boolean(blocker) || restore.isPending}
        title={blocker || undefined}
        onclick={() => restore.mutate()}
      >
        {restore.isPending ? "Restoring…" : "Restore Server Settings"}
      </button>
    {/if}
  {/snippet}
</Modal>
