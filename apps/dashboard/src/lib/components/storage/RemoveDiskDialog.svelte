<script lang="ts">
  import { markStale } from "#lib/api/queries.ts";
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { removeBlocked, roleNoun } from "#lib/storage.ts";

  interface Props {
    pool: Schema<"Pool">;
    disk: Schema<"Disk">;
    onClose: () => void;
  }
  let { pool, disk, onClose }: Props = $props();

  const client = useQueryClient();
  let error = $state("");
  const blocked = $derived(removeBlocked(pool, disk));

  const remove = createMutation(() => ({
    mutationFn: () =>
      call(api.DELETE("/storage/pools/{uuid}/disks", { params: { path: { uuid: pool.uuid }, query: { disk: disk.path } } })),
    onMutate: () => (error = ""),
    onSuccess: onClose,
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && onClose()}
  title={`Remove Disk "${disk.name}"`}
  description={`Disk ${disk.name} will be removed from ${roleNoun(pool.role)} "${pool.label}" and erased.`}
>
  <p>Its data moves to the remaining disks first, which can take hours.</p>
  <p class="mt-2">All {roleNoun(pool.role)} data will be retained.</p>
  {#if blocked}<p class="mt-2 text-muted">{blocked}</p>{/if}
  {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" title={blocked} disabled={!!blocked || remove.isPending} onclick={() => remove.mutate()}>
      Remove and Erase
    </button>
  {/snippet}
</Modal>
