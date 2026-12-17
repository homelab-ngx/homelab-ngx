<script lang="ts">
  import type { SecurityAudit } from "#lib/api/client.ts";
  import Pill from "#lib/components/Pill.svelte";
  import ProgressBar from "#lib/components/ProgressBar.svelte";
  import { duration } from "#lib/format.ts";
  import FindingCounts from "./FindingCounts.svelte";

  interface Props {
    audit: SecurityAudit;
  }
  let { audit }: Props = $props();

  const p = $derived(audit.progress);
  const progressValue = $derived(Math.min(1, Math.max(0, p.percent / 100)));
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
    <h2 class="font-semibold">Auditing</h2>
    <Pill tone="running">Running</Pill>
  </div>
  <div class="mt-3">
    <ProgressBar value={progressValue} label="Areas done" tone="accent" moving />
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
