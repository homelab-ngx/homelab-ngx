<script lang="ts">
  import { markStale } from "#lib/api/queries.ts";
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { createWarnings, defaultLabel, importRefusal, nextMountPath, roleNoun, type ArrayRole } from "#lib/storage.ts";

  interface Props {
    /** A bcachefs no array records. */
    found: Schema<"Found">;
    /** The arrays there are: the import mounts at the lowest free path of its role. */
    pools: Pick<Schema<"Pool">, "mount_path" | "mountdir">[];
    onClose: () => void;
  }
  let { found: f, pools, onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let role = $state<ArrayRole>("pool");
  let label = $state("");
  let error = $state("");

  const path = $derived(nextMountPath(pools, role));
  const refusal = $derived(importRefusal(f));
  const hddInCache = $derived(createWarnings(role, f.disks).includes("hdd_in_cache"));
  const blocked = $derived.by(() => {
    if (refusal === "encrypted") return "The file system is encrypted, which is not supported yet.";
    if (refusal === "member_missing") return `${f.missing.length === 1 ? "A member is" : "Members are"} missing: ${f.missing.join(", ")}. Plug in every disk to import.`;
    if (f.state === "mounted") return `It is mounted at ${f.mountdir}. Unmount it first.`;
    if (!path) return `All nine ${roleNoun(role)} mount points are taken.`;
    return "";
  });

  const run = createMutation(() => ({
    mutationFn: () => call(api.POST("/storage/import", { body: { uuid: f.uuid, role, label: label.trim() || undefined } })),
    onMutate: () => (error = ""),
    onSuccess: onClose,
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));

  function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!blocked) run.mutate();
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title={`Import "${f.fs_label || f.uuid.slice(0, 8)}"`}>
  <form id="{id}-form" class="grid gap-4" onsubmit={submit}>
    <fieldset class="grid gap-2 sm:grid-cols-2">
      <legend class="mb-1 text-muted">Role</legend>
      {#each ["pool", "cache"] as const as r (r)}
        {@const at = nextMountPath(pools, r)}
        <label class="flex items-baseline gap-2.5 rounded-md border border-line px-3 py-2 has-checked:border-accent has-checked:bg-accent-soft">
          <input type="radio" name="{id}-role" value={r} checked={role === r} onchange={() => (role = r)} />
          <span class="grid">
            <span class="font-medium">{roleNoun(r)}</span>
            <span class="text-xs text-muted">{at || "–"}</span>
          </span>
        </label>
      {/each}
    </fieldset>

    <div class="grid gap-1">
      <label for="{id}-label" class="text-muted">Label (optional)</label>
      <input id="{id}-label" class="input" autocomplete="off" maxlength="160" placeholder={defaultLabel(path)} bind:value={label} />
    </div>

    <p class="text-muted">Copies, compression and targets stay as they are. Nothing is erased.</p>
    {#if hddInCache}<p class="text-warn">An HDD is slow for app data. A Cache is meant for SSDs.</p>{/if}
    {#if blocked}<p class="text-muted">{blocked}</p>{/if}
    {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" title={blocked || undefined} disabled={!!blocked || run.isPending}>
      {run.isPending ? "Importing…" : `Import as ${roleNoun(role)}`}
    </button>
  {/snippet}
</Modal>
