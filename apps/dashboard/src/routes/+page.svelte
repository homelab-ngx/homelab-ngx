<script lang="ts">
  import { createQuery, keepPreviousData, useQueryClient } from "@tanstack/svelte-query";
  import { Check, ChevronRight } from "@lucide/svelte";
  import { api, call, describe, type Schema, type ServiceInfo } from "#lib/api/client.ts";
  import { keys, poll, servicesQuery, stacksQuery } from "#lib/api/queries.ts";
  import Chart from "#lib/components/Chart.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill, { type Tone } from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import UpdatedDialog from "#lib/components/core/UpdatedDialog.svelte";
  import { backupKeys, type Backup, type Coverage, type Destination } from "#lib/backups.ts";
  import { bytes } from "#lib/format.ts";
  import { fetchHostSettings, hostKeys } from "#lib/host.ts";
  import { notificationKeys, type Snapshot } from "#lib/notifications.ts";
  import { notificationsTray } from "#lib/notifications-tray.svelte.ts";
  import { attentionItems, offersRestore, RESTORE_HREF, setupChecklist, type AttentionItem, type SetupStepId } from "#lib/overview.ts";

  const SETUP_LABEL: Record<SetupStepId, string> = {
    storage: "Create a Storage Pool",
    remote: "Set Up a Domain or VPN",
    stack: "Add a Stack",
    backup: "Configure a Backup",
  };

  function attentionLabel(item: AttentionItem): string {
    const n = item.count ?? 0;
    const plural = (s: string) => `${n} ${n === 1 ? s : `${s}s`}`;
    switch (item.id) {
      case "failed-services":
        return plural("failed service");
      case "failed-host-services":
        return plural("failed system service");
      case "core-update-failed":
        return "Host update rolled back";
      case "failing-channels":
        return plural("failing channel");
      case "open-problems":
        return plural("open problem");
      case "degraded-disks":
        return plural("degraded disk");
      case "appdata-on-system":
        return "App data is on the system disk · Set up";
      case "appdata-setup":
        return "Making the Cache for app data…";
      case "stack-updates":
        return plural("stack update");
      case "core-update":
        return "Host update ready";
      case "uncovered-backups":
        return `${plural("stack")} not backed up`;
    }
  }
  import { profileMarks } from "#lib/power-meter.ts";
  import { watts } from "#lib/power-profile.ts";
  import { LiveMetrics } from "#lib/live-metrics.svelte.ts";
  import { assignStackHues, byScope, CORE_HUE, latest, mood, PAIR_HUES, PARTS, powerStat, stackTableRows, statOrNone, summaryRange, topStacks, type Frames, type Line, type Mood, type Resource, type Summary } from "#lib/metrics.ts";
  import { fetchSettingsStatus, settingsStatusKey } from "#lib/settings.ts";
  import { stackTitles } from "#lib/stacks.ts";
  import { fullness, poolsSummary } from "#lib/storage.ts";

  type Range = "live" | "24h" | "7d" | "30d";
  const RANGES: { id: Range; label: string }[] = [
    { id: "live", label: "Live" },
    { id: "24h", label: "24 Hours" },
    { id: "7d", label: "7 Days" },
    { id: "30d", label: "30 Days" },
  ];
  let range = $state<Range>("live");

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
  const client = useQueryClient();
  const stacks = createQuery(() => stacksQuery());
  const services = createQuery(() => servicesQuery(client));
  const coreServices = createQuery(() => ({
    queryKey: keys.coreServices,
    queryFn: () => call<ServiceInfo[]>(api.GET("/core-services")),
    refetchInterval: poll.normal,
    retry: false,
  }));
  const notifications = createQuery(() => ({
    queryKey: notificationKeys.snapshot,
    queryFn: () => call<Snapshot>(api.GET("/notifications")),
    refetchInterval: poll.normal,
  }));
  const settingsStatus = createQuery(() => ({
    queryKey: settingsStatusKey,
    queryFn: fetchSettingsStatus,
    refetchInterval: poll.normal,
  }));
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
  const coverage = createQuery(() => ({
    queryKey: backupKeys.coverage,
    queryFn: () => call<Coverage>(api.GET("/backup-coverage")),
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

  const attention = $derived(
    attentionItems({
      services: services.data,
      coreServices: coreServices.data,
      notifications: notifications.data,
      stacks: stacks.data,
      settingsStatus: settingsStatus.data,
      storage: storage.data,
      coverage: coverage.data,
    }),
  );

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

<div class="flex flex-wrap items-end justify-between gap-3">
  <div>
    <div class="flex flex-wrap items-center gap-2">
      <h1 class="text-xl font-semibold">
        <Help label="Overview">
          Over the last minute. Idle and light load: nothing waits, with CPU usage under or over 10%. Medium and heavy load: work waits
          for CPU, memory or disks.
        </Help>
      </h1>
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
</div>

{#if attention.length > 0}
  <section aria-label="Needs Attention" class="mt-4 rounded-lg border border-line bg-surface px-3 py-2.5">
    <div class="flex flex-wrap items-center gap-x-4 gap-y-2">
      <h2 class="font-semibold">Needs Attention</h2>
      <ul class="flex flex-wrap items-center gap-x-4 gap-y-1.5">
        {#each attention as item (item.id)}
          <li>
            {#if item.href}
              <a
                href={item.href}
                class="inline-flex items-center gap-1.5 rounded-sm text-fg hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
              >
                <StatusMark tone={item.tone} />
                <span>{attentionLabel(item)}</span>
                <ChevronRight class="size-3.5 text-muted" aria-hidden="true" />
              </a>
            {:else}
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-sm text-fg hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                onclick={() => (notificationsTray.open = true)}
              >
                <StatusMark tone={item.tone} />
                <span>{attentionLabel(item)}</span>
                <ChevronRight class="size-3.5 text-muted" aria-hidden="true" />
              </button>
            {/if}
          </li>
        {/each}
      </ul>
    </div>
  </section>
{/if}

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
  <section aria-label="Get Started" class="card mt-4">
    <div class="flex items-center justify-between gap-2">
      <h2 class="font-semibold">Get Started</h2>
      <button type="button" class="btn btn-sm" onclick={dismissOnboarding}>Dismiss</button>
    </div>
    <ul class="mt-3 grid gap-2 sm:grid-cols-2">
      {#each checklist as step (step.id)}
        <li>
          <a
            href={step.href}
            class="flex items-center justify-between gap-2 rounded-md border border-line px-3 py-2 transition-colors hover:border-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <span class="flex items-center gap-2 {step.done ? 'text-muted line-through' : 'text-fg'}">
              {#if step.done}
                <Check class="size-4 shrink-0 text-ok" aria-hidden="true" />
              {:else}
                <span class="size-4 shrink-0 rounded-full border border-muted" aria-hidden="true"></span>
              {/if}
              <span>{SETUP_LABEL[step.id]}</span>
            </span>
            {#if !step.done}<ChevronRight class="size-3.5 shrink-0 text-muted" aria-hidden="true" />{/if}
          </a>
        </li>
      {/each}
    </ul>
  </section>
{/if}

<section aria-label="Now" class="mt-4 grid grid-cols-2 gap-3 md:grid-cols-4 {hasPower ? 'lg:grid-cols-5' : ''}">
  <div class="card">
    <p class="text-muted">CPU Usage</p>
    <p class="mt-1 text-lg tabular-nums">{cpuNow === undefined ? "–" : pct(cpuNow)}</p>
    <p class="text-xs text-muted">{cores ? `of ${cores} cores` : ""}</p>
  </div>
  <div class="card">
    <p class="text-muted">Memory</p>
    <p class="mt-1 text-lg tabular-nums">{memNow === undefined ? "–" : bytes(memNow)}</p>
    <p class="text-xs text-muted">{memTotal ? `of ${bytes(memTotal)}` : ""}</p>
  </div>
  <div class="card">
    <p class="text-muted">Temperature</p>
    <p class="mt-1 text-lg tabular-nums">{tempCpu === undefined ? "–" : degrees(tempCpu)}</p>
    <p class="text-xs text-muted">CPU</p>
    {#if tempDisk !== undefined}<p class="text-xs text-muted">System Disk <span class="tabular-nums text-fg">{degrees(tempDisk)}</span></p>{/if}
  </div>
  {#if hasPower}
    <a
      class="card group block transition-colors hover:border-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      href="/settings/system#profile"
    >
      <p class="flex items-center justify-between text-muted">
        <span>Power</span>
        <ChevronRight class="size-3.5 text-muted transition-colors group-hover:text-fg" aria-hidden="true" />
      </p>
      <p class="mt-1 text-lg tabular-nums">{watts(powerWall ?? powerCpu)}</p>
      <p class="text-xs text-muted">{powerWall === undefined ? "CPU Package" : "Wall"}</p>
      {#if powerWall !== undefined && powerCpu !== undefined}
        <p class="text-xs text-muted">CPU <span class="tabular-nums text-fg">{watts(powerCpu)}</span></p>
      {/if}
    </a>
  {/if}
  <a
    class="card group block transition-colors hover:border-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {hasPower ? 'col-span-2 md:col-span-4 lg:col-span-1' : ''}"
    href="/storage"
  >
    <p class="flex items-center justify-between text-muted">
      <span>Storage</span>
      <ChevronRight class="size-3.5 text-muted transition-colors group-hover:text-fg" aria-hidden="true" />
    </p>
    {#if storageSummary}
      {@const sTone = fullness(storageSummary.maxPercent)}
      {@const pctUsed = Math.min(100, Math.max(0, storageSummary.percent))}
      <p class="mt-1 text-lg tabular-nums {sTone === 'bad' ? 'text-bad' : sTone === 'warn' ? 'text-warn' : ''}">{Math.round(storageSummary.percent)}% used</p>
      <div class="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-sunken" aria-hidden="true">
        <div
          class="h-full rounded-full {sTone === 'bad' ? 'bg-bad' : sTone === 'warn' ? 'bg-warn' : 'bg-accent'}"
          style:width="{pctUsed}%"
        ></div>
      </div>
      <dl class="mt-1.5 text-xs text-muted">
        <div class="flex gap-1.5"><dt>Free</dt><dd class="tabular-nums text-fg">{bytes(storageSummary.free)}</dd></div>
        {#if storageSummary.singlePool}
          <div class="flex min-w-0 gap-1.5"><dt>{storageSummary.singlePool.role === "cache" ? "Cache" : "Pool"}</dt><dd class="truncate text-fg" title={storageSummary.singlePool.mountdir}>{storageSummary.singlePool.label}</dd></div>
        {:else}
          <div class="flex gap-1.5"><dt>Pools</dt><dd class="tabular-nums text-fg">{storageSummary.count}</dd></div>
        {/if}
      </dl>
    {:else}
      <p class="mt-1 text-lg">–</p>
      <p class="text-xs text-muted">
        {storage.isPending ? "" : storage.data?.pools.some((p) => p.state === "mounted") ? "The size is not available." : "No pool is mounted."}
      </p>
    {/if}
  </a>
</section>

<div class="mt-5 flex flex-wrap items-center gap-2" role="group" aria-label="Time range">
  {#each RANGES as r (r.id)}
    <button
      type="button"
      class="btn btn-sm {range === r.id ? 'border-accent bg-accent-soft text-accent' : ''}"
      aria-pressed={range === r.id}
      onclick={() => (range = r.id)}
    >
      {r.label}
    </button>
  {/each}
  <dl class="flex flex-wrap gap-x-4 text-xs text-muted">
    {#if range === "live"}
      <div class="flex gap-1.5"><dt>Span</dt><dd class="text-fg">15 minutes</dd></div>
      <div class="flex gap-1.5"><dt>Totals and Averages</dt><dd class="text-fg">24 hours</dd></div>
    {/if}
    <div class="flex gap-1.5">
      <dt>Interval</dt>
      <dd class="text-fg">{range === "live" ? "2 s" : range === "24h" ? "1 minute" : range === "7d" ? "5 minutes" : "30 minutes"}</dd>
    </div>
  </dl>
</div>

{#if history.error && range !== "live"}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(history.error)}</p>
{/if}

{#if shown && shown.at.length > 1}
  <div class="mt-4 grid grid-cols-1 gap-3 md:grid-cols-2 {reloading ? 'opacity-60' : ''}">
    <section class="card min-w-0">
      <h2 class="font-semibold">
        <Help label="CPU Usage">
          Share of total CPU ({cores || "all"} cores) each stack used. System is the host outside stacks: System Services are the
          host's services, backups and this dashboard, System Sessions are sign-ins and what they start, and System Kernel is the kernel's own work.
        </Help>
      </h2>
      <Chart at={shown.at} lines={byScope(shown, "cpu", cpuHues, title)} stacked format={pct} floor={5} ceiling={100} sync="overview" label="CPU usage by stack" />
    </section>
    <section class="card min-w-0">
      <h2 class="font-semibold">
        <Help label="Memory">
          Memory each stack uses, without file cache the host can hand back at once. System Kernel is memory the host keeps for
          itself, much of it file cache.
        </Help>
      </h2>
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
    <section class="card min-w-0">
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
    <section class="card min-w-0">
      <h2 class="font-semibold">Disks</h2>
      <Chart at={shown.at} lines={two("Read", shown.host.disk_read, "Written", shown.host.disk_write)} format={rate} floor={1e6} sync="overview" label="Disk reads and writes" />
    </section>
    <section class="card min-w-0">
      <div class="flex flex-wrap items-baseline justify-between gap-x-3">
        <h2 class="font-semibold">
          <Help label="Network">
            Received and Sent are the bytes the host's network ports moved over the span, 24 hours while Live is on. Time
            the host was off or restarting is not counted.
          </Help>
        </h2>
        {#if netRx !== undefined || netTx !== undefined}
          <!-- Two rows, like the Temperature card's beside it, so the two charts line up. -->
          <dl class="grid grid-cols-[auto_auto] gap-x-3 text-xs text-muted" aria-label="Network totals">
            <div class="col-span-2 grid grid-cols-subgrid"><dt>Received</dt><dd class="text-right tabular-nums text-fg">{bytes(netRx ?? 0)}</dd></div>
            <div class="col-span-2 grid grid-cols-subgrid"><dt>Sent</dt><dd class="text-right tabular-nums text-fg">{bytes(netTx ?? 0)}</dd></div>
          </dl>
        {/if}
      </div>
      <Chart at={shown.at} lines={two("Received", shown.host.net_rx, "Sent", shown.host.net_tx)} format={rate} floor={1e5} sync="overview" label="Network traffic" />
    </section>
    <section class="card min-w-0">
      <div class="flex flex-wrap items-baseline justify-between gap-x-3">
        <h2 class="font-semibold">
          <Help label="Temperature">
            Average and P99 are over the span, 24 hours while Live is on. P99 is the temperature only 1% of the minutes went
            above.
          </Help>
        </h2>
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
    {#if powerLines(shown).length}
      <section class="card min-w-0">
        <div class="flex flex-wrap items-baseline justify-between gap-x-3">
          <h2 class="font-semibold">
            <Help label="Power">
              Wall is the power meter's reading of the whole machine, CPU the processor alone. A dashed line marks a profile
              change. Average and P99 are the wall's over the span (the CPU's without a meter), 24 hours while Live is on.
              P99 is the power only 1% of the minutes went above.
            </Help>
          </h2>
          {#if power}
            <dl class="flex gap-x-3 text-xs text-muted" aria-label="{power.source === 'wall' ? 'Wall' : 'CPU'} power over the span">
              <div class="flex gap-1"><dt>Average</dt><dd class="tabular-nums text-fg">{watts(power.stat.avg)}</dd></div>
              <div class="flex gap-1"><dt>P99</dt><dd class="tabular-nums">{watts(power.stat.p99)}</dd></div>
            </dl>
          {/if}
        </div>
        <Chart
          at={shown.at}
          lines={powerLines(shown)}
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
  <p class="mt-4 text-muted">Loading…</p>
{:else if range !== "live"}
  <div class="card mt-4 text-center text-muted">No readings are stored for this range.</div>
{/if}

{#if stackRows.length > 0 || core.cpu !== undefined || core.memory !== undefined}
  <section class="mt-5" aria-labelledby="who">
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

<style>
  .swatch {
    background: var(--light);
  }
  :global(.dark) .swatch {
    background: var(--dark);
  }
</style>
