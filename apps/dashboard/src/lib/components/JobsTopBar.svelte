<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { Activity } from "@lucide/svelte";
  import { poll } from "#lib/api/queries.ts";
  import JobsDialog from "#lib/components/JobsDialog.svelte";
  import { badgeTotal, fetchJobs, jobKeys, type JobListResponse } from "#lib/jobs.ts";
  import { jobsPanel, liveJobs } from "#lib/live-jobs.svelte.ts";

  const client = useQueryClient();
  $effect(() => {
    liveJobs.open(client);
    return () => liveJobs.close();
  });

  const snapshot = createQuery(() => ({
    queryKey: jobKeys.snapshot,
    queryFn: (): Promise<JobListResponse> => fetchJobs("all"),
    refetchInterval: () => (liveJobs.connected ? false : poll.normal),
  }));

  const counts = $derived(snapshot.data?.counts ?? { running: 0, queued: 0, unread_failed: 0 });
  const total = $derived(badgeTotal(counts));
  const label = $derived.by(() => {
    if (total === 0) return "Jobs";
    const parts: string[] = [];
    if (counts.running > 0) parts.push(`${counts.running} running`);
    if (counts.queued > 0) parts.push(`${counts.queued} queued`);
    if (counts.unread_failed > 0) parts.push(`${counts.unread_failed} unread failed`);
    return `Jobs, ${parts.join(", ")}`;
  });
</script>

<button
  type="button"
  class="relative flex shrink-0 items-center rounded-md py-1 pr-3 pl-2 text-muted hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
  aria-label={label}
  aria-expanded={jobsPanel.open}
  onclick={() => (jobsPanel.open = !jobsPanel.open)}
>
  <span class="relative">
    <Activity class="size-4" aria-hidden="true" />
    {#if total > 0}
      <span
        class="absolute -top-1.5 left-full ml-px text-xs leading-none font-semibold tabular-nums {counts.unread_failed > 0 ? 'text-bad' : 'text-accent'}"
        aria-hidden="true"
      >{total}</span>
    {/if}
  </span>
</button>

{#if jobsPanel.open}
  <JobsDialog snapshot={snapshot.data} onClose={() => (jobsPanel.open = false)} />
{/if}
