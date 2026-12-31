<script lang="ts">
  import { ChevronDown, ChevronRight, Search } from "@lucide/svelte";
  import { keys, poll } from "#lib/api/queries.ts";
  import { createInfiniteQuery } from "@tanstack/svelte-query";
  import { replaceState } from "$app/navigation";
  import { page } from "$app/state";
  import { onDestroy, tick, untrack } from "svelte";
  import { SvelteSet } from "svelte/reactivity";
  import { segments, type Segment } from "#lib/ansi.ts";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { clockTime, dayDate, fullStamp } from "#lib/format.ts";
  import { byDay, formatLogLines, LOG_LEVELS, levelWord } from "#lib/logs.ts";
  import { copyText } from "#lib/shell.ts";
  import AskButton from "./ask/AskButton.svelte";
  import RowMenu, { type MenuItem } from "./RowMenu.svelte";

  type LogPage = Schema<"LogPage">;

  export interface LogUnit {
    id: string;
    label: string;
    /** A heading the picker groups units under. */
    group?: string;
  }

  interface Props {
    /** The units the picker offers; one unit hides the picker. */
    units: LogUnit[];
    /** The unit shown first. */
    initial: string;
    /** Inside a dialog: skip syncing filters to the page URL. */
    boxed?: boolean;
  }
  let { units, initial, boxed = false }: Props = $props();

  const PAGE_SIZE = 100;
  const FOLLOW_MS = poll.live;
  const EXPAND_LIMIT = 140;

  const validLevel = (v: string | null) => (LOG_LEVELS.some((l) => l.id === v) ? v! : "");

  // The picker owns the choice from here; `initial` only seeds it.
  let unit = $state(untrack(() => initial));
  let level = $state(untrack(() => (boxed ? "" : validLevel(page.url.searchParams.get("level")))));
  const initialQuery = untrack(() => (boxed ? "" : (page.url.searchParams.get("q") ?? "").trim()));
  let text = $state(initialQuery);
  let search = $state(initialQuery);
  let follow = $state(false);
  let copied = $state(false);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let pane = $state<HTMLElement>();
  const expanded = new SvelteSet<string>();

  function toggleExpand(cursor: string) {
    if (expanded.has(cursor)) expanded.delete(cursor);
    else expanded.add(cursor);
  }

  onDestroy(() => clearTimeout(copyTimer));

  // Debounce the search box into the query.
  $effect(() => {
    const t = text.trim();
    const timer = setTimeout(() => (search = t), 300);
    return () => clearTimeout(timer);
  });

  $effect(() => {
    if (boxed) return;
    const u = new URL(untrack(() => page.url.href));
    if (unit) u.searchParams.set("unit", unit);
    else u.searchParams.delete("unit");
    if (level) u.searchParams.set("level", level);
    else u.searchParams.delete("level");
    if (search) u.searchParams.set("q", search);
    else u.searchParams.delete("q");
    if (u.search !== untrack(() => page.url.search)) replaceState(u, {});
  });

  const groups = $derived.by(() => {
    const out: { title: string; members: LogUnit[] }[] = [];
    for (const u of units) {
      const title = u.group ?? "";
      const g = out.find((x) => x.title === title) ?? out[out.push({ title, members: [] }) - 1]!;
      g.members.push(u);
    }
    return out;
  });
  const label = $derived(units.find((u) => u.id === unit)?.label ?? unit);

  const priority = $derived(LOG_LEVELS.find((l) => l.id === level)?.priority);
  const logs = createInfiniteQuery(() => ({
    queryKey: keys.logs(unit, search, level),
    queryFn: ({ pageParam }: { pageParam: string }) =>
      call<LogPage>(
        api.GET("/logs", {
          params: { query: { unit, lines: PAGE_SIZE, before: pageParam || undefined, priority, q: search || undefined } },
        }),
      ),
    initialPageParam: "",
    getNextPageParam: (last: LogPage) => (last.more ? last.entries.at(-1)?.cursor : undefined),
    refetchInterval: follow ? FOLLOW_MS : false,
  }));
  // The daemon answers newest first; the pane reads down the page like a
  // terminal, oldest at the top and the newest line at the bottom.
  const lines = $derived((logs.data?.pages.flatMap((p) => p.entries) ?? []).reverse());
  const days = $derived(byDay(lines));
  const queryId = $derived(`${unit}\0${search}\0${level}`);
  const latestCursor = $derived(logs.data?.pages[0]?.entries[0]?.cursor);

  let scrolledQuery = "";
  let scrolledCursor: string | undefined;
  let wasFollowing = false;

  $effect(() => {
    const el = pane;
    const q = queryId;
    const cursor = latestCursor;
    const following = follow;
    if (!el || !cursor) {
      if (!cursor) {
        scrolledQuery = "";
        scrolledCursor = undefined;
      }
      wasFollowing = following;
      return;
    }
    if (scrolledQuery !== q || (following && (!wasFollowing || scrolledCursor !== cursor))) {
      el.scrollTop = el.scrollHeight;
    }
    scrolledQuery = q;
    scrolledCursor = cursor;
    wasFollowing = following;
  });

  // Older lines go in above: keep the line the reader was on where it was.
  async function loadOlder() {
    const el = pane;
    const below = el ? el.scrollHeight - el.scrollTop : 0;
    await logs.fetchNextPage();
    await tick();
    if (el) el.scrollTop = el.scrollHeight - below;
  }

  const levelOf = (p: number) => {
    const word = levelWord(p);
    return {
      word,
      textCls: p <= 3 ? "font-semibold text-bad" : p === 4 ? "font-semibold text-warn" : "text-muted",
      rowCls: p <= 3 ? "bg-bad-soft/50" : p === 4 ? "bg-warn-soft/40" : "",
    };
  };

  function plainText(segs: readonly Segment[]): string {
    return segs.map((s) => s.text).join("");
  }

  function isExpandable(plain: string): boolean {
    return plain.includes("\n") || plain.length > EXPAND_LIMIT;
  }

  function extraLineCount(plain: string): number {
    const trimmed = plain.replace(/\r?\n$/, "");
    return trimmed.includes("\n") ? trimmed.split(/\r?\n/).length - 1 : 0;
  }

  function previewSegments(segs: readonly Segment[]): Segment[] {
    const out: Segment[] = [];
    for (const seg of segs) {
      const nl = seg.text.search(/\r?\n/);
      if (nl === -1) {
        out.push(seg);
      } else {
        if (nl > 0) out.push({ text: seg.text.slice(0, nl), cls: seg.cls });
        break;
      }
    }
    return out;
  }

  async function copyLogs() {
    if (!lines.length) return;
    await copyText(formatLogLines(lines));
    copied = true;
    clearTimeout(copyTimer);
    copyTimer = setTimeout(() => (copied = false), 2_000);
  }

  function downloadLogs() {
    if (!lines.length) return;
    const blob = new Blob([formatLogLines(lines)], { type: "text/plain;charset=utf-8" });
    const href = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = href;
    a.download = `${unit.replace(/\.service$/, "") || "logs"}.log`;
    document.body.append(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(href);
  }

  const menuItems = $derived<MenuItem[]>([
    {
      label: logs.isFetching ? "Refreshing…" : "Refresh Logs",
      disabled: logs.isFetching,
      onSelect: () => void logs.refetch(),
    },
    {
      label: copied ? "Copied" : "Copy Logs",
      disabled: lines.length === 0,
      title: lines.length === 0 ? "No log lines to copy." : undefined,
      onSelect: () => void copyLogs(),
    },
    {
      label: "Download Logs",
      disabled: lines.length === 0,
      title: lines.length === 0 ? "No log lines to download." : undefined,
      onSelect: downloadLogs,
    },
  ]);
</script>

<div class="flex min-h-0 flex-col gap-3">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex min-w-0 flex-1 flex-wrap items-center gap-2">
      {#if units.length > 1}
        <div
          class="inline-flex h-8 max-w-full items-center gap-1.5 rounded-full border border-line bg-surface px-3 text-xs font-medium text-fg transition-colors hover:bg-sunken focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-accent"
        >
          <span class="shrink-0 text-muted select-none" aria-hidden="true">Service:</span>
          <select
            aria-label="Service"
            bind:value={unit}
            onchange={() => expanded.clear()}
            class="max-w-48 min-w-0 cursor-pointer bg-transparent py-1 pr-1 text-xs font-medium text-fg outline-none"
          >
            {#if !units.some((u) => u.id === unit)}
              <option value={unit}>{unit}</option>
            {/if}
            {#each groups as g (g.title)}
              {#if g.title}
                <optgroup label={g.title}>
                  {#each g.members as u (u.id)}<option value={u.id}>{u.label}</option>{/each}
                </optgroup>
              {:else}
                {#each g.members as u (u.id)}<option value={u.id}>{u.label}</option>{/each}
              {/if}
            {/each}
          </select>
        </div>
      {/if}
      <select
        aria-label="Level"
        bind:value={level}
        class="h-8 cursor-pointer rounded-full border border-line bg-surface px-3 py-1 text-xs font-medium text-fg transition-colors hover:bg-sunken focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      >
        {#each LOG_LEVELS as l (l.id)}<option value={l.id}>{l.label}</option>{/each}
      </select>
      <div class="relative flex min-w-44 flex-1 items-center sm:max-w-xs">
        <Search class="pointer-events-none absolute left-3 size-3.5 text-muted" aria-hidden="true" />
        <input
          type="search"
          aria-label="Search logs"
          placeholder="Search logs"
          bind:value={text}
          class="h-8 w-full rounded-full border border-line bg-sunken py-1 pr-3 pl-8 text-xs text-fg placeholder:text-muted/70 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        />
      </div>
    </div>

    <div class="flex shrink-0 flex-wrap items-center gap-2">
      <button
        type="button"
        aria-pressed={follow}
        onclick={() => (follow = !follow)}
        class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {follow
          ? 'border-ok/40 bg-ok-soft text-ok'
          : 'border-line bg-surface text-muted hover:bg-sunken hover:text-fg'}"
      >
        <span
          aria-hidden="true"
          class="size-1.5 rounded-full {follow ? 'bg-ok motion-safe:animate-pulse' : 'bg-muted/60'}"
        ></span>
        <span>{follow ? "Following" : "Paused"}</span>
      </button>
      {#if lines.length > 0}
        <AskButton title="{label} logs" subject={{ kind: "logs", ref: unit, q: search || undefined, priority }} />
      {/if}
      <RowMenu name="Log actions" vertical items={menuItems} />
    </div>
  </div>

  <div class="flex flex-col overflow-hidden rounded-lg border border-line bg-surface">
    <section
      bind:this={pane}
      aria-label="Log lines of {label}"
      class="overflow-auto {boxed ? 'h-[55vh]' : 'h-[calc(100dvh-16rem)] min-h-[28rem]'}"
    >
      {#if logs.error}
        <p role="alert" class="m-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(logs.error)}</p>
      {:else if logs.isPending}
        <p class="p-4 text-xs text-muted">Reading lines…</p>
      {:else if lines.length === 0}
        <p class="p-4 text-xs text-muted">No lines{search ? ` matching "${search}"` : ""} from {label}.</p>
      {:else}
        <table class="w-full table-auto border-collapse text-left tabular-nums sm:table-fixed">
          <thead class="sticky top-0 z-10 border-b border-line bg-sunken">
            <tr>
              <th scope="col" class="w-7 border-b border-line bg-sunken px-1 py-2">
                <span class="sr-only">Expand</span>
              </th>
              <th scope="col" class="label w-32 border-b border-line bg-sunken px-2.5 py-2 whitespace-nowrap max-sm:hidden sm:w-36">
                Timestamp
              </th>
              <th scope="col" class="label w-18 border-b border-line bg-sunken px-2.5 py-2 whitespace-nowrap max-sm:hidden">
                Level
              </th>
              <th scope="col" class="label border-b border-line bg-sunken px-2.5 py-2">
                Message
              </th>
            </tr>
          </thead>
          <tbody>
            {#each days as d (d.day)}
              <tr>
                <td colspan="4" class="border-b border-line bg-sunken/70 px-3 py-1 text-xs font-medium text-muted">
                  {dayDate(d.lines[0]!.time)}
                </td>
              </tr>
              {#each d.lines as l (l.cursor)}
                {@const lv = levelOf(l.priority)}
                {@const segs = segments(l.message)}
                {@const plain = plainText(segs)}
                {@const expandable = isExpandable(plain)}
                {@const isExpanded = expandable && expanded.has(l.cursor)}
                {@const extra = extraLineCount(plain)}
                <tr class="border-b border-line align-top last:border-0 {lv.rowCls}">
                  <td class="w-7 px-1 py-1.5 text-center">
                    {#if expandable}
                      <button
                        type="button"
                        aria-expanded={isExpanded}
                        aria-label={isExpanded ? "Collapse log line" : "Expand log line"}
                        onclick={() => toggleExpand(l.cursor)}
                        class="inline-flex size-5 items-center justify-center rounded text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                      >
                        {#if isExpanded}
                          <ChevronDown class="size-3.5" aria-hidden="true" />
                        {:else}
                          <ChevronRight class="size-3.5" aria-hidden="true" />
                        {/if}
                      </button>
                    {/if}
                  </td>
                  <td class="w-32 px-2.5 py-1.5 font-mono text-xs leading-5 whitespace-nowrap text-muted max-sm:hidden sm:w-36">
                    <time datetime={l.time} title={fullStamp(l.time)}>{clockTime(l.time, true)}</time>
                  </td>
                  <td class="w-18 px-2.5 py-1.5 font-mono text-xs leading-5 whitespace-nowrap max-sm:hidden {lv.textCls}">
                    {lv.word}
                  </td>
                  <td class="px-2.5 py-1.5 font-mono text-xs leading-5 text-fg">
                    <div class="mb-0.5 flex items-baseline gap-2 sm:hidden" aria-hidden="true">
                      <span class="text-muted">{clockTime(l.time, true)}</span>
                      <span class={lv.textCls}>{lv.word}</span>
                    </div>
                    {#if expandable}
                      <div class="flex min-w-0 items-baseline gap-1.5">
                        <span class="min-w-0 truncate">
                          {#each previewSegments(segs) as seg, i (i)}{#if seg.cls}<span class={seg.cls}>{seg.text}</span>{:else}{seg.text}{/if}{/each}
                        </span>
                        {#if extra > 0}
                          <span class="shrink-0 font-sans text-xs text-muted">+{extra} {extra === 1 ? "line" : "lines"}</span>
                        {/if}
                      </div>
                    {:else}
                      <div class="break-words whitespace-pre-wrap">
                        {#each segs as seg, i (i)}{#if seg.cls}<span class={seg.cls}>{seg.text}</span>{:else}{seg.text}{/if}{/each}
                      </div>
                    {/if}
                  </td>
                </tr>
                {#if isExpanded}
                  <tr class="border-b border-line bg-sunken last:border-0">
                    <td colspan="4" class="px-3 py-2.5 pl-10">
                      <dl class="mb-2 flex flex-wrap gap-x-5 gap-y-1 text-xs">
                        <div class="flex items-center gap-1.5">
                          <dt class="text-muted">Timestamp</dt>
                          <dd class="text-fg">{fullStamp(l.time)}</dd>
                        </div>
                        {#if label !== unit}
                          <div class="flex items-center gap-1.5">
                            <dt class="text-muted">Service</dt>
                            <dd class="text-fg">{label}</dd>
                          </div>
                        {/if}
                        <div class="flex items-center gap-1.5">
                          <dt class="text-muted">Unit</dt>
                          <dd class="text-fg">{unit}</dd>
                        </div>
                        <div class="flex items-center gap-1.5">
                          <dt class="text-muted">Level</dt>
                          <dd class={lv.textCls}>{lv.word}</dd>
                        </div>
                      </dl>
                      <pre class="max-h-80 overflow-auto rounded border border-line bg-surface p-2.5 font-mono text-xs leading-5 break-words whitespace-pre-wrap text-fg">{#each segs as seg, i (i)}{#if seg.cls}<span class={seg.cls}>{seg.text}</span>{:else}{seg.text}{/if}{/each}</pre>
                    </td>
                  </tr>
                {/if}
              {/each}
            {/each}
          </tbody>
        </table>
      {/if}
    </section>

    <div class="flex flex-wrap items-center justify-between gap-2 border-t border-line bg-sunken px-3 py-2 text-xs text-muted">
      <div class="flex flex-wrap items-center gap-3">
        <span class="tabular-nums">Showing {lines.length} {lines.length === 1 ? "line" : "lines"} · {label}</span>
        {#if copied}
          <span role="status" class="font-medium text-ok">Copied to clipboard</span>
        {/if}
      </div>
      {#if logs.hasNextPage}
        <button type="button" class="btn btn-sm" disabled={logs.isFetchingNextPage} onclick={loadOlder}>
          {logs.isFetchingNextPage ? "Loading…" : "Load Older Lines"}
        </button>
      {/if}
    </div>
  </div>
</div>
