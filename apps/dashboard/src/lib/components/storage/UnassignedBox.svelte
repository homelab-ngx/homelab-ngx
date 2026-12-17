<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import FoundBox from "./FoundBox.svelte";
  import SpareBox from "./SpareBox.svelte";

  type Found = Schema<"Found">;
  type Partition = Schema<"Partition">;

  interface Props {
    /** The bcachefs arrays no Cache or Pool records. */
    found: Found[];
    /** Disks in no array. */
    disks?: Schema<"Disk">[];
    /** Partitions that are not mounted. */
    partitions: Partition[];
    busy: boolean;
    /** The partition whose Mount is running, by uuid. */
    mounting: string;
    onImport: (f: Found) => void;
    onErase: (f: Found) => void;
    onMount: (p: Partition, name: string, readOnly: boolean) => void;
  }
  let { found, disks = [], partitions, busy, mounting, onImport, onErase, onMount }: Props = $props();

  const hasSpare = $derived(disks.length > 0 || partitions.length > 0);
  const empty = $derived(found.length === 0 && !hasSpare);
  const heading = $derived(
    found.length > 0 && hasSpare
      ? disks.length > 0
        ? "Unassigned Disks and Arrays"
        : "Found Arrays and Unassigned Partitions"
      : found.length > 0
        ? "Found Arrays"
        : partitions.length > 0
          ? "Unassigned Partitions"
          : "Unassigned Disks and Arrays",
  );
</script>

<section class="overflow-hidden rounded-lg border border-line bg-surface" aria-labelledby="unassigned-h">
  <h2 id="unassigned-h" class="border-b border-line bg-sunken px-3 py-2 font-semibold">
    <Help label={heading}>
      Disks, partitions and bcachefs arrays in no Cache or Pool. Import keeps an array's files; a new Cache or Pool erases its disks. A
      partition with another file system mounts under /var/mnt.
    </Help>
  </h2>
  <div class="divide-y divide-line">
    {#if found.length > 0}
      <FoundBox {found} {busy} {onImport} {onErase} />
    {/if}
    {#if hasSpare}
      <SpareBox {disks} {partitions} {busy} {mounting} {onMount} />
    {/if}
    {#if empty}
      <p class="px-3 py-2 text-muted">No unassigned disks.</p>
    {/if}
  </div>
</section>
