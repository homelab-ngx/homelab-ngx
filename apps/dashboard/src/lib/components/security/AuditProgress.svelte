<script lang="ts">
  import type { SecurityAudit } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { duration } from "#lib/format.ts";
  import FindingCounts from "./FindingCounts.svelte";

  interface Props {
    audit: SecurityAudit;
  }
  let { audit }: Props = $props();

  const p = $derived(audit.progress);
  const current = $derived(audit.chunks.find((c) => c.area === p.current) ?? audit.chunks.find((c) => c.state === "pending"));

  // The elapsed time moves while the audit runs.
  let now = $state(Date.now());
  $effect(() => {
    const tick = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(tick);
  });
</script>

<section class="card" aria-live="polite" aria-label="Audit progress">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h2 class="font-semibold">
      <Help label="Auditing">
        One area at a time, then a summary. It keeps running when this page is closed, and goes on after the daemon restarts.
      </Help>
    </h2>
    <Pill tone="info">running</Pill>
  </div>
  <div
    class="mt-3 h-1.5 overflow-hidden rounded-full bg-sunken"
    role="progressbar"
    aria-label="Areas done"
    aria-valuemin={0}
    aria-valuemax={100}
    aria-valuenow={p.percent}
  >
    <div class="h-full rounded-full bg-accent transition-[width]" style:width="{Math.max(p.percent, 4)}%"></div>
  </div>
  <dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs tabular-nums">
    <dt class="text-muted">Current Area</dt>
    <dd>{current?.title ?? "Summary"}</dd>
    <dt class="text-muted">Areas Done</dt>
    <dd>{p.done} of {p.total}</dd>
    <dt class="text-muted">Findings</dt>
    <dd><FindingCounts counts={audit.counts} /></dd>
    <dt class="text-muted">Elapsed</dt>
    <dd>{duration(audit.started_at, null, now)}</dd>
  </dl>
</section>
