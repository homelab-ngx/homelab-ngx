<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { fetchNixStore, keys, poll } from "#lib/api/queries.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import { ago, bytes } from "#lib/format.ts";
  import { fullness, preparedBases, systemDisk, type SystemDiskPartKind } from "#lib/storage.ts";

  const store = createQuery(() => ({ queryKey: keys.nixStore, queryFn: fetchNixStore, refetchInterval: poll.slow }));
  const disk = $derived(store.data ? systemDisk(store.data) : null);
  const bases = $derived(store.data ? preparedBases(store.data) : []);
  const cleanup = "Automatic cleanup keeps the running version of each stack and two earlier versions.";
  const holds = $derived(
    disk?.own
      ? "This partition holds the Nix store for stack builds."
      : "The system disk holds host settings, logs, the Nix store and stack data stored outside arrays.",
  );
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
  <SettingsSection title={disk.own ? "Nix Store" : "System Disk"} help="{holds} {cleanup}" bodyClass="mt-3">
    {#snippet status()}
      {#if store.data.collecting || store.data.collected_at}
        <dl class="flex gap-1.5 text-xs text-muted">
          <dt>Last Cleanup</dt>
          <dd>{store.data.collecting ? "Running" : ago(store.data.collected_at)}</dd>
        </dl>
      {/if}
    {/snippet}
    <div class="grid gap-3 rounded-lg border border-line bg-surface p-4">
      <div>
        <div class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 tabular-nums">
          <span><span class="font-semibold">{bytes(disk.used)}</span> <span class="text-muted">used of {bytes(disk.total)}</span></span>
          <span class="whitespace-nowrap {toneText[fullness(disk.percent)]}">{bytes(disk.free)} free</span>
        </div>
        <div class="mt-2 flex h-2 w-full overflow-hidden rounded-full bg-sunken" role="img" aria-label="{Math.round(disk.percent)}% used">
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
      </div>
      {#if disk.parts.length > 1}
        <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted">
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
        <!-- Open from the start when an image needs attention. -->
        <Disclosure label="Pre-built Stack Base Images" summary={String(bases.length)} open={bases.some((b) => b.tone === "warn" || b.tone === "bad")}>
          {#snippet help()}
            Stacks on the same channel share a NixOS base image. The host removes it once all stacks on that channel update.
          {/snippet}
          <dl class="grid gap-1">
            {#each bases as b (b.id)}
              <div class="flex flex-wrap items-baseline justify-between gap-x-4">
                <dt>{b.channel} <span class="text-muted tabular-nums">{b.rev}</span></dt>
                <dd class={toneText[b.tone]}>{b.state}</dd>
              </div>
            {/each}
          </dl>
        </Disclosure>
      {/if}
    </div>
  </SettingsSection>
{/if}
