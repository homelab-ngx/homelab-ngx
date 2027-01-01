<script lang="ts">
  import { LoaderCircle } from "@lucide/svelte";
  import type { Schema, Stack } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import { ago, bytes } from "#lib/format.ts";
  import { browseHref, canEditSubvolumeProfile, capacity, effectiveCopies, folderName, isTiered, measuredAt, profileLabel, segments, sortFolders, swatchOf, usedBy } from "#lib/storage.ts";
  import StackChips from "./StackChips.svelte";

  type Pool = Schema<"Pool">;
  type Subvolume = Schema<"Subvolume">;

  interface Props {
    /** Each mounted pool with its folders. */
    groups: { pool: Pool; folders: Subvolume[] }[];
    stacks: Stack[];
    busy: boolean;
    measuring: boolean;
    onMeasure: () => void;
    onNew: (p: Pool) => void;
    onProfile?: (p: Pool, f: Subvolume) => void;
    onDelete: (path: string) => void;
  }
  let { groups, stacks, busy, measuring, onMeasure, onNew, onProfile, onDelete }: Props = $props();

  const all = $derived(groups.flatMap((g) => g.folders));
  /** One pool needs no band, and its Add Subvolume sits in the section's header. */
  const single = $derived(groups.length === 1);
  /** Show the Profile column across all pools when any pool supports profile edits, so columns align. */
  const anyEditable = $derived(groups.some((g) => canEditSubvolumeProfile(g.pool)));
  const measurements = $derived(groups.filter((g) => g.folders.length > 0));
  const columns = $derived(anyEditable ? 5 : 4);
</script>

<SettingsSection
  title="Subvolumes"
  help="The host recalculates subvolume sizes every few hours. Each size counts shared data once, before compression."
  bodyClass="mt-3"
>
  {#snippet actions()}
    <button type="button" class="btn" disabled={measuring || all.length === 0} onclick={onMeasure}>
      {#if measuring}<LoaderCircle class="size-3.5 animate-spin motion-reduce:animate-none" aria-hidden="true" />{/if}
      Recalculate Sizes
    </button>
    {#if single}
      <button type="button" class="btn" disabled={busy} onclick={() => onNew(groups[0]!.pool)}>Add Subvolume</button>
    {/if}
  {/snippet}

  <div class="relative overflow-x-auto rounded-lg border border-line bg-surface">
    <table class="w-full border-collapse text-left tabular-nums">
      <thead>
        <tr>
          <th scope="col" class="label px-4 py-2">Subvolume</th>
          <th scope="col" class="label w-24 px-4 py-2 text-right sm:w-28">
            <Help label="Size">
              {#if measuring}
                Recalculating…
              {:else}
                <span class="block font-medium">Last Calculation</span>
                {#each measurements as g (g.pool.uuid)}
                  {@const at = measuredAt(g.folders)}
                  <span class="block">{g.pool.label}: {at ? ago(at) : "Not calculated"}</span>
                {:else}
                  No sizes calculated.
                {/each}
              {/if}
            </Help>
          </th>
          {#if anyEditable}
            <th scope="col" class="label px-4 py-2 whitespace-nowrap max-sm:hidden sm:w-32 md:w-40">
              <Help label="Profile">
                The profile sets the disk type and number of copies. Hot favors SSDs, Cold favors HDDs, and Cached moves new data from SSDs to HDDs.
              </Help>
            </th>
          {/if}
          <th scope="col" class="label px-4 py-2 whitespace-nowrap max-sm:hidden sm:w-[32%] md:w-[36%]">Used By</th>
          <th scope="col" class="w-14 px-4 py-2"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      {#each groups as g (g.pool.uuid)}
        {@const cap = capacity(g.pool)}
        {@const segs = cap ? segments(g.folders, cap.total, g.pool.mountdir, cap.used) : []}
        {@const sorted = sortFolders(g.folders, g.pool.mountdir)}
        {@const tiered = isTiered(g.pool)}
        {@const editable = canEditSubvolumeProfile(g.pool)}
        {@const poolCopies = Math.max(1, g.pool.data_replicas || 1)}
        <tbody>
          {#if !single}
            <tr class="border-t border-line bg-sunken">
              <th scope="rowgroup" colspan={columns} class="px-4 py-1.5 font-normal">
                <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
                  <h3 class="font-semibold">{g.pool.label}</h3>
                  <span class="text-muted">{g.pool.mountdir}</span>
                  <span class="ml-auto flex flex-wrap items-center gap-2">
                    <button type="button" class="btn" disabled={busy} onclick={() => onNew(g.pool)}>Add Subvolume</button>
                  </span>
                </div>
              </th>
            </tr>
          {/if}
          {#each sorted as f (f.id)}
            {@const name = folderName(f.path, g.pool.mountdir)}
            {@const users = usedBy(f.path, stacks)}
            {@const swatch = swatchOf(segs, name, f.used_bytes > 0)}
            {@const copies = effectiveCopies(g.pool, f)}
            {@const copiesCustom = !!f.data_replicas && f.data_replicas !== poolCopies}
            {@const menuItems = [
              ...(editable && onProfile ? [{ label: "Edit Storage Profile", disabled: busy, onSelect: () => onProfile(g.pool, f) }] : []),
              {
                label: "Delete Subvolume",
                danger: true,
                disabled: busy,
                onSelect: () => onDelete(f.path),
              },
            ]}
            {#snippet profile()}
              {#if !editable}
                <span class="text-muted">Default</span>
              {:else if tiered && f.profile}
                <span class={f.profile === "cached" ? "text-muted" : ""}>{profileLabel[f.profile]}</span>
                {#if copiesCustom}
                  <span class={copies === 1 && poolCopies > 1 ? "text-warn" : "text-muted"}>· {copies}×</span>
                {/if}
              {:else if tiered}
                <span class="text-muted">{copiesCustom ? `${copies}×` : "Unknown"}</span>
              {:else}
                <span class={copiesCustom && copies === 1 && poolCopies > 1 ? "text-warn" : copiesCustom ? "" : "text-muted"}>{copies}×</span>
              {/if}
            {/snippet}
            <tr class="border-t border-line">
              <td class="px-4 py-2">
                <span class="inline-flex max-w-full items-center gap-2">
                  <span aria-hidden="true" class="size-2.5 shrink-0 rounded-sm" style:background={swatch ?? "transparent"}></span>
                  <a class="link min-w-0 [overflow-wrap:anywhere]" href={browseHref(f.path)} title={f.path}>{name}</a>
                </span>
                {#if editable && (tiered || copiesCustom)}
                  <div class="pl-4.5 text-xs text-muted sm:hidden">{@render profile()}</div>
                {/if}
                {#if users.length > 0}
                  <span class="mt-1 flex flex-wrap gap-1 pl-4.5 sm:hidden"><StackChips names={users} {stacks} /></span>
                {/if}
              </td>
              <td class="px-4 py-2 text-right whitespace-nowrap">{f.used_bytes < 0 ? "Unknown" : bytes(f.used_bytes)}</td>
              {#if anyEditable}
                <td class="px-4 py-2 whitespace-nowrap max-sm:hidden">
                  {@render profile()}
                </td>
              {/if}
              <td class="px-4 py-2 max-sm:hidden">
                {#if users.length > 0}
                  <span class="flex flex-wrap gap-1"><StackChips names={users} {stacks} /></span>
                {:else}
                  <span class="text-muted">No path mappings</span>
                {/if}
              </td>
              <td class="px-4 py-2 text-right">
                <RowMenu quiet name={f.path} items={menuItems} />
              </td>
            </tr>
          {:else}
            <tr class="border-t border-line"><td colspan={columns} class="px-4 py-3 text-muted">No subvolumes.</td></tr>
          {/each}
        </tbody>
      {/each}
    </table>
  </div>
</SettingsSection>
