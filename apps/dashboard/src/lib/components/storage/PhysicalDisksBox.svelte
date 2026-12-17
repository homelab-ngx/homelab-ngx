<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import { bytes } from "#lib/format.ts";
  import { diskState, kindWord, poolDiskState, role, running } from "#lib/storage.ts";
  import RemovalStatus from "./RemovalStatus.svelte";

  type Pool = Schema<"Pool">;
  type Disk = Schema<"Disk">;

  interface Props {
    pools: Pool[];
    spare: Disk[];
    busy: boolean;
    onRemoveDisk: (pool: Pool, disk: Disk) => void;
    onEndRemoval: (pool: Pool) => void;
    onCreateFromDisk?: (diskPath: string) => void;
  }
  let { pools, spare, busy, onRemoveDisk, onEndRemoval, onCreateFromDisk }: Props = $props();

  const rows = $derived([
    ...pools.flatMap((pool) => pool.disks.map((disk) => ({ pool, disk }))),
    ...spare.map((disk) => ({ pool: null as Pool | null, disk })),
  ]);
  const hasDiskUsage = $derived(pools.some((p) => p.state === "mounted" && p.disks.some((d) => !!d.usage)));
  const orphanOps = $derived(pools.filter((p) => p.operation && !p.disks.some((d) => d.path === p.operation?.disk)));

  const roleWord = { fast: "Fast disk", storage: "Storage disk", "": "" } as const;

  function rowMenu(pool: Pool | null, disk: Disk): MenuItem[] {
    if (pool && pool.state === "mounted") {
      return [
        {
          label: "Remove Disk",
          danger: true,
          disabled: busy || running(pool.operation),
          onSelect: () => onRemoveDisk(pool, disk),
        },
      ];
    }
    if (!pool && onCreateFromDisk) {
      return [
        {
          label: "Create Cache or Pool",
          disabled: busy,
          onSelect: () => onCreateFromDisk(disk.path),
        },
      ];
    }
    return [];
  }
</script>

<section class="overflow-hidden rounded-lg border border-line bg-surface" aria-labelledby="physical-disks-h">
  <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-line bg-sunken px-3 py-2">
    <h2 id="physical-disks-h" class="font-semibold">
      <Help label="Physical Disks">
        Attached disks and partitions across all arrays, plus spare disks available for new or existing arrays.
      </Help>
    </h2>
    {#if rows.length > 0}
      <span class="text-xs text-muted tabular-nums">{rows.length} {rows.length === 1 ? "disk" : "disks"}</span>
    {/if}
  </div>

  {#if rows.length > 0}
    <div class="overflow-x-auto">
      <table class="w-full border-collapse text-left tabular-nums">
        <thead>
          <tr class="border-b border-line">
            <th scope="col" class="label px-3 py-2">Device</th>
            <th scope="col" class="label px-3 py-2 max-sm:hidden">Model</th>
            <th scope="col" class="label px-3 py-2 max-sm:hidden">
              <Help label="Array & Role">The array a disk belongs to, and its tier on a mixed Cache and HDD Pool.</Help>
            </th>
            <th scope="col" class="label px-3 py-2">Health</th>
            <th scope="col" class="label px-3 py-2 text-right max-md:hidden">Temperature</th>
            <th scope="col" class="label px-3 py-2 text-right max-lg:hidden">Power-On Hours</th>
            <th scope="col" class="label px-3 py-2 text-right max-lg:hidden">
              <Help label="Bad Sectors">Spots that stopped reading reliably. A few can be harmless; a growing number means the disk is wearing out.</Help>
            </th>
            {#if hasDiskUsage}<th scope="col" class="label px-3 py-2 text-right max-md:hidden">Used</th>{/if}
            <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">Size</th>
            <th scope="col" class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#each rows as row (row.pool ? `${row.pool.uuid}:${row.disk.path}` : `spare:${row.disk.path}`)}
            {@const d = row.disk}
            {@const pool = row.pool}
            {@const h = d.health}
            {@const st = pool ? poolDiskState(d) : diskState(d)}
            {@const leaving = pool && running(pool.operation) && pool.operation?.disk === d.path}
            {@const tierRole = pool ? role(pool, d) : ""}
            {@const modelText = d.parent ? `Partition of ${d.parent}` : d.friendly_name || d.model || ""}
            {@const items = rowMenu(pool, d)}
            <tr class="border-b border-line last:border-0">
              <td class="px-3 py-2.5 align-middle">
                <div class="flex flex-wrap items-baseline gap-x-1.5">
                  <span class="font-medium">{d.name}</span>
                  <span class="text-xs text-muted">{kindWord(d)}</span>
                </div>
                {#if modelText}
                  <div class="mt-0.5 text-xs text-muted sm:hidden">{modelText}</div>
                {/if}
                <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted sm:hidden">
                  {#if pool}
                    <span class="font-medium text-fg">{pool.label}</span>
                    {#if roleWord[tierRole]}<span>{roleWord[tierRole]}</span>{/if}
                  {:else}
                    <span>Spare</span>
                    {#if d.contents}<span class="text-warn">Holds {d.contents}</span>{/if}
                  {/if}
                  <span class="tabular-nums">{bytes(d.size)}</span>
                </div>
              </td>
              <td class="px-3 py-2 max-sm:hidden">
                <div class={modelText ? "" : "text-muted"}>{modelText || "–"}</div>
                {#if d.serial}
                  <div class="text-xs text-muted">{d.serial}</div>
                {/if}
              </td>
              <td class="px-3 py-2 max-sm:hidden">
                {#if pool}
                  <div>
                    <span>{pool.label}</span>
                    {#if roleWord[tierRole]}
                      <span class="ml-1.5 text-xs text-muted">{roleWord[tierRole]}</span>
                    {/if}
                  </div>
                  {#if d.bcachefs_label}
                    <div class="text-xs text-muted">{d.bcachefs_label}</div>
                  {/if}
                {:else}
                  <div class="text-muted">Spare</div>
                  {#if d.contents}
                    <div class="text-xs text-warn">Holds {d.contents}</div>
                  {:else}
                    <div class="text-xs text-muted">Empty</div>
                  {/if}
                {/if}
              </td>
              <td class="px-3 py-2 whitespace-nowrap">
                {#if leaving}
                  <Pill tone="running">Leaving</Pill>
                {:else}
                  <Pill tone={st.tone}>{st.word}</Pill>
                {/if}
              </td>
              <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden {h && h.temperature_c >= 55 ? 'text-warn' : ''}">
                {h ? `${h.temperature_c} °C` : "–"}
              </td>
              <td class="px-3 py-2 text-right whitespace-nowrap max-lg:hidden">
                {h ? h.power_on_hours.toLocaleString() : "–"}
              </td>
              <td class="px-3 py-2 text-right max-lg:hidden {h && h.bad_sectors > 0 ? 'text-warn' : ''}">
                {h ? h.bad_sectors : "–"}
              </td>
              {#if hasDiskUsage}
                <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden">
                  {#if pool && pool.state === "mounted" && d.usage}
                    {bytes(d.usage.used_bytes)} <span class="text-muted">· {d.usage.used_percent}%</span>
                  {:else}
                    –
                  {/if}
                </td>
              {/if}
              <td class="px-3 py-2 text-right whitespace-nowrap max-sm:hidden">{bytes(d.size)}</td>
              <td class="w-10 px-3 py-2 text-right align-middle">
                {#if items.length > 0}
                  <RowMenu name={d.name} {items} />
                {/if}
              </td>
            </tr>
            {#if pool && pool.operation && pool.operation.disk === d.path}
              <tr class="border-b border-line bg-sunken last:border-0">
                <td colspan={hasDiskUsage ? 10 : 9} class="px-3 py-2 sm:pl-8">
                  <RemovalStatus operation={pool.operation} {busy} track="bg-surface" onEnd={() => onEndRemoval(pool)} />
                </td>
              </tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </div>
  {:else}
    <p class="px-3 py-3 text-muted">No attached disks found.</p>
  {/if}

  {#each orphanOps as pool (pool.uuid)}
    {#if pool.operation}
      <div class="border-t border-line px-3 py-2.5">
        <RemovalStatus operation={pool.operation} {busy} onEnd={() => onEndRemoval(pool)} />
      </div>
    {/if}
  {/each}
</section>
