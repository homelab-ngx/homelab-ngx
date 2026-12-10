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

  const stateWord = { encrypted: "encrypted", member_missing: "member missing" } as const;
</script>

<section class="overflow-hidden rounded-lg border border-line bg-surface" aria-labelledby="found-h">
  <h2 id="found-h" class="border-b border-line bg-sunken px-3 py-2 font-semibold">
    <Help label="Unimported Arrays">
      bcachefs file systems on these disks that are not a Cache or Pool yet. Import keeps their files and settings. Erase makes a new
      one from the disks.
    </Help>
  </h2>
  <div class="overflow-x-auto">
    <table class="w-full border-collapse text-left tabular-nums">
      <thead>
        <tr class="border-b border-line">
          <th scope="col" class="label px-3 py-2">Label</th>
          <th scope="col" class="label px-3 py-2">State</th>
          <th scope="col" class="label px-3 py-2 max-sm:hidden">Disks</th>
          <th scope="col" class="label px-3 py-2 text-right max-md:hidden">Copies</th>
          <th scope="col" class="label px-3 py-2 max-md:hidden">Compression</th>
          <th scope="col" class="label px-3 py-2 text-right">Size</th>
          <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each found as f (f.uuid)}
          {@const refusal = importRefusal(f)}
          {@const name = f.fs_label || f.uuid.slice(0, 8)}
          <tr class="border-b border-line last:border-0">
            <td class="px-3 py-2 [overflow-wrap:anywhere]" title={f.uuid}>{name}</td>
            <td class="px-3 py-2 whitespace-nowrap">
              {#if refusal}
                <span title={refusal === "member_missing" ? `Missing: ${f.missing.join(", ")}` : undefined}>
                  <Pill tone="warn">{stateWord[refusal]}</Pill>
                </span>
              {:else if f.state === "mounted"}
                <Pill tone="info">mounted</Pill>
              {:else}
                <Pill tone="idle">not imported</Pill>
              {/if}
            </td>
            <td class="px-3 py-2 max-sm:hidden">{f.disks.map((d) => d.name).join(", ")}</td>
            <td class="px-3 py-2 text-right max-md:hidden">{f.data_replicas}</td>
            <td class="px-3 py-2 max-md:hidden {f.compression ? '' : 'text-muted'}">{f.compression || "none"}</td>
            <td class="px-3 py-2 text-right whitespace-nowrap">{bytes(f.size)}</td>
            <td class="px-3 py-2">
              <span class="flex items-center justify-end gap-2">
                <button type="button" class="btn btn-sm" disabled={busy} onclick={() => onImport(f)}>Import</button>
                <RowMenu
                  {name}
                  items={[
                    {
                      label: "Erase Disks…",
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
</section>
