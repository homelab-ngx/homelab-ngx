<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import { bytes } from "#lib/format.ts";
  import { importRefusal } from "#lib/storage.ts";

  type Found = Schema<"Found">;

  interface Props {
    /** The bcachefs file systems no array records. */
    found: Found[];
    busy: boolean;
    onImport: (f: Found) => void;
    /** Opens Create with the file system's disks ticked: they are erased. */
    onErase: (f: Found) => void;
  }
  let { found, busy, onImport, onErase }: Props = $props();

  const stateWord = { encrypted: "Encrypted", member_missing: "Member missing" } as const;
</script>

<div class="relative overflow-x-auto rounded-lg border border-line bg-surface">
  <table class="w-full border-collapse text-left tabular-nums">
    <thead>
      <tr>
        <th scope="col" class="label px-4 py-2">Array</th>
        <th scope="col" class="label px-4 py-2">State</th>
        <th scope="col" class="label px-4 py-2 max-sm:hidden">Disks</th>
        <th scope="col" class="label px-4 py-2 text-right max-md:hidden">Copies</th>
        <th scope="col" class="label px-4 py-2 max-md:hidden">Compression</th>
        <th scope="col" class="label px-4 py-2 text-right max-sm:hidden">Size</th>
        <th scope="col" class="px-4 py-2"><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each found as f (f.uuid)}
        {@const refusal = importRefusal(f)}
        {@const name = f.fs_label || f.uuid.slice(0, 8)}
        <tr class="border-t border-line">
          <td class="px-4 py-2 [overflow-wrap:anywhere]" title={f.uuid}>
            <Help label={name}>
              <span class="block">{f.uuid}</span>
              <span class="block">Disks: {f.disks.map((d) => d.name).join(", ")}</span>
              <span class="block">Copies: {f.data_replicas}</span>
              <span class="block">Compression: {f.compression || "Disabled"}</span>
            </Help>
            <span class="block text-xs text-muted sm:hidden">{bytes(f.size)}</span>
          </td>
          <td class="px-4 py-2 whitespace-nowrap">
            {#if refusal}
              <span title={refusal === "member_missing" ? `Missing: ${f.missing.join(", ")}` : undefined}>
                <Pill tone="warn">{stateWord[refusal]}</Pill>
              </span>
            {:else if f.state === "mounted"}
              <Pill tone="info">Mounted</Pill>
            {:else}
              <Pill tone="idle">Not imported</Pill>
            {/if}
          </td>
          <td class="px-4 py-2 max-sm:hidden">{f.disks.map((d) => d.name).join(", ")}</td>
          <td class="px-4 py-2 text-right max-md:hidden">{f.data_replicas}</td>
          <td class="px-4 py-2 max-md:hidden {f.compression ? '' : 'text-muted'}">{f.compression || "Disabled"}</td>
          <td class="px-4 py-2 text-right whitespace-nowrap max-sm:hidden">{bytes(f.size)}</td>
          <td class="px-4 py-2">
            <span class="flex items-center justify-end gap-2">
              <button type="button" class="btn btn-sm" disabled={busy} onclick={() => onImport(f)}>Import</button>
              <RowMenu
                quiet
                {name}
                items={[
                  {
                    label: "Erase Disks",
                    danger: true,
                    disabled: busy || f.state === "mounted",
                    title: f.state === "mounted" ? "It is mounted." : undefined,
                    onSelect: () => onErase(f),
                  },
                ]}
              />
            </span>
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>
