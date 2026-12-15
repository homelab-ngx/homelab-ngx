<script lang="ts">
  import { markStale } from "#lib/api/queries.ts";
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import { createWarnings, defaultCopies, defaultLabel, maxCopies, nextMountPath, roleNoun, tiering, withContents, type ArrayRole } from "#lib/storage.ts";
  import DiskLine from "./DiskLine.svelte";

  interface Props {
    /** The disks and partitions an array can be made from. */
    spare: Schema<"Disk">[];
    /** The arrays there are: the new one mounts at the lowest free path of its role. */
    pools: Pick<Schema<"Pool">, "mount_path" | "mountdir">[];
    /** Disks ticked when the dialog opens, by path: a found bcachefs's, to erase them. */
    initial?: string[];
    onClose: () => void;
  }
  let { spare, pools, initial = [], onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let role = $state<ArrayRole>("pool");
  let label = $state("");
  const ticked = $state<Record<string, boolean>>(untrack(() => Object.fromEntries(initial.map((p) => [p, true]))));
  /** The copies picked; null keeps the role's default for the disks ticked. */
  let copies = $state<number | null>(null);
  let typed = $state("");
  let error = $state("");

  const noun = $derived(roleNoun(role));
  const path = $derived(nextMountPath(pools, role));
  /** The label the array gets: the one typed, or the role's default at its path. */
  const named = $derived(label.trim() || defaultLabel(path));
  const picked = $derived(spare.filter((d) => ticked[d.path]));
  const most = $derived(maxCopies(picked.length));
  const kept = $derived(Math.min(copies ?? defaultCopies(role, picked.length), most));
  const erased = $derived(withContents(picked));
  const tiers = $derived(role === "pool" ? tiering(picked) : null);
  const warnings = $derived(createWarnings(role, picked, kept));
  const blocked = $derived.by(() => {
    if (!path) return `All nine ${noun} mount points are taken.`;
    if (picked.length === 0) return "Pick at least one disk.";
    return "";
  });
  const ready = $derived(!blocked && (erased.length === 0 || typed === named));

  const create = createMutation(() => ({
    mutationFn: () =>
      call(
        api.POST("/storage/pools", {
          body: {
            role,
            label: label.trim() || undefined,
            disks: picked.map((d) => d.path),
            copies: kept,
            confirm: erased.length > 0 ? typed : undefined,
          },
        }),
      ),
    onMutate: () => (error = ""),
    onSuccess: onClose,
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client, "storage"),
  }));

  function pickRole(r: ArrayRole) {
    role = r;
    copies = null;
  }

  function submit(e: SubmitEvent) {
    e.preventDefault();
    if (ready) create.mutate();
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title="Create {noun}">
  <form id="{id}-form" class="grid gap-4" onsubmit={submit}>
    <fieldset class="grid gap-2 sm:grid-cols-2">
      <legend class="mb-1 text-muted">
        <Help label="Role">
          A Cache holds app data on fast disks, one copy. A Pool holds bulk files, two copies on two or more disks. Either can hold
          anything.
        </Help>
      </legend>
      {#each ["cache", "pool"] as const as r (r)}
        <label class="flex items-baseline gap-2.5 rounded-md border border-line px-3 py-2 has-checked:border-accent has-checked:bg-accent-soft">
          <input type="radio" name="{id}-role" value={r} checked={role === r} onchange={() => pickRole(r)} />
          <span class="grid">
            <span class="font-medium">{roleNoun(r)}</span>
            <span class="text-xs text-muted">{r === "cache" ? "Fast disks for app data." : "Bulk storage."}</span>
          </span>
        </label>
      {/each}
    </fieldset>

    <div class="grid gap-1">
      <label for="{id}-label" class="text-muted">Label (optional)</label>
      <input id="{id}-label" class="input" autocomplete="off" maxlength="160" placeholder={defaultLabel(path)} bind:value={label} />
    </div>

    <dl class="flex gap-1.5">
      <dt class="text-muted">
        <Help label="Mount Point">The lowest free path of the role. It never changes; the label can.</Help>
      </dt>
      <dd>{path || "–"}</dd>
    </dl>

    <fieldset class="grid gap-1">
      <legend class="mb-1 text-muted">Disks</legend>
      {#each spare as d (d.path)}
        <label class="flex items-baseline gap-2.5 rounded-md border border-line px-3 py-2 has-checked:border-accent">
          <input type="checkbox" bind:checked={ticked[d.path]} />
          <DiskLine disk={d} />
        </label>
      {:else}
        <p class="text-muted">No spare disks or partitions.</p>
      {/each}
      {#if tiers}<p class="text-xs text-muted">Fast disks: {tiers.ssd} SSD · Storage disks: {tiers.hdd} HDD</p>{/if}
    </fieldset>

    <fieldset class="flex flex-wrap items-center gap-x-4 gap-y-1">
      <legend class="mb-1 text-muted">
        <Help label="Copies">
          Each copy of a file is on a different disk. With 2 copies one disk can fail without losing files, and the {noun} holds half as
          much.
        </Help>
      </legend>
      {#each [1, 2, 3] as n (n)}
        <label class="flex items-center gap-1.5 {n > most ? 'text-muted' : ''}">
          <input type="radio" name="{id}-copies" value={n} checked={kept === n} disabled={n > most} onchange={() => (copies = n)} />
          {n}
        </label>
      {/each}
    </fieldset>

    {#each warnings as w (w)}
      <p class="text-warn">
        {#if w === "one_copy"}
          1 copy: if a disk fails, all data is lost. Use 2 copies or back up critical data.
        {:else}
          An HDD is slow for app data. A Cache is meant for SSDs.
        {/if}
      </p>
    {/each}

    {#if erased.length > 0}
      <div class="grid gap-1">
        <p class="text-warn">Everything on {erased.map((d) => d.name).join(", ")} will be permanently erased.</p>
        <label for="{id}-typed" class="text-muted">Type {named} to confirm</label>
        <input id="{id}-typed" class="input" autocomplete="off" spellcheck="false" bind:value={typed} />
      </div>
    {/if}
    {#if blocked}<p class="text-muted">{blocked}</p>{/if}
    {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" title={blocked || undefined} disabled={!ready || create.isPending}>
      {create.isPending ? "Creating…" : erased.length > 0 ? "Erase and Create" : `Create ${noun}`}
    </button>
  {/snippet}
</Modal>
