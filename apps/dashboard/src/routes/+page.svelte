<script lang="ts">
  import { createQuery, keepPreviousData } from "@tanstack/svelte-query";
  import { Archive, Check, ChevronRight, Globe, HardDrive, Layers } from "@lucide/svelte";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { keys, poll, stacksQuery } from "#lib/api/queries.ts";
  import Chart from "#lib/components/Chart.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill, { type Tone } from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import UpdatedDialog from "#lib/components/core/UpdatedDialog.svelte";
  import { backupKeys, type Backup, type Destination } from "#lib/backups.ts";
  import { bytes } from "#lib/format.ts";
  import { fetchHostSettings, hostKeys } from "#lib/host.ts";
  import { offersRestore, RESTORE_HREF, setupChecklist, type SetupStepId } from "#lib/overview.ts";
  import { profileMarks } from "#lib/power-meter.ts";
  import { watts } from "#lib/power-profile.ts";
  import { LiveMetrics } from "#lib/live-metrics.svelte.ts";
  import {
    assignStackHues,
    byScope,
    CORE_HUE,
    latest,
    mood,
    PAIR_HUES,
    PARTS,
    powerStat,
    stackTableRows,
    statOrNone,
    summaryRange,
    topStacks,
    type Frames,
    type Line,
    type Mood,
    type Resource,
    type Summary,
  } from "#lib/metrics.ts";
  import { stackTitles } from "#lib/stacks.ts";
  import { fullness, poolsSummary } from "#lib/storage.ts";

  const SETUP_STEP: Record<SetupStepId, { label: string; summary: string; Icon: typeof HardDrive }> = {
    storage: {
      label: "Create a Storage Pool",
      summary: "Combine spare disks into a Pool or Cache for app data.",
      Icon: HardDrive,
    },
    remote: {
      label: "Set Up a Domain or VPN",
      summary: "Add a domain for HTTPS routes or enable Tailscale or WireGuard.",
      Icon: Globe,
    },
    stack: {
      label: "Add a Stack",
      summary: "Install a service stack from the marketplace or a Git repository.",
      Icon: Layers,
    },
    backup: {
      label: "Configure a Backup",
      summary: "Schedule backups of stack data and Server Settings to a destination.",
      Icon: Archive,
    },
  };

  type Range = "live" | "24h" | "7d" | "30d";
  const RANGES: { id: Range; label: string; ariaLabel: string }[] = [
    { id: "live", label: "Live", ariaLabel: "Live" },
    { id: "24h", label: "24h", ariaLabel: "24 Hours" },
    { id: "7d", label: "7d", ariaLabel: "7 Days" },
    { id: "30d", label: "30d", ariaLabel: "30 Days" },
  ];
  let range = $state<Range>("live");

  type Tab = "compute" | "io" | "thermals";
  const TABS: { id: Tab; label: string }[] = [
    { id: "compute", label: "Compute & Stacks" },
    { id: "io", label: "Disks & Network" },
    { id: "thermals", label: "Thermals & Power" },
  ];
  let activeTab = $state<Tab>("compute");
  let tabEls = $state<Record<Tab, HTMLButtonElement | null>>({
    compute: null,
    io: null,
    thermals: null,
  });

  function onTabKeydown(e: KeyboardEvent) {
    const idx = TABS.findIndex((t) => t.id === activeTab);
    let nextIdx: number | null = null;
    if (e.key === "ArrowRight") nextIdx = (idx + 1) % TABS.length;
    else if (e.key === "ArrowLeft") nextIdx = (idx - 1 + TABS.length) % TABS.length;
    else if (e.key === "Home") nextIdx = 0;
    else if (e.key === "End") nextIdx = TABS.length - 1;
    if (nextIdx === null) return;
    e.preventDefault();
    const next = TABS[nextIdx]!.id;
    activeTab = next;
    tabEls[next]?.focus();
  }

  // The live stream runs while the page is visible, whatever the range: the
  // figures at the top are always "now".
  const live = new LiveMetrics();
  $effect(() => {
    const sync = () => (document.hidden ? live.close() : live.open());
    sync();
    document.addEventListener("visibilitychange", sync);
    return () => {
      document.removeEventListener("visibilitychange", sync);
      live.close();
    };
  });

  const history = createQuery(() => ({
    queryKey: keys.metricsHistory(range),
    queryFn: () =>
      call<Schema<"MetricsHistory">>(
        api.GET("/metrics/history", { params: { query: { range: range === "live" ? "24h" : range } } }),
      ),
    enabled: range !== "live",
    refetchInterval: poll.slow,
    placeholderData: keepPreviousData,
  }));
  // Totals and averages over the selected span; Live reads the last 24 hours.
  const summary = createQuery(() => ({
    queryKey: keys.metricsSummary(summaryRange(range)),
    queryFn: () => call<Summary>(api.GET("/metrics/summary", { params: { query: { range: summaryRange(range) } } })),
    refetchInterval: poll.slow,
    placeholderData: keepPreviousData,
  }));
  const netRx = $derived(summary.data?.net_rx ?? undefined);
  const netTx = $derived(summary.data?.net_tx ?? undefined);
  const tempStats = $derived(
    [
      { label: "CPU", stat: statOrNone(summary.data?.temp_cpu) },
      { label: "System Disk", stat: statOrNone(summary.data?.temp_disk) },
    ].filter((t) => t.stat !== undefined),
  );
  const power = $derived(powerStat(summary.data));
  const stacks = createQuery(() => stacksQuery());
  const storage = createQuery(() => ({
    queryKey: keys.storage,
    queryFn: () => call<Schema<"StorageStatus">>(api.GET("/storage")),
    refetchInterval: poll.slow,
  }));
  const hostSettings = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
    refetchInterval: poll.slow,
  }));
  const backups = createQuery(() => ({
    queryKey: backupKeys.list,
    queryFn: () => call<Backup[]>(api.GET("/backups")),
    refetchInterval: poll.slow,
  }));
  const destinations = createQuery(() => ({
    queryKey: backupKeys.destinations,
    queryFn: () => call<Destination[]>(api.GET("/backup-destinations")),
    refetchInterval: poll.slow,
  }));

  const ONBOARDING_KEY = "homelab.onboarding.dismissed";
  let onboardingDismissed = $state(readDismissed());
  function readDismissed(): boolean {
    try {
      return localStorage.getItem(ONBOARDING_KEY) === "1";
    } catch {
      return false;
    }
  }
  function dismissOnboarding() {
    onboardingDismissed = true;
    try {
      localStorage.setItem(ONBOARDING_KEY, "1");
    } catch {
      // A private window keeps dismissal for this load only.
    }
  }

  // A fresh server, or one rebuilt after a loss, can start from a backup.
  const restore = $derived(offersRestore({ stacks: stacks.data, destinations: destinations.data }));

  const checklist = $derived(
    onboardingDismissed
      ? []
      : setupChecklist({
          storage: storage.data,
          host: hostSettings.data,
          stacks: stacks.data,
          backups: backups.data,
        }),
  );
  const checklistDone = $derived(checklist.filter((s) => s.done).length);

  const now = $derived(live.frames);
  const shown: Frames | undefined = $derived(range === "live" ? live.frames : history.data?.frames);
  const reloading = $derived(range !== "live" && history.isPlaceholderData);

  // Each chart independently picks the top 6 running/sampled stacks by usage;
  // stacks appearing in both charts share the same colour.
  const cpuHues = $derived(shown ? assignStackHues(topStacks(shown, "cpu")) : new Map());
  const memHues = $derived(shown ? assignStackHues(topStacks(shown, "memory"), cpuHues) : new Map());
  const liveCpuHues = $derived(assignStackHues(topStacks(now, "cpu")));
  const liveTableHues = $derived.by(() => {
    const m = new Map(assignStackHues(topStacks(now, "memory"), liveCpuHues));
    for (const [k, v] of liveCpuHues) m.set(k, v);
    return m;
  });

  const title = $derived(stackTitles(stacks.data));

  const cores = $derived(live.info?.cores ?? 0);
  const memTotal = $derived(live.info?.memory_total ?? 0);
  const system = $derived(live.info?.model.trim() ?? "");
  const cpuNow = $derived(latest(now.host.cpu));
  const memNow = $derived(latest(now.host.memory));
  const tempCpu = $derived(latest(now.temp_cpu));
  const powerCpu = $derived(latest(now.power_cpu));
  const powerWall = $derived(latest(now.power_wall));
  const hasPower = $derived(powerWall !== undefined || powerCpu !== undefined);
  const tempDisk = $derived(latest(now.temp_disk));
  const storageSummary = $derived(poolsSummary(storage.data?.pools ?? []));

  const health = $derived(mood(now));
  const MOOD: Record<Mood, { tone: Tone; word: string }> = {
    idle: { tone: "ok", word: "Idle" },
    light: { tone: "ok", word: "Light load" },
    medium: { tone: "warn", word: "Medium load" },
    heavy: { tone: "bad", word: "Heavy load" },
  };
  const WAITS: Record<Resource, string> = { cpu: "CPU Wait", memory: "Memory Wait", disks: "Disk Wait" };
  const line = $derived.by(() => {
    if (!health) return live.connected ? "Collecting readings…" : "Connecting…";
    if (health.mood === "idle" || health.mood === "light") return "";
    return `${health.waits ? WAITS[health.waits] : "CPU Usage"} ${pct(health.share)}`;
  });

  const pct = (v: number) => (v > 0 && v < 0.1 ? "<0.1%" : v < 10 ? `${v.toFixed(1)}%` : `${Math.round(v)}%`);
  const rate = (v: number) => `${bytes(v)}/s`;
  const degrees = (v: number) => `${Math.round(v)} °C`;

  const two = (a: string, av: (number | null)[], b: string, bv: (number | null)[]): Line[] => [
    { label: a, hue: PAIR_HUES[0]!, values: av },
    { label: b, hue: PAIR_HUES[1]!, values: bv },
  ];
  const any = (vs: (number | null)[]) => vs.some((v) => v !== null);
  /** The meter's line and the CPU package's, each only where it has readings. */
  const powerLines = (f: Frames) => two("Wall", f.power_wall, "CPU", f.power_cpu).filter((l) => any(l.values));
  const shownPowerLines = $derived(shown ? powerLines(shown) : []);

  /** Core's parts fold into one row above the running stacks. */
  const parts = $derived(
    PARTS.map((p) => ({
      key: p.key,
      label: p.short,
      hue: p.hue,
      cpu: latest(now[p.key].cpu),
      memory: latest(now[p.key].memory),
    })),
  );
  const stackRows = $derived(stackTableRows(now, liveTableHues, stacks.data, title));
  const total = (vs: (number | undefined)[]) =>
    vs.some((v) => v !== undefined) ? vs.reduce<number>((t, v) => t + (v ?? 0), 0) : undefined;
  const core = $derived({ cpu: total(parts.map((p) => p.cpu)), memory: total(parts.map((p) => p.memory)) });
  let coreOpen = $state(false);
</script>

<svelte:head><title>Overview · Homelab-ngx</title></svelte:head>

<UpdatedDialog />

<div class="flex flex-wrap items-start justify-between gap-3 sm:items-end">
  <div>
    <div class="flex flex-wrap items-center gap-2">
      <h1 class="text-2xl md:text-3xl font-semibold tracking-tight">Overview</h1>
      {#if health}
        {#if health.mood === "idle"}
          <span class="inline-flex items-center" title="Idle">
            <StatusMark tone="ok" />
            <span class="sr-only">Idle</span>
          </span>
        {:else}
          <Pill tone={MOOD[health.mood].tone}>{MOOD[health.mood].word}</Pill>
        {/if}
      {/if}
    </div>
    {#if line}<p class="mt-0.5 text-muted">{line}</p>{/if}
    {#if system}<p class="mt-0.5 text-xs text-muted">System <span class="text-fg">{system}</span></p>{/if}
  </div>

  <div class="flex shrink-0 flex-col items-start gap-1 sm:items-end">
    <div role="group" aria-label="Time range" class="inline-flex h-8 shrink-0 overflow-hidden rounded-md border border-line bg-surface">
      {#each RANGES as r, i (r.id)}
        <button
          type="button"
          class="btn h-full rounded-none border-y-0 border-r-0 px-3 py-0 text-xs focus-visible:-outline-offset-2 {i === 0 ? 'border-l-0' : ''} {range === r.id ? 'bg-accent-soft text-accent hover:bg-accent-soft' : ''}"
          aria-pressed={range === r.id}
          aria-label={r.ariaLabel}
          title={r.ariaLabel}
          onclick={() => (range = r.id)}
        >
          {r.label}
        </button>
      {/each}
    </div>
    <p class="text-xs text-muted tabular-nums">
      {#if range === "live"}
        Span <span class="text-fg">15 min</span> <span aria-hidden="true">·</span> Totals <span class="text-fg">24 h</span>
      {:else}
        Interval <span class="text-fg">{range === "24h" ? "1 min" : range === "7d" ? "5 min" : "30 min"}</span>
      {/if}
    </p>
  </div>
</div>

<section
  aria-label="Now"
  class="card-figures mt-4 grid grid-cols-2 overflow-hidden rounded-lg border border-line bg-surface md:grid-cols-4 {hasPower ? 'lg:grid-cols-5' : ''}"
>
  <div class="px-4 py-3.5">
    <p class="label">CPU</p>
    <p class="mt-1 text-xl font-semibold tabular-nums md:text-2xl">{cpuNow === undefined ? "–" : pct(cpuNow)}</p>
    {#if cores}<p class="mt-1 text-xs text-muted tabular-nums">of {cores} cores</p>{/if}
  </div>

  <div class="border-l border-line px-4 py-3.5">
    <p class="label">Memory</p>
    <p class="mt-1 text-xl font-semibold tabular-nums md:text-2xl">{memNow === undefined ? "–" : bytes(memNow)}</p>
    {#if memTotal}<p class="mt-1 text-xs text-muted tabular-nums">of {bytes(memTotal)}</p>{/if}
  </div>

  <div class="border-t border-line px-4 py-3.5 md:border-t-0 md:border-l">
    <p class="label">Temperature</p>
    <p class="mt-1 text-xl font-semibold tabular-nums md:text-2xl">{tempCpu === undefined ? "–" : degrees(tempCpu)}</p>
    <p class="mt-1 text-xs text-muted">CPU</p>
    {#if tempDisk !== undefined}
      <p class="text-xs text-muted">System Disk <span class="tabular-nums text-fg">{degrees(tempDisk)}</span></p>
    {/if}
  </div>

  {#if hasPower}
    <a
      class="group block border-t border-l border-line px-4 py-3.5 transition-colors hover:bg-sunken/60 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent md:border-t-0"
      href="/settings/performance"
    >
      <p class="flex items-center justify-between gap-2">
        <span class="label">Power</span>
        <ChevronRight class="size-3.5 shrink-0 text-muted transition-colors group-hover:text-fg" aria-hidden="true" />
      </p>
      <p class="mt-1 text-xl font-semibold tabular-nums md:text-2xl">{watts(powerWall ?? powerCpu)}</p>
      <p class="mt-1 text-xs text-muted">{powerWall === undefined ? "CPU Package" : "Wall"}</p>
      {#if powerWall !== undefined && powerCpu !== undefined}
        <p class="text-xs text-muted">CPU <span class="tabular-nums text-fg">{watts(powerCpu)}</span></p>
      {/if}
    </a>
  {/if}

  <a
    class="group block border-t border-line px-4 py-3.5 transition-colors hover:bg-sunken/60 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {hasPower ? 'col-span-2 md:col-span-4 lg:col-span-1 lg:border-t-0 lg:border-l' : 'border-l md:border-t-0'}"
    href="/storage"
  >
    <p class="flex items-center justify-between gap-2">
      <span class="label">Storage</span>
      <ChevronRight class="size-3.5 shrink-0 text-muted transition-colors group-hover:text-fg" aria-hidden="true" />
    </p>
    {#if storageSummary}
      {@const sTone = fullness(storageSummary.maxPercent)}
      {@const pctUsed = Math.min(100, Math.max(0, storageSummary.percent))}
      <p class="mt-1 text-xl font-semibold tabular-nums md:text-2xl {sTone === 'bad' ? 'text-bad' : sTone === 'warn' ? 'text-warn' : ''}">
        {Math.round(storageSummary.percent)}%<span class="sr-only"> used</span>
      </p>
      <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-sunken" aria-hidden="true">
        <div
          class="h-full rounded-full {sTone === 'bad' ? 'bg-bad' : sTone === 'warn' ? 'bg-warn' : 'bg-accent'}"
          style:width="{pctUsed}%"
        ></div>
      </div>
      <p class="mt-1.5 text-xs text-muted tabular-nums">
        <span class="text-fg">{bytes(storageSummary.used)}</span> of {bytes(storageSummary.total)}
      </p>
    {:else}
      <p class="mt-1 text-xl font-semibold tabular-nums text-muted md:text-2xl">–</p>
      <p class="mt-1 text-xs text-muted">
        {storage.isPending ? "" : storage.data?.pools.some((p) => p.state === "mounted") ? "The size is not available." : "No pool is mounted."}
      </p>
    {/if}
  </a>
</section>

{#if restore}
  <section aria-label="Restore from a Backup" class="card mt-4 flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="font-semibold">Restore from a Backup</h2>
      <p class="mt-0.5 text-muted">Open an earlier server's backup with its recovery kit, then pick the stacks to bring back.</p>
    </div>
    <a href={RESTORE_HREF} class="btn">Restore from a Backup</a>
  </section>
{/if}

{#if checklist.length > 0}
  <section aria-label="Get Started" class="mt-4 overflow-hidden rounded-lg border border-line bg-surface">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line px-4 py-2.5">
      <div class="flex items-baseline gap-2.5">
        <h2 class="font-semibold">Get Started</h2>
        <span class="text-xs text-muted tabular-nums">{checklistDone} of {checklist.length} done</span>
      </div>
      <button type="button" class="btn btn-sm" onclick={dismissOnboarding}>Dismiss</button>
    </div>
    <ol class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4">
      {#each checklist as step, i (step.id)}
        {@const meta = SETUP_STEP[step.id]}
        <li
          class="flex border-line {i > 0 ? 'border-t' : ''} {i === 1 ? 'sm:border-t-0' : ''} {i % 2 === 1 ? 'sm:border-l' : ''} {i >= 2 ? 'lg:border-t-0 lg:border-l' : ''}"
        >
          <a
            href={step.href}
            class="group flex flex-1 flex-col p-4 transition-colors hover:bg-sunken/60 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
          >
            <div class="flex items-center justify-between gap-2">
              <meta.Icon class="size-4 shrink-0 {step.done ? 'text-ok' : 'text-muted'}" aria-hidden="true" />
              {#if step.done}
                <span class="inline-flex items-center gap-1 text-xs text-ok">
                  <Check class="size-3.5 shrink-0" aria-hidden="true" />Done
                </span>
              {:else}
                <ChevronRight class="size-3.5 shrink-0 text-muted transition-colors group-hover:text-fg" aria-hidden="true" />
              {/if}
            </div>
            <h3 class="mt-2.5 font-semibold {step.done ? 'text-muted line-through' : 'text-fg'}">
              {i + 1}. {meta.label}
            </h3>
            <p class="mt-1 text-xs text-muted">{meta.summary}</p>
          </a>
        </li>
      {/each}
    </ol>
  </section>
{/if}

<div class="mt-5 border-b border-line">
  <div role="tablist" aria-label="Overview sections" class="tab-strip -mb-px flex min-w-0 items-center gap-5">
  {#each TABS as t (t.id)}
    <button
      bind:this={tabEls[t.id]}
      id="tab-{t.id}"
      type="button"
      role="tab"
      aria-selected={activeTab === t.id}
      aria-controls="panel-{t.id}"
      tabindex={activeTab === t.id ? 0 : -1}
      onclick={() => (activeTab = t.id)}
      onkeydown={onTabKeydown}
      class="inline-flex shrink-0 items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === t.id
        ? 'border-accent text-accent'
        : 'border-transparent text-muted hover:text-fg'}"
    >
      {t.label}
    </button>
  {/each}
  </div>
</div>

{#if history.error && range !== "live"}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(history.error)}</p>
{/if}

{#if activeTab === "compute"}
  <div id="panel-compute" role="tabpanel" aria-labelledby="tab-compute" class="mt-4 flex flex-col gap-5">
    {#if shown && shown.at.length > 1}
      <div class="grid grid-cols-1 gap-4 md:grid-cols-2 {reloading ? 'opacity-60' : ''}">
        <section class="card card-compact min-w-0">
          <h2 class="font-semibold">CPU Usage</h2>
          <Chart at={shown.at} lines={byScope(shown, "cpu", cpuHues, title)} stacked format={pct} floor={5} ceiling={100} sync="overview" label="CPU usage by stack" />
        </section>
        <section class="card card-compact min-w-0">
          <h2 class="font-semibold">Memory</h2>
          <Chart
            at={shown.at}
            lines={byScope(shown, "memory", memHues, title)}
            stacked
            format={bytes}
            floor={1e9}
            ceiling={memTotal || undefined}
            sync="overview"
            label="Memory use by stack"
          />
        </section>
      </div>
    {:else if range !== "live" && history.isPending}
      <p class="text-muted">Loading…</p>
    {:else if range !== "live"}
      <div class="card text-center text-muted">No readings are stored for this range.</div>
    {/if}

    {#if stackRows.length > 0 || core.cpu !== undefined || core.memory !== undefined}
      <section aria-labelledby="who">
        <h2 id="who" class="font-semibold">Now, by Stack</h2>
        <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full table-fixed border-collapse text-left tabular-nums">
            <thead class="bg-sunken">
              <tr>
                <th scope="col" class="label px-3 py-2">Stack</th>
                <th scope="col" class="label w-20 px-3 py-2 text-right whitespace-nowrap sm:w-24 lg:w-28">CPU</th>
                <th scope="col" class="label w-24 px-3 py-2 text-right whitespace-nowrap sm:w-28 lg:w-32">Memory</th>
                <th scope="col" class="label px-3 py-2 text-right whitespace-nowrap max-md:hidden md:w-32 lg:w-36">Received</th>
                <th scope="col" class="label px-3 py-2 text-right whitespace-nowrap max-md:hidden md:w-32 lg:w-36">Sent</th>
              </tr>
            </thead>
            <tbody>
              <tr class="border-t border-line">
                <td class="px-3 py-2">
                  <span class="flex min-w-0 items-center gap-2">
                    <span aria-hidden="true" class="swatch size-2.5 shrink-0 rounded-full" style:--light={CORE_HUE.light} style:--dark={CORE_HUE.dark}></span>
                    <button
                      type="button"
                      class="inline-flex min-w-0 items-center gap-1.5 rounded-sm hover:text-core focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-core"
                      aria-expanded={coreOpen}
                      aria-controls={PARTS.map((p) => `part-${p.key}`).join(" ")}
                      onclick={() => (coreOpen = !coreOpen)}
                    >
                      <span class="truncate">System</span>
                      <ChevronRight class="size-3.5 shrink-0 text-muted transition-transform {coreOpen ? 'rotate-90' : ''}" aria-hidden="true" />
                    </button>
                  </span>
                </td>
                <td class="px-3 py-2 text-right whitespace-nowrap">{core.cpu === undefined ? "–" : pct(core.cpu)}</td>
                <td class="px-3 py-2 text-right whitespace-nowrap">{core.memory === undefined ? "–" : bytes(core.memory)}</td>
                <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden">–</td>
                <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden">–</td>
              </tr>
              {#each parts as r (r.key)}
                <tr id="part-{r.key}" class="border-t border-line bg-sunken" hidden={!coreOpen}>
                  <td class="py-1.5 pr-3 pl-8">
                    <span class="flex min-w-0 items-center gap-2">
                      <span aria-hidden="true" class="swatch size-2 shrink-0 rounded-full" style:--light={r.hue.light} style:--dark={r.hue.dark}></span>
                      <span class="truncate">{r.label}</span>
                    </span>
                  </td>
                  <td class="px-3 py-1.5 text-right whitespace-nowrap">{r.cpu === undefined ? "–" : pct(r.cpu)}</td>
                  <td class="px-3 py-1.5 text-right whitespace-nowrap">{r.memory === undefined ? "–" : bytes(r.memory)}</td>
                  <td class="px-3 py-1.5 text-right whitespace-nowrap max-md:hidden">–</td>
                  <td class="px-3 py-1.5 text-right whitespace-nowrap max-md:hidden">–</td>
                </tr>
              {/each}
              {#each stackRows as r (r.name)}
                <tr class="border-t border-line">
                  <td class="px-3 py-2">
                    <span class="flex min-w-0 items-center gap-2">
                      <span aria-hidden="true" class="swatch size-2.5 shrink-0 rounded-full" style:--light={r.hue.light} style:--dark={r.hue.dark}></span>
                      <a class="link min-w-0 truncate" href={r.href} title={r.label}>{r.label}</a>
                    </span>
                  </td>
                  <td class="px-3 py-2 text-right whitespace-nowrap">{r.cpu === undefined ? "–" : pct(r.cpu)}</td>
                  <td class="px-3 py-2 text-right whitespace-nowrap">{r.memory === undefined ? "–" : bytes(r.memory)}</td>
                  <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden">{r.rx === undefined ? "–" : rate(r.rx)}</td>
                  <td class="px-3 py-2 text-right whitespace-nowrap max-md:hidden">{r.tx === undefined ? "–" : rate(r.tx)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/if}
  </div>
{:else if activeTab === "io"}
  <div id="panel-io" role="tabpanel" aria-labelledby="tab-io" class="mt-4">
    {#if shown && shown.at.length > 1}
      <div class="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3 {reloading ? 'opacity-60' : ''}">
        <section class="card card-compact min-w-0">
          <h2 class="font-semibold">
            <Help label="Waiting">
              Share of the time some work waited for CPU, memory or disks. Short spikes are normal; a line that stays up means
              the host is short of that resource.
            </Help>
          </h2>
          <Chart
            at={shown.at}
            lines={[...two("CPU", shown.host.pressure_cpu, "Memory", shown.host.pressure_memory), { label: "Disks", hue: PAIR_HUES[2]!, values: shown.host.pressure_io }]}
            format={pct}
            floor={5}
            ceiling={100}
            sync="overview"
            label="Time spent waiting for CPU, memory and disks"
          />
        </section>
        <section class="card card-compact min-w-0">
          <h2 class="font-semibold">Disks</h2>
          <Chart at={shown.at} lines={two("Read", shown.host.disk_read, "Written", shown.host.disk_write)} format={rate} floor={1e6} sync="overview" label="Disk reads and writes" />
        </section>
        <section class="card card-compact min-w-0 md:col-span-2 xl:col-span-1">
          <div class="flex flex-wrap items-baseline justify-between gap-x-3">
            <h2 class="font-semibold">Network</h2>
            {#if netRx !== undefined || netTx !== undefined}
              <dl class="grid grid-cols-[auto_auto] gap-x-3 text-xs text-muted" aria-label="Network totals">
                <div class="col-span-2 grid grid-cols-subgrid"><dt>Received</dt><dd class="text-right tabular-nums text-fg">{bytes(netRx ?? 0)}</dd></div>
                <div class="col-span-2 grid grid-cols-subgrid"><dt>Sent</dt><dd class="text-right tabular-nums text-fg">{bytes(netTx ?? 0)}</dd></div>
              </dl>
            {/if}
          </div>
          <Chart at={shown.at} lines={two("Received", shown.host.net_rx, "Sent", shown.host.net_tx)} format={rate} floor={1e5} sync="overview" label="Network traffic" />
        </section>
      </div>
    {:else if range !== "live" && history.isPending}
      <p class="text-muted">Loading…</p>
    {:else if range !== "live"}
      <div class="card text-center text-muted">No readings are stored for this range.</div>
    {/if}
  </div>
{:else}
  <div id="panel-thermals" role="tabpanel" aria-labelledby="tab-thermals" class="mt-4">
    {#if shown && shown.at.length > 1}
      <div class="grid grid-cols-1 gap-4 md:grid-cols-2 {reloading ? 'opacity-60' : ''}">
        <section class="card card-compact min-w-0">
          <div class="flex flex-wrap items-baseline justify-between gap-x-3">
            <h2 class="font-semibold">Temperature</h2>
            {#if tempStats.length}
              <dl class="grid grid-cols-[auto_auto_auto] gap-x-3 text-xs text-muted" aria-label="Temperature over the span">
                {#each tempStats as t (t.label)}
                  <div class="col-span-3 grid grid-cols-subgrid">
                    <dt>{t.label}</dt>
                    <dd class="tabular-nums">Average <span class="text-fg">{degrees(t.stat?.avg ?? 0)}</span></dd>
                    <dd class="tabular-nums">P99 {degrees(t.stat?.p99 ?? 0)}</dd>
                  </div>
                {/each}
              </dl>
            {/if}
          </div>
          <Chart at={shown.at} lines={two("CPU", shown.temp_cpu, "System Disk", shown.temp_disk)} format={degrees} floor={60} sync="overview" label="Temperatures" />
        </section>
        {#if shownPowerLines.length > 0}
          <section class="card card-compact min-w-0">
            <div class="flex flex-wrap items-baseline justify-between gap-x-3">
              <h2 class="font-semibold">Power</h2>
              {#if power}
                <dl class="flex gap-x-3 text-xs text-muted" aria-label="{power.source === 'wall' ? 'Wall' : 'CPU'} power over the span">
                  <div class="flex gap-1"><dt>Average</dt><dd class="tabular-nums text-fg">{watts(power.stat.avg)}</dd></div>
                  <div class="flex gap-1"><dt>P99</dt><dd class="tabular-nums">{watts(power.stat.p99)}</dd></div>
                </dl>
              {/if}
            </div>
            <Chart
              at={shown.at}
              lines={shownPowerLines}
              format={watts}
              floor={10}
              marks={range === "live" ? [] : profileMarks(history.data?.profile_changes)}
              sync="overview"
              label="Power draw"
            />
          </section>
        {/if}
      </div>
    {:else if range !== "live" && history.isPending}
      <p class="text-muted">Loading…</p>
    {:else if range !== "live"}
      <div class="card text-center text-muted">No readings are stored for this range.</div>
    {/if}
  </div>
{/if}

<style>
  .swatch {
    background: var(--light);
  }
  :global(.dark) .swatch {
    background: var(--dark);
  }
</style>
