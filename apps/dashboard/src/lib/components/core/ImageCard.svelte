<script lang="ts">
  import { Download, ExternalLink, HardDrive, Layers, Power, RefreshCw } from "@lucide/svelte";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import AskButton from "#lib/components/ask/AskButton.svelte";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import { actionLabel as jobActionLabel } from "#lib/components/JobLabels.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import ProgressBar from "#lib/components/ProgressBar.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { clockTime, dateTime, dayKey, duration } from "#lib/format.ts";
  import { clock, fetchPower, powerHref, powerKey } from "#lib/power.ts";
  import { startInstall } from "#lib/power-start.svelte.ts";
  import { releaseBadge, type ReleaseNote, upgradeNotes } from "./changelog.ts";
  import {
    activeStepPills,
    availableRelease,
    componentStates,
    type CoreDeploy,
    deployError,
    deployShare,
    heroState,
    installedSummary,
    runningVersion,
    updateOf,
    VERSION_ROLE,
  } from "./core.ts";
  import ReleaseChanges from "./ReleaseChanges.svelte";

  interface Props {
    image: Schema<"ImageStatus">;
    releases?: readonly ReleaseNote[];
    changelogLoading?: boolean;
    /** Active or recently failed non-build deploy operation. */
    deploy?: CoreDeploy;
    /** The daemon is not answering while restarting during an install. */
    away?: boolean;
    /** Typical duration of this deploy kind, in seconds. */
    typical?: number;
    /** A queued host update job waiting for active jobs to finish. */
    queuedUpdate?: Schema<"Job">;
    cancelingQueued?: boolean;
    onCancelQueued?: (id: number) => void;
    /** An operation is running. */
    busy: boolean;
    onReboot: () => void;
    /** Called when an operation (build, download, install) returns its deploy record. */
    onStarted?: (d: CoreDeploy) => void;
    /** Called when Check for Updates completes. */
    onChecked?: (st: Schema<"ImageStatus">) => void;
  }
  let {
    image,
    releases = [],
    changelogLoading = false,
    deploy,
    away = false,
    typical,
    queuedUpdate,
    cancelingQueued = false,
    onCancelQueued,
    busy,
    onReboot,
    onStarted,
    onChecked,
  }: Props = $props();
  const id = $props.id();

  const client = useQueryClient();
  let error = $state("");
  let checking = $state(false);
  let installing = $state(false);
  let when = $state<"later" | "now" | "at">("later");
  let at = $state("03:30");
  let logModalDeploy = $state<CoreDeploy | null>(null);

  const activeDeploy = $derived(deploy && deploy.kind !== "build" && deploy.result === "running" ? deploy : undefined);
  const failedDeploy = $derived(
    deploy && deploy.kind !== "build" && deploy.result !== "running" && deploy.result !== "healthy" ? deploy : undefined,
  );
  const hero = $derived(heroState(image, activeDeploy, failedDeploy, !!queuedUpdate, away));
  const comp = $derived(componentStates(image));
  const update = $derived(updateOf(image));
  const running = $derived(runningVersion(image));

  // Elapsed clock ticks while a live update runs inside the hero card.
  let now = $state(Date.now());
  $effect(() => {
    if (!activeDeploy) return;
    now = Date.now();
    const tick = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(tick);
  });

  const share = $derived(activeDeploy ? deployShare(activeDeploy, now, typical) : 0);
  const left = $derived(activeDeploy && typical ? typical - (now - Date.parse(activeDeploy.started_at)) / 1000 : 0);
  const stepPills = $derived(activeDeploy ? activeStepPills(activeDeploy, away) : []);

  const power = createQuery(() => ({ queryKey: powerKey, queryFn: fetchPower, enabled: !!update || installing, staleTime: 0 }));
  const affectedJobs = $derived(power.data?.affected_jobs ?? []);
  const criticalJobs = $derived(affectedJobs.filter((j) => j.severity === "critical"));
  const warningJobs = $derived(affectedJobs.filter((j) => j.severity !== "critical"));
  const busyWork = $derived(affectedJobs.length === 0 ? (power.data?.busy ?? []) : []);
  const hasActiveWork = $derived(affectedJobs.length > 0 || busyWork.length > 0);
  const interrupts = $derived(hasActiveWork && (!update?.reboot || when === "now"));

  function jobTitle(j: Schema<"PowerAffectedJob">): string {
    const label = jobActionLabel(j.action);
    return j.target_label ? `${label}: ${j.target_label}` : label;
  }

  const op = createMutation(() => ({
    mutationFn: (run: () => Promise<unknown>) => run(),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => {
      checking = false;
      markStale(client, "systemUpdates");
    },
  }));

  function runDeploy(fn: () => Promise<CoreDeploy>) {
    op.mutate(async () => {
      const d = await fn();
      onStarted?.(d);
      return d;
    });
  }

  const checkUpdates = () => {
    checking = true;
    op.mutate(async () => {
      const st = await call<Schema<"ImageStatus">>(api.POST("/system-updates/image/check"));
      client.setQueryData(keys.image, st);
      onChecked?.(st);
      return st;
    });
  };

  const downloadVersion = (version: string) => {
    runDeploy(() =>
      call<CoreDeploy>(
        api.POST("/system-updates/image/download", version ? { body: { version } } : undefined),
      ),
    );
  };

  const build = () => runDeploy(() => call<CoreDeploy>(api.POST("/system-updates/image/build")));

  async function install(waitForJobs?: boolean) {
    installing = false;
    if (!update) return;
    if (!update.reboot) {
      const body: { wait_for_jobs?: boolean } = {};
      if (waitForJobs !== undefined) body.wait_for_jobs = waitForJobs;
      runDeploy(() => call<CoreDeploy>(api.POST("/system-updates/image/core", { body })));
      return;
    }
    const reboot = when === "later" ? "" : when === "now" ? "now" : at;
    // Updating and rebooting now (without waiting for jobs) is one run, followed
    // on the power page from the start. It needs the boot the run begins in.
    if (reboot === "now" && !waitForJobs) {
      const version = update.version;
      const from = (await client.ensureQueryData({ queryKey: powerKey, queryFn: fetchPower }).catch(() => undefined))?.boot_id;
      if (from) {
        startInstall(from);
        await goto(powerHref("reboot", from, page.url.pathname, { to: version, install: true, t: Date.now() }));
        return;
      }
    }
    const body: { reboot: string; wait_for_jobs?: boolean } = { reboot };
    if (waitForJobs !== undefined) body.wait_for_jobs = waitForJobs;
    runDeploy(() => call<CoreDeploy>(api.POST("/system-updates/image/release", { body })));
  }

  const boot = (version: string, mode: "once" | "default") =>
    op.mutate(() => call(api.POST("/system-updates/image/boot", { body: { version, mode } })));

  async function onInstallClick() {
    if (!update) return;
    if (update.reboot) {
      installing = true;
      return;
    }
    const p = power.data ?? (await client.ensureQueryData({ queryKey: powerKey, queryFn: fetchPower }).catch(() => undefined));
    const active = (p?.affected_jobs?.length ?? 0) > 0 || (p?.busy?.length ?? 0) > 0;
    if (active) {
      installing = true;
      return;
    }
    await install(true);
  }

  function retryDeploy(d: CoreDeploy) {
    if (d.kind === "download") {
      downloadVersion(d.version || availableRelease(image));
      return;
    }
    void onInstallClick();
  }

  const bootMenu = (version: string) => [
    { label: "Boot Once", onSelect: () => boot(version, "once") },
    { label: "Boot by Default", onSelect: () => boot(version, "default") },
  ];

  // Automatic updates: derived from server state with a draft time while editing.
  let autoAtDraft = $state<string | null>(null);
  const auto = $derived(Boolean(image.auto_install_at));
  const autoAt = $derived(autoAtDraft ?? (image.auto_install_at || "03:30"));
  function saveAuto(nextOn: boolean, nextAt: string) {
    op.mutate(async () => {
      const st = await call<Schema<"ImageStatus">>(
        api.PUT("/system-updates/image/auto-install", { body: { at: nextOn ? nextAt : "" } }),
      );
      autoAtDraft = null;
      client.setQueryData(keys.image, st);
      return st;
    });
  }

  // Last-checked label in host time zone and clock format.
  const checkedAt = $derived(image.release.checked_at);
  const checkedKind = $derived.by(() => {
    if (!checkedAt) return "never" as const;
    const today = dayKey(Date.now());
    const d = dayKey(checkedAt);
    if (d === today) return "today" as const;
    if (d === dayKey(Date.now() - 86_400_000)) return "yesterday" as const;
    return "date" as const;
  });

  // Changelog notes for the offered/target release (non-current) or active release (current).
  const isCurrentView = $derived(hero.mode === "current" || hero.mode === "check_failed");
  const featuredNotes = $derived.by(() => {
    if (isCurrentView) return [];
    const target = hero.version;
    if (!target) return [];
    return upgradeNotes(releases, target, running);
  });
  const activeNote = $derived.by(() => {
    if (!isCurrentView || releases.length === 0) return undefined;
    return releases.find((r) => r.version === running) ?? releases[0];
  });
  const earlierReleases = $derived.by(() => {
    if (isCurrentView) {
      return activeNote ? releases.filter((r) => r.version !== activeNote.version) : releases;
    }
    const shown = new Set(featuredNotes.map((r) => r.version));
    return releases.filter((r) => !shown.has(r.version));
  });

  const slotSummary = $derived(installedSummary(image));
  const checkDisabled = $derived(
    busy || checking || op.isPending || hero.mode === "waiting" || hero.mode === "pending_restart",
  );

  function stepLabel(step: CoreDeploy["steps"][number], state: "done" | "running"): string {
    switch (step) {
      case "verify":
        return state === "done" ? "Signature verified" : "Verify signature";
      case "download":
        return state === "done" ? "Downloaded" : "Download files";
      case "prepare":
        return state === "done" ? "Staged" : "Prepare files";
      case "install":
        return state === "done" ? "OS Image written" : "Write OS Image";
      case "apply":
        return state === "done" ? "Live Extension applied" : "Apply Live Extension";
      case "restart":
        return state === "done" ? "Services restarted" : "Restart System Services";
      case "health":
        return state === "done" ? "Health verified" : "Health check";
      case "fetch":
        return state === "done" ? "Fetched" : "Fetch";
      case "build":
        return state === "done" ? "Built" : "Build";
    }
  }

  function runningPillLabel(phase: "downloading" | "staging" | "installing" | "restarting" | "rolling_back"): string {
    switch (phase) {
      case "downloading":
        return "Downloading";
      case "staging":
        return "Staging";
      case "restarting":
        return "Restarting";
      case "rolling_back":
        return "Rolling back";
      default:
        return "Installing";
    }
  }

  function failedPillLabel(kind: CoreDeploy["kind"], result: CoreDeploy["result"]): string {
    if (result === "rolled_back") return "Update rolled back";
    if (kind === "download") return "Download failed";
    if (kind === "core-update") return "Live Extension failed";
    if (kind === "image-update") return "OS Image failed";
    return "Update failed";
  }

  function effectText(effect: ReturnType<typeof componentStates>["extension"]["effect"]): string {
    switch (effect) {
      case "services_restart":
        return "System Services restart";
      case "host_reboot":
        return "Host reboot";
      case "rolled_back":
        return "Rolled back";
      case "fallback_active":
        return "Fallback active";
      default:
        return "";
    }
  }
</script>

{#snippet checkedStamp()}
  {#if checkedKind === "never"}
    Never checked
  {:else if checkedKind === "today"}
    Last checked today at <span class="tabular-nums">{clockTime(checkedAt!)}</span>
  {:else if checkedKind === "yesterday"}
    Last checked yesterday at <span class="tabular-nums">{clockTime(checkedAt!)}</span>
  {:else}
    Last checked <span class="tabular-nums">{dateTime(checkedAt!)}</span>
  {/if}
{/snippet}

<!-- 1. Release Hero Card -->
<section class="card mt-5 border-core/40" aria-labelledby="{id}-hero">
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
    <div class="flex min-w-0 items-center gap-3.5">
      <div class="flex size-11 shrink-0 items-center justify-center rounded-lg bg-core-soft text-core" aria-hidden="true">
        <RefreshCw class="size-5 {checking || hero.mode === 'running' ? 'motion-safe:animate-spin' : ''}" />
      </div>
      <div class="min-w-0">
        {#if hero.mode === "current"}
          <h2 id="{id}-hero" class="text-base font-semibold text-core">Up to date</h2>
          <p class="mt-0.5 text-xs text-muted">{@render checkedStamp()}</p>
        {:else if hero.mode === "check_failed"}
          <h2 id="{id}-hero" class="text-base font-semibold text-core">Update check failed</h2>
          <div class="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-1">
            <Pill tone="bad">Check failed</Pill>
          </div>
        {:else}
          <h2 id="{id}-hero" class="text-base font-semibold text-core tabular-nums">
            {hero.version ? `Homelab-ngx v${hero.version}` : "Host Update"}
          </h2>
          <div class="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-1">
            {#if hero.mode === "available"}
              <Pill tone="info">Update available</Pill>
              {#if hero.reboot === true}
                <span class="inline-flex items-center gap-1 text-xs text-muted">
                  <Power class="size-3.5" aria-hidden="true" />Reboot required
                </span>
              {:else if hero.reboot === false}
                <span class="inline-flex items-center gap-1 text-xs text-muted">
                  <Layers class="size-3.5" aria-hidden="true" />No reboot required
                </span>
              {/if}
            {:else if hero.mode === "running"}
              <Pill tone="running">{runningPillLabel(hero.phase)}</Pill>
            {:else if hero.mode === "staged"}
              <Pill tone="info">Ready to install</Pill>
              {#if hero.reboot}
                <span class="inline-flex items-center gap-1 text-xs text-muted">
                  <Power class="size-3.5" aria-hidden="true" />Reboot required
                </span>
              {:else}
                <span class="inline-flex items-center gap-1 text-xs text-muted">
                  <Layers class="size-3.5" aria-hidden="true" />No reboot required
                </span>
              {/if}
            {:else if hero.mode === "waiting"}
              <Pill tone="warn">Queued</Pill>
            {:else if hero.mode === "pending_reboot"}
              <Pill tone="warn">Pending reboot</Pill>
            {:else if hero.mode === "pending_restart"}
              <Pill tone="warn">Pending restart</Pill>
            {:else if hero.mode === "failed_deploy"}
              <Pill tone="bad">{failedPillLabel(hero.kind, hero.result)}</Pill>
            {/if}
          </div>
        {/if}
      </div>
    </div>

    {#if hero.mode === "current"}
      <button
        type="button"
        class="btn shrink-0 max-sm:w-full max-sm:justify-center"
        disabled={checkDisabled}
        onclick={checkUpdates}
      >
        <RefreshCw class="size-3.5 {checking ? 'motion-safe:animate-spin' : ''}" aria-hidden="true" />
        {checking ? "Checking…" : "Check for Updates"}
      </button>
    {:else if hero.mode === "available"}
      <button
        type="button"
        class="btn btn-primary shrink-0 max-sm:w-full max-sm:justify-center"
        disabled={busy || op.isPending}
        onclick={() => downloadVersion(hero.version)}
      >
        <Download class="size-3.5" aria-hidden="true" />
        Update to v{hero.version}
      </button>
    {:else if hero.mode === "staged"}
      <button
        type="button"
        class="btn btn-primary shrink-0 max-sm:w-full max-sm:justify-center"
        disabled={busy || op.isPending}
        onclick={onInstallClick}
      >
        Install v{hero.version}
      </button>
    {:else if hero.mode === "pending_reboot"}
      <button
        type="button"
        class="btn btn-primary shrink-0 max-sm:w-full max-sm:justify-center"
        disabled={busy}
        onclick={onReboot}
      >
        <Power class="size-3.5" aria-hidden="true" />
        Reboot Host
      </button>
    {/if}
  </div>

  <!-- State-specific guidance, progress, waiting or failure bar -->
  {#if hero.mode === "available"}
    <p class="mt-3 text-xs text-muted">Download and stage now. Install when ready.</p>
  {:else if hero.mode === "staged"}
    <p class="mt-3 text-xs text-muted">
      {hero.reboot ? "Choose when to reboot the host." : "System Services will restart. Stacks keep running."}
    </p>
  {:else if hero.mode === "pending_reboot"}
    <p class="mt-3 text-xs text-muted">
      {#if hero.osVersion}
        Reboot the host to activate OS Image {hero.osVersion}.
      {:else}
        Reboot the host to activate the pending OS Image.
      {/if}
    </p>
  {:else if hero.mode === "pending_restart"}
    <p class="mt-3 text-xs text-muted">System Services will restart automatically. Stacks will keep running.</p>
  {:else if hero.mode === "running" && activeDeploy}
    <div class="mt-4" aria-live="polite">
      <ProgressBar value={share} label={runningPillLabel(hero.phase)} tone="accent" moving />
      <div class="mt-2.5 flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 text-xs">
        <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
          {#each stepPills as s (s.id)}
            <span class="inline-flex items-center gap-1.5">
              <StatusMark tone={s.state === "done" ? "ok" : "running"} />
              <span>{stepLabel(s.id, s.state)}</span>
            </span>
          {/each}
        </div>
        <span class="text-muted tabular-nums">
          Elapsed {duration(activeDeploy.started_at, activeDeploy.finished_at, now)}
          {#if left >= 1}
            <span class="ml-2">about {clock(left)} left</span>
          {/if}
        </span>
      </div>
      {#if away}
        <p class="mt-2 text-xs text-muted">The daemon and dashboard are restarting. The health check continues.</p>
      {/if}
    </div>
  {:else if hero.mode === "waiting" && queuedUpdate}
    <div role="status" class="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-md bg-warn-soft px-3.5 py-2.5 text-warn">
      <div class="min-w-0">
        <p class="font-semibold">Waiting for jobs</p>
        <p class="mt-0.5 text-xs">
          {queuedUpdate.wait?.detail || "The update will install after active jobs finish. New scheduled jobs are on hold."}
        </p>
      </div>
      <div class="flex shrink-0 flex-wrap items-center gap-2">
        <a href="/jobs" class="btn btn-sm">View Jobs</a>
        <button
          type="button"
          class="btn btn-sm"
          disabled={cancelingQueued}
          onclick={() => onCancelQueued?.(queuedUpdate.id)}
        >
          Cancel Update
        </button>
      </div>
    </div>
  {:else if hero.mode === "failed_deploy" && failedDeploy}
    <div role="alert" class="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-md bg-bad-soft px-3.5 py-2.5 text-bad">
      <div class="min-w-0">
        <p class="font-semibold">{failedPillLabel(failedDeploy.kind, failedDeploy.result)}</p>
        <p class="mt-0.5 text-xs">{failedDeploy.reason || deployError(failedDeploy)}</p>
      </div>
      <div class="flex shrink-0 flex-wrap items-center gap-2">
        <button type="button" class="btn btn-sm" onclick={() => (logModalDeploy = failedDeploy)}>View Logs</button>
        <button type="button" class="btn btn-sm" disabled={busy || op.isPending} onclick={() => retryDeploy(failedDeploy)}>Retry</button>
      </div>
    </div>
  {/if}

  {#if image.release.error && hero.mode !== "running"}
    <div role="alert" class="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-md bg-bad-soft px-3.5 py-2.5 text-bad">
      <div class="min-w-0">
        <p class="font-semibold">Could not reach the release server</p>
        <p class="mt-0.5 text-xs">{image.release.error}</p>
      </div>
      <button type="button" class="btn btn-sm shrink-0" disabled={checkDisabled} onclick={checkUpdates}>Retry</button>
    </div>
  {/if}

  {#if error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}

  <!-- Inline Changelog for offered/pending/running/failed release -->
  {#if !isCurrentView}
    <div class="mt-4 border-t border-line pt-4">
      <div class="flex items-center justify-between gap-2">
        <h3 class="font-semibold">Changelog</h3>
        {#if featuredNotes[0]?.url}
          <a class="link inline-flex items-center gap-1 text-xs" href={featuredNotes[0].url} target="_blank" rel="noreferrer">
            View Release Notes<ExternalLink class="size-3" aria-hidden="true" />
          </a>
        {/if}
      </div>
      <div class="mt-2.5">
        {#if changelogLoading && featuredNotes.length === 0}
          <p class="text-xs text-muted">Loading…</p>
        {:else if featuredNotes.length === 1}
          <ReleaseChanges note={featuredNotes[0]!} hideLink />
        {:else if featuredNotes.length > 1}
          <div class="grid gap-3">
            {#each featuredNotes as note (note.version)}
              <div class="grid gap-1.5 border-t border-line pt-2.5 first:border-t-0 first:pt-0">
                <span class="text-xs font-semibold text-muted tabular-nums">v{note.version}</span>
                <ReleaseChanges {note} hideLink />
              </div>
            {/each}
          </div>
        {:else}
          <p class="text-xs text-muted">No release notes available.</p>
        {/if}
      </div>
    </div>

    <div class="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-line pt-3">
      <span class="text-xs text-muted">{@render checkedStamp()}</span>
      <button type="button" class="btn" disabled={checkDisabled} onclick={checkUpdates}>
        <RefreshCw class="size-3.5 {checking ? 'motion-safe:animate-spin' : ''}" aria-hidden="true" />
        {checking ? "Checking…" : "Check for Updates"}
      </button>
    </div>
  {/if}
</section>

<!-- 2. Independent Component Versions -->
<section class="mt-8 border-t border-line pt-8" aria-labelledby="{id}-versions">
  <h2 id="{id}-versions" class="text-base font-semibold tracking-tight md:text-lg">Versions</h2>
  <div class="mt-4 divide-y divide-line rounded-lg border border-line bg-surface">
    <!-- Live Extension Row -->
    <div class="grid grid-cols-1 gap-y-1.5 px-4 py-3 sm:grid-cols-[minmax(0,11rem)_minmax(0,9rem)_minmax(0,1fr)_auto] sm:items-center sm:gap-x-4">
      <div class="flex items-center justify-between gap-2 sm:contents">
        <span class="inline-flex items-center gap-2 font-medium">
          <Layers class="size-4 shrink-0 text-muted" aria-hidden="true" />
          Live Extension
        </span>
        <span class="tabular-nums">
          <span class="mr-1.5 text-muted">Active</span>{comp.extension.active || "Unknown"}
        </span>
      </div>
      <div class="flex items-center justify-between gap-2 sm:contents">
        <div>
          {#if comp.extension.kind === "up_to_date"}
            <Pill tone="ok">Up to date</Pill>
          {:else if comp.extension.kind === "available"}
            <Pill tone="info">Available <span class="tabular-nums">{comp.extension.version}</span></Pill>
          {:else if comp.extension.kind === "staged"}
            <Pill tone="info">Staged <span class="tabular-nums">{comp.extension.version}</span></Pill>
          {:else if comp.extension.kind === "pending_restart"}
            <Pill tone="warn">Pending restart <span class="tabular-nums">{comp.extension.version}</span></Pill>
          {:else if comp.extension.kind === "pending_reboot"}
            <Pill tone="warn">Pending reboot <span class="tabular-nums">{comp.extension.version}</span></Pill>
          {:else if comp.extension.kind === "failed"}
            <Pill tone="bad">Failed <span class="tabular-nums">{comp.extension.version}</span></Pill>
          {/if}
        </div>
        <div class="flex items-center justify-end gap-2">
          {#if effectText(comp.extension.effect)}
            <span class="text-xs text-muted">{effectText(comp.extension.effect)}</span>
          {/if}
        </div>
      </div>
    </div>

    <!-- OS Image Row -->
    <div class="grid grid-cols-1 gap-y-1.5 px-4 py-3 sm:grid-cols-[minmax(0,11rem)_minmax(0,9rem)_minmax(0,1fr)_auto] sm:items-center sm:gap-x-4">
      <div class="flex items-center justify-between gap-2 sm:contents">
        <span class="inline-flex items-center gap-2 font-medium">
          <HardDrive class="size-4 shrink-0 text-muted" aria-hidden="true" />
          OS Image
        </span>
        <span class="tabular-nums">
          <span class="mr-1.5 text-muted">Active</span>{comp.osImage.active || "Unknown"}
        </span>
      </div>
      <div class="flex items-center justify-between gap-2 sm:contents">
        <div>
          {#if comp.osImage.kind === "up_to_date"}
            <Pill tone="ok">Up to date</Pill>
          {:else if comp.osImage.kind === "available"}
            <Pill tone="info">Available <span class="tabular-nums">{comp.osImage.version}</span></Pill>
          {:else if comp.osImage.kind === "staged"}
            <Pill tone="info">Staged <span class="tabular-nums">{comp.osImage.version}</span></Pill>
          {:else if comp.osImage.kind === "pending_reboot"}
            <Pill tone="warn">Pending reboot <span class="tabular-nums">{comp.osImage.version}</span></Pill>
          {:else if comp.osImage.kind === "failed"}
            <Pill tone="bad">Failed <span class="tabular-nums">{comp.osImage.version}</span></Pill>
          {/if}
        </div>
        <div class="flex items-center justify-end gap-2">
          {#if effectText(comp.osImage.effect)}
            <span class="text-xs text-muted">{effectText(comp.osImage.effect)}</span>
          {/if}
          {#if comp.osImage.kind === "failed" && comp.osImage.version}
            <RowMenu name={comp.osImage.version} items={bootMenu(comp.osImage.version)} />
          {/if}
        </div>
      </div>
    </div>
  </div>

  {#if image.boot_check}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">
      <Help label="Start Check Failed">This version ran before, so the host stayed up. Fix the cause or pick another version under Versions on This Host.</Help>: {image.boot_check}
    </p>
  {/if}
</section>

<!-- 3. Automatic Updates, Versions on This Host, Development -->
<section class="mt-8 border-t border-line pt-8" aria-labelledby="{id}-auto">
  <h2 id="{id}-auto" class="text-base font-semibold tracking-tight md:text-lg">Automatic Updates</h2>
  <div class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface px-4 py-3">
    <Help label="Update Automatically" class="font-medium">Downloads and installs new releases at this time of day and reboots when needed. Off: checks every two hours without downloading.</Help>
    <div class="flex items-center gap-2.5">
      {#if auto}
        <input
          type="time"
          class="input max-w-36 tabular-nums"
          aria-label="Time of the automatic update"
          value={autoAt}
          oninput={(e) => (autoAtDraft = e.currentTarget.value)}
          onchange={(e) => saveAuto(auto, e.currentTarget.value)}
          disabled={op.isPending}
        />
      {/if}
      <Switch checked={auto} label="Update Automatically" disabled={op.isPending} onChange={(on) => saveAuto(on, autoAt)} />
    </div>
  </div>

  <div class="mt-4 divide-y divide-line rounded-lg border border-line bg-surface">
    <div class="px-4 py-3">
      <Disclosure section label="Versions on This Host" summary={slotSummary || undefined} remember="updates-versions">
        {#snippet help()}Keeps the active OS Image and one fallback slot. Boots the fallback automatically if an update fails.{/snippet}
        <p class="label mt-1">OS Image Slots</p>
        <ul class="mt-1 flex flex-col divide-y divide-line">
          {#each image.installed as v (v.version)}
            {@const role = VERSION_ROLE[v.state] ?? { tone: "idle" as const, label: v.state }}
            <li class="flex min-h-10 items-center gap-x-3 py-1.5">
              <span class="flex min-w-0 grow flex-wrap items-center gap-x-2 gap-y-0.5">
                <StatusMark tone={role.tone} />
                <span>{role.label}</span>
                {#if image.oneshot === v.version}<span class="text-xs text-muted">boots once</span>{/if}
                {#if image.default === v.version}<span class="text-xs text-muted">boots by default</span>{/if}
              </span>
              <span class="shrink-0 tabular-nums text-muted">{v.version}</span>
              <span class="flex w-8 shrink-0 justify-end">
                {#if v.version !== image.booted}<RowMenu name={v.version} items={bootMenu(v.version)} />{/if}
              </span>
            </li>
          {/each}
        </ul>
        {#if image.default}
          <div class="mt-2 flex justify-end">
            <button type="button" class="btn btn-sm" disabled={busy || op.isPending} onclick={() => boot("", "default")}>
              Boot Newest by Default
            </button>
          </div>
        {/if}
        {#if image.core.installed.length > 0}
          <p class="label mt-3">Live Extensions</p>
          <ul class="mt-1 flex flex-col divide-y divide-line">
            {#each image.core.installed as ver (ver)}
              {@const isRunning = ver === comp.extension.active}
              {@const isFailed = (image.core.failed ?? []).includes(ver) || ver === image.core.fell_back_from}
              {@const isPending = ver === image.core.pending_restart}
              <li class="flex min-h-10 items-center gap-x-3 py-1.5">
                <span class="flex min-w-0 grow items-center gap-2">
                  <StatusMark tone={isFailed ? "bad" : isRunning ? "ok" : isPending ? "warn" : "idle"} />
                  <span>{isFailed ? "Failed" : isRunning ? "Active" : isPending ? "Pending restart" : "Fallback"}</span>
                </span>
                <span class="shrink-0 tabular-nums text-muted">{ver}</span>
                <span class="w-8 shrink-0" aria-hidden="true"></span>
              </li>
            {/each}
          </ul>
        {/if}
      </Disclosure>
    </div>

    {#if image.source}
      <div class="px-4 py-3">
        <Disclosure section label="Development" summary={image.source} remember="updates-development">
          {#snippet help()}Builds main on this host when newer commits exist and prepares it as an update.{/snippet}
          <div class="flex justify-end">
            <button type="button" class="btn" disabled={busy || op.isPending} onclick={build}>Build from Main</button>
          </div>
        </Disclosure>
      </div>
    {/if}
  </div>
</section>

<!-- 4. Release Notes -->
{#if isCurrentView || earlierReleases.length > 0}
  <section class="mt-8 border-t border-line pt-8" aria-labelledby="{id}-changelog">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 id="{id}-changelog" class="text-base font-semibold tracking-tight md:text-lg">
        Release Notes{#if isCurrentView && activeNote}<span class="ml-2 font-normal text-muted tabular-nums">v{activeNote.version}</span>{/if}
      </h2>
      {#if isCurrentView && activeNote?.url}
        <a class="link inline-flex items-center gap-1 text-xs" href={activeNote.url} target="_blank" rel="noreferrer">
          View Release Notes<ExternalLink class="size-3" aria-hidden="true" />
        </a>
      {/if}
    </div>
    <div class="mt-4 divide-y divide-line rounded-lg border border-line bg-surface">
      {#if isCurrentView}
        <div class="px-4 py-3.5">
          {#if changelogLoading && !activeNote}
            <p class="text-xs text-muted">Loading…</p>
          {:else if activeNote}
            <ReleaseChanges note={activeNote} hideLink />
          {:else}
            <p class="text-xs text-muted">No release notes yet.</p>
          {/if}
        </div>
      {/if}
      {#if earlierReleases.length > 0}
        <div class="px-4 py-3">
          <Disclosure
            section
            label="Earlier Releases"
            summary="{earlierReleases.length} {earlierReleases.length === 1 ? 'release' : 'releases'}"
          >
            <div class="divide-y divide-line">
              {#each earlierReleases as r (r.version)}
                {@const badge = releaseBadge(r.version, image)}
                <div class="py-3 first:pt-1 last:pb-0">
                  <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
                    <span class="font-semibold tabular-nums">v{r.version}</span>
                    {#if badge}<Pill tone={badge.tone}>{badge.label}</Pill>{/if}
                    {#if r.date}<span class="text-xs text-muted tabular-nums">{r.date}</span>{/if}
                  </div>
                  <div class="mt-2"><ReleaseChanges note={r} /></div>
                </div>
              {/each}
            </div>
          </Disclosure>
        </div>
      {/if}
    </div>
  </section>
{/if}

<!-- Install / Reboot Choices Modal -->
<Modal
  open={installing}
  onOpenChange={(o) => (installing = o)}
  title="Install v{update?.version ?? ""}"
  description={update?.reboot
    ? "OS Image activates at reboot. Compatible Live Extension updates restart services now."
    : "Updating the Live Extension restarts System Services while stacks keep running."}
>
  {#snippet children()}
    {#if update?.reboot}
      <fieldset class="grid gap-2">
        <legend class="mb-1 text-muted">Reboot</legend>
        <label
          class="flex cursor-pointer items-center gap-2.5 rounded-md border px-3 py-2 transition-colors {when === 'later'
            ? 'border-accent bg-accent-soft'
            : 'border-line bg-surface hover:bg-sunken'}"
        >
          <input type="radio" class="accent-accent" bind:group={when} value="later" />
          <span class="font-medium">Later</span>
        </label>
        <label
          class="flex cursor-pointer items-center gap-2.5 rounded-md border px-3 py-2 transition-colors {when === 'now'
            ? 'border-accent bg-accent-soft'
            : 'border-line bg-surface hover:bg-sunken'}"
        >
          <input type="radio" class="accent-accent" bind:group={when} value="now" />
          <span class="font-medium">Now</span>
        </label>
        <div
          class="flex flex-wrap items-center justify-between gap-2.5 rounded-md border px-3 py-2 transition-colors {when === 'at'
            ? 'border-accent bg-accent-soft'
            : 'border-line bg-surface hover:bg-sunken'}"
        >
          <label class="flex grow cursor-pointer items-center gap-2.5">
            <input type="radio" class="accent-accent" bind:group={when} value="at" />
            <span class="font-medium">At</span>
          </label>
          <input
            type="time"
            class="input max-w-36 tabular-nums"
            aria-label="Reboot time"
            bind:value={at}
            disabled={when !== "at"}
          />
        </div>
      </fieldset>
    {/if}
    {#if criticalJobs.length > 0 && interrupts}
      <div role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">
        <p class="font-medium">Critical work in progress</p>
        <ul class="mt-1 list-inside list-disc">
          {#each criticalJobs as j (j.id)}<li>{jobTitle(j)} ({j.state})</li>{/each}
        </ul>
      </div>
    {/if}
    {#if warningJobs.length > 0 && interrupts}
      <div role="status" class="mt-3 rounded-md bg-warn-soft px-3 py-2 text-warn">
        <p class="font-medium">Active jobs in progress</p>
        <ul class="mt-1 list-inside list-disc">
          {#each warningJobs as j (j.id)}<li>{jobTitle(j)} ({j.state})</li>{/each}
        </ul>
      </div>
    {/if}
    {#if busyWork.length > 0 && interrupts}
      <div role="status" class="mt-3 rounded-md bg-warn-soft px-3 py-2 text-warn">
        <p>Interrupted:</p>
        <ul class="mt-1 list-inside list-disc">
          {#each busyWork as b (b)}<li>{b}</li>{/each}
        </ul>
      </div>
    {/if}
    {#if interrupts}
      <p class="mt-3 text-xs text-muted">New scheduled jobs stay on hold while waiting.</p>
    {/if}
  {/snippet}
  {#snippet actions()}
    {#if interrupts}
      <button type="button" class="btn btn-danger" onclick={() => install(false)}>
        {update?.reboot && when === "now" ? "Update Anyway" : "Update Now"}
      </button>
      <button type="button" class="btn btn-primary" onclick={() => install(true)}>Update When Jobs Finish</button>
    {:else}
      <button type="button" class="btn btn-primary" onclick={() => install()}>Install</button>
    {/if}
  {/snippet}
</Modal>

<!-- Failed Deploy Logs Modal -->
<Modal
  open={!!logModalDeploy}
  onOpenChange={(o) => {
    if (!o) logModalDeploy = null;
  }}
  wide
  title={logModalDeploy ? failedPillLabel(logModalDeploy.kind, logModalDeploy.result) : "Update Logs"}
>
  {#snippet headerActions()}
    {#if logModalDeploy}
      <AskButton small title="Host {logModalDeploy.kind}" subject={{ kind: "core_deploy", ref: String(logModalDeploy.id) }} />
    {/if}
  {/snippet}
  {#snippet children()}
    {#if logModalDeploy}
      {#if logModalDeploy.reason}
        <pre class="max-h-40 overflow-auto whitespace-pre-wrap rounded-md bg-bad-soft px-3 py-2 font-mono text-xs text-bad">{logModalDeploy.reason}</pre>
      {/if}
      {#if logModalDeploy.failed_units.length > 0}
        <p role="status" class="mt-3 rounded-md bg-warn-soft px-3 py-2 text-warn">Did not start: {logModalDeploy.failed_units.join(", ")}.</p>
      {/if}
      {#if logModalDeploy.log}
        <pre class="mt-3 max-h-96 overflow-auto whitespace-pre-wrap rounded-md bg-sunken p-3 font-mono text-xs">{logModalDeploy.log}</pre>
      {:else}
        <p class="mt-3 text-xs text-muted">No output recorded.</p>
      {/if}
    {/if}
  {/snippet}
</Modal>
