<script lang="ts">
  import { formatProgress, type JobProgress } from "#lib/jobs.ts";
  import { progressUnitLabel } from "./JobLabels.svelte";

  interface Props {
    progress: JobProgress;
    running?: boolean;
    compact?: boolean;
  }
  let { progress, running = false, compact = false }: Props = $props();

  const formatted = $derived(formatProgress(progress));
  const unit = $derived(progressUnitLabel(progress.kind, progress.total ?? progress.current));
  const summaryText = $derived(
    formatted.totalText
      ? progress.kind === "bytes"
        ? `${formatted.currentText} of ${formatted.totalText}`
        : `${formatted.currentText} of ${formatted.totalText} ${unit}`
      : progress.kind === "bytes"
        ? formatted.currentText
        : `${formatted.currentText} ${unit}`,
  );
</script>

<div class="min-w-0 {compact ? 'space-y-1' : 'space-y-1.5'}" role="status">
  <div
    class="h-1.5 w-full overflow-hidden rounded-full bg-sunken"
    role="progressbar"
    aria-label="Job progress"
    aria-valuemin={0}
    aria-valuemax={formatted.percent !== null ? 100 : undefined}
    aria-valuenow={formatted.percent ?? undefined}
  >
    {#if formatted.percent !== null}
      <div class="h-full rounded-full bg-accent transition-[width] duration-300 motion-reduce:transition-none" style="width: {formatted.percent}%"></div>
    {:else if running}
      <div class="h-full w-1/4 rounded-full bg-accent motion-safe:animate-pulse"></div>
    {:else}
      <div class="h-full w-full rounded-full bg-muted/40"></div>
    {/if}
  </div>
  <div class="flex items-center justify-between gap-2 text-xs text-muted tabular-nums">
    <span class="truncate">{summaryText}</span>
    {#if formatted.percent !== null}
      <span class="shrink-0">{formatted.percent}%</span>
    {/if}
  </div>
</div>
