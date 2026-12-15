<script lang="ts">
  import { keys, markStale } from "#lib/api/queries.ts";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { bytes } from "#lib/format.ts";

  interface Props {
    /** The host path to delete. */
    path: string;
    type: Schema<"Entry">["type"];
    /** The space deleting it returns, when it was measured. */
    freed?: number | null;
    onClose: () => void;
    onDeleted?: () => void;
  }
  let { path, type, freed = null, onClose, onDeleted }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  const name = $derived(path.slice(path.lastIndexOf("/") + 1));
  const folder = $derived(type === "dir");
  let typed = $state("");
  let error = $state("");

  // A folder that holds anything is deleted with all of it, so its name is typed first.
  const inside = createQuery(() => ({
    queryKey: keys.browse(path),
    queryFn: () => call<Schema<"Listing">>(api.GET("/storage/browse", { params: { query: { path } } })),
    enabled: folder,
    retry: false,
  }));
  const items = $derived(folder ? inside.data?.total : 0);
  const ready = $derived(items === 0 || (items !== undefined && typed === name));

  const remove = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/storage/entry", { params: { query: { path, confirm: items ? typed : undefined } } })),
    onMutate: () => (error = ""),
    onSuccess: () => {
      onDeleted?.();
      onClose();
    },
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));

  const kind = $derived(folder ? "Directory" : type === "symlink" ? "Link" : "File");
  const description = $derived.by(() => {
    if (type === "symlink") return "The link will be permanently deleted. The target will be retained.";
    const freeing = freed ? ` Frees ${bytes(freed)}.` : "";
    if (!folder) return `The file will be permanently deleted.${freeing}`;
    if (items === undefined) return "The directory and all its contents will be permanently deleted.";
    if (!items) return "The empty directory will be permanently deleted.";
    return `The directory and its ${items.toLocaleString()} item${items === 1 ? "" : "s"} will be permanently deleted.${freeing}`;
  });

  function submit(e: SubmitEvent) {
    e.preventDefault();
    if (ready) remove.mutate();
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title={`Delete ${kind} "${name}"`} {description}>
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    <p class="text-muted [overflow-wrap:anywhere]">{path}</p>
    {#if inside.error}
      <p role="alert" class="text-bad">{describe(inside.error)}</p>
    {:else if items}
      <div class="grid gap-1">
        <label for="{id}-typed" class="text-muted">Type {name} to confirm</label>
        <input id="{id}-typed" class="input" autocomplete="off" spellcheck="false" bind:value={typed} />
      </div>
    {/if}
    {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-danger" disabled={!ready || remove.isPending}>Delete</button>
  {/snippet}
</Modal>
