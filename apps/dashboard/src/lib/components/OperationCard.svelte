<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import type { Stack, StackUpdate } from "#lib/api/client.ts";
  import { fetchUpdate, keys, poll } from "#lib/api/queries.ts";
  import { failedPackage, logOf, logPackages, logTotals, phaseLabel } from "#lib/buildlog.ts";
  import { bytes, duration, shortRev } from "#lib/format.ts";
  import { operationSteps, stackTitle, stepWord } from "#lib/stacks.ts";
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
  /** The steps the daemon says this operation has: an update of a stopped stack ends with the build. */
  const { steps, current } = $derived(operationSteps(op));
  const installing = $derived(op.kind === "start" && stack.generation <= 1 && attempt?.kind === "install");
  /** While it runs the card says what is happening; once it has ended, what it was. */
  const title = $derived(
    (running
      ? {
          start: installing ? "Installing" : "Starting",
          stop: "Stopping",
          restart: "Restarting",
          update: "Updating",
          rollback: "Rolling Back",
          restore: "Restoring",
          previous_copy: "Updating Previous Copy of",
          reset_app_data: "Resetting App Data of",
        }
      : {
          start: installing ? "Install of" : "Start of",
          stop: "Stop of",
          restart: "Restart of",
          update: "Update of",
          rollback: "Rollback of",
          restore: "Restore of",
          previous_copy: "Previous Copy Change on",
          reset_app_data: "App Data Reset of",
        })[op.kind] +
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
    refetchInterval: running ? poll.live : false,
  }));
  const log = $derived(logged && output.data?.id === logged.id ? (output.data.log ?? "").trimEnd() : "");
  /** How far nix is, while it builds. */
  const build = $derived(running ? op.build : undefined);
  const building = $derived(running && op.step === "build");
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

<!-- The Nix client, its CPU limit while it builds, and what the host's Nix ran instead. -->
{#snippet nixFacts(nix: NonNullable<typeof op.nix>)}
  <dt class="text-muted">Nix Client</dt>
  <dd>
    {nix.client}{#if building && nix.cpu_limit}{" · "}up to {nix.cpu_limit} {nix.cpu_limit === 1 ? "core" : "cores"} (shared){/if}
  </dd>
  {#if nix.fallbacks.length > 0}
    <dt class="text-muted">Nix Fallback</dt>
    <dd class="flex flex-wrap gap-x-3">
      {#each nix.fallbacks as command (command)}<Pill tone="warn">{command}</Pill>{/each}
    </dd>
  {/if}
{/snippet}

<section class="card" aria-live="polite" aria-label="{title} progress">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h3 class="font-semibold">{title}</h3>
    {#if running}
      <span class="text-xs text-muted tabular-nums" aria-live="off">{op.step ? stepWord[op.step] : op.kind === "reset_app_data" ? op.phase : "Starting"} · {duration(op.started_at, op.finished_at, now)}</span>
    {:else if op.error}
      <Pill tone="bad">Failed</Pill>
    {:else}
      <Pill tone="ok">Completed</Pill>
    {/if}
  </div>
  {#if steps.length > 0}
    <div class="mt-3"><Steps {steps} {current} failed={!running && !!op.error} /></div>
  {/if}
  {#if running && op.nix && (building || op.nix.fallbacks.length > 0)}
    <dl class="mt-3 grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-4 gap-y-0.5 text-xs tabular-nums">{@render nixFacts(op.nix)}</dl>
  {/if}
  {#if build && planned}
    <div class="mt-4 grid gap-3 tabular-nums sm:grid-cols-2" aria-live="off">
      <div class="rounded-lg border border-line p-3">
        <p class="label">Packages Built</p>
        <p class="mt-1"><span class="text-lg font-semibold">{build.built}</span> <span class="text-muted">of {build.to_build}</span></p>
        <div class="mt-2">
          <ProgressBar value={build.to_build ? build.built / build.to_build : 1} label="Packages built" tone="ok" moving={build.building.length > 0} />
        </div>
      </div>
      <div class="rounded-lg border border-line p-3">
        <p class="label">Packages Fetched</p>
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
            <th scope="col" class="label py-2">Package</th>
            <th scope="col" class="label px-3 py-2">Phase</th>
            <th scope="col" class="label py-2 text-right">Time</th>
          </tr>
        </thead>
        <tbody>
          {#each build.building as b (b.name)}
            <tr class="border-b border-line">
              <td class="max-w-xs truncate py-1.5" title={b.name}>{b.name}</td>
              <td class="px-3 py-1.5 text-muted">{phaseLabel(b.phase) || "–"}</td>
              <td class="py-1.5 text-right whitespace-nowrap text-muted">{duration(b.started_at, undefined, now)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  {/if}
  {#if !running}
    <dl class="mt-3 grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-4 gap-y-0.5 text-xs tabular-nums">
      <dt class="text-muted">Duration</dt>
      <dd>{duration(op.started_at, op.finished_at, now)}</dd>
      {#if totals.built || totals.fetched}
        <dt class="text-muted">Built</dt>
        <dd>{totals.built} {totals.built === 1 ? "package" : "packages"}</dd>
        <dt class="text-muted">Fetched</dt>
        <dd>{totals.fetched} {totals.fetched === 1 ? "package" : "packages"}</dd>
      {/if}
      {#if op.nix}{@render nixFacts(op.nix)}{/if}
    </dl>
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
    <Disclosure label="Package Changes" summary={String(changes.length)} class="mt-3">
      <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-0.5 text-xs">
        {#each changes as c (c.name)}
          <dt class="text-muted">{c.name}</dt>
          <dd class="min-w-0 break-words">{c.from || "none"} → {c.to || "none"}</dd>
        {/each}
      </dl>
    </Disclosure>
  {/if}
</section>
