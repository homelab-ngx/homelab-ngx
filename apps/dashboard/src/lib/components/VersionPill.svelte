<script lang="ts">
  import Help from "#lib/components/Help.svelte";
  import { poll } from "#lib/api/queries.ts";
  import { uptime } from "#lib/metrics.ts";

  interface Props {
    /** The running Live Extension version. */
    version: string;
    /** Unix seconds; uptime is left out when the host does not report it. */
    bootedAt?: number;
  }
  let { version, bootedAt }: Props = $props();

  // Uptime ticks here, so pages other than Overview never open the metrics stream.
  let nowMs = $state(Date.now());
  $effect(() => {
    const id = setInterval(() => (nowMs = Date.now()), poll.slow);
    return () => clearInterval(id);
  });
  const uptimeText = $derived(bootedAt ? uptime(bootedAt, nowMs) : "");
</script>

<!-- The version beside the host name; its tooltip holds the other host facts. -->
<Help label="Live Extension {version}" class="shrink-0">
  {#snippet trigger()}
    <span class="max-w-18 truncate rounded-full border border-line bg-surface px-1.5 py-0.5 text-xs leading-none text-muted tabular-nums">{version}</span>
  {/snippet}
  <span class="block font-medium">homelab-ngx</span>
  <dl class="mt-1 grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-xs tabular-nums">
    <dt class="text-muted">Live Extension</dt>
    <dd>{version}</dd>
    <dt class="text-muted">Dashboard</dt>
    <dd>{__DASHBOARD_BUILD__}</dd>
    {#if uptimeText}
      <dt class="text-muted">Uptime</dt>
      <dd>{uptimeText}</dd>
    {/if}
  </dl>
</Help>
