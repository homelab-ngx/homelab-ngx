<script lang="ts">
  import type { Schema, Stack } from "#lib/api/client.ts";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import { bytes } from "#lib/format.ts";
  import { browseHref, usedBy } from "#lib/storage.ts";
  import StackChips from "./StackChips.svelte";

  type Partition = Schema<"Partition">;

  interface Props {
    /** The mounted partitions. */
    partitions: Partition[];
    stacks: Stack[];
    busy: boolean;
    onAutoMount: (p: Partition, on: boolean) => void;
    onUnmount: (p: Partition) => void;
  }
  let { partitions, stacks, busy, onAutoMount, onUnmount }: Props = $props();
</script>

<SettingsSection
  title="Mounted Partitions"
  help="A partition with another file system, for copying files in a terminal. A stack's directories cannot be on it. Its data is on one disk."
  bodyClass="mt-3"
>
  <div class="relative overflow-x-auto rounded-lg border border-line bg-surface">
    <table class="w-full border-collapse text-left tabular-nums">
      <thead>
        <tr>
          <th scope="col" class="label px-4 py-2">Partition</th>
          <th scope="col" class="label px-4 py-2 max-md:hidden">Device</th>
          <th scope="col" class="label px-4 py-2 whitespace-nowrap max-md:hidden">File System</th>
          <th scope="col" class="label px-4 py-2 text-right">Used</th>
          <th scope="col" class="label px-4 py-2 whitespace-nowrap max-sm:hidden">Used By</th>
          <th scope="col" class="px-4 py-2"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each partitions as part (part.uuid)}
          {@const users = usedBy(part.mountdir, stacks)}
          <tr class="border-t border-line">
            <td class="px-4 py-2">
              <span class="flex flex-wrap items-center gap-x-3 gap-y-1">
                <a class="link [overflow-wrap:anywhere]" href={browseHref(part.mountdir)} title={part.mountdir}>{part.mount_name}</a>
                <span class="text-xs text-muted md:hidden">{part.path.replace("/dev/", "")} ({part.fstype})</span>
                <Pill tone="warn">No parity</Pill>
                {#if part.read_only}<Pill tone="idle">Read-only</Pill>{/if}
              </span>
              {#if users.length > 0}
                <span class="mt-1 flex flex-wrap gap-1 sm:hidden"><StackChips names={users} {stacks} /></span>
              {/if}
            </td>
            <td class="px-4 py-2 text-muted max-md:hidden">{part.path.replace("/dev/", "")}</td>
            <td class="px-4 py-2 text-muted max-md:hidden">{part.fstype}</td>
            <td class="px-4 py-2 text-right whitespace-nowrap">
              {#if part.usage}
                {bytes(part.usage.total - part.usage.free)} <span class="text-muted">of {bytes(part.usage.total)}</span>
              {:else}
                {bytes(part.size)}
              {/if}
            </td>
            <td class="px-4 py-2 max-sm:hidden">
              {#if users.length > 0}
                <span class="flex flex-wrap gap-1"><StackChips names={users} {stacks} /></span>
              {:else}
                <span class="text-muted">No path mappings</span>
              {/if}
            </td>
            <td class="px-4 py-2 text-right">
              <RowMenu
                quiet
                name={part.mount_name}
                items={[
                  { label: part.auto_mount ? "Stop Mounting at Startup" : "Mount at Startup", disabled: busy, onSelect: () => onAutoMount(part, !part.auto_mount) },
                  {
                    label: "Unmount Partition",
                    danger: true,
                    disabled: busy || users.length > 0,
                    title: users.length > 0 ? "Stacks use this partition." : undefined,
                    onSelect: () => onUnmount(part),
                  },
                ]}
              />
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
</SettingsSection>
