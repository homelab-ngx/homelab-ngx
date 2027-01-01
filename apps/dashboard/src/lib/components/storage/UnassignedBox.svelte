<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import FoundBox from "./FoundBox.svelte";
  import SpareBox from "./SpareBox.svelte";

  type Found = Schema<"Found">;
  type Partition = Schema<"Partition">;

  interface Props {
    /** The bcachefs arrays no Cache or Pool records. */
    found: Found[];
    /** Partitions that are not mounted. */
    partitions: Partition[];
    busy: boolean;
    onImport: (f: Found) => void;
    onErase: (f: Found) => void;
    onMount: (p: Partition) => void;
  }
  let { found, partitions, busy, onImport, onErase, onMount }: Props = $props();
</script>

{#if found.length > 0}
  <SettingsSection
    title="Found Arrays"
    help="Import preserves the files on a detected bcachefs array. Creating a Cache or Pool erases its disks."
    bodyClass="mt-3"
  >
    <FoundBox {found} {busy} {onImport} {onErase} />
  </SettingsSection>
{/if}
{#if partitions.length > 0}
  <SettingsSection
    title="Unassigned Partitions"
    help="These partitions are outside the arrays. The host mounts them under /var/mnt."
    bodyClass="mt-3"
  >
    <SpareBox {partitions} {busy} {onMount} />
  </SettingsSection>
{/if}
