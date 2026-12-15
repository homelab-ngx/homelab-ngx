<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { appDataCandidates, roleNoun, suggestedAppDataPool } from "#lib/storage.ts";

  interface Props {
    appData: Schema<"AppDataStatus">;
    pools: Schema<"Pool">[];
    onClose: () => void;
  }
  let { appData, pools, onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  const candidates = $derived(appDataCandidates(pools));
  const initialPool = untrack(() => {
    const list = appDataCandidates(pools);
    if (appData.pool_uuid && list.some((p) => p.uuid === appData.pool_uuid)) return appData.pool_uuid;
    return suggestedAppDataPool(pools, appData.suggested_pool_uuid)?.uuid ?? "";
  });

  let poolUUID = $state(initialPool);
  let folder = $state(untrack(() => appData.folder || "appdata"));
  let error = $state("");

  const selected = $derived(candidates.find((p) => p.uuid === poolUUID) ?? null);
  const folderName = $derived(folder.trim() || "appdata");
  const preview = $derived(selected ? `${selected.mount_path}/${folderName}` : "");

  const save = createMutation(() => ({
    mutationFn: () =>
      call<Schema<"AppDataStatus">>(
        api.PUT("/storage/appdata", {
          body: { pool_uuid: poolUUID, folder: folder.trim() || undefined },
        }),
      ),
    onMutate: () => (error = ""),
    onSuccess: onClose,
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage", "stacks", "notifications"),
  }));

  function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!poolUUID) return;
    save.mutate();
  }
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && onClose()}
  title={appData.path ? "Change App-Data Directory" : "Set Up App-Data Directory"}
  description="New stacks keep their state here. Existing stacks stay where they are."
>
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    {#if candidates.length === 0}
      <p class="text-muted">No mounted writable Cache or Pool is available.</p>
    {:else}
      <fieldset class="grid gap-1.5">
        <legend class="label">Array</legend>
        {#each candidates as p (p.uuid)}
          <label class="flex items-center justify-between gap-3 rounded-md border border-line px-3 py-2 has-checked:border-accent has-checked:bg-accent-soft">
            <span class="flex items-center gap-2">
              <input type="radio" name="{id}-pool" value={p.uuid} bind:group={poolUUID} />
              <span class="font-medium">{p.label}</span>
              <span class="text-muted">{p.mount_path}</span>
            </span>
            <Pill tone={p.role === "cache" ? "info" : "idle"}>{roleNoun(p.role)}</Pill>
          </label>
        {/each}
      </fieldset>

      {#if selected?.role === "pool"}
        <p class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          A Cache on SSDs is faster; a Pool still gets snapshots.
        </p>
      {/if}

      <label class="grid gap-1">
        <span class="label">Directory</span>
        <input
          id="{id}-folder"
          class="input"
          autocomplete="off"
          spellcheck="false"
          maxlength="64"
          placeholder="appdata"
          bind:value={folder}
        />
      </label>

      {#if preview}
        <p class="text-muted">Path: <span class="text-fg">{preview}</span></p>
      {/if}
    {/if}
    {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={save.isPending || !poolUUID}>
      {save.isPending ? "Saving…" : appData.path ? "Save" : "Set Up"}
    </button>
  {/snippet}
</Modal>
