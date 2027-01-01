<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { describe } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import JobProgressBar from "#lib/components/JobProgressBar.svelte";
  import {
    COMPONENT_LABEL,
    featureLabel,
    featureLinkLabel,
    initiatorLabel,
    ITEM_STATE_LABEL,
    outcomeLabel,
    actionLabel,
    SEVERITY_LABEL,
    STATE_LABEL,
    stepLabel,
    targetLabel,
    VERSION_STATUS_LABEL,
    waitLabel,
  } from "#lib/components/JobLabels.svelte";
  import { duration, stamp } from "#lib/format.ts";
  import {
    canCloseProblem,
    cancelJob,
    closeJobProblem,
    featureHref,
    hostComponent,
    isActiveState,
    isFailureState,
    itemFeatureHref,
    itemLogHref,
    itemTone,
    jobHref,
    jobKeys,
    jobSeverity,
    logHref,
    retryJob,
    severityTone,
    versionStatusCode,
    type Job,
    type JobFilter,
  } from "#lib/jobs.ts";
  import { notificationsTray } from "#lib/notifications-tray.svelte.ts";

  interface Props {
    job: Job;
    nowMs: number;
    filter?: JobFilter;
    showFollowLink?: boolean;
  }
  let { job, nowMs, filter = "all", showFollowLink = false }: Props = $props();

  const component = $derived(hostComponent(job));
  const vStatus = $derived(versionStatusCode(job));
  const severity = $derived(jobSeverity(job));
  const fHref = $derived(featureHref(job));
  const lHref = $derived(logHref(job));
  const currentStepIdx = $derived(job.step ? job.steps.indexOf(job.step) : -1);
  const hasNotificationLink = $derived(Boolean(job.notification_id || job.problem_key));

  const client = useQueryClient();
  let actionError = $state("");

  const cancelMut = createMutation(() => ({
    mutationFn: (id: number) => cancelJob(id),
    onMutate: () => {
      actionError = "";
    },
    onSuccess: () => {
      void markStale(client, "jobs");
    },
    onError: (e: unknown) => {
      actionError = describe(e);
    },
  }));

  const retryMut = createMutation(() => ({
    mutationFn: (id: number) => retryJob(id),
    onMutate: () => {
      actionError = "";
    },
    onSuccess: (created: Job) => {
      void markStale(client, "jobs");
      void goto(jobHref(created.id, filter));
    },
    onError: (e: unknown) => {
      actionError = describe(e);
    },
  }));

  let confirmClose = $state(false);

  const closeMut = createMutation(() => ({
    mutationFn: (id: number) => closeJobProblem(id),
    onSuccess: (closed: Job) => {
      client.setQueryData(jobKeys.detail(closed.id), closed);
      confirmClose = false;
    },
    onSettled: () => {
      void markStale(client, "jobs");
      void markStale(client, "notifications");
    },
  }));

  function askClose() {
    closeMut.reset();
    confirmClose = true;
  }

  function stepTone(idx: number): "ok" | "info" | "running" | "bad" | "warn" | "idle" {
    if (job.state === "completed") return "ok";
    if (currentStepIdx < 0) return "idle";
    if (idx < currentStepIdx) return "ok";
    if (idx === currentStepIdx) {
      if (job.state === "running") return "running";
      if (job.state === "failed" || job.state === "rolled_back") return "bad";
      if (isFailureState(job.state)) return "warn";
      return "idle";
    }
    return "idle";
  }
</script>

<div class="space-y-3">
  {#if job.error?.message}
    <div role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-xs text-bad">
      <p class="font-medium break-words">{job.error.message}</p>
      {#if job.error.code}
        <p class="mt-0.5 text-muted">Code: {job.error.code}</p>
      {/if}
    </div>
  {/if}

  {#if job.wait}
    <div class="rounded-md border border-line bg-surface px-3 py-2 text-xs">
      <span class="font-medium">Waiting:</span>
      <span class="text-muted break-words">{waitLabel(job.wait)}</span>
      {#if job.wait.blocking_job_id}
        <a class="link ml-1.5" href={jobHref(job.wait.blocking_job_id, filter)}>Job #{job.wait.blocking_job_id}</a>
      {/if}
    </div>
  {/if}

  {#if job.progress}
    <div class="max-w-md">
      <JobProgressBar progress={job.progress} running={job.state === "running"} />
    </div>
  {/if}

  {#if job.steps.length > 0}
    <div>
      <p class="label mb-1.5">Steps</p>
      <ol class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
        {#each job.steps as step, idx (step)}
          <li class="inline-flex items-center gap-1.5 {idx === currentStepIdx && job.state === 'running' ? 'font-medium text-fg' : 'text-muted'}">
            <StatusMark tone={stepTone(idx)} />
            <span>{stepLabel(step)}</span>
          </li>
        {/each}
      </ol>
    </div>
  {/if}

  <dl class="grid grid-cols-1 gap-x-6 gap-y-2 text-xs sm:grid-cols-2 lg:grid-cols-3">
    <div>
      <dt class="label">Job ID</dt>
      <dd class="mt-0.5 text-fg tabular-nums">#{job.id}</dd>
    </div>
    <div>
      <dt class="label">Feature</dt>
      <dd class="mt-0.5 text-fg">{featureLabel(job.feature)}</dd>
    </div>
    {#if component}
      <div>
        <dt class="label">Component</dt>
        <dd class="mt-0.5 text-fg">{COMPONENT_LABEL[component]}</dd>
      </div>
    {/if}
    <div>
      <dt class="label">Job Outcome</dt>
      <dd class="mt-0.5 text-fg">
        {STATE_LABEL[job.state]}{#if job.outcome_code && !vStatus} ({outcomeLabel(job.outcome_code)}){/if}
      </dd>
    </div>
    <div>
      <dt class="label">Severity</dt>
      <dd class="mt-0.5">
        <Pill tone={severityTone(severity)}>{SEVERITY_LABEL[severity]}</Pill>
      </dd>
    </div>
    {#if isFailureState(job.state)}
      <div>
        <dt class="label">Read Status</dt>
        <dd class="mt-0.5 text-fg">{job.read_at ? "Read" : "Unread"}</dd>
      </div>
    {/if}
    {#if job.problem_key && (job.problem_closed_at || job.problem_open || !isActiveState(job.state))}
      <div>
        <dt class="label">Problem</dt>
        <dd class="mt-0.5 text-fg tabular-nums">
          {#if job.problem_closed_at}
            <Pill tone="idle">Closed</Pill>
            <time class="ml-1.5" datetime={job.problem_closed_at}>{stamp(job.problem_closed_at)}</time>
          {:else}
            <Pill tone={job.problem_open ? severityTone(severity) : "ok"}>{job.problem_open ? "Open" : "Resolved"}</Pill>
          {/if}
        </dd>
      </div>
    {/if}
    {#if vStatus}
      <div>
        <dt class="label">Version Status</dt>
        <dd class="mt-0.5 text-fg">{VERSION_STATUS_LABEL[vStatus]}</dd>
      </div>
    {/if}
    <div>
      <dt class="label">Initiator</dt>
      <dd class="mt-0.5 text-fg">{initiatorLabel(job.initiator)}</dd>
    </div>
    {#if job.step}
      <div>
        <dt class="label">Step</dt>
        <dd class="mt-0.5 text-fg">{stepLabel(job.step)}</dd>
      </div>
    {/if}
    <div>
      <dt class="label">Created</dt>
      <dd class="mt-0.5 text-fg tabular-nums"><time datetime={job.created_at}>{stamp(job.created_at)}</time></dd>
    </div>
    {#if job.started_at}
      <div>
        <dt class="label">Started</dt>
        <dd class="mt-0.5 text-fg tabular-nums"><time datetime={job.started_at}>{stamp(job.started_at)}</time></dd>
      </div>
    {/if}
    {#if job.finished_at}
      <div>
        <dt class="label">Finished</dt>
        <dd class="mt-0.5 text-fg tabular-nums"><time datetime={job.finished_at}>{stamp(job.finished_at)}</time></dd>
      </div>
    {/if}
    <div>
      <dt class="label">Duration</dt>
      <dd class="mt-0.5 text-fg tabular-nums">
        {job.started_at ? duration(job.started_at, job.finished_at, nowMs) : "Queued"}
      </dd>
    </div>
    <div>
      <dt class="label">Attempt</dt>
      <dd class="mt-0.5 text-fg tabular-nums">
        {job.attempt}
        {#if job.retry_of}
          <span class="text-muted"> (retry of <a class="link" href={jobHref(job.retry_of, filter)}>Job #{job.retry_of}</a>)</span>
        {/if}
      </dd>
    </div>
    {#if job.retried_by.length > 0}
      <div>
        <dt class="label">Retries</dt>
        <dd class="mt-0.5 flex flex-wrap gap-1.5 tabular-nums">
          {#each job.retried_by as rid (rid)}
            <a class="link" href={jobHref(rid, filter)}>Job #{rid}</a>
          {/each}
        </dd>
      </div>
    {/if}
  </dl>

  {#if job.items.length > 0}
    <div>
      <p class="label mb-1.5">Items ({job.items.length})</p>
      <div class="overflow-x-auto rounded-md border border-line bg-surface">
        <table class="w-full text-left text-xs">
          <thead class="border-b border-line bg-sunken">
            <tr>
              <th class="label px-3 py-2">Item</th>
              <th class="label px-3 py-2 max-sm:hidden">State</th>
              <th class="label px-3 py-2 max-md:hidden">Detail</th>
              <th class="label px-3 py-2 text-right max-sm:hidden">Duration</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-line">
            {#each job.items as item (item.key)}
              {@const iHref = itemFeatureHref(job, item)}
              {@const iLogHref = itemLogHref(job, item)}
              <tr>
                <td class="px-3 py-2 align-top">
                  <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                    {#if iHref}
                      <a class="link font-medium" href={iHref}>{item.label || item.key}</a>
                    {:else}
                      <span class="font-medium text-fg">{item.label || item.key}</span>
                    {/if}
                    {#if iLogHref}
                      <a class="link text-muted" href={iLogHref}>Logs</a>
                    {/if}
                  </div>
                  <div class="mt-1 space-y-0.5 sm:hidden">
                    <Pill tone={itemTone(item.state)}>{ITEM_STATE_LABEL[item.state]}</Pill>
                    {#if item.error?.message}
                      <p class="text-bad break-words">{item.error.message}</p>
                    {:else if item.wait}
                      <p class="text-muted break-words">Waiting: {waitLabel(item.wait)}</p>
                    {:else if item.step}
                      <p class="text-muted">Step: {stepLabel(item.step)}</p>
                    {/if}
                    <p class="text-muted tabular-nums">
                      {item.started_at ? duration(item.started_at, item.finished_at, nowMs) : "Queued"}
                    </p>
                  </div>
                </td>
                <td class="px-3 py-2 align-top max-sm:hidden">
                  <Pill tone={itemTone(item.state)}>{ITEM_STATE_LABEL[item.state]}</Pill>
                </td>
                <td class="px-3 py-2 align-top max-md:hidden">
                  {#if item.error?.message}
                    <span class="text-bad break-words">{item.error.message}</span>
                  {:else if item.wait}
                    <span class="text-muted break-words">Waiting: {waitLabel(item.wait)}</span>
                  {:else if item.step}
                    <span class="text-muted">{stepLabel(item.step)}</span>
                  {:else}
                    <span class="text-muted">No details</span>
                  {/if}
                </td>
                <td class="px-3 py-2 text-right align-top text-muted tabular-nums max-sm:hidden">
                  {item.started_at ? duration(item.started_at, item.finished_at, nowMs) : "Queued"}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}

  {#if actionError}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-xs text-bad">{actionError}</p>
  {/if}

  {#if job.can_cancel || job.can_retry || canCloseProblem(job) || fHref || lHref || hasNotificationLink || showFollowLink}
    <div class="flex flex-wrap items-center gap-2 pt-1">
      {#if job.can_cancel}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={cancelMut.isPending}
          onclick={() => cancelMut.mutate(job.id)}
        >
          {cancelMut.isPending ? "Canceling…" : "Cancel"}
        </button>
      {/if}
      {#if job.can_retry}
        <button
          type="button"
          class="btn btn-sm"
          disabled={retryMut.isPending}
          onclick={() => retryMut.mutate(job.id)}
        >
          {retryMut.isPending ? "Retrying…" : "Retry"}
        </button>
      {/if}
      {#if canCloseProblem(job)}
        <button type="button" class="btn btn-sm" onclick={askClose}>Close Problem</button>
      {/if}
      {#if showFollowLink && isActiveState(job.state)}
        <a class="btn btn-sm" href={jobHref(job.id, filter)}>Follow</a>
      {/if}
      {#if hasNotificationLink}
        <button type="button" class="btn btn-sm" onclick={() => (notificationsTray.open = true)}>
          View Notifications
        </button>
      {/if}
      {#if fHref}
        <a class="btn btn-sm" href={fHref}>{featureLinkLabel(job)}</a>
      {/if}
      {#if lHref}
        <a class="btn btn-sm" href={lHref}>View Logs</a>
      {/if}
    </div>
  {/if}
</div>

{#if confirmClose}
  <Modal open={true} onOpenChange={(o) => !o && !closeMut.isPending && (confirmClose = false)} title="Close Problem">
    <div class="space-y-3">
      <p class="break-words">{actionLabel(job.action)}: {targetLabel(job.target)}</p>
      <p>The problem stops counting as open. Job history stays, and nothing is retried.</p>
      <p>A new failure, or a check that still finds it, reopens it.</p>
      {#if closeMut.error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2">{describe(closeMut.error)}</p>{/if}
    </div>
    {#snippet actions()}
      <button type="button" class="btn btn-primary" disabled={closeMut.isPending} onclick={() => closeMut.mutate(job.id)}>
        {closeMut.isPending ? "Closing…" : "Close Problem"}
      </button>
    {/snippet}
  </Modal>
{/if}
