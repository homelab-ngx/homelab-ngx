<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { fetchNixStore, keys, poll } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import { ago, bytes } from "#lib/format.ts";
  import { fullness, preparedBases, systemDisk } from "#lib/storage.ts";

  const store = createQuery(() => ({ queryKey: keys.nixStore, queryFn: fetchNixStore, refetchInterval: poll.slow }));
  const disk = $derived(store.data ? systemDisk(store.data) : null);
  const bases = $derived(store.data ? preparedBases(store.data) : []);
  const toneText = { ok: "text-muted", warn: "text-warn", bad: "text-bad", info: "text-muted", idle: "text-muted" } as const;
</script>

<!-- The disk the host is on, with the Nix store's share of it. A host
     installed before the store moved to /var has the store on a partition
     of its own, and the figures are that partition's. -->
{#if disk && store.data}
  <section class="overflow-hidden rounded-lg border border-line bg-surface" aria-labelledby="system-disk-h">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sunken px-3 py-2">
      <h2 id="system-disk-h" class="min-w-0 font-semibold">
        <Help label={disk.own ? "Nix store" : "System disk"}>
          {#if disk.own}
            The partition the stacks are built into.
          {:else}
            The disk the host is on. It holds the host's settings, stack data kept outside a pool, and the Nix store the stacks are built into.
          {/if}
          A stack keeps the version it runs and two before it; older ones are deleted after an update, and when the disk runs low.
        </Help>
      </h2>
      {#if store.data.collecting || store.data.collected_at}
        <span class="ml-auto text-xs font-normal text-muted">
          {#if store.data.collecting}
            cleaning up
          {:else if store.data.collected_at}
            cleaned up {ago(store.data.collected_at)}
          {/if}
        </span>
      {/if}
    </div>
    <div class="px-3 py-3">
      <div class="flex flex-col gap-2 tabular-nums sm:flex-row sm:items-center sm:gap-4">
        <div class="flex h-2 w-full overflow-hidden rounded-full bg-sunken sm:min-w-48 sm:flex-1" role="img" aria-label="{Math.round(disk.percent)}% used">
          {#if disk.parts.length === 1}
            <span class="h-full bg-accent" style:width="{disk.percent}%" title="{bytes(disk.used)} used"></span>
          {:else}
            {#each disk.parts as p (p.label)}
              <span
                class="h-full not-first:border-l not-first:border-surface"
                style:width="{p.percent}%"
                style:background={p.color}
                title="{p.label} · {bytes(p.bytes)}"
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
          {#each disk.parts as p (p.label)}
            <span class="inline-flex items-center gap-1.5">
              <span aria-hidden="true" class="size-2 rounded-sm" style:background={p.color}></span>
              <span>{p.label}</span>
              <span class="tabular-nums">{bytes(p.bytes)}</span>
            </span>
          {/each}
        </div>
      {/if}
      {#if bases.length}
        <dl class="mt-3 border-t border-line pt-2 text-xs">
          <dt class="text-muted">
            <Help label="Prepared">
              When a channel the stacks follow moves, the system every stack on it shares is built ahead, so their next updates download only their own packages. It is kept until every stack on the channel runs that commit.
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
