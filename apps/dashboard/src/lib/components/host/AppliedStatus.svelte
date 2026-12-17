<script lang="ts">
  import Pill from "#lib/components/Pill.svelte";
  import type { HostSettings } from "#lib/host.ts";

  /** Who keeps the host's settings, and how their last apply went. */
  let { settings: s }: { settings: HostSettings } = $props();
  const errors = $derived(s.applied?.errors ?? []);
</script>

{#if s.managed === "nixos"}
  <div class="mt-4 flex flex-wrap items-center gap-2 rounded-lg border border-line bg-surface px-4 py-2.5 text-muted">
    <Pill tone="idle">NixOS</Pill>
    <span>Settings are managed by the host's NixOS configuration.</span>
  </div>
{:else if errors.length > 0}
  <div role="alert" class="mt-4 rounded-lg border border-bad/30 bg-bad-soft px-4 py-3 text-bad">
    <div class="flex flex-wrap items-center gap-2">
      <Pill tone="bad">Apply failed</Pill>
    </div>
    <ul class="mt-2 space-y-1">
      {#each errors as e, i (`${i}:${e}`)}
        <li class="break-words">{e}</li>
      {/each}
    </ul>
  </div>
{/if}
