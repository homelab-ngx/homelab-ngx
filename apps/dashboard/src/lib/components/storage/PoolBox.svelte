<script lang="ts">
  import { LoaderCircle } from "@lucide/svelte";
  import type { Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import Tooltip from "#lib/components/Tooltip.svelte";
  import { bytes } from "#lib/format.ts";
  import { capacity, diskCounts, flaggedDisks, fullness, metadataReconcileBlocked, poolBlocked, poolDiskState, removal, role, roleNoun, running, segmentColor, segments } from "#lib/storage.ts";

  type Pool = Schema<"Pool">;
  type Disk = Schema<"Disk">;

  interface Props {
    /** An array: a Cache or a Pool. */
    pool: Pool;
    /** The array's folders: the bar is split by them. */
    folders: Schema<"Subvolume">[];
    /** Disks, the removal's place among them, and the pool's actions; off shows the space alone. */
    advanced: boolean;
    /** A storage request is running: the actions wait. */
    busy: boolean;
    /** This array's Mount is the request running. */
    mounting: boolean;
    /** The host's app-data folder, when this array holds it. */
    appDataPath?: string;
    onMount: () => void;
    onRename: () => void;
    onAutoMount: (on: boolean) => void;
    onAddDisk: () => void;
    onRemoveDisk: (d: Disk) => void;
    onUnmount: () => void;
    onDelete: () => void;
    /** Stops a removal, or clears one that ended. */
    onEndRemoval: () => void;
  }
  let { pool: p, folders, advanced, busy, mounting, appDataPath = "", onMount, onRename, onAutoMount, onAddDisk, onRemoveDisk, onUnmount, onDelete, onEndRemoval }: Props = $props();

  const mounted = $derived(p.state === "mounted");
  const cap = $derived(capacity(p));
  const segs = $derived(cap ? segments(folders, cap.total, p.mountdir, cap.used) : []);
  const blocked = $derived(poolBlocked(p));
  const leaving = $derived(running(p.operation) ? p.operation?.disk : undefined);
  const hasDiskUsage = $derived(mounted && p.disks.some((d) => !!d.usage));
  const cachedBytes = $derived(p.usage?.cached_bytes ?? 0);
  const reconcileData = $derived(p.usage?.reconcile_data_bytes ?? 0);
  const reconcileMeta = $derived(p.usage?.reconcile_metadata_bytes ?? 0);
  const ssdCount = $derived(diskCounts(p).ssd);
  const metaBlocked = $derived(metadataReconcileBlocked(p));
  const noun = $derived(roleNoun(p.role));

  const roleWord = { fast: "Fast disk", storage: "Storage disk", "": "–" } as const;
  /** The removal's state, one plain phrase per phase. */
  const phaseWord = { moving: "Moving files", removing: "Removing", erasing: "Erasing", done: "Removed", failed: "Failed" } as const;
  const toneText = { ok: "text-muted", warn: "text-warn", bad: "text-bad", info: "text-muted", running: "text-muted", idle: "text-muted" } as const;
</script>

{#snippet removalLine(o: NonNullable<Pool["operation"]>, track = "bg-sunken")}
  {@const r = removal(o)}
  <div role="status">
    <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
      <dl class="flex flex-wrap gap-x-4 gap-y-0.5 tabular-nums">
        <div class="flex gap-1.5">
          <dt class="text-muted">Removing Disk</dt>
          <dd>{r.disk}</dd>
        </div>
        <div class="flex gap-1.5">
          <dt class="text-muted">State</dt>
          <dd class={o.phase === "failed" ? "text-bad" : ""}>{phaseWord[r.phase]}</dd>
        </div>
        {#if r.phase === "moving"}
          <div class="flex gap-1.5">
            <dt class="text-muted">Moved</dt>
            <dd class="whitespace-nowrap">{bytes(r.moved)} of {bytes(r.total)} · {r.percent}%</dd>
          </div>
        {/if}
      </dl>
      {#if running(o)}
        <div class="h-1.5 min-w-40 flex-1 overflow-hidden rounded-full {track}" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={r.percent} aria-label="Data moved off the disk">
          <div class="h-full rounded-full bg-accent transition-[width] duration-700" style:width="{r.percent}%"></div>
        </div>
      {:else}
        <span class="flex-1"></span>
      {/if}
      <button type="button" class="btn btn-sm" disabled={busy || (running(o) && o.phase !== "moving")} onclick={onEndRemoval}>
        {running(o) ? "Stop Removal" : "Dismiss"}
      </button>
    </div>
    {#if !running(o) && o.error}<p class="mt-1 text-sm text-muted [overflow-wrap:anywhere]">{o.error}</p>{/if}
  </div>
{/snippet}

<section class="overflow-hidden rounded-lg border border-line bg-surface" aria-label={p.label}>
  <div class="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sunken px-3 py-2">
    <h3 class="min-w-0 font-semibold [overflow-wrap:anywhere]">{p.label}</h3>
    <!-- A mounted array's state is the mark before its path; any other state keeps its mark and word. -->
    {#if mounted && !p.read_only}
      <span class="inline-flex items-center gap-1.5 text-muted" title="Mounted">
        <StatusMark tone="ok" /><span class="sr-only">Mounted at</span>{p.mountdir || p.mount_path}
      </span>
    {:else}
      <span class="text-muted">{p.mountdir || p.mount_path}</span>
      <Pill tone={p.read_only ? "bad" : "idle"}>{p.read_only ? "Read-only" : "Unmounted"}</Pill>
    {/if}
    {#if appDataPath}
      <Tooltip class="inline-flex rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
        <span class="label rounded-sm border border-line px-1.5 py-px">App Data</span>
        {#snippet content()}New stacks keep their state in {appDataPath}.{/snippet}
      </Tooltip>
    {/if}
    <span class="ml-auto flex flex-wrap items-center gap-2">
      <span class="text-xs text-muted">
        <Help label={p.data_replicas > 1 ? `${p.data_replicas} copies of each file` : "1 copy of each file"}>
          {#if p.data_replicas > 1}
            Each copy is on a different disk, so one disk can fail without losing files. Sizes on this page count one copy.
          {:else}
            If a disk fails, data on it is lost and can only be recovered from backups.
          {/if}
        </Help>
      </span>
      <RowMenu name={p.label} items={[{ label: `Rename ${noun}`, disabled: busy, onSelect: onRename }]} />
    </span>
  </div>

  <div class="px-3 py-3">
    {#if !mounted}
      <div class="flex flex-wrap items-center justify-end gap-3">
        <button type="button" class="btn btn-primary" disabled={busy} onclick={onMount}>
          {#if mounting && busy}<LoaderCircle class="size-3.5 animate-spin motion-reduce:animate-none" aria-hidden="true" />Mounting…{:else}Mount {noun}{/if}
        </button>
      </div>
    {:else if cap}
      <div class="flex flex-col gap-2 tabular-nums sm:flex-row sm:items-center sm:gap-4">
        <div class="flex h-2 w-full overflow-hidden rounded-full bg-sunken sm:min-w-48 sm:flex-1" role="img" aria-label="{Math.round(cap.percent)}% used">
          {#if segs.length > 0}
            {#each segs as s, i (s.label)}
              <span
                class="h-full not-first:border-l not-first:border-surface"
                style:width="{s.percent}%"
                style:background={segmentColor(i, s.other)}
                title="{s.label} · {bytes(s.bytes)}"
              ></span>
            {/each}
          {:else}
            <span class="h-full bg-accent" style:width="{cap.percent}%" title="{bytes(cap.used)} used"></span>
          {/if}
        </div>
        <div class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 sm:shrink-0">
          <span class="whitespace-nowrap">{bytes(cap.used)} <span class="text-muted">used of {bytes(cap.total)}</span></span>
          <span class="whitespace-nowrap {toneText[fullness(cap.percent)]}">{bytes(cap.free)} free</span>
        </div>
      </div>
    {:else}
      <p class="text-muted">The {noun}'s size could not be read.</p>
    {/if}
    <!-- With the disks hidden, a removal shows here: it is long, and it can be stopped. -->
    {#if p.operation && (!advanced || !p.disks.some((d) => d.path === p.operation?.disk))}
      <div class="mt-3 border-t border-line pt-3">{@render removalLine(p.operation)}</div>
    {/if}
    {#if !advanced}
      {@const flagged = flaggedDisks(p.disks)}
      {#if flagged.length > 0}
        <ul class="mt-3 grid gap-1.5 border-t border-line pt-3 tabular-nums" aria-label="Degraded disks">
          {#each flagged as d (d.path)}
            {@const st = poolDiskState(d)}
            {@const h = d.health}
            {@const badCount = h && h.bad_sectors > 0 ? h.bad_sectors : 0}
            <li class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <Pill tone={st.tone}>
                {#if st.word === "Bad sectors" && badCount > 0}
                  {badCount} bad sector{badCount === 1 ? "" : "s"}
                {:else}
                  {st.word}
                {/if}
              </Pill>
              <span>{d.name}</span>
              {#if d.friendly_name || d.model}
                <span class="text-muted">{d.friendly_name || d.model}</span>
              {/if}
              {#if badCount > 0 && st.word !== "Bad sectors"}
                <span class="text-xs text-warn">{badCount} bad sector{badCount === 1 ? "" : "s"}</span>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {/if}
  </div>

  {#if advanced}
    <div class="overflow-x-auto border-t border-line">
      <table class="w-full border-collapse text-left tabular-nums">
        <thead>
          <tr class="border-b border-line">
            <th scope="col" class="label px-3 py-2">Disk</th>
            <th scope="col" class="label px-3 py-2 max-md:hidden">Label</th>
            <th scope="col" class="label px-3 py-2 max-md:hidden">
              <Help label="Role">New files land on the fast disks and move to the storage disks later.</Help>
            </th>
            <th scope="col" class="label px-3 py-2">Health</th>
            <th scope="col" class="label px-3 py-2 text-right max-md:hidden">Temperature</th>
            <th scope="col" class="label px-3 py-2 text-right max-md:hidden">Power-On Hours</th>
            <th scope="col" class="label px-3 py-2 text-right max-md:hidden">
              <Help label="Bad Sectors">Spots that stopped reading reliably. A few can be harmless; a growing number means the disk is wearing out.</Help>
            </th>
            {#if hasDiskUsage}<th scope="col" class="label px-3 py-2 text-right">Used</th>{/if}
            <th scope="col" class="label px-3 py-2 text-right">Size</th>
            {#if mounted}<th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>{/if}
          </tr>
        </thead>
        <tbody>
          {#each p.disks as d (d.path)}
            {@const st = poolDiskState(d)}
            {@const h = d.health}
            <tr class="border-b border-line last:border-0">
              <td class="px-3 py-2">
                <span>{d.name}</span>
                <span class="ml-1.5 text-muted max-sm:ml-0 max-sm:block max-sm:text-xs">{d.friendly_name || d.model || ""}</span>
              </td>
              <td class="px-3 py-2 whitespace-nowrap text-muted max-md:hidden">{d.bcachefs_label || "–"}</td>
              <td class="px-3 py-2 whitespace-nowrap max-md:hidden">{roleWord[role(p, d)]}</td>
              <td class="px-3 py-2">
                {#if leaving === d.path}<Pill tone="running">Leaving</Pill>{:else}<Pill tone={st.tone}>{st.word}</Pill>{/if}
              </td>
              <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden {h && h.temperature_c >= 55 ? 'text-warn' : ''}">{h ? `${h.temperature_c} °C` : "–"}</td>
              <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden">{h ? h.power_on_hours.toLocaleString() : "–"}</td>
              <td class="px-3 py-2 text-right max-md:hidden {h && h.bad_sectors > 0 ? 'text-warn' : ''}">{h ? h.bad_sectors : "–"}</td>
              {#if hasDiskUsage}
                <td class="px-3 py-2 text-right whitespace-nowrap">
                  {#if d.usage}{bytes(d.usage.used_bytes)} <span class="text-muted">· {d.usage.used_percent}%</span>{:else}–{/if}
                </td>
              {/if}
              <td class="px-3 py-2 text-right whitespace-nowrap">{bytes(d.size)}</td>
              {#if mounted}
                <td class="px-3 py-2 text-right">
                  <RowMenu name={d.name} items={[{ label: "Remove Disk", danger: true, disabled: running(p.operation), onSelect: () => onRemoveDisk(d) }]} />
                </td>
              {/if}
            </tr>
            {#if p.operation && p.operation.disk === d.path}
              <tr class="border-b border-line bg-sunken last:border-0">
                <td colspan={hasDiskUsage ? 10 : 9} class="px-3 py-2 sm:pl-8">{@render removalLine(p.operation, "bg-surface")}</td>
              </tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </div>

    {#if mounted && (cachedBytes > 0 || reconcileData > 0 || reconcileMeta > 0)}
      <dl class="flex flex-wrap items-center gap-x-6 gap-y-1.5 border-t border-line px-3 py-2 text-xs tabular-nums">
        {#if cachedBytes > 0}
          <div class="flex items-center gap-2">
            <dt class="text-muted">
              <Help label="On Fast Disks">
                bcachefs keeps recently written or read data on the fast disks as well, and drops it as space is needed.
              </Help>
            </dt>
            <dd>{bytes(cachedBytes)}</dd>
          </div>
        {/if}
        {#if reconcileData > 0}
          <div class="flex items-center gap-2">
            <dt class="text-muted">
              <Help label="Pending Data">Data waiting to move to its target tier or copy count in the background.</Help>
            </dt>
            <dd>{bytes(reconcileData)}</dd>
          </div>
        {/if}
        {#if reconcileMeta > 0}
          <div class="flex items-center gap-2">
            <dt class="text-muted">
              <Help label="Pending Metadata">
                {#if metaBlocked}
                  bcachefs keeps {p.metadata_replicas} metadata copies on the fast disks, while the {noun} has {ssdCount} SSD. Pending metadata waits until a second SSD is added.
                {:else}
                  Metadata waiting to move to its target tier or copy count in the background.
                {/if}
              </Help>
            </dt>
            <dd>{bytes(reconcileMeta)}</dd>
            {#if metaBlocked}<dd class="text-warn">Waits for another SSD.</dd>{/if}
          </div>
        {/if}
      </dl>
    {/if}

    <div class="flex flex-wrap items-center gap-x-6 gap-y-2 border-t border-line px-3 py-2.5">
      <span class="flex items-center gap-2">
        <span aria-hidden="true">Mount at Startup</span>
        <Switch checked={p.auto_mount} label="Mount {p.label} at startup" disabled={busy} onChange={onAutoMount} />
      </span>
      {#if blocked}<span class="text-xs text-muted">{blocked}</span>{/if}
      <span class="ml-auto flex flex-wrap gap-2">
        {#if mounted}
          <button type="button" class="btn btn-sm" disabled={busy || !!blocked} title={blocked || undefined} onclick={onAddDisk}>Add Disk</button>
          <button type="button" class="btn btn-sm btn-danger" disabled={busy || !!blocked} title={blocked || undefined} onclick={onUnmount}>Unmount {noun}</button>
        {/if}
        <button type="button" class="btn btn-sm btn-danger" disabled={busy || !!blocked} title={blocked || undefined} onclick={onDelete}>Delete {noun}</button>
      </span>
    </div>
  {/if}
</section>
