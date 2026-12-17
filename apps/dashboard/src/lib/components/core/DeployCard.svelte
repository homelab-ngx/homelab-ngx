<script lang="ts">
  import AskButton from "#lib/components/ask/AskButton.svelte";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import ProgressBar from "#lib/components/ProgressBar.svelte";
  import StepBars from "#lib/components/StepBars.svelte";
  import { duration, shortRev } from "#lib/format.ts";
  import { clock } from "#lib/power.ts";
  import { type CoreDeploy, deployError, deployRows, deployShare, deployStepWord, deployTitle } from "./core.ts";
  import { followEnd } from "#lib/follow.ts";

  interface Props {
    deploy: CoreDeploy;
    /** The daemon is not answering, which is expected while the switch restarts it. */
    away?: boolean;
    /** How long the last one of its kind took, in seconds: the bar's guide to the time left. */
    typical?: number;
    /** Called to dismiss a finished deploy card. */
    onDismiss?: () => void;
  }
  let { deploy, away = false, typical, onDismiss }: Props = $props();

  const running = $derived(deploy.result === "running");
  const ok = $derived(deploy.result === "healthy");
  const title = $derived(deployTitle(deploy, shortRev));

  // The elapsed time moves while the deploy runs.
  let now = $state(Date.now());
  $effect(() => {
    if (!running) return;
    const tick = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(tick);
  });

  const share = $derived(deployShare(deploy, now, typical));
  const left = $derived(running && typical ? typical - (now - Date.parse(deploy.started_at)) / 1000 : 0);
</script>

<section class="card" aria-live="polite" aria-label="{title} progress">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h2 class="font-semibold">
      <Help label={title}>
        Returns to the previous version if the health check fails. Keeps running if this page closes.
      </Help>
    </h2>
    <div class="flex items-center gap-2">
      {#if running}
        <Pill tone="running">{deploy.rolling_back ? "Rolling back" : deploy.step ? deployStepWord[deploy.step] : "Starting"}</Pill>
      {:else if ok}
        <Pill tone="ok">Completed</Pill>
      {:else if deploy.result === "rolled_back"}
        <Pill tone="warn">Rolled back</Pill>
      {:else}
        <Pill tone="bad">Failed</Pill>
      {/if}
      {#if !running && (!ok || deploy.failed_units.length > 0)}
        <AskButton small title="Host {deploy.kind}" subject={{ kind: "core_deploy", ref: String(deploy.id) }} />
      {/if}
      {#if !running && onDismiss}
        <button type="button" class="btn btn-sm" onclick={onDismiss}>Dismiss</button>
      {/if}
    </div>
  </div>
  <div class="mt-3">
    <ProgressBar value={share} label={title} tone={running ? "accent" : ok ? "ok" : "bad"} moving={running} />
  </div>
  <div class="mt-2"><StepBars rows={deployRows(deploy, running && away)} /></div>
  <dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs tabular-nums">
    <dt class="text-muted">Elapsed</dt>
    <dd>{duration(deploy.started_at, deploy.finished_at, now)}</dd>
    {#if left >= 1}
      <dt class="text-muted">Time Left</dt>
      <dd>about {clock(left)}</dd>
    {/if}
  </dl>
  {#if running && away}
    <p class="mt-1 text-xs text-muted">The daemon and dashboard are restarting. The health check continues.</p>
  {:else if !running && !ok}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{deployError(deploy)}.</p>
  {/if}
  {#if deploy.reason}
    <pre class="mt-2 max-h-60 overflow-auto whitespace-pre-wrap rounded-md bg-bad-soft px-3 py-2 font-mono text-xs text-bad">{deploy.reason}</pre>
  {/if}
  {#if deploy.failed_units.length > 0}
    <p role="status" class="mt-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      Did not start: {deploy.failed_units.join(", ")}. Update kept.
    </p>
  {/if}
  {#if deploy.log}
    <Disclosure label="Output" class="mt-3">
      <pre class="max-h-80 overflow-auto whitespace-pre-wrap font-mono text-xs" {@attach followEnd(deploy.log)}>{deploy.log}</pre>
    </Disclosure>
  {/if}
</section>
