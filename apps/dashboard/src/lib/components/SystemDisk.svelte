<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { fetchNixStore, keys, poll } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import { ago, bytes } from "#lib/format.ts";
  import { fullness, preparedBases, systemDisk, type SystemDiskPartKind } from "#lib/storage.ts";

  const store = createQuery(() => ({ queryKey: keys.nixStore, queryFn: fetchNixStore, refetchInterval: poll.slow }));
  const disk = $derived(store.data ? systemDisk(store.data) : null);
  const bases = $derived(store.data ? preparedBases(store.data) : []);
  const toneText = { ok: "text-muted", warn: "text-warn", bad: "text-bad", info: "text-muted", running: "text-muted", idle: "text-muted" } as const;
  const partLabel: Record<SystemDiskPartKind, string> = {
    nix_store: "Nix Store",
    stack_data: "Stack Data",
    logs: "Logs",
    caches: "Cache Files",
    machines: "Machines",
    updates: "Updates",
    used: "Used",
    other: "Other",
  };
</script>

<!-- The disk the host is on, with its measured categories. A host
     installed before the store moved to /var has the store on a partition
     of its own, and the figures are that partition's. -->
{#if disk && store.data}
  <section class="overflow-hidden rounded-lg border border-line bg-surface" aria-labelledby="system-disk-h">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sunken px-3 py-2">
      <h2 id="system-disk-h" class="min-w-0 font-semibold">
        <Help label={disk.own ? "Nix Store" : "System Disk"}>
          {#if disk.own}
            Partition holding the Nix store for stack builds.
          {:else}
            Holds host settings, logs, stack data not on an array, and the Nix store.
          {/if}
          Each stack keeps its running version and two earlier ones; older builds are cleaned up automatically.
        </Help>
      </h2>
      {#if store.data.collecting || store.data.collected_at}
        <dl class="ml-auto flex gap-1.5 text-xs font-normal">
          <dt class="text-muted">Last Cleanup</dt>
          <dd>{store.data.collecting ? "Running" : ago(store.data.collected_at)}</dd>
        </dl>
      {/if}
    </div>
    <div class="px-3 py-3">
      <div class="flex flex-col gap-2 tabular-nums sm:flex-row sm:items-center sm:gap-4">
        <div class="flex h-2 w-full overflow-hidden rounded-full bg-sunken sm:min-w-48 sm:flex-1" role="img" aria-label="{Math.round(disk.percent)}% used">
          {#if disk.parts.length === 1}
            <span class="h-full bg-accent" style:width="{disk.percent}%" title="{bytes(disk.used)} used"></span>
          {:else}
            {#each disk.parts as p (p.kind)}
              <span
                class="h-full not-first:border-l not-first:border-surface"
                style:width="{p.percent}%"
                style:background={p.color}
                title="{partLabel[p.kind]} · {bytes(p.bytes)}"
              ></span>
            {/each}
          {/if}
        </div>
        <div class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 sm:shrink-0">
          <span class="whitespace-nowrap">{bytes(disk.used)} <span class="text-muted">used of {bytes(disk.total)}</span></span>
          <span class="whitespace-nowrap {toneText[fullness(disk.percent)]}">{bytes(disk.free)} free</span>
        </div>
      </div>
      {#if disk.parts.length > 1}
        <div class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted">
          {#each disk.parts as p (p.kind)}
            <span class="inline-flex items-center gap-1.5">
              <span aria-hidden="true" class="size-2 rounded-sm" style:background={p.color}></span>
              <span>{partLabel[p.kind]}</span>
              <span class="tabular-nums">{bytes(p.bytes)}</span>
            </span>
          {/each}
        </div>
      {/if}
      {#if bases.length}
        <dl class="mt-3 border-t border-line pt-2 text-xs">
          <dt class="text-muted">
            <Help label="Pre-built Stack Base Images">
              Shared NixOS base built ahead for each channel so stack updates only fetch app packages. Removed once every stack on that channel updates.
            </Help>
          </dt>
          {#each bases as b (b.id)}
            <dd class="mt-1 flex flex-wrap items-baseline justify-between gap-x-4">
              <span>{b.channel} <span class="text-muted tabular-nums">{b.rev}</span></span>
              <span class={toneText[b.tone]}>{b.state}</span>
            </dd>
          {/each}
        </dl>
      {/if}
    </div>
  </section>
{/if}
