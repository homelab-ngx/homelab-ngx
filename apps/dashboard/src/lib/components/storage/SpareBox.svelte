<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import { bytes } from "#lib/format.ts";

  type Partition = Schema<"Partition">;

  interface Props {
    /** Partitions that are not mounted. */
    partitions: Partition[];
    busy: boolean;
    /** Opens the mount dialog. */
    onMount: (p: Partition) => void;
  }
  let { partitions, busy, onMount }: Props = $props();
</script>

<div class="relative overflow-x-auto rounded-lg border border-line bg-surface">
  <table class="w-full border-collapse text-left tabular-nums">
    <thead>
      <tr>
        <th scope="col" class="label px-4 py-2">Partition</th>
        <th scope="col" class="label px-4 py-2 max-md:hidden">Disk</th>
        <th scope="col" class="label px-4 py-2 whitespace-nowrap max-sm:hidden">File System</th>
        <th scope="col" class="label px-4 py-2 text-right">Size</th>
        <th scope="col" class="px-4 py-2"><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each partitions as part (part.uuid)}
        <tr class="border-t border-line">
          <td class="px-4 py-2 [overflow-wrap:anywhere]" title={part.path}>
            <span>{part.label || part.path.replace("/dev/", "")}</span>
            <span class="block text-xs text-muted md:hidden">{part.disk} <span class="sm:hidden">{part.fstype}</span></span>
          </td>
          <td class="px-4 py-2 max-md:hidden">{part.disk}</td>
          <td class="px-4 py-2 max-sm:hidden">{part.fstype}</td>
          <td class="px-4 py-2 text-right whitespace-nowrap">{bytes(part.size)}</td>
          <td class="px-4 py-2 text-right">
            <button type="button" class="btn btn-sm" aria-label="Mount {part.label || part.path}" disabled={busy} onclick={() => onMount(part)}>Mount</button>
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>
