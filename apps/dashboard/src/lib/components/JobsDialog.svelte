<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { X } from "@lucide/svelte";
  import { Dialog } from "bits-ui";
  import { describe } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Pill from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import JobProgressBar from "#lib/components/JobProgressBar.svelte";
  import {
    actionLabel,
    COMPONENT_LABEL,
    STATE_LABEL,
    stepLabel,
    targetLabel,
    VERSION_STATUS_LABEL,
    waitLabel,
  } from "#lib/components/JobLabels.svelte";
  import { ago, duration, stamp } from "#lib/format.ts";
  import {
    cancelJob,
    hostComponent,
    isActiveState,
    isCoreJob,
    isUnreadFailure,
    jobHref,
    jobTone,
    versionStatusCode,
    type JobListResponse,
  } from "#lib/jobs.ts";
  import { liveJobs } from "#lib/live-jobs.svelte.ts";

  interface Props {
    snapshot: JobListResponse | undefined;
    onClose: () => void;
  }
  let { snapshot, onClose }: Props = $props();

  const counts = $derived(snapshot?.counts ?? { running: 0, queued: 0, unread_failed: 0 });
  const activeJobs = $derived((snapshot?.jobs ?? []).filter((j) => isActiveState(j.state)));
  const unreadFailures = $derived((snapshot?.jobs ?? []).filter((j) => isUnreadFailure(j)));
  const hasRunning = $derived(activeJobs.some((j) => j.state === "running"));

  const client = useQueryClient();
  let actionError = $state("");
  let cancelingId = $state<number | null>(null);

  const cancelMut = createMutation(() => ({
    mutationFn: (id: number) => cancelJob(id),
    onMutate: (id: number) => {
      actionError = "";
      cancelingId = id;
    },
    onSuccess: () => {
      void markStale(client, "jobs");
    },
    onError: (e: unknown) => {
      actionError = describe(e);
    },
    onSettled: () => {
      cancelingId = null;
    },
  }));

  let nowMs = $state(Date.now());
  $effect(() => {
    if (!hasRunning) return;
    nowMs = Date.now();
    const id = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(id);
  });
</script>

<Dialog.Root open={true} onOpenChange={(o) => !o && onClose()}>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 z-40 bg-black/50" />
    <Dialog.Content
      class="fixed inset-y-0 right-0 z-50 flex w-full flex-col border-l border-line bg-surface shadow-xl sm:max-w-md motion-safe:animate-sheet-in"
    >
      <div class="flex items-center gap-2 border-b border-line px-4 py-3">
        <Dialog.Title class="min-w-0 flex-1 text-base font-semibold">Jobs</Dialog.Title>
        <a
          class="rounded-sm px-1.5 py-0.5 text-xs text-accent hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          href="/jobs"
          onclick={onClose}
        >View All</a>
        <Dialog.Close
          class="rounded-md p-1 text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
          aria-label="Close"
        >
          <X class="size-4" aria-hidden="true" />
        </Dialog.Close>
      </div>

      <dl class="grid grid-cols-3 divide-x divide-line border-b border-line bg-sunken text-center">
        <div class="px-3 py-2">
          <dt class="label">Running</dt>
          <dd class="mt-0.5 inline-flex items-center justify-center gap-1.5 font-semibold tabular-nums">
            <StatusMark tone={counts.running > 0 ? "running" : "idle"} />
            <span>{counts.running}</span>
          </dd>
        </div>
        <div class="px-3 py-2">
          <dt class="label">Queued</dt>
          <dd class="mt-0.5 inline-flex items-center justify-center gap-1.5 font-semibold tabular-nums">
            <StatusMark tone="idle" />
            <span>{counts.queued}</span>
          </dd>
        </div>
        <div class="px-3 py-2">
          <dt class="label">Unread Failed</dt>
          <dd class="mt-0.5 inline-flex items-center justify-center gap-1.5 font-semibold tabular-nums">
            <StatusMark tone={counts.unread_failed > 0 ? "bad" : "idle"} />
            <span class={counts.unread_failed > 0 ? "text-bad" : ""}>{counts.unread_failed}</span>
          </dd>
        </div>
      </dl>

      {#if !liveJobs.connected}
        <p class="border-b border-line bg-warn-soft px-4 py-1.5 text-xs text-warn" role="status">
          Reconnecting to live job updates.
        </p>
      {/if}
      {#if actionError}
        <p class="border-b border-line bg-bad-soft px-4 py-1.5 text-xs text-bad" role="alert">
          {actionError}
        </p>
      {/if}

      <div class="min-h-0 flex-1 overflow-y-auto">
        <section aria-labelledby="jobs-panel-active-h">
          <div class="flex items-center justify-between gap-2 bg-sunken px-4 py-1.5">
            <h2 id="jobs-panel-active-h" class="label py-0.5">Active</h2>
            {#if activeJobs.length > 0}
              <a class="link text-xs" href="/jobs?filter=active" onclick={onClose}>Open Active</a>
            {/if}
          </div>
          {#if activeJobs.length === 0}
            <p class="border-t border-line px-4 py-2.5 text-muted">No active jobs.</p>
          {:else}
            <ul class="divide-y divide-line border-t border-line">
              {#each activeJobs as job (job.id)}
                {@const component = hostComponent(job)}
                {@const isCore = isCoreJob(job)}
                <li class="px-4 py-2.5">
                  <div class="flex items-start gap-2">
                    <div class="min-w-0 flex-1">
                      <a
                        href={jobHref(job.id, "active")}
                        onclick={onClose}
                        class="block truncate rounded-sm font-medium hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 {isCore ? 'text-core focus-visible:outline-core' : 'text-accent focus-visible:outline-accent'}"
                        title="{actionLabel(job.action)}: {targetLabel(job.target)}"
                      >
                        {actionLabel(job.action)}: {targetLabel(job.target)}
                      </a>
                      {#if component}
                        <p class="text-xs text-muted">Component: {COMPONENT_LABEL[component]}</p>
                      {/if}
                      {#if job.state === "queued" && job.wait}
                        <p class="mt-0.5 text-xs text-muted break-words">
                          Waiting: {waitLabel(job.wait)}
                        </p>
                      {:else if job.step}
                        <p class="mt-0.5 text-xs text-muted">
                          Step: {stepLabel(job.step)}
                        </p>
                      {/if}
                      <p class="mt-0.5 text-xs text-muted tabular-nums">
                        {#if job.started_at}
                          Elapsed: {duration(job.started_at, job.finished_at, nowMs)}
                        {:else}
                          Queued <time datetime={job.created_at} title={stamp(job.created_at)}>{ago(job.created_at, nowMs)}</time>
                        {/if}
                      </p>
                    </div>
                    <div class="flex shrink-0 flex-col items-end gap-1">
                      <Pill tone={jobTone(job.state)}>{STATE_LABEL[job.state]}</Pill>
                      {#if job.can_cancel}
                        <button
                          type="button"
                          class="btn btn-sm btn-danger"
                          disabled={cancelingId === job.id}
                          onclick={() => cancelMut.mutate(job.id)}
                        >
                          {cancelingId === job.id ? "Canceling…" : "Cancel"}
                        </button>
                      {/if}
                    </div>
                  </div>
                  {#if job.progress}
                    <div class="mt-2">
                      <JobProgressBar progress={job.progress} running={job.state === "running"} compact />
                    </div>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <section aria-labelledby="jobs-panel-failed-h">
          <div class="flex items-center justify-between gap-2 border-t border-line bg-sunken px-4 py-1.5">
            <h2 id="jobs-panel-failed-h" class="label py-0.5">Unread Failures</h2>
            {#if unreadFailures.length > 0}
              <a class="link text-xs" href="/jobs?filter=failed" onclick={onClose}>Open Failed</a>
            {/if}
          </div>
          {#if unreadFailures.length === 0}
            <p class="border-t border-line px-4 py-2.5 text-muted">No unread job failures.</p>
          {:else}
            <ul class="divide-y divide-line border-t border-line">
              {#each unreadFailures as job (job.id)}
                {@const component = hostComponent(job)}
                {@const vStatus = versionStatusCode(job)}
                {@const isCore = isCoreJob(job)}
                <li class="px-4 py-2.5">
                  <div class="flex items-start gap-2">
                    <div class="min-w-0 flex-1">
                      <a
                        href={jobHref(job.id, "failed")}
                        onclick={onClose}
                        class="flex items-start gap-1.5 rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 {isCore ? 'focus-visible:outline-core' : 'focus-visible:outline-accent'}"
                      >
                        <span class="mt-1.5 size-1.5 shrink-0 rounded-full bg-bad" aria-label="Unread"></span>
                        <span class="min-w-0 flex-1 truncate font-medium hover:underline {isCore ? 'text-core' : 'text-accent'}" title="{actionLabel(job.action)}: {targetLabel(job.target)}">
                          {actionLabel(job.action)}: {targetLabel(job.target)}
                        </span>
                      </a>
                      {#if component}
                        <p class="text-xs text-muted">Component: {COMPONENT_LABEL[component]}</p>
                      {/if}
                      {#if vStatus}
                        <p class="text-xs text-muted">Version status: {VERSION_STATUS_LABEL[vStatus]}</p>
                      {/if}
                      {#if job.error?.message}
                        <p class="mt-0.5 text-xs text-bad break-words">{job.error.message}</p>
                      {/if}
                      <p class="mt-0.5 text-xs text-muted">
                        <time datetime={job.finished_at ?? job.updated_at} title={stamp(job.finished_at ?? job.updated_at)}>
                          {ago(job.finished_at ?? job.updated_at, nowMs)}
                        </time>
                      </p>
                    </div>
                    <span class="shrink-0">
                      <Pill tone={jobTone(job.state)}>{STATE_LABEL[job.state]}</Pill>
                    </span>
                  </div>
                </li>
              {/each}
            </ul>
          {/if}
        </section>
      </div>

      <div class="border-t border-line bg-surface px-4 py-2.5">
        <a href="/jobs" onclick={onClose} class="btn w-full justify-center">Open Jobs Page</a>
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
