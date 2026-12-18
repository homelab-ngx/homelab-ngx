<script lang="ts">
  import { LoaderCircle } from "@lucide/svelte";
  import type { Schema } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Tooltip from "#lib/components/Tooltip.svelte";
  import { bytes } from "#lib/format.ts";
  import { capacity, diskCounts, flaggedDisks, fullness, metadataReconcileBlocked, poolBlocked, poolDiskState, roleNoun, segmentColor, segments } from "#lib/storage.ts";
  import RemovalStatus from "./RemovalStatus.svelte";

  type Pool = Schema<"Pool">;

  interface Props {
    /** An array: a Cache or a Pool. */
    pool: Pool;
    /** The array's folders: the bar is split by them. */
    folders: Schema<"Subvolume">[];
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
    onUnmount: () => void;
    onDelete: () => void;
    /** Stops a removal, or clears one that ended. */
    onEndRemoval: () => void;
    /** Switches to the Disks & Drives tab. */
    onViewDisks?: () => void;
  }
  let { pool: p, folders, busy, mounting, appDataPath = "", onMount, onRename, onAutoMount, onAddDisk, onUnmount, onDelete, onEndRemoval, onViewDisks }: Props = $props();

  const mounted = $derived(p.state === "mounted");
  const cap = $derived(capacity(p));
  const segs = $derived(cap ? segments(folders, cap.total, p.mountdir, cap.used) : []);
  const blocked = $derived(poolBlocked(p));
  const cachedBytes = $derived(p.usage?.cached_bytes ?? 0);
  const reconcileData = $derived(p.usage?.reconcile_data_bytes ?? 0);
  const reconcileMeta = $derived(p.usage?.reconcile_metadata_bytes ?? 0);
  const counts = $derived(diskCounts(p));
  const metaBlocked = $derived(metadataReconcileBlocked(p));
  const missingSSDs = $derived(p.metadata_replicas - counts.ssd);
  const noun = $derived(roleNoun(p.role));
  const flagged = $derived(flaggedDisks(p.disks));

  const menuItems = $derived<MenuItem[]>([
    ...(!mounted ? [{ label: `Mount ${noun}`, disabled: busy, onSelect: onMount }] : []),
    { label: `Rename ${noun}`, disabled: busy, onSelect: onRename },
    { label: "Mount at Startup", checked: p.auto_mount, disabled: busy, onSelect: () => onAutoMount(!p.auto_mount) },
    ...(mounted ? [{ label: "Add Disk", separatorBefore: true, disabled: busy || !!blocked, title: blocked || undefined, onSelect: onAddDisk }] : []),
    ...(onViewDisks ? [{ label: "View Disks", separatorBefore: !mounted, onSelect: onViewDisks }] : []),
    ...(mounted ? [{ label: `Unmount ${noun}`, danger: true, disabled: busy || !!blocked, title: blocked || undefined, onSelect: onUnmount }] : []),
    { label: `Delete ${noun}`, danger: true, disabled: busy || !!blocked, title: blocked || undefined, onSelect: onDelete },
  ]);

  const toneText = { ok: "text-muted", warn: "text-warn", bad: "text-bad", info: "text-muted", running: "text-muted", idle: "text-muted" } as const;
</script>

<section class="flex flex-col overflow-hidden rounded-lg border border-line bg-surface" aria-label={p.label}>
  <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1 border-b border-line bg-sunken px-3 py-2">
    <h3 class="min-w-0 font-semibold [overflow-wrap:anywhere]">{p.label}</h3>
    <span class="label rounded-sm border border-line px-1.5 py-px">{noun}</span>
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
      <span class="inline-flex items-baseline gap-1.5 tabular-nums">
        <Help label="Default Copies" class="text-muted">
          {#if p.data_replicas > 1}
            The array stores copies on separate disks. Subvolumes inherit this setting unless you change their copy count.
          {:else if p.data_replicas === 1}
            By default, the array has no disk redundancy. If a disk fails, restore its data from a backup.
          {:else}
            The host could not determine the default number of data copies for this array.
          {/if}
        </Help>
        <span class="font-medium">{p.data_replicas > 0 ? p.data_replicas : "Unknown"}</span>
      </span>
      <RowMenu name={p.label} items={menuItems} />
    </span>
  </div>

  <div class="flex-1 px-3 py-3">
    {#if !mounted}
      <div class="flex flex-wrap items-center justify-between gap-3">
        <span class="text-muted">Array is unmounted.</span>
        <button type="button" class="btn btn-primary" disabled={busy} onclick={onMount}>
          {#if mounting && busy}<LoaderCircle class="size-3.5 animate-spin motion-reduce:animate-none" aria-hidden="true" />Mounting…{:else}Mount {noun}{/if}
        </button>
      </div>
    {:else if cap}
      <div class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 tabular-nums">
        <span><span class="font-semibold">{bytes(cap.used)}</span> <span class="text-muted">used of {bytes(cap.total)}</span></span>
        <span class="whitespace-nowrap {toneText[fullness(cap.percent)]}">{bytes(cap.free)} free</span>
      </div>
      <div class="mt-2 flex h-2 w-full overflow-hidden rounded-full bg-sunken" role="img" aria-label="{Math.round(cap.percent)}% used">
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
    {:else}
      <p class="text-muted">Array capacity is unavailable.</p>
    {/if}

    {#if p.operation}
      <div class="mt-3 border-t border-line pt-3">
        <RemovalStatus operation={p.operation} {busy} onEnd={onEndRemoval} />
      </div>
    {/if}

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

    {#if mounted && (cachedBytes > 0 || reconcileData > 0 || reconcileMeta > 0)}
      <div class="mt-3 flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
        {#if metaBlocked}
          <p class="text-warn">Add {missingSSDs} {missingSSDs === 1 ? "SSD" : "SSDs"} for the remaining metadata {missingSSDs === 1 ? "copy" : "copies"}.</p>
        {/if}
        <Disclosure label="Usage Details" class="min-w-0 open:w-full">
          <dl class="grid gap-1.5 tabular-nums">
            {#if cachedBytes > 0}
              <div class="flex justify-between gap-2">
                <dt class="text-muted">
                  <Help label="Cached Data">The array keeps extra copies of recently accessed data on SSDs until it needs the space.</Help>
                </dt>
                <dd>{bytes(cachedBytes)}</dd>
              </div>
            {/if}
            {#if reconcileData > 0}
              <div class="flex justify-between gap-2">
                <dt class="text-muted">
                  <Help label="Pending Data">The array moves data between disks and adjusts the number of copies in the background.</Help>
                </dt>
                <dd>{bytes(reconcileData)}</dd>
              </div>
            {/if}
            {#if reconcileMeta > 0}
              <div class="flex justify-between gap-2">
                <dt class="text-muted">
                  <Help label="Pending Metadata">
                    {#if metaBlocked}
                      Each metadata copy needs a separate SSD. This array has {counts.ssd} of the {p.metadata_replicas} required.
                    {:else}
                      The array moves metadata between disks and adjusts the number of copies in the background.
                    {/if}
                  </Help>
                </dt>
                <dd>{bytes(reconcileMeta)}</dd>
              </div>
            {/if}
          </dl>
        </Disclosure>
      </div>
    {/if}
  </div>

  <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 border-t border-line px-3 py-2 text-muted tabular-nums">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
      {#if p.disks.length === 0}
        <span>No disks</span>
      {:else if counts.ssd > 0 && counts.hdd > 0}
        <span>{p.disks.length} disks ({counts.ssd} SSD, {counts.hdd} HDD)</span>
      {:else}
        <span>{p.disks.length} {p.disks.length === 1 ? "disk" : "disks"} ({counts.ssd > 0 ? "SSD" : "HDD"})</span>
      {/if}
      {#if !p.auto_mount}<span>Manual mount</span>{/if}
      {#if blocked}<span>{blocked}</span>{/if}
    </div>
    {#if onViewDisks}
      <button type="button" class="link" onclick={onViewDisks}>View Disks</button>
    {/if}
  </div>
</section>
