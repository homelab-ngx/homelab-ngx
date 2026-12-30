<script lang="ts">
  import { markStale, poll } from "#lib/api/queries.ts";
  import { untrack } from "svelte";
  import { ChevronDown, X } from "@lucide/svelte";
  import { createInfiniteQuery, createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { Dialog } from "bits-ui";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import AskButton from "#lib/components/ask/AskButton.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { notificationWords } from "#lib/components/NotificationWords.svelte";
  import { ago, stamp } from "#lib/format.ts";
  import { liveNotifications } from "#lib/live-notifications.svelte.ts";
  import {
    deliveryStatus,
    detail,
    entryHref,
    entryUrgency,
    failingOf,
    isCoreHref,
    isEntryExpandable,
    isEntryRead,
    LOG_PAGE,
    notificationKeys,
    openOf,
    openProblemSeverity,
    type DeliveryStatus,
    type Entry,
    type SeverityLevel,
    type Snapshot,
  } from "#lib/notifications.ts";

  const SEVERITY_LABEL: Record<SeverityLevel, string> = {
    info: "Information",
    warning: "Warning",
    error: "Error",
    critical: "Critical",
  };

  function formatDelivery(status: DeliveryStatus): string {
    if (status.kind === "none") return "";
    if (status.kind === "all_filtered") return "Filtered";
    return status.items.map((i) => `${i.channel} ${i.outcome}`).join(", ");
  }

  interface Props {
    /** The header's snapshot query data: the tray shows what the bell counts. */
    snapshot: Snapshot | undefined;
    onClose: () => void;
  }
  let { snapshot, onClose }: Props = $props();

  const client = useQueryClient();
  // Capture what was already read before opening so unread dots stay visible during this session.
  const seenUpTo = untrack(() => snapshot?.read_up_to ?? 0);
  let markedUpTo = 0;

  $effect(() => {
    const latest = snapshot?.latest_id ?? 0;
    const readUpTo = snapshot?.read_up_to ?? 0;
    if (latest > readUpTo && latest > markedUpTo) {
      markedUpTo = latest;
      void call<Schema<"MarkReadResponse">>(api.POST("/notifications/read", { body: { up_to: latest } }))
        .then((res) => {
          client.setQueryData<Snapshot>(notificationKeys.snapshot, (cur) =>
            cur ? { ...cur, read_up_to: Math.max(cur.read_up_to, res.read_up_to), unread: res.unread } : cur,
          );
          void markStale(client, "jobs");
        })
        .catch(() => {
          markedUpTo = 0;
        });
    }
  });

  const failing = $derived(failingOf(snapshot));
  const open = $derived(openOf(snapshot));
  let expandedOpen = $state<Record<string, boolean>>({});
  let expandedLog = $state<Record<number, boolean>>({});
  let clearError = $state("");

  /** The persisted log (90 days), newest first, paged by id. It is read only while the tray is open. */
  const log = createInfiniteQuery(() => ({
    queryKey: notificationKeys.log,
    queryFn: ({ pageParam }: { pageParam: number | undefined }) =>
      call<Entry[]>(api.GET("/notifications/log", { params: { query: { before: pageParam, limit: LOG_PAGE } } })),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (page: Entry[]) => (page.length === LOG_PAGE ? page.at(-1)?.id : undefined),
    refetchInterval: () => (liveNotifications.connected ? false : poll.normal),
  }));
  const entries = $derived(log.data?.pages.flat() ?? []);
  /** An open problem's newest log entry, which the assistant reads. */
  const entryOf = (key: string) => entries.find((e) => e.key === key);

  const clearLog = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/notifications/log")),
    onMutate: () => {
      clearError = "";
    },
    onSuccess: () => {
      expandedLog = {};
      void markStale(client, "notifications");
    },
    onError: (e: unknown) => {
      clearError = describe(e);
    },
  }));
</script>

<!-- A history row's time with its first body line, problem resolution when present, and delivery issues on labeled lines. -->
{#snippet subtitle(e: Entry, more: string, expanded: boolean, statusText: string, hasError: boolean, resolved: boolean, reminded: boolean)}
  <span class="block text-xs text-muted {expanded ? 'break-words' : 'truncate'}">
    <time datetime={e.at}>{stamp(e.at)}</time>{#if !expanded && more}&nbsp;·&nbsp;{more}{/if}
  </span>
  {#if resolved}
    <span class="block text-xs text-muted">Status: <span class="text-ok">Resolved</span></span>
  {:else if reminded}
    <span class="block text-xs text-muted">Status: Reminder</span>
  {/if}
  {#if statusText}
    <span class="block truncate text-xs text-muted">Delivery: <span class={hasError ? "text-bad" : "text-fg"}>{statusText}</span></span>
  {/if}
{/snippet}

<Dialog.Root open={true} onOpenChange={(o) => !o && onClose()}>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 z-40 bg-black/50" />
    <Dialog.Content
      class="fixed inset-y-0 right-0 z-50 flex w-full flex-col border-l border-line bg-surface shadow-xl sm:max-w-md motion-safe:animate-sheet-in"
    >
      <div class="flex items-center gap-2 border-b border-line px-4 py-3">
        <Dialog.Title class="min-w-0 flex-1 text-base font-semibold">Notifications</Dialog.Title>
        <a
          class="rounded-sm px-1.5 py-0.5 text-xs text-muted hover:text-fg hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          href="/settings/system#channels"
          onclick={onClose}
        >Edit Channels</a>
        <Dialog.Close class="rounded-md p-1 text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent" aria-label="Close">
          <X class="size-4" aria-hidden="true" />
        </Dialog.Close>
      </div>

      <div class="min-h-0 flex-1 overflow-y-auto">
        {#if failing.length > 0}
          <section aria-labelledby="tray-failing-h">
            <div class="flex items-center justify-between gap-2 bg-sunken px-4 py-1.5">
              <h2 id="tray-failing-h" class="label py-0.5">Failing Channels</h2>
              <a class="link text-xs" href="/settings/system#channels" onclick={onClose}>Go to Channels</a>
            </div>
            <ul class="divide-y divide-line border-y border-line">
              {#each failing as f (f.name)}
                <li class="px-4 py-2">
                  <div class="flex items-start gap-2">
                    <div class="min-w-0 flex-1">
                      <span class="block truncate">{f.name}</span>
                      <p class="text-xs break-words text-muted">
                        <time datetime={f.since} title={stamp(f.since)}>{ago(f.since)}</time>{#if f.error}&nbsp;·&nbsp;{f.error}{/if}
                      </p>
                    </div>
                    <span class="min-w-18 shrink-0"><Pill tone="bad">Failing</Pill></span>
                    <span class="w-7 shrink-0" aria-hidden="true"></span>
                  </div>
                </li>
              {/each}
            </ul>
          </section>
        {/if}

        <section aria-labelledby="tray-open-h">
          <h2 id="tray-open-h" class="label bg-sunken px-4 py-2">Open Problems</h2>
          {#if open.length === 0}
            <p class="border-t border-line px-4 py-2 text-muted">No open problems.</p>
          {:else}
            <ul class="divide-y divide-line border-t border-line">
              {#each open as p (p.key)}
                {@const href = entryHref(p)}
                {@const isCore = isCoreHref(href)}
                {@const entry = entryOf(p.key)}
                {@const words = notificationWords({ ...p, body: entry?.body ?? "" })}
                {@const more = detail(words)}
                {@const expanded = !!expandedOpen[p.key]}
                {@const problemSev = openProblemSeverity(p)}
                <li class="px-4 py-2">
                  <div class="flex items-start gap-2">
                    <div class="min-w-0 flex-1">
                      {#if href}
                        <a
                          class="block rounded-sm hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 {isCore ? 'text-core focus-visible:outline-core' : 'text-accent focus-visible:outline-accent'} {expanded ? 'font-medium break-words' : 'truncate'}"
                          {href}
                          title={words.title}
                          onclick={onClose}
                        >{words.title}</a>
                      {:else}
                        <span class="block {expanded ? 'font-medium break-words' : 'truncate'}" title={words.title}>{words.title}</span>
                      {/if}
                      <p class="text-xs text-muted {expanded ? 'break-words' : 'truncate'}">
                        <time datetime={p.opened_at} title={stamp(p.opened_at)}>{ago(p.opened_at)}</time>{#if !expanded && more}&nbsp;·&nbsp;{more}{/if}
                      </p>
                      {#if p.level}
                        <p class="text-xs text-muted">Severity: {SEVERITY_LABEL[problemSev.level]}</p>
                      {/if}
                    </div>
                    <span class="min-w-18 shrink-0"><Pill tone={problemSev.tone}>Open</Pill></span>
                    <button
                      type="button"
                      class="btn btn-sm shrink-0 px-1.5"
                      aria-expanded={expanded}
                      aria-label={expanded ? "Collapse notification" : "Expand notification"}
                      onclick={() => (expandedOpen[p.key] = !expanded)}
                    >
                      <ChevronDown class="size-3.5 transition-transform {expanded ? 'rotate-180' : ''}" aria-hidden="true" />
                    </button>
                    {#if entry}
                      <AskButton small title={words.title} subject={{ kind: "notification", ref: String(entry.id) }} />
                    {/if}
                  </div>
                  {#if expanded}
                    <div class="mt-2 rounded-md bg-sunken px-2.5 py-2 text-xs whitespace-pre-wrap break-words text-muted">
                      <p class="text-fg">{words.title}</p>
                      {#if words.body && words.body.trim() !== words.title.trim()}
                        <p class="mt-1">{words.body}</p>
                      {/if}
                    </div>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <section aria-labelledby="tray-log-h">
          <div class="flex items-center justify-between gap-2 border-t border-line bg-sunken px-4 py-1.5">
            <h2 id="tray-log-h" class="label py-0.5">History</h2>
            {#if entries.length > 0}
              <button type="button" class="btn btn-sm" disabled={clearLog.isPending} onclick={() => clearLog.mutate()}>Clear History</button>
            {/if}
          </div>
          {#if clearError}
            <p role="alert" class="border-t border-line bg-bad-soft px-4 py-2 text-xs text-bad">{clearError}</p>
          {/if}
          {#if log.error}
            <p class="border-t border-line px-4 py-2 text-bad">{describe(log.error)}</p>
          {:else if log.isPending}
            <p class="border-t border-line px-4 py-2 text-muted">Loading…</p>
          {:else if entries.length === 0}
            <p class="border-t border-line px-4 py-2 text-muted">No notifications in the last 90 days.</p>
          {:else}
            <ol class="divide-y divide-line border-t border-line">
              {#each entries as e (e.id)}
                {@const urgency = entryUrgency(e)}
                {@const status = deliveryStatus(e)}
                {@const statusText = formatDelivery(status)}
                {@const hasError = status.kind === "issues" && status.hasError}
                {@const words = notificationWords(e)}
                {@const more = detail(words)}
                {@const href = entryHref(e)}
                {@const isCore = isCoreHref(href)}
                {@const unread = !isEntryRead(e, seenUpTo)}
                {@const expanded = !!expandedLog[e.id]}
                {@const hasBody = Boolean(words.body.trim() && words.body.trim() !== words.title.trim())}
                {@const errors = e.deliveries.filter((d) => !d.ok && !d.filtered && d.error)}
                {@const expandable = isEntryExpandable({ ...e, ...words })}
                <li class="px-4 py-2">
                  <div class="flex items-start gap-2">
                    {#if href}
                      <a
                        class="group block min-w-0 flex-1 rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 {isCore ? 'focus-visible:outline-core' : 'focus-visible:outline-accent'}"
                        {href}
                        onclick={onClose}
                      >
                        <span class="flex items-start gap-1.5">
                          {#if unread}<span class="mt-1.5 size-1.5 shrink-0 rounded-full {isCore ? 'bg-core' : 'bg-accent'}" aria-label="Unread"></span>{/if}
                          <span class="min-w-0 flex-1 group-hover:underline {isCore ? 'text-core' : 'text-accent'} {expanded ? 'font-medium break-words' : 'truncate'}" title={words.title}>{words.title}</span>
                        </span>
                        {@render subtitle(e, more, expanded, statusText, hasError, urgency.resolved, urgency.reminded)}
                      </a>
                    {:else}
                      <div class="min-w-0 flex-1">
                        <span class="flex items-start gap-1.5">
                          {#if unread}<span class="mt-1.5 size-1.5 shrink-0 rounded-full bg-accent" aria-label="Unread"></span>{/if}
                          <span class="min-w-0 flex-1 {expanded ? 'font-medium break-words' : 'truncate'}" title={words.title}>{words.title}</span>
                        </span>
                        {@render subtitle(e, more, expanded, statusText, hasError, urgency.resolved, urgency.reminded)}
                      </div>
                    {/if}
                    <span class="min-w-24 shrink-0"><Pill tone={urgency.tone}>{SEVERITY_LABEL[urgency.level]}</Pill></span>
                    {#if expandable}
                      <button
                        type="button"
                        class="btn btn-sm shrink-0 px-1.5"
                        aria-expanded={expanded}
                        aria-label={expanded ? `Collapse ${words.title}` : `Expand ${words.title}`}
                        onclick={() => (expandedLog[e.id] = !expanded)}
                      >
                        <ChevronDown class="size-3.5 transition-transform {expanded ? 'rotate-180' : ''}" aria-hidden="true" />
                      </button>
                    {:else}
                      <span class="w-7 shrink-0" aria-hidden="true"></span>
                    {/if}
                    {#if urgency.tone === "bad" || urgency.tone === "warn"}
                      <AskButton small title={words.title} subject={{ kind: "notification", ref: String(e.id) }} />
                    {/if}
                  </div>
                  {#if expanded && expandable}
                    <div class="mt-2 rounded-md bg-sunken px-2.5 py-2 text-xs whitespace-pre-wrap break-words text-muted">
                      {#if hasBody}<p>{words.body}</p>{/if}
                      {#each errors as d (d.channel)}
                        <p class="mt-1 text-bad">{d.channel}: {d.error}</p>
                      {/each}
                    </div>
                  {/if}
                </li>
              {/each}
            </ol>
            {#if log.hasNextPage}
              <p class="px-4 py-3">
                <button type="button" class="btn btn-sm" disabled={log.isFetchingNextPage} onclick={() => log.fetchNextPage()}>
                  {log.isFetchingNextPage ? "Loading…" : "Show Older"}
                </button>
              </p>
            {/if}
          {/if}
        </section>
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
