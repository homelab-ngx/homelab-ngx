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
  description="The disk {disk.name} leaves the {roleNoun(pool.role)} {pool.label} and is erased."
>
  <p>Its files move to the other disks first, which can take hours.</p>
  <p class="mt-2">The files stay in the {roleNoun(pool.role)}.</p>
  {#if blocked}<p class="mt-2 text-muted">{blocked}</p>{/if}
  {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" title={blocked} disabled={!!blocked || remove.isPending} onclick={() => remove.mutate()}>
      Remove
    </button>
  {/snippet}
</Modal>
