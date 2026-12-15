<script lang="ts">
  import { markStale } from "#lib/api/queries.ts";
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { defaultLabel, roleNoun } from "#lib/storage.ts";

  interface Props {
    pool: Schema<"Pool">;
    onClose: () => void;
  }
  let { pool, onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  /** The label being typed, from the one the array has. */
  let label = $state(untrack(() => pool.label));
  let error = $state("");

  const rename = createMutation(() => ({
    mutationFn: () =>
      call(api.PATCH("/storage/pools/{uuid}", { params: { path: { uuid: pool.uuid } }, body: { label: label.trim() } })),
    onMutate: () => (error = ""),
    onSuccess: onClose,
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));

  function submit(e: SubmitEvent) {
    e.preventDefault();
    rename.mutate();
  }
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && onClose()}
  title={`Rename ${roleNoun(pool.role)} "${pool.label}"`}
  description="Only the label changes. The mount point stays at {pool.mount_path}."
>
  <form id="{id}-form" class="grid gap-1" onsubmit={submit}>
    <label for="{id}-label" class="text-muted">Label</label>
    <input id="{id}-label" class="input" autocomplete="off" maxlength="160" placeholder={defaultLabel(pool.mount_path)} bind:value={label} />
    {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={rename.isPending || label.trim() === pool.label}>Rename</button>
  {/snippet}
</Modal>
