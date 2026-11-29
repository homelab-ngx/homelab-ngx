<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import type { Stack, StackUpdate } from "#lib/api/client.ts";
  import { busyPoll, fetchUpdate, keys } from "#lib/api/queries.ts";
  import { failedPackage, logOf, logPackages, logTotals, phaseLabel } from "#lib/buildlog.ts";
  import { bytes, duration, shortRev } from "#lib/format.ts";
  import { stackTitle, stepOf, updateSteps } from "#lib/stacks.ts";
  import AskButton from "./ask/AskButton.svelte";
  import Disclosure from "./Disclosure.svelte";
  import Pill from "./Pill.svelte";
  import ProgressBar from "./ProgressBar.svelte";
  import Steps from "./Steps.svelte";
  import { followEnd } from "#lib/follow.ts";

  interface Props {
    stack: Stack;
    /** The stack's latest attempt, for its package changes. */
    attempt?: StackUpdate;
  }
  let { stack, attempt }: Props = $props();

  const op = $derived(stack.operation!);
  const running = $derived(!op.finished_at);
  const stepped = $derived(op.kind === "start" || op.kind === "update" || op.kind === "rollback");
  /** An update of a stopped stack ends with the build: nothing is switched to or checked. */
  const builtOnly = $derived(!running && !op.error && /the stack is not running/.test(op.phase));
  const steps = $derived(builtOnly ? updateSteps.slice(0, 2) : updateSteps);
  const current = $derived(running ? stepOf(op.phase) : op.error ? stepOf(op.phase) : steps.length);
  const title = $derived(
    {
      start: stack.generation <= 1 && attempt?.kind === "install" ? "Installing" : "Starting",
      stop: "Stopping",
      restart: "Restarting",
      update: "Updating",
      rollback: "Rolling back",
    }[op.kind] +
      ` ${stackTitle(stack)}` +
      (op.kind === "update" && stack.approved ? ` to ${shortRev(stack.approved.rev)}` : ""),
  );
  const changes = $derived(attempt && attempt.stack === stack.name ? attempt.changes : []);
  /** The failed attempt this operation ran, to ask about. */
  const failedAttempt = $derived(
    !running && op.error && attempt?.stack === stack.name && attempt.result !== "healthy" && attempt.result !== "running" ? attempt : undefined,
  );

  /** The attempt whose output this card shows: the one running, or the one that failed. */
  /** The attempt this operation made, once it has ended: the newest one, started with it. */
  const ended = $derived(
    !running && attempt?.stack === stack.name && attempt.result !== "running" && Date.parse(attempt.started_at) >= Date.parse(op.started_at) - 1000
      ? attempt
      : undefined,
  );
  const logged = $derived(running ? (attempt?.stack === stack.name && attempt.result === "running" ? attempt : undefined) : ended);
  const output = createQuery(() => ({
    queryKey: keys.update(logged?.id ?? 0),
    queryFn: () => fetchUpdate(logged!.id),
    enabled: !!logged,
    refetchInterval: running ? busyPoll : false,
  }));
  const log = $derived(logged && output.data?.id === logged.id ? (output.data.log ?? "").trimEnd() : "");
  /** How far nix is, while it builds. */
  const build = $derived(running ? op.build : undefined);
  const planned = $derived(!!build && build.to_build + build.to_fetch > 0);

  /** The package whose output shows: the operator's pick, else the one that failed, else all. */
  const packages = $derived(logPackages(log));
  /** What the build did in all, for the card of an operation that has ended. */
  const totals = $derived(logTotals(log));
  let picked = $state<string | null>(null);
  const pkg = $derived(picked !== null && (picked === "" || packages.includes(picked)) ? picked : running ? "" : failedPackage(log));
  const shown = $derived(logOf(log, pkg));

  // The elapsed time moves while the operation runs.
  let now = $state(Date.now());
  $effect(() => {
    if (!running) return;
    const tick = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(tick);
  });
</script>

<section class="card" aria-live="polite" aria-label="{title} progress">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h3 class="font-semibold">{running ? title : `${title}: ${op.error ? "failed" : "done"}`}</h3>
    {#if running}
      <span class="text-xs text-muted tabular-nums" aria-live="off">{op.phase} · {duration(op.started_at, op.finished_at, now)}</span>
    {:else if op.error}
      <Pill tone="bad">Failed</Pill>
    {:else}
      <Pill tone="ok">{op.phase}</Pill>
    {/if}
  </div>
  {#if stepped}
    <div class="mt-3"><Steps {steps} {current} failed={!running && !!op.error} /></div>
  {/if}
  {#if build && planned}
    <div class="mt-4 grid gap-3 tabular-nums sm:grid-cols-2" aria-live="off">
      <div class="rounded-lg border border-line p-3">
        <p class="label">Built</p>
        <p class="mt-1"><span class="text-lg font-semibold">{build.built}</span> <span class="text-muted">of {build.to_build}</span></p>
        <div class="mt-2">
          <ProgressBar value={build.to_build ? build.built / build.to_build : 1} label="Packages built" tone="ok" moving={build.building.length > 0} />
        </div>
      </div>
      <div class="rounded-lg border border-line p-3">
        <p class="label">Fetched</p>
        <p class="mt-1">
          <span class="text-lg font-semibold">{build.fetched}</span>
          <span class="text-muted">of {build.to_fetch}{#if build.to_fetch_bytes}{" · "}{bytes(build.fetched_bytes)} of {bytes(build.to_fetch_bytes)}{/if}</span>
        </p>
        <div class="mt-2">
          <ProgressBar
            value={build.to_fetch_bytes ? build.fetched_bytes / build.to_fetch_bytes : build.to_fetch ? build.fetched / build.to_fetch : 1}
            label="Packages fetched"
            moving={build.fetching > 0}
          />
        </div>
      </div>
    </div>
    {#if build.building.length > 0}
      <table class="mt-3 w-full border-collapse text-left tabular-nums" aria-live="off">
        <thead>
          <tr class="border-b border-line">
            <th scope="col" class="label py-2">Building</th>
            <th scope="col" class="label px-3 py-2">Phase</th>
            <th scope="col" class="label py-2 text-right">Time</th>
          </tr>
        </thead>
        <tbody>
          {#each build.building as b (b.name)}
            <tr class="border-b border-line">
              <td class="py-1.5 break-all">{b.name}</td>
              <td class="px-3 py-1.5 text-muted">{phaseLabel(b.phase) || "–"}</td>
              <td class="py-1.5 text-right whitespace-nowrap text-muted">{duration(b.started_at, undefined, now)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  {/if}
  {#if !running}
    <p class="mt-3 text-xs text-muted tabular-nums">
      {duration(op.started_at, op.finished_at, now)}{#if totals.built || totals.fetched}{" · "}{totals.built} built, {totals.fetched} fetched{/if}
    </p>
  {/if}
  {#if op.error}
    <div class="mt-2 flex items-start gap-2">
      <p class="min-w-0 flex-1 text-bad">{op.error}</p>
      {#if failedAttempt}
        <AskButton small title="{stackTitle(stack)} {failedAttempt.kind}" subject={{ kind: "stack_update", ref: String(failedAttempt.id) }} />
      {/if}
    </div>
  {/if}
  {#if log}
    <Disclosure label="Output" class="mt-3" remember="stack-operation-output">
      {#if packages.length > 1}
        <select class="input mb-2" aria-label="Package" value={pkg} onchange={(e) => (picked = e.currentTarget.value)}>
          <option value="">All packages</option>
          {#each packages as p (p)}<option value={p}>{p}</option>{/each}
        </select>
      {/if}
      <pre
        aria-live="off"
        {@attach followEnd(shown)}
        class="max-h-72 overflow-auto font-mono text-xs leading-relaxed whitespace-pre-wrap">{shown}</pre>
    </Disclosure>
  {/if}
  {#if changes.length > 0}
    <Disclosure label="{changes.length} package change{changes.length === 1 ? '' : 's'}" class="mt-3">
      <ul class="text-xs">
        {#each changes as c (c.name)}
          <li>{c.name}: {c.from || "∅"} → {c.to || "∅"}</li>
        {/each}
      </ul>
    </Disclosure>
  {/if}
</section>
