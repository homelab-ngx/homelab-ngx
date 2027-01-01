<script lang="ts">
  import { keys, poll } from "#lib/api/queries.ts";
  import { untrack } from "svelte";
  import { createQuery } from "@tanstack/svelte-query";
  import { goto, replaceState } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, DEMO, describe, withTimeout } from "#lib/api/client.ts";
  import { fetchHostSettings, hostKeys } from "#lib/host.ts";
  import type { CoreDeploy } from "#lib/components/core/core.ts";
  import ProgressBar from "#lib/components/ProgressBar.svelte";
  import StepBars from "#lib/components/StepBars.svelte";
  import { start } from "#lib/power-start.svelte.ts";
  import {
    fetchPower,
    phaseRows,
    powerView,
    probeTimeout,
    stuck,
    timer,
    titleOf,
    type PowerAction,
    type PowerStatus,
  } from "#lib/power.ts";

  // The address holds what the page needs, so a reload during the reboot
  // picks up where it was: the action, the boot it began in, the page to go
  // back to, the version to come back on, whether an install runs first,
  // when it was asked for, and what the page has seen since.
  const q = page.url.searchParams;
  const action: PowerAction = q.get("action") === "poweroff" ? "poweroff" : "reboot";
  const from = q.get("from") ?? "";
  const back = q.get("back")?.startsWith("/") ? q.get("back")! : "/";
  const to = q.get("to") ?? "";
  const installs = q.get("install") === "1";
  const since = Number(q.get("t")) || Date.now();
  let downSince = $state<number | undefined>(Number(q.get("down")) || undefined);
  let sawReady = $state(q.get("ready") === "1");
  let past = $state(q.get("past") === "1");
  let deployId = $state(Number(q.get("deploy")) || 0);

  function remember(key: string, value: string) {
    const u = new URL(page.url.href);
    if (u.searchParams.get(key) === value) return;
    u.searchParams.set(key, value);
    replaceState(u, {});
  }
  $effect(() => remember("t", String(since)));

  // The request this page was opened for, while this tab still holds it.
  const mine = $derived(from && start.from === from ? start : undefined);
  $effect(() => {
    if (mine?.deploy) remember("deploy", String(mine.deploy));
  });

  function wentDown() {
    if (downSince) return;
    downSince = Date.now();
    remember("down", String(downSince));
  }

  // The daemon keeps the host up until a read like this one has seen it
  // ready, so the page can say every step finished.
  function ready() {
    wentDown();
    if (sawReady) return;
    sawReady = true;
    remember("ready", "1");
  }

  // The install is over and the shutdown its reboot begins is next: from
  // here a daemon that does not answer is the host going down, not the
  // install restarting it.
  function pastInstall() {
    if (past) return;
    past = true;
    remember("past", "1");
  }

  /** The install this run follows: the one the request started, or after a reload the newest for this version. */
  function pick(list: CoreDeploy[]): CoreDeploy | undefined {
    const id = mine?.deploy || deployId;
    if (id) return list.find((d) => d.id === id);
    if (mine?.pending) return undefined;
    const d = list.find((x) => x.kind === "install" && (!to || x.version === to));
    if (d) deployId = d.id;
    return d;
  }

  // Every read answers: a host that is down is a result, not an error.
  let last = $state<PowerStatus | undefined>();
  let deploy = $state<CoreDeploy | undefined>();
  let probeAbort: AbortController | undefined;
  async function fetchDeploys(signal: AbortSignal | undefined) {
    const t = withTimeout(signal, probeTimeout);
    try {
      return await call(api.GET("/system-updates/deploys", { signal: t.signal, cache: "no-store" }));
    } finally {
      t.clear();
    }
  }
  const read = createQuery(() => ({
    queryKey: keys.powerFollow,
    queryFn: async ({ signal }) => {
      const following = installs && !past;
      const abort = new AbortController();
      const onCancel = () => abort.abort(signal.reason);
      if (signal.aborted) abort.abort(signal.reason);
      else signal.addEventListener("abort", onCancel, { once: true });
      probeAbort = abort;
      let p: PromiseSettledResult<PowerStatus>;
      let d: PromiseSettledResult<CoreDeploy[] | undefined>;
      try {
        [p, d] = await Promise.allSettled([
          fetchPower({ signal: abort.signal, timeoutMs: probeTimeout }),
          following ? fetchDeploys(abort.signal) : Promise.resolve(undefined),
        ]);
      } finally {
        signal.removeEventListener("abort", onCancel);
        if (probeAbort === abort) probeAbort = undefined;
      }
      if (p.status === "rejected" || !p.value || typeof p.value.boot_id !== "string" || !p.value.boot_id) {
        if (!following) wentDown();
        return { reachable: false, status: undefined };
      }
      const s = p.value;
      const ours = s.boot_id === from || !from;
      if (d.status === "fulfilled" && d.value) deploy = pick(d.value) ?? deploy;
      if (ours && (deploy?.result === "healthy" || (s.phase !== "idle" && s.phase !== "failed"))) pastInstall();
      if (s.phase === "going_down" && ours) ready();
      if (ours) last = s;
      return { reachable: true, status: s };
    },
    refetchInterval: poll.countdown,
    refetchIntervalInBackground: true,
    networkMode: "always",
    retry: false,
    gcTime: 0,
  }));

  let now = $state(Date.now());
  $effect(() => {
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(t);
  });

  // When a background tab or sleeping phone wakes, abort any stalled probe
  // from before sleep and check the host right away.
  $effect(() => {
    let retryTimer: ReturnType<typeof setTimeout> | undefined;
    const triggerProbe = () => {
      now = Date.now();
      if (untrack(() => isBack)) return;
      if (probeAbort) {
        probeAbort.abort();
        clearTimeout(retryTimer);
        retryTimer = setTimeout(() => {
          if (!untrack(() => isBack)) void read.refetch({ cancelRefetch: true });
        }, 0);
      } else {
        void read.refetch({ cancelRefetch: true });
      }
    };
    const wake = () => {
      if (document.visibilityState === "hidden") return;
      triggerProbe();
    };
    document.addEventListener("visibilitychange", wake);
    window.addEventListener("focus", wake);
    window.addEventListener("pageshow", wake);
    window.addEventListener("online", triggerProbe);
    return () => {
      clearTimeout(retryTimer);
      document.removeEventListener("visibilitychange", wake);
      window.removeEventListener("focus", wake);
      window.removeEventListener("pageshow", wake);
      window.removeEventListener("online", triggerProbe);
    };
  });

  const reachable = $derived(read.data?.reachable ?? false);
  const expected = $derived(last?.expected_seconds ?? 120);
  const view = $derived(
    powerView({
      action,
      from,
      status: read.data?.status ?? last,
      reachable,
      checked: read.data !== undefined,
      downSince,
      now,
      expected,
      start: mine,
      install: installs ? { deploy, past } : undefined,
    }),
  );
  // The steps stay on the page once the host is gone.
  const steps = $derived(view.stage === "back" || view.steps.length === 0 ? (last?.steps ?? []) : view.steps);
  const tm = $derived(timer(view, { since, downSince, now, expected }));
  const ended = $derived(stuck(view.stage));
  const settled = $derived(ended || view.stage === "back" || view.stage === "off");

  // The overall bar never goes back.
  let top = 0;
  const peak = $derived.by(() => (top = Math.max(top, view.share)));

  // The host's name and the version it runs now, from what the pages before
  // already read; and once it is back, the version it came back on.
  const host = createQuery(() => ({ queryKey: hostKeys.settings, queryFn: fetchHostSettings, retry: false, staleTime: Infinity }));
  const image = createQuery(() => ({
    queryKey: keys.image,
    queryFn: () => call(api.GET("/system-updates/image")),
    enabled: !!to,
    retry: false,
    staleTime: Infinity,
  }));
  const isBack = $derived(view.stage === "back");
  const after = createQuery(() => ({
    queryKey: keys.imageAfter(from),
    queryFn: () => call(api.GET("/system-updates/image")),
    enabled: !!to && isBack,
    retry: false,
  }));
  const was = $derived(image.data && image.data.booted !== to ? image.data.booted : "");
  const landed = $derived(after.data?.booted ?? "");
  const rows = $derived(
    phaseRows({
      action,
      stage: view.stage,
      phase: last?.phase,
      sawReady,
      steps,
      install: installs ? { deploy, past, reachable } : undefined,
      to: landed || to,
    }),
  );

  // Back: a full load, so an update's new dashboard is the one that runs.
  // An update ends on the overview, which says the version it runs. The
  // demo keeps its made-up host only while the page is not reloaded.
  const next = $derived(to ? `/?updated=${encodeURIComponent(to)}${was ? `&from=${encodeURIComponent(was)}` : ""}` : back);
  $effect(() => {
    if (!isBack) return;
    const t = setTimeout(() => {
      const dest = untrack(() => next);
      if (DEMO) void goto(dest, { replaceState: true });
      else location.replace(dest);
    }, 2500);
    return () => clearTimeout(t);
  });

  // Force stop: kill what a slow stack waits for, rather than wait for
  // systemd's timeout.
  let forcing = $state<string | undefined>();
  let forceError = $state("");
  async function forceStop(stack: string) {
    forcing = stack;
    forceError = "";
    try {
      await call(api.POST("/system/power/force-stop", { body: { stack } }));
    } catch (e) {
      forceError = describe(e);
    } finally {
      forcing = undefined;
    }
  }

  const title = $derived(titleOf(view.stage, action, installs && !past));
  const line = $derived(
    {
      starting: "Starting.",
      refused: view.error,
      installing: reachable ? `Installing ${to}.` : "Restarting the daemon.",
      install_failed: view.error,
      stopping: last?.phase === "stopping_backups" ? "Stopping the backups before the stacks and pools." : "Stopping the stacks and unmounting the pools.",
      failed: view.error,
      ready: action === "reboot" ? "Ready. Rebooting now." : "Ready. Powering off now.",
      down: "The host is offline while it reboots.",
      late: "The reboot is taking longer than usual. The page is still checking.",
      back: landed && to && landed !== to ? `Back on ${landed}; ${to} did not start.` : landed ? `Back on ${landed}.` : "The host is back.",
      off: "Off. Start it again with its power button.",
    }[view.stage],
  );
</script>

<svelte:head><title>{title} · Homelab-ngx</title></svelte:head>

<header class="text-center">
  {#if host.data?.host.hostname}<p class="text-xs text-muted">{host.data.host.hostname}</p>{/if}
  <h1 class={["text-xl font-semibold", view.stage === "late" ? "text-warn" : "text-core"]}>{title}</h1>
  {#if to}<p class="mt-0.5 text-muted tabular-nums">{was ? `${was} → ` : ""}{to}</p>{/if}
</header>

<section class="card card-timer mt-6 grid gap-5" aria-label="{title} progress">
  <div class="flex items-end justify-between gap-3">
    <p class="flex items-baseline gap-2" aria-hidden="true">
      <span class="text-4xl font-semibold tracking-tight tabular-nums">{tm.value}</span>
      <span class="text-xs text-muted">{tm.label}</span>
    </p>
    <p class="text-muted tabular-nums" aria-hidden="true">{Math.round(peak * 100)}%</p>
  </div>

  <div class="-mt-2">
    <ProgressBar
      value={peak}
      label={title}
      tall
      tone={ended ? "bad" : view.stage === "back" ? "ok" : "accent"}
      moving={!settled}
      late={view.stage === "late"}
    />
  </div>

  {#if ended}
    <div role="alert" class="grid gap-2 rounded-md bg-bad-soft px-3 py-2 text-bad">
      <p>{line}</p>
      {#if view.stage === "install_failed" && deploy?.reason}
        <pre class="max-h-40 overflow-auto font-mono text-xs whitespace-pre-wrap">{deploy.reason}</pre>
      {/if}
    </div>
    <div class="flex justify-end"><a class="btn" href={back}>Go Back</a></div>
  {:else}
    <p role="status" class="text-center">{line}</p>
  {/if}
</section>

<section class="card mt-4 py-1.5" aria-label="Steps">
  <StepBars {rows} onforce={forceStop} {forcing} />
  {#if forceError}<p role="alert" class="py-1.5 text-sm text-bad">{forceError}</p>{/if}
</section>
