<script lang="ts">
  import { keys, poll } from "#lib/api/queries.ts";
  import { createInfiniteQuery } from "@tanstack/svelte-query";
  import { replaceState } from "$app/navigation";
  import { page } from "$app/state";
  import { onDestroy, untrack } from "svelte";
  import { segments } from "#lib/ansi.ts";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { stamp } from "#lib/format.ts";
  import { formatLogLines, LOG_LEVELS, levelWord } from "#lib/logs.ts";
  import { copyText } from "#lib/shell.ts";
  import AskButton from "./ask/AskButton.svelte";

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
  const lines = $derived(logs.data?.pages.flatMap((p) => p.entries) ?? []);
  const queryId = $derived(`${unit}\0${search}\0${level}`);
  const latestCursor = $derived(logs.data?.pages[0]?.entries.at(-1)?.cursor);

  let scrolledQuery = "";
  let scrolledCursor: string | undefined;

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
      return;
    }
    if (scrolledQuery !== q || (following && scrolledCursor !== cursor)) {
      el.scrollTop = el.scrollHeight;
    }
    scrolledQuery = q;
    scrolledCursor = cursor;
  });

  const levelOf = (p: number) => ({
    word: levelWord(p),
    cls: p <= 3 ? "text-bad" : p === 4 ? "text-warn" : "text-muted",
  });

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
</script>

<div class="flex min-h-0 flex-col gap-3">
  <div class="flex flex-wrap items-center gap-2">
    {#if units.length > 1}
      <label class="min-w-0 flex-1 max-sm:order-1 sm:w-56 sm:flex-none">
        <span class="sr-only">Service</span>
        <select class="input" bind:value={unit}>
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
      </label>
    {/if}
    <label class="max-sm:order-3 max-sm:basis-full sm:min-w-40 sm:flex-1">
      <span class="sr-only">Search</span>
      <input class="input" type="search" placeholder="Search" bind:value={text} />
    </label>
    <label class="min-w-0 flex-1 max-sm:order-2 sm:w-48 sm:flex-none">
      <span class="sr-only">Level</span>
      <select class="input" bind:value={level}>
        {#each LOG_LEVELS as l (l.id)}<option value={l.id}>{l.label}</option>{/each}
      </select>
    </label>
    <div class="flex flex-wrap items-center gap-2 max-sm:order-4 max-sm:w-full">
      <label class="flex items-center gap-1.5">
        <input type="checkbox" class="accent-accent" bind:checked={follow} />
        Follow
      </label>
      <button type="button" class="btn" disabled={logs.isFetching} onclick={() => logs.refetch()}>
        {logs.isFetching ? "Reading…" : "Refresh Logs"}
      </button>
      {#if lines.length}
        <button type="button" class="btn" onclick={copyLogs}>{copied ? "Copied" : "Copy Logs"}</button>
        <button type="button" class="btn" onclick={downloadLogs}>Download Logs</button>
        <AskButton title="{label} logs" subject={{ kind: "logs", ref: unit, q: search || undefined, priority }} />
      {/if}
    </div>
  </div>

  <section
    bind:this={pane}
    aria-label="Log lines of {label}"
    class="h-[60vh] overflow-auto rounded-md border border-line bg-sunken p-3 font-mono text-xs leading-5"
  >
    {#if logs.error}
      <p role="alert" class="text-bad">{describe(logs.error)}</p>
    {:else if logs.isPending}
      <p class="text-muted">Reading lines…</p>
    {:else if lines.length === 0}
      <p class="text-muted">No lines{search ? ` matching "${search}"` : ""} from {label}.</p>
    {:else}
      <ol>
        {#each lines as l (l.cursor)}
          {@const lv = levelOf(l.priority)}
          <li class="flex items-baseline gap-3 py-px">
            <time datetime={l.time} class="shrink-0 whitespace-nowrap text-muted">{stamp(l.time)}</time>
            <span class="w-11 shrink-0 {lv.cls}">{lv.word}</span>
            <span class="min-w-0 flex-1 break-words whitespace-pre-wrap"
              >{#each segments(l.message) as seg, i (i)}{#if seg.cls}<span class={seg.cls}>{seg.text}</span>{:else}{seg.text}{/if}{/each}</span
            >
          </li>
        {/each}
      </ol>
      {#if logs.hasNextPage}
        <button type="button" class="btn btn-sm mt-3" disabled={logs.isFetchingNextPage} onclick={() => logs.fetchNextPage()}>
          {logs.isFetchingNextPage ? "Loading…" : "Load Older Lines"}
        </button>
      {/if}
    {/if}
  </section>
</div>
