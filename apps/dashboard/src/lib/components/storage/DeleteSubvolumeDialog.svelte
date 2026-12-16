<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { onMount } from "svelte";
  import { api, call, describe, ProblemError, type Schema } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { bytes } from "#lib/format.ts";

  let { path, onClose }: { path: string; onClose: () => void } = $props();
  const client = useQueryClient();
  let preview = $state<Schema<"SubvolumeDeletePreview">>();
  let error = $state("");
  let confirmed = $state(false);

  onMount(() => {
    const controller = new AbortController();
    call<Schema<"SubvolumeDeletePreview">>(
      api.GET("/storage/subvolume/delete-preview", { params: { query: { path } }, signal: controller.signal }),
    ).then(
      (result) => (preview = result),
      (e) => (error = describe(e)),
    );
    return () => controller.abort();
  });

  const remove = createMutation(() => ({
    mutationFn: (identity: string) =>
      call(api.DELETE("/storage/subvolume", { params: { query: { path, identity, delete_all_data: confirmed } } })),
    onSuccess: onClose,
    onError: (e: unknown) => {
      error = e instanceof ProblemError && e.code === "subvolume_not_empty"
        ? "The subvolume now contains data. Open Delete Subvolume again to review it."
        : describe(e);
    },
    onSettled: () => markStale(client, "storage"),
  }));
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title="Delete Subvolume" closeLabel={error || remove.isPending ? "Close" : "Cancel"}>
  <div class="grid gap-3 [overflow-wrap:anywhere]">
    <p class="font-medium">{path}</p>
    {#if error}
      <p role="alert" class="text-bad">{error}</p>
    {:else if remove.isPending}
      <p role="status">Deleting subvolume… Follow the job in Jobs.</p>
    {:else if !preview}
      <p role="status">Checking dependencies and counting files…</p>
    {:else}
      {#if preview.non_empty}
        <p>The subvolume and all its contents will be permanently deleted.</p>
        <dl class="flex flex-wrap gap-x-8 gap-y-2 tabular-nums">
          <div><dt class="label">Files</dt><dd>{preview.files.toLocaleString()}</dd></div>
          <div><dt class="label">Total File Size</dt><dd>{bytes(preview.bytes)}</dd></div>
        </dl>
        <p class="text-bad">You cannot undo this action.</p>
      {:else}
        <p>This empty subvolume will be permanently deleted.</p>
      {/if}
      {#if preview.snapshots}
        <p>Existing bcachefs snapshots will be kept. The space they use will not be freed.</p>
      {/if}
      {#if preview.non_empty}
        <label class="flex items-center gap-2 p-1 font-semibold">
          <input type="checkbox" bind:checked={confirmed} /> DELETE ALL DATA
        </label>
      {/if}
    {/if}
  </div>
  {#snippet actions()}
    {#if preview && !error && !remove.isPending}
      {@const current = preview}
      <button type="button" class="btn btn-danger" disabled={current.non_empty && !confirmed} onclick={() => remove.mutate(current.identity)}>Delete</button>
    {/if}
  {/snippet}
</Modal>
