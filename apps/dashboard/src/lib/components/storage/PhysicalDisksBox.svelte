<script lang="ts">
  import { ChevronRight } from "@lucide/svelte";
  import { SvelteSet } from "svelte/reactivity";
  import type { Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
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

  const columns = $derived(hasDiskUsage ? 8 : 7);
  const uid = $props.id();
  /** The disks whose details are open, by row key. */
  const opened = new SvelteSet<string>();
  const toggle = (key: string) => (opened.has(key) ? opened.delete(key) : opened.add(key));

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

{#snippet fact(label: string, value: string, cls = "")}
  <div class="flex justify-between gap-4 sm:block {cls}">
    <dt class="text-xs text-muted">{label}</dt>
    <dd class="[overflow-wrap:anywhere]">{value}</dd>
  </div>
{/snippet}

<SettingsSection
  title="Physical Disks"
  help="Attached disks and partitions across all arrays, plus spare disks available for new or existing arrays."
  bodyClass="mt-3"
>
  <div class="overflow-hidden rounded-lg border border-line bg-surface">
    {#if rows.length > 0}
      <div class="relative overflow-x-auto">
        <table class="w-full border-collapse text-left tabular-nums">
          <thead>
            <tr>
              <th scope="col" class="label px-4 py-2">Device</th>
              <th scope="col" class="label px-4 py-2 max-sm:hidden">Model</th>
              <th scope="col" class="label px-4 py-2 max-sm:hidden">
                <Help label="Array & Role">The array a disk belongs to and its role in a Pool with SSDs and HDDs.</Help>
              </th>
              <th scope="col" class="label px-4 py-2">Health</th>
              <th scope="col" class="label px-4 py-2 text-right max-md:hidden">Temperature</th>
              {#if hasDiskUsage}<th scope="col" class="label px-4 py-2 text-right max-md:hidden">Used</th>{/if}
              <th scope="col" class="label px-4 py-2 text-right max-sm:hidden">Size</th>
              <th scope="col" class="w-10 px-4 py-2"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {#each rows as row, i (row.pool ? `${row.pool.uuid}:${row.disk.path}` : `spare:${row.disk.path}`)}
              {@const d = row.disk}
              {@const pool = row.pool}
              {@const key = pool ? `${pool.uuid}:${d.path}` : `spare:${d.path}`}
              {@const open = opened.has(key)}
              {@const h = d.health}
              {@const st = pool ? poolDiskState(d) : diskState(d)}
              {@const leaving = pool && running(pool.operation) && pool.operation?.disk === d.path}
              {@const tierRole = pool ? role(pool, d) : ""}
              {@const modelText = d.parent ? `Partition of ${d.parent}` : d.friendly_name || d.model || ""}
              {@const usage = pool && pool.state === "mounted" ? d.usage : undefined}
              {@const items = rowMenu(pool, d)}
              <tr class="border-t border-line">
                <td class="px-4 py-2.5">
                  <button
                    type="button"
                    class="-ml-1 inline-flex min-h-7 items-center gap-1.5 rounded-sm pr-1 hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                    aria-label="Details for {d.name}"
                    aria-expanded={open}
                    aria-controls={open ? `${uid}-disk-${i}` : undefined}
                    onclick={() => toggle(key)}
                  >
                    <ChevronRight class="size-3.5 shrink-0 text-muted transition-transform motion-reduce:transition-none {open ? 'rotate-90' : ''}" aria-hidden="true" />
                    {d.name}
                  </button>
                  <div class="pl-4 text-xs text-muted">{kindWord(d)}</div>
                  <div class="pl-4 text-xs text-muted sm:hidden">
                    {#if modelText}<div class="mt-0.5">{modelText}</div>{/if}
                    <div class="mt-0.5 flex flex-wrap gap-x-2">
                      {#if pool}
                        <span>{pool.label}</span>
                        {#if roleWord[tierRole]}<span>{roleWord[tierRole]}</span>{/if}
                      {:else}
                        <span>Spare</span>
                        <span class={d.contents ? "text-warn" : ""}>{d.contents ? `Holds ${d.contents}` : "Empty"}</span>
                      {/if}
                      <span>{bytes(d.size)}</span>
                    </div>
                  </div>
                </td>
                <td class="px-4 py-2.5 max-sm:hidden {modelText ? '' : 'text-muted'}">{modelText || "–"}</td>
                <td class="px-4 py-2.5 max-sm:hidden">
                  {#if pool}
                    <div>{pool.label}</div>
                    {#if roleWord[tierRole]}<div class="text-xs text-muted">{roleWord[tierRole]}</div>{/if}
                  {:else}
                    <div class="text-muted">Spare</div>
                    <div class="text-xs {d.contents ? 'text-warn' : 'text-muted'}">{d.contents ? `Holds ${d.contents}` : "Empty"}</div>
                  {/if}
                </td>
                <td class="px-4 py-2.5 whitespace-nowrap">
                  {#if leaving && st.tone !== "warn" && st.tone !== "bad"}
                    <Pill tone="running">Leaving</Pill>
                  {:else if h && st.word === "Bad sectors"}
                    <Pill tone={st.tone}>{h.bad_sectors} bad sector{h.bad_sectors === 1 ? "" : "s"}</Pill>
                  {:else}
                    <Pill tone={st.tone}>{st.word}</Pill>
                    {#if h && h.bad_sectors > 0}
                      <div class="text-xs text-warn">{h.bad_sectors} bad sector{h.bad_sectors === 1 ? "" : "s"}</div>
                    {/if}
                  {/if}
                </td>
                <td class="px-4 py-2.5 text-right whitespace-nowrap max-md:hidden {h && h.temperature_c >= 55 ? 'text-warn' : 'text-muted'}">
                  {h ? `${h.temperature_c} °C` : "–"}
                </td>
                {#if hasDiskUsage}
                  <td class="px-4 py-2.5 text-right whitespace-nowrap max-md:hidden">
                    {#if usage}
                      {bytes(usage.used_bytes)} <span class="text-muted">· {usage.used_percent}%</span>
                    {:else}
                      <span class="text-muted">–</span>
                    {/if}
                  </td>
                {/if}
                <td class="px-4 py-2.5 text-right whitespace-nowrap max-sm:hidden">{bytes(d.size)}</td>
                <td class="w-10 px-4 py-2.5 text-right">
                  {#if items.length > 0}
                    <RowMenu quiet name={d.name} {items} />
                  {/if}
                </td>
              </tr>
              {#if open}
                <tr id="{uid}-disk-{i}" class="border-t border-line bg-sunken">
                  <td colspan={columns} class="py-3 pr-4 pl-8">
                    <dl class="grid gap-x-8 gap-y-2 sm:grid-cols-4">
                      {@render fact("Serial Number", d.serial || "Unknown")}
                      {@render fact("Power-On Hours", h ? h.power_on_hours.toLocaleString() : "Unknown")}
                      <div class="flex justify-between gap-4 sm:block">
                        <dt class="text-xs text-muted">
                          <Help label="Bad Sectors">Spots that stopped reading reliably. A few can be harmless; a growing number means the disk is wearing out.</Help>
                        </dt>
                        <dd class={h && h.bad_sectors > 0 ? "text-warn" : ""}>{h ? h.bad_sectors : "Unknown"}</dd>
                      </div>
                      {#if d.bcachefs_label}{@render fact("bcachefs Label", d.bcachefs_label)}{/if}
                      {@render fact("Temperature", h ? `${h.temperature_c} °C` : "Unknown", "md:hidden")}
                      {#if usage}{@render fact("Used", `${bytes(usage.used_bytes)} (${usage.used_percent}%)`, "md:hidden")}{/if}
                    </dl>
                  </td>
                </tr>
              {/if}
              {#if pool && pool.operation && pool.operation.disk === d.path}
                <tr class="border-t border-line bg-sunken">
                  <td colspan={columns} class="px-4 py-2 sm:pl-8">
                    <RemovalStatus operation={pool.operation} {busy} track="bg-surface" onEnd={() => onEndRemoval(pool)} />
                  </td>
                </tr>
              {/if}
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <p class="px-4 py-3 text-muted">No attached disks found.</p>
    {/if}

    {#each orphanOps as pool (pool.uuid)}
      {#if pool.operation}
        <div class="border-t border-line px-4 py-2.5">
          <RemovalStatus operation={pool.operation} {busy} onEnd={() => onEndRemoval(pool)} />
        </div>
      {/if}
    {/each}
  </div>
</SettingsSection>
