<script lang="ts">
  import { ChevronRight, X } from "@lucide/svelte";
  import { createInfiniteQuery, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { describe } from "#lib/api/client.ts";
  import { markStale, poll } from "#lib/api/queries.ts";
  import JobDetailView from "#lib/components/JobDetailView.svelte";
  import JobProgressBar from "#lib/components/JobProgressBar.svelte";
  import {
    actionLabel,
    COMPONENT_LABEL,
    initiatorLabel,
    SEVERITY_LABEL,
    STATE_LABEL,
    stepLabel,
    targetLabel,
    VERSION_STATUS_LABEL,
    waitLabel,
  } from "#lib/components/JobLabels.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import { ago, duration, stamp } from "#lib/format.ts";
  import {
    applyJobToPages,
    applyJobToSnapshot,
    fetchJob,
    fetchJobs,
    hostComponent,
    isActiveState,
    isCoreJob,
    isUnreadFailure,
    itemSummary,
    jobHref,
    jobKeys,
    jobSeverity,
    JOBS_PAGE,
    jobTone,
    markJobRead,
    parseJobFilter,
    parseJobId,
    severityTone,
    versionStatusCode,
    type Job,
    type JobFilter,
    type JobListResponse,
  } from "#lib/jobs.ts";
  import type { InfiniteData } from "@tanstack/svelte-query";
  import { LiveJobFollow, liveJobs } from "#lib/live-jobs.svelte.ts";

  const FILTERS: { id: JobFilter; label: string }[] = [
    { id: "all", label: "All" },
    { id: "active", label: "Active" },
    { id: "failed", label: "Failed" },
  ];

  const client = useQueryClient();
  const filter = $derived(parseJobFilter(page.url.searchParams.get("filter")));
  const selectedId = $derived(parseJobId(page.url.searchParams.get("job")));

  const list = createInfiniteQuery(() => ({
    queryKey: jobKeys.list(filter),
    queryFn: ({ pageParam }: { pageParam: number | undefined }) => fetchJobs(filter, pageParam, JOBS_PAGE),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (lastPage: JobListResponse) => (lastPage.has_more ? lastPage.jobs.at(-1)?.id : undefined),
    refetchInterval: () => (liveJobs.connected ? false : poll.normal),
  }));

  const snapshotQuery = createQuery(() => ({
    queryKey: jobKeys.snapshot,
    queryFn: () => fetchJobs("all"),
    refetchInterval: () => (liveJobs.connected ? false : poll.normal),
  }));

  const jobs = $derived(list.data?.pages.flatMap((p) => p.jobs) ?? []);
  const counts = $derived(snapshotQuery.data?.counts ?? list.data?.pages[0]?.counts ?? { running: 0, queued: 0, unread_failed: 0 });

  // Selected job detail (from ?job=<id>) with dedicated SSE follow stream when active.
  const follower = new LiveJobFollow();
  const selectedQuery = createQuery(() => ({
    queryKey: jobKeys.detail(selectedId ?? 0),
    queryFn: () => fetchJob(selectedId!),
    enabled: selectedId !== null,
    refetchInterval: (q) => {
      const data = q.state.data as Job | undefined;
      if (!data || !isActiveState(data.state)) return false;
      return follower.connected ? false : poll.live;
    },
  }));

  const selectedJob = $derived(
    selectedId !== null ? (selectedQuery.data ?? jobs.find((j) => j.id === selectedId) ?? null) : null,
  );

  $effect(() => {
    const id = selectedId;
    const active = selectedJob ? isActiveState(selectedJob.state) : true;
    if (id !== null && active) {
      follower.open(client, id);
      return () => follower.close();
    }
    follower.close();
    return undefined;
  });

  let expanded = $state<Record<number, boolean>>({});
  const markedReadIds = new Set<number>();

  function markReadOnce(job: Job) {
    if (!isUnreadFailure(job) || markedReadIds.has(job.id)) return;
    markedReadIds.add(job.id);
    void markJobRead(job.id)
      .then((updated) => {
        client.setQueryData(jobKeys.detail(updated.id), updated);
        client.setQueryData<JobListResponse>(jobKeys.snapshot, (cur) => applyJobToSnapshot(cur, updated));
        for (const f of FILTERS) {
          client.setQueryData<InfiniteData<JobListResponse, number | undefined>>(jobKeys.list(f.id), (old) =>
            applyJobToPages(old, updated, f.id),
          );
        }
        void markStale(client, "notifications");
      })
      .catch(() => {
        markedReadIds.delete(job.id);
      });
  }

  $effect(() => {
    if (selectedJob && isUnreadFailure(selectedJob)) {
      markReadOnce(selectedJob);
    }
  });

  const hasRunning = $derived(
    jobs.some((j) => j.state === "running") || (selectedJob !== null && selectedJob.state === "running"),
  );

  let nowMs = $state(Date.now());
  $effect(() => {
    if (!hasRunning) return;
    nowMs = Date.now();
    const id = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(id);
  });

  function setFilter(next: JobFilter) {
    const params = new URLSearchParams(page.url.search);
    if (next === "all") params.delete("filter");
    else params.set("filter", next);
    const qs = params.toString();
    void goto(qs ? `/jobs?${qs}` : "/jobs", { replaceState: true });
  }

  function clearSelected() {
    const params = new URLSearchParams(page.url.search);
    params.delete("job");
    const qs = params.toString();
    void goto(qs ? `/jobs?${qs}` : "/jobs", { replaceState: true });
  }

  function toggleRow(job: Job) {
    const next = !expanded[job.id];
    expanded[job.id] = next;
    if (next && isUnreadFailure(job)) {
      markReadOnce(job);
    }
  }
</script>

<svelte:head>
  <title>Jobs — homelab</title>
</svelte:head>

<div class="flex flex-wrap items-center justify-between gap-3">
  <div>
    <h1 class="text-2xl md:text-3xl font-semibold tracking-tight">Jobs</h1>
  </div>
  <dl class="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs tabular-nums">
    <div class="inline-flex items-center gap-1.5">
      <StatusMark tone={counts.running > 0 ? "running" : "idle"} />
      <dt class="text-muted">Running</dt>
      <dd class="font-semibold text-fg">{counts.running}</dd>
    </div>
    <div class="inline-flex items-center gap-1.5">
      <StatusMark tone="idle" />
      <dt class="text-muted">Queued</dt>
      <dd class="font-semibold text-fg">{counts.queued}</dd>
    </div>
    <div class="inline-flex items-center gap-1.5">
      <StatusMark tone={counts.unread_failed > 0 ? "bad" : "idle"} />
      <dt class="text-muted">Unread Failed</dt>
      <dd class="font-semibold {counts.unread_failed > 0 ? 'text-bad' : 'text-fg'}">{counts.unread_failed}</dd>
    </div>
  </dl>
</div>

{#if !liveJobs.connected}
  <p role="status" class="mt-4 rounded-md bg-warn-soft px-3 py-2 text-xs text-warn">
    Reconnecting to live job updates.
  </p>
{/if}

{#if selectedId !== null}
  <section aria-labelledby="selected-job-h" class="card mt-4">
    <div class="flex items-start justify-between gap-3">
      <div class="min-w-0 flex-1">
        {#if selectedJob}
          {@const component = hostComponent(selectedJob)}
          <div class="flex flex-wrap items-center gap-2">
            <h2 id="selected-job-h" class="font-semibold">
              {actionLabel(selectedJob.action)}: {targetLabel(selectedJob.target)}
            </h2>
            <Pill tone={jobTone(selectedJob.state)}>{STATE_LABEL[selectedJob.state]}</Pill>
            {#if isUnreadFailure(selectedJob) || jobSeverity(selectedJob) !== "info"}
              {@const sev = jobSeverity(selectedJob)}
              <Pill tone={severityTone(sev)}>{SEVERITY_LABEL[sev]}</Pill>
            {/if}
            {#if isActiveState(selectedJob.state)}
              <span class="text-xs text-muted">{follower.connected ? "Following live" : "Polling"}</span>
            {/if}
          </div>
          {#if component}
            <p class="mt-0.5 text-xs text-muted">Component: {COMPONENT_LABEL[component]}</p>
          {/if}
        {:else}
          <h2 id="selected-job-h" class="font-semibold">Job #{selectedId}</h2>
        {/if}
      </div>
      <button type="button" class="btn btn-sm shrink-0" onclick={clearSelected} aria-label="Close job details">
        <X class="size-3.5" aria-hidden="true" />
        <span>Close</span>
      </button>
    </div>

    <div class="mt-3">
      {#if selectedQuery.error}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-xs text-bad">{describe(selectedQuery.error)}</p>
      {:else if follower.streamError}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-xs text-bad">{follower.streamError}</p>
      {:else if selectedJob}
        <JobDetailView job={selectedJob} {nowMs} {filter} />
      {:else}
        <p class="text-muted">Loading…</p>
      {/if}
    </div>
  </section>
{/if}

<div class="mt-4 flex flex-wrap items-center justify-between gap-2">
  <div class="inline-flex rounded-md border border-line bg-surface p-0.5" role="group" aria-label="Job filter">
    {#each FILTERS as f (f.id)}
      <button
        type="button"
        aria-pressed={filter === f.id}
        class="rounded-sm px-3 py-1 text-xs font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {filter === f.id
          ? 'bg-accent-soft text-accent'
          : 'text-muted hover:text-fg'}"
        onclick={() => setFilter(f.id)}
      >
        {f.label}
      </button>
    {/each}
  </div>
</div>

{#if list.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-xs text-bad">{describe(list.error)}</p>
{:else if list.isPending}
  <p class="mt-4 rounded-lg border border-line bg-surface px-4 py-3 text-muted">Loading…</p>
{:else if jobs.length === 0}
  <p class="mt-4 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
    {#if filter === "active"}
      No active jobs.
    {:else if filter === "failed"}
      No failed jobs.
    {:else}
      No jobs recorded.
    {/if}
  </p>
{:else}
  <div class="mt-4 overflow-x-auto rounded-lg border border-line bg-surface">
    <table class="w-full text-left md:min-w-[760px]">
      <thead class="border-b border-line bg-sunken">
        <tr>
          <th class="label px-3 py-2">Job</th>
          <th class="label px-3 py-2 max-sm:hidden">State</th>
          <th class="label px-3 py-2 max-md:hidden">Progress</th>
          <th class="label px-3 py-2 max-lg:hidden">Initiator</th>
          <th class="label px-3 py-2 text-right max-sm:hidden">Duration</th>
        </tr>
      </thead>
      <tbody class="divide-y divide-line">
        {#each jobs as job (job.id)}
          {@const open = !!expanded[job.id]}
          {@const component = hostComponent(job)}
          {@const vStatus = versionStatusCode(job)}
          {@const unread = isUnreadFailure(job)}
          {@const grouped = job.item_count > 0 || job.items.length > 0}
          {@const summary = grouped ? itemSummary(job.items) : null}
          {@const isCore = isCoreJob(job)}
          {@const skipped = job.action === "stack.bulk_update" ? (summary?.skipped ?? 0) : 0}
          <tr class={selectedId === job.id ? "bg-accent-soft/30" : ""}>
            <td class="px-3 py-2.5 align-top">
              <div class="flex items-start gap-2">
                <button
                  type="button"
                  class="mt-0.5 rounded-sm p-0.5 text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
                  aria-expanded={open}
                  aria-label={open ? `Collapse job ${job.id}` : `Expand job ${job.id}`}
                  onclick={() => toggleRow(job)}
                >
                  <ChevronRight class="size-4 transition-transform motion-reduce:transition-none {open ? 'rotate-90' : ''}" aria-hidden="true" />
                </button>
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-1.5">
                    {#if unread}
                      <span class="size-1.5 shrink-0 rounded-full bg-bad" aria-label="Unread"></span>
                    {/if}
                    <a
                      href={jobHref(job.id, filter)}
                      class="font-medium hover:underline rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 {isCore ? 'text-core focus-visible:outline-core' : 'text-accent focus-visible:outline-accent'}"
                    >
                      {actionLabel(job.action)}
                    </a>
                    <span class="text-fg">{targetLabel(job.target)}</span>
                    {#if grouped}
                      <span class="rounded-sm bg-sunken px-1.5 py-0.5 text-xs text-muted tabular-nums">
                        {#if summary && summary.total > 0}
                          {summary.completed + skipped}/{summary.total} items{#if skipped > 0}{" · "}{skipped} skipped{/if}
                        {:else}
                          {job.item_count} items
                        {/if}
                      </span>
                    {/if}
                    {#if job.attempt > 1}
                      <span class="rounded-sm bg-sunken px-1.5 py-0.5 text-xs text-muted tabular-nums">Attempt {job.attempt}</span>
                    {/if}
                    {#if job.problem_closed_at}
                      <span class="rounded-sm bg-sunken px-1.5 py-0.5 text-xs text-muted">Problem Closed</span>
                    {/if}
                  </div>

                  {#if component}
                    <p class="mt-0.5 text-xs text-muted">Component: {COMPONENT_LABEL[component]}</p>
                  {/if}

                  <!-- Compact narrow-screen summary so phones never scroll sideways. -->
                  <div class="mt-1.5 space-y-1 sm:hidden">
                    <div class="flex flex-wrap items-center gap-2">
                      <Pill tone={jobTone(job.state)}>{STATE_LABEL[job.state]}</Pill>
                      <span class="text-xs text-muted tabular-nums">
                        {job.started_at ? duration(job.started_at, job.finished_at, nowMs) : "Queued"}
                      </span>
                    </div>
                    {#if vStatus}
                      <p class="text-xs text-muted">Version status: {VERSION_STATUS_LABEL[vStatus]}</p>
                    {/if}
                    {#if job.wait}
                      <p class="text-xs text-muted break-words">Waiting: {waitLabel(job.wait)}</p>
                    {:else if job.error?.message}
                      <p class="text-xs text-bad break-words">{job.error.message}</p>
                    {:else if job.step}
                      <p class="text-xs text-muted">Step: {stepLabel(job.step)}</p>
                    {/if}
                    {#if job.progress}
                      <JobProgressBar progress={job.progress} running={job.state === "running"} compact />
                    {/if}
                  </div>
                </div>
              </div>
            </td>

            <td class="px-3 py-2.5 align-top max-sm:hidden">
              <Pill tone={jobTone(job.state)}>{STATE_LABEL[job.state]}</Pill>
              {#if vStatus}
                <p class="mt-0.5 text-xs text-muted">Version: {VERSION_STATUS_LABEL[vStatus]}</p>
              {/if}
            </td>

            <td class="px-3 py-2.5 align-top max-md:hidden">
              {#if job.progress}
                <div class="max-w-xs space-y-1">
                  {#if job.step}
                    <p class="text-xs text-muted">{stepLabel(job.step)}</p>
                  {/if}
                  <JobProgressBar progress={job.progress} running={job.state === "running"} compact />
                </div>
              {:else if job.wait}
                <p class="text-xs text-muted break-words">
                  {waitLabel(job.wait)}
                  {#if job.wait.blocking_job_id}
                    <a class="link ml-1" href={jobHref(job.wait.blocking_job_id, filter)}>Job #{job.wait.blocking_job_id}</a>
                  {/if}
                </p>
              {:else if job.error?.message}
                <p class="line-clamp-2 max-w-sm text-xs text-bad" title={job.error.message}>{job.error.message}</p>
              {:else if job.step}
                <p class="text-xs text-muted">{stepLabel(job.step)}</p>
              {:else}
                <p class="text-xs text-muted">No details</p>
              {/if}
            </td>

            <td class="px-3 py-2.5 align-top text-xs text-muted max-lg:hidden">
              {initiatorLabel(job.initiator)}
            </td>

            <td class="px-3 py-2.5 text-right align-top tabular-nums max-sm:hidden">
              <div class="text-xs text-fg">
                {job.started_at ? duration(job.started_at, job.finished_at, nowMs) : "Queued"}
              </div>
              <div class="mt-0.5 text-xs text-muted">
                <time datetime={job.created_at} title={stamp(job.created_at)}>{ago(job.created_at, nowMs)}</time>
              </div>
            </td>
          </tr>

          {#if open}
            <tr class="bg-sunken">
              <td colspan="5" class="px-4 py-3 sm:pl-10">
                <JobDetailView {job} {nowMs} {filter} showFollowLink />
              </td>
            </tr>
          {/if}
        {/each}
      </tbody>
    </table>
  </div>

  {#if list.hasNextPage}
    <div class="mt-4">
      <button type="button" class="btn btn-sm" disabled={list.isFetchingNextPage} onclick={() => list.fetchNextPage()}>
        {list.isFetchingNextPage ? "Loading…" : "Show Older"}
      </button>
    </div>
  {/if}
{/if}
