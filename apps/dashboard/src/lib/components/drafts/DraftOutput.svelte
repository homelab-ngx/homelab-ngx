<script lang="ts">
  import type { DraftBuild, DraftCheck } from "#lib/api/client.ts";
  import { segments } from "#lib/ansi.ts";
  import { duration, shortRev } from "#lib/format.ts";
  import Pill, { type Tone } from "#lib/components/Pill.svelte";
  import { followEnd } from "#lib/follow.ts";

  interface Props {
    check?: DraftCheck;
    /** The files changed after the check. */
    checkStale: boolean;
    build?: DraftBuild;
    /** The build is of another version than the one shown. */
    buildStale: boolean;
    /** Summary sits inline in the right rail; full renders inside the log modal. */
    mode?: "summary" | "full";
    /** Show the file a problem is in. */
    onShow: (path: string) => void;
    /** Empty the output until the next Check or Build. */
    onClear?: () => void;
  }
  let { check, checkStale, build, buildStale, mode = "full", onShow, onClear }: Props = $props();

  const buildTone: Record<DraftBuild["result"], Tone> = { running: "running", built: "ok", failed: "bad", interrupted: "warn" };
  const buildLabel: Record<DraftBuild["result"], string> = {
    running: "Building",
    built: "Built",
    failed: "Failed",
    interrupted: "Interrupted",
  };
</script>

{#if mode === "summary"}
  <div class="flex flex-col gap-2.5 text-xs">
    {#if check}
      <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span class="text-muted">Check</span>
        <Pill tone={check.ok ? "ok" : "bad"}>{check.ok ? "Valid" : `${check.problems.length} problem${check.problems.length === 1 ? "" : "s"}`}</Pill>
        {#if checkStale}<span class="text-muted">outdated</span>{:else if !check.saved}<span class="text-muted">unsaved</span>{/if}
      </div>
      {#if !check.ok}
        <ul class="flex max-h-40 flex-col gap-1.5 overflow-y-auto rounded-md border border-line bg-sunken p-2">
          {#each check.problems as p, i (i)}
            <li class="flex flex-col gap-0.5">
              <button type="button" class="link self-start text-xs font-medium" onclick={() => onShow(p.file)}>{p.file}</button>
              {#if p.message.includes("\n")}
                <pre class="overflow-x-auto font-mono text-xs leading-relaxed whitespace-pre text-bad">{p.message}</pre>
              {:else}
                <span class="break-words text-bad">{p.message}</span>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {/if}

    {#if build}
      <div class="flex flex-wrap items-center gap-x-2 gap-y-1 tabular-nums">
        <span class="text-muted">Build</span>
        <Pill tone={buildTone[build.result]}>{buildLabel[build.result]}</Pill>
        {#if buildStale && build.result !== "running"}<span class="text-muted">outdated</span>{/if}
        <span class="text-muted">rev {shortRev(build.rev)}</span>
        <span class="text-muted">{duration(build.started_at, build.finished_at)}</span>
      </div>
      {#if build.result === "interrupted"}
        <p class="text-muted">The server restarted during the build.</p>
      {/if}
      {#if build.error}
        <pre class="max-h-28 overflow-auto rounded-md border border-line bg-sunken p-2 font-mono text-xs leading-relaxed whitespace-pre-wrap text-bad">{build.error}</pre>
      {/if}
    {/if}
  </div>
{:else}
  <div class="flex flex-col gap-3">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-md border border-line bg-sunken px-3 py-2 text-xs">
      {#if check}
        <span class="flex items-center gap-1.5 text-muted">
          Check <Pill tone={check.ok ? "ok" : "bad"}>{check.ok ? "Valid" : `${check.problems.length} problem${check.problems.length === 1 ? "" : "s"}`}</Pill>
          {#if checkStale}<span>outdated</span>{:else if !check.saved}<span>unsaved</span>{/if}
        </span>
      {/if}
      {#if build}
        <span class="flex items-center gap-1.5 text-muted">
          Build <Pill tone={buildTone[build.result]}>{buildLabel[build.result]}</Pill>
          {#if buildStale && build.result !== "running"}<span>outdated</span>{/if}
        </span>
        <span class="text-muted tabular-nums">Revision {shortRev(build.rev)}</span>
        <span class="text-muted tabular-nums">Duration {duration(build.started_at, build.finished_at)}</span>
      {/if}
      {#if (check || build) && onClear}
        <button type="button" class="link ml-auto text-muted" onclick={onClear}>Clear Output</button>
      {/if}
    </div>

    <div {@attach followEnd(build?.log)} aria-live="polite" class="max-h-[60vh] min-h-48 overflow-auto rounded-md border border-line bg-sunken p-3">
      {#if !check && !build}
        <p class="text-muted">No check or build output.</p>
      {/if}
      {#if check && !check.ok}
        <ul class="mb-3 flex flex-col gap-1.5">
          {#each check.problems as p, i (i)}
            <li class="flex flex-wrap items-baseline gap-x-2">
              <button type="button" class="link shrink-0 text-xs" onclick={() => onShow(p.file)}>{p.file}</button>
              {#if p.message.includes("\n")}
                <pre class="min-w-0 overflow-x-auto font-mono text-xs leading-relaxed whitespace-pre text-bad">{p.message}</pre>
              {:else}
                <span class="min-w-0 break-words text-bad">{p.message}</span>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
      {#if build}
        {#if build.result === "interrupted"}
          <p class="mb-2 text-muted">The server restarted during the build.</p>
        {/if}
        {#if build.error}
          <pre class="mb-2 font-mono text-xs leading-relaxed whitespace-pre-wrap text-bad">{build.error}</pre>
        {/if}
        {#if build.log}
          <pre class="font-mono text-xs leading-relaxed whitespace-pre-wrap text-muted">{#each build.log.split("\n") as line, i (i)}{#each segments(line) as s, j (j)}<span class={s.cls}>{s.text}</span>{/each}{"\n"}{/each}</pre>
        {/if}
      {/if}
    </div>
  </div>
{/if}
