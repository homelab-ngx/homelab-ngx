<script lang="ts">
  import { onMount } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { Archive, Clock, Database, ListChecks } from "@lucide/svelte";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import BackupForm from "#lib/components/backups/BackupForm.svelte";
  import BackupSettingsCard from "#lib/components/backups/BackupSettingsCard.svelte";
  import DestinationForm from "#lib/components/backups/DestinationForm.svelte";
  import PasswordDialog from "#lib/components/backups/PasswordDialog.svelte";
  import ChangePasswordDialog from "#lib/components/backups/ChangePasswordDialog.svelte";
  import RestoreDialog from "#lib/components/backups/RestoreDialog.svelte";
  import RestoreStatusCard from "#lib/components/backups/RestoreStatusCard.svelte";
  import LiveProgress from "#lib/components/backups/LiveProgress.svelte";
  import RunStrip from "#lib/components/backups/RunStrip.svelte";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill, { type Tone } from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import Schedule from "#lib/components/backups/Schedule.svelte";
  import { ago, bytes, duration, stamp } from "#lib/format.ts";
  import { fetchStacks, keys, markStale, poll, pollWhile } from "#lib/api/queries.ts";
  import { stackTitles } from "#lib/stacks.ts";
  import {
    backupKeys,
    backupState,
    busy,
    canPreview,
    CHECK_STATE,
    dayMarks,
    describeKeep,
    describeKeepShort,
    destinationWhere,
    ignoredStacks,
    uncovered,
    type Backup,
    type Coverage,
    type Destination,
    type DestinationIntent,
    type RestoreOperation,
  } from "#lib/backups.ts";

  const client = useQueryClient();

  type BackupSettings = Schema<"BackupSettings">;
  type Tab = "backups" | "destinations" | "settings";
  const TABS: readonly Tab[] = ["backups", "destinations", "settings"];

  function tabFromUrl(url: { searchParams: { get(name: string): string | null }; hash: string }): Tab {
    const q = url.searchParams.get("tab");
    if (q === "destinations" || q === "settings" || q === "backups") return q;
    if (url.hash === "#destinations") return "destinations";
    if (url.hash === "#settings") return "settings";
    return "backups";
  }

  const activeTab = $derived(tabFromUrl(page.url));
  let backupsTab = $state<HTMLButtonElement | null>(null);
  let destinationsTab = $state<HTMLButtonElement | null>(null);
  let settingsTab = $state<HTMLButtonElement | null>(null);
  const tabButton = (t: Tab) => (t === "backups" ? backupsTab : t === "destinations" ? destinationsTab : settingsTab);

  function selectTab(next: Tab) {
    if (next === activeTab && !page.url.hash) return;
    void goto(next === "backups" ? "/backups" : `/backups?tab=${next}`, {
      replace: true,
      reset: false,
    });
  }

  function onTabKeydown(e: KeyboardEvent) {
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight" && e.key !== "Home" && e.key !== "End") return;
    e.preventDefault();
    const idx = TABS.indexOf(activeTab);
    const next: Tab =
      e.key === "Home"
        ? TABS[0]!
        : e.key === "End"
          ? TABS[TABS.length - 1]!
          : TABS[(idx + (e.key === "ArrowRight" ? 1 : TABS.length - 1)) % TABS.length]!;
    selectTab(next);
    tabButton(next)?.focus();
  }

  const stacks = createQuery(() => ({ queryKey: keys.stacks, queryFn: fetchStacks }));
  const title = $derived(stackTitles(stacks.data));
  const backups = createQuery(() => ({
    queryKey: backupKeys.list,
    queryFn: () => call(api.GET("/backups")) as Promise<Backup[]>,
    refetchInterval: (q) => (q.state.data?.some(busy) ? poll.live : poll.normal),
  }));
  const destinations = createQuery(() => ({
    queryKey: backupKeys.destinations,
    queryFn: () => call<Destination[]>(api.GET("/backup-destinations")),
    refetchInterval: (q) => (q.state.data?.some((d) => d.last_check?.result === "running") ? poll.live : poll.slow),
  }));
  const coverage = createQuery(() => ({
    queryKey: backupKeys.coverage,
    queryFn: () => call<Coverage>(api.GET("/backup-coverage")),
    refetchInterval: poll.slow,
  }));
  const restores = createQuery(() => ({
    queryKey: backupKeys.restores,
    queryFn: () => call<RestoreOperation[]>(api.GET("/backup-restores")),
    refetchInterval: pollWhile((ops: RestoreOperation[]) => ops.some((o) => o.result === "running"), poll.slow),
  }));
  const settings = createQuery(() => ({
    queryKey: keys.backups.settings,
    queryFn: () => call<BackupSettings>(api.GET("/backup-settings")),
    enabled: activeTab === "settings",
  }));

  function onSettingsSaved(next: BackupSettings) {
    client.setQueryData(keys.backups.settings, next);
    void markStale(client, "backupSettings");
  }

  const list = $derived(backups.data ?? []);
  const backupIdByName = $derived(new Map(list.map((b) => [b.name, b.id])));
  const dests = $derived(destinations.data ?? []);
  const latestRestore = $derived((restores.data ?? [])[0] ?? null);
  const missing = $derived(uncovered(coverage.data));
  const ignored = $derived(ignoredStacks(coverage.data));
  const SUMMARY_ORDER = ["Failed", "Partially completed", "Overdue", "Canceled", "Running", "Previewing", "Never run", "Disabled", "Unknown"] as const;
  const summary = $derived.by(() => {
    if (backups.isPending) return ["Loading…"];
    if (list.length === 0) return ["No backups"];
    const counts = new Map<string, number>();
    for (const b of list) {
      const label = backupState(b).label;
      if (label !== "OK") counts.set(label, (counts.get(label) ?? 0) + 1);
    }
    const parts = [`${list.length} backup${list.length === 1 ? "" : "s"}`];
    for (const label of SUMMARY_ORDER) {
      const n = counts.get(label);
      if (n) parts.push(`${n} ${label.toLowerCase()}`);
    }
    return parts;
  });

  let error = $state("");
  /** Open dialogs. */
  let form = $state<{ backup: Backup | null; preselect: string[] } | null>(null);
  let destForm = $state<{ destination: Destination | null; intent?: DestinationIntent } | null>(null);
  let restoreDest = $state<Destination | null>(null);
  let dismissedRestoreId = $state<number>(0);
  // The overview's "Restore from a Backup" links here with ?add=existing.
  onMount(() => {
    if (page.url.searchParams.get("add") !== "existing") return;
    destForm = { destination: null, intent: "existing" };
    void goto("/backups", { replaceState: true });
  });
  let password = $state<{ destination: Destination; generated: string; recoveryKit: string; changed?: boolean } | null>(null);
  /** The restic destination whose password is being changed. */
  let changePassword = $state<Destination | null>(null);
  let confirm = $state<{ title: string; body: string; label: string; run: () => Promise<unknown> } | null>(null);
  let tests = $state<Record<number, Schema<"DestinationTest"> | "running">>({});
  let copiedUrl = $state<number | null>(null);
  let copyUrlTimer: ReturnType<typeof setTimeout> | undefined;
  async function copyUrl(d: Destination) {
    try {
      if (navigator.clipboard) await navigator.clipboard.writeText(destinationWhere(d));
      copiedUrl = d.id;
      clearTimeout(copyUrlTimer);
      copyUrlTimer = setTimeout(() => {
        if (copiedUrl === d.id) copiedUrl = null;
      }, 2000);
    } catch {
      copiedUrl = null;
    }
  }
  $effect(() => () => clearTimeout(copyUrlTimer));
  /** Where the not-backed-up folders are added: a backup's id, or "new". */
  let target = $state<number | "new">("new");
  const targetBackup = $derived(list.find((b) => b.id === target) ?? null);

  const refresh = () => markStale(client, "backups");
  const visibleRestore = $derived(
    latestRestore && (latestRestore.result === "running" || latestRestore.id !== dismissedRestoreId) ? latestRestore : null,
  );

  const askCancelRestore = (id: number) =>
    (confirm = {
      title: "Stop Restore",
      body: "The current stack restore will stop and remaining stacks will be canceled. Restored stacks remain installed.",
      label: "Stop Restore",
      run: () => call(api.POST("/backup-restores/{id}/cancel", at(id))),
    });

  /** Runs one change; every change reads the page again. */
  const op = createMutation(() => ({
    mutationFn: (run: () => Promise<unknown>) => run(),
    onMutate: () => (error = ""),
    onSuccess: () => (confirm = null),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: refresh,
  }));

  const at = (id: number) => ({ params: { path: { id } } });
  /** The row shows the run as it goes; the backup's own page shows it folder by folder. */
  const runNow = (b: Backup) => op.mutate(() => call(api.POST("/backups/{id}/run", at(b.id))));
  const preview = (b: Backup) => op.mutate(() => call(api.POST("/backups/{id}/preview", at(b.id))));
  const askStop = (b: Backup) =>
    (confirm = {
      title: b.previewing ? `Stop Preview of "${b.name}"` : `Stop Run of "${b.name}"`,
      body: b.previewing ? "The preview will end without a result." : "The run will stop now. Files already copied will be retained at the destination.",
      label: b.previewing ? "Stop Preview" : "Stop Run",
      run: () => call(api.POST("/backups/{id}/cancel", at(b.id))),
    });
  const runHref = (b: Backup) => (run: number) => `/backups/${b.id}?run=${run}`;
  const setEnabled = (b: Backup, enabled: boolean) => op.mutate(() => call(api.PATCH("/backups/{id}", { ...at(b.id), body: { enabled } })));
  function askDeleteBackup(b: Backup) {
    form = null;
    confirm = {
      title: `Delete Backup "${b.name}"`,
      body: "The backup configuration and schedule will be permanently deleted. Existing snapshots and copies will be retained.",
      label: "Delete",
      run: () => call(api.DELETE("/backups/{id}", at(b.id))),
    };
  }
  const askDeleteDestination = (d: Destination) =>
    (confirm = {
      title: `Remove Destination "${d.name}"`,
      body: "The destination and its stored credentials will be removed. Existing snapshots and copies will be retained.",
      label: "Remove",
      run: () => call(api.DELETE("/backup-destinations/{id}", at(d.id))),
    });

  const duplicate = (d: Destination) => op.mutate(() => call(api.POST("/backup-destinations/{id}/duplicate", at(d.id))));
  const checkDest = (d: Destination) => op.mutate(() => call(api.POST("/backup-destinations/{id}/check", at(d.id))));
  const refreshDestSummary = (d: Destination) => op.mutate(() => call(api.POST("/backup-destinations/{id}/refresh", at(d.id))));
  const ignoreStack = (stack: string) =>
    op.mutate(() => call(api.POST("/backup-coverage/ignored", { body: { stack } })));
  const unignoreStack = (stack: string) =>
    op.mutate(() => call(api.DELETE("/backup-coverage/ignored", { params: { query: { stack } } })));

  async function test(d: Destination) {
    tests[d.id] = "running";
    try {
      tests[d.id] = await call(api.POST("/backup-destinations/{id}/test", at(d.id)));
    } catch (e) {
      tests[d.id] = { ok: false, detail: describe(e) };
    }
  }

  /** A destination's row state: the last test's answer, else whether it is ready for runs. */
  function destinationState(d: Destination, t: Schema<"DestinationTest"> | "running" | undefined): { tone: Tone; label: string } {
    if (t === "running") return { tone: "running", label: "Testing" };
    if (t) return t.ok ? { tone: "ok", label: "Tested" } : { tone: "bad", label: "Failed" };
    if (d.kind === "restic" && !d.password_confirmed) return { tone: "warn", label: "Skipped" };
    return d.used_by.length > 0 ? { tone: "ok", label: "Ready" } : { tone: "idle", label: "Unused" };
  }

  function destinationSaved(created: Schema<"DestinationCreated">) {
    destForm = null;
    void refresh();
    if (created.recovery_kit) {
      password = {
        destination: created.destination,
        generated: created.generated_password ?? "",
        recoveryKit: created.recovery_kit,
      };
    }
  }

  const goesTo = (b: Backup) => b.destinations.map((d) => d.name).join(", ");
  /** A backup's setup problems, one sentence each under its name. */
  function setupProblems(b: Backup): string[] {
    const lost = b.sources.reduce(
      (n, s) => n + (s.problem ? 1 : 0) + s.folders.filter((f) => !f.skipped && !!f.problem).length,
      0,
    );
    return [
      b.destinations.length === 0 ? "No destination is set." : "",
      b.destinations.some((d) => !d.ready) ? "A destination recovery kit is not saved." : "",
      lost === 1 ? "1 source is not found." : lost > 1 ? `${lost} sources are not found.` : "",
    ].filter(Boolean);
  }
</script>

<svelte:head><title>Backups · Homelab-ngx</title></svelte:head>

<div class="flex flex-wrap items-end justify-between gap-3">
  <div>
    <h1 class="text-2xl md:text-3xl font-semibold tracking-tight">Backups</h1>
    <ul class="mt-0.5 flex flex-wrap gap-x-4 text-muted" aria-label="Summary">
      {#each summary as fact (fact)}<li>{fact}</li>{/each}
    </ul>
  </div>
  {#if activeTab === "backups" && list.length > 0}
    <button
      type="button"
      class="btn btn-primary"
      disabled={dests.length === 0}
      title={dests.length === 0 ? "Add a destination first." : ""}
      onclick={() => (form = { backup: null, preselect: [] })}
    >
      Add Backup
    </button>
  {:else if activeTab === "destinations"}
    <button type="button" class="btn btn-primary" onclick={() => (destForm = { destination: null })}>
      Add Destination
    </button>
  {/if}
</div>

<div class="mt-4 border-b border-line">
  <div role="tablist" aria-label="Backups" class="tab-strip -mb-px flex min-w-0 items-center gap-5">
  <button
    bind:this={backupsTab}
    id="tab-backups"
    type="button"
    role="tab"
    aria-selected={activeTab === "backups"}
    aria-controls="panel-backups"
    tabindex={activeTab === "backups" ? 0 : -1}
    onclick={() => selectTab("backups")}
    onkeydown={onTabKeydown}
    class="inline-flex shrink-0 items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'backups'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Backups</span>
    {#if list.length > 0}
      <span
        class="rounded-full px-1.5 py-0.5 text-xs tabular-nums {activeTab === 'backups'
          ? 'bg-accent-soft text-accent'
          : 'bg-sunken text-muted'}"
      >
        {list.length}
      </span>
    {/if}
  </button>
  <button
    bind:this={destinationsTab}
    id="tab-destinations"
    type="button"
    role="tab"
    aria-selected={activeTab === "destinations"}
    aria-controls="panel-destinations"
    tabindex={activeTab === "destinations" ? 0 : -1}
    onclick={() => selectTab("destinations")}
    onkeydown={onTabKeydown}
    class="inline-flex shrink-0 items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'destinations'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Destinations</span>
    {#if dests.length > 0}
      <span
        class="rounded-full px-1.5 py-0.5 text-xs tabular-nums {activeTab === 'destinations'
          ? 'bg-accent-soft text-accent'
          : 'bg-sunken text-muted'}"
      >
        {dests.length}
      </span>
    {/if}
  </button>
  <button
    bind:this={settingsTab}
    id="tab-settings"
    type="button"
    role="tab"
    aria-selected={activeTab === "settings"}
    aria-controls="panel-settings"
    tabindex={activeTab === "settings" ? 0 : -1}
    onclick={() => selectTab("settings")}
    onkeydown={onTabKeydown}
    class="inline-flex shrink-0 items-center gap-2 border-b-2 px-0.5 py-2.5 font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent {activeTab === 'settings'
      ? 'border-accent text-accent'
      : 'border-transparent text-muted hover:text-fg'}"
  >
    <span>Settings</span>
  </button>
  </div>
</div>

{#if error && !confirm}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}

{#snippet lastRun(last: NonNullable<Backup["last_run"]>)}
  <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs tabular-nums">
    <dt class="text-muted">Started</dt>
    <dd class="whitespace-nowrap" title={stamp(last.started_at)}>{ago(last.started_at)}</dd>
    <dt class="text-muted">Duration</dt>
    <dd class="whitespace-nowrap">{duration(last.started_at, last.finished_at)}</dd>
    <dt class="text-muted">Sent</dt>
    <dd class="whitespace-nowrap">{bytes(last.bytes)}</dd>
  </dl>
{/snippet}

{#snippet lastCheck(d: Destination)}
  {#if d.kind !== "restic"}
    <span class="text-muted">N/A</span>
  {:else if !d.last_check}
    <span class="text-muted">Not checked</span>
  {:else}
    {@const c = d.last_check}
    {@const cs = CHECK_STATE[c.result]}
    {@const at = c.finished_at ?? c.started_at}
    <Pill tone={cs.tone}>{cs.label}</Pill>
    <span class="text-muted" title={stamp(at)}>{ago(at)}</span>
  {/if}
{/snippet}

{#snippet backupChips(names: string[])}
  {#each names as name (name)}
    {@const id = backupIdByName.get(name)}
    {#if id !== undefined}
      <a
        class="rounded border border-line bg-sunken px-1.5 text-xs text-fg hover:border-accent hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        href="/backups/{id}"
      >{name}</a>
    {:else}
      <span class="rounded border border-line bg-sunken px-1.5 text-xs text-muted">{name}</span>
    {/if}
  {/each}
{/snippet}

{#if activeTab === "backups"}
  <div id="panel-backups" role="tabpanel" aria-labelledby="tab-backups">
    {#each [backups.error, destinations.error, coverage.error, restores.error] as e, i (i)}
      {#if e}<p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(e)}</p>{/if}
    {/each}

    {#if visibleRestore}
      <RestoreStatusCard
        operation={visibleRestore}
        cancelling={op.isPending}
        onCancel={askCancelRestore}
        onDismiss={() => (dismissedRestoreId = visibleRestore.id)}
      />
    {/if}

    {#if missing.length > 0}
      <section class="mt-4 rounded-lg border border-line bg-surface px-3 py-2.5" aria-label="Not backed up">
        <div class="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
          <div class="min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
              <Pill tone="warn">Not backed up</Pill>
              <p>
                <Help label="{missing.length} stack{missing.length === 1 ? '' : 's'}">
                  Running stacks are not copied until they are added to a backup, so nothing uploads unasked.
                </Help>
              </p>
            </div>
            <ul class="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted">
              {#each missing as m (m.stack)}
                <li class="inline-flex items-center gap-1.5">
                  <span>{title(m.stack)}</span>
                  <button
                    type="button"
                    class="link text-xs"
                    disabled={op.isPending}
                    aria-label="Ignore {title(m.stack)}"
                    onclick={() => ignoreStack(m.stack)}
                  >
                    Ignore
                  </button>
                </li>
              {/each}
            </ul>
          </div>
          <div class="flex flex-wrap items-center gap-2 sm:shrink-0">
            {#if list.length > 0}
              <label class="sr-only" for="not-backed-up-target">Add to Backup</label>
              <select id="not-backed-up-target" class="input w-auto" bind:value={target}>
                {#each list as b (b.id)}<option value={b.id}>{b.name}</option>{/each}
                <option value="new">A new backup</option>
              </select>
            {/if}
            <button
              type="button"
              class="btn"
              disabled={dests.length === 0}
              title={dests.length === 0 ? "Add a destination first." : ""}
              onclick={() => (form = { backup: targetBackup, preselect: missing.map((m) => m.stack) })}
            >
              Review Stacks
            </button>
          </div>
        </div>
      </section>
    {/if}

    {#if ignored.length > 0}
      <div class="mt-3">
        <Disclosure label="Ignored Stacks" summary="{ignored.length} stack{ignored.length === 1 ? '' : 's'}">
          <ul class="flex flex-wrap gap-x-4 gap-y-1.5 text-xs text-muted">
            {#each ignored as m (m.stack)}
              <li class="inline-flex items-center gap-1.5">
                <span>{title(m.stack)}</span>
                <button
                  type="button"
                  class="link text-xs"
                  disabled={op.isPending}
                  aria-label="Restore {title(m.stack)}"
                  onclick={() => unignoreStack(m.stack)}
                >
                  Restore
                </button>
              </li>
            {/each}
          </ul>
        </Disclosure>
      </div>
    {/if}

    {#if backups.data && list.length === 0}
      <div class="flex flex-col items-center px-2 py-10 text-center sm:py-14">
        <Archive class="size-7 text-muted" aria-hidden="true" />
        <h2 class="mt-3 text-lg font-semibold">Set up your first Backup</h2>
        <p class="mt-1 text-muted">Copy stack directories and Server Settings to off-host storage on a schedule.</p>
        <ol
          class="mt-6 grid w-full max-w-3xl grid-cols-1 divide-y divide-line overflow-hidden rounded-lg border border-line bg-surface text-left sm:grid-cols-3 sm:divide-x sm:divide-y-0"
        >
          <li class="p-4 sm:p-5">
            <Database class="size-4 text-muted" aria-hidden="true" />
            <h3 class="mt-2.5 font-semibold">1. Add a destination</h3>
            <p class="mt-1 text-muted">Connect a restic repository, S3 bucket, or rclone remote.</p>
          </li>
          <li class="p-4 sm:p-5">
            <ListChecks class="size-4 text-muted" aria-hidden="true" />
            <h3 class="mt-2.5 font-semibold">2. Pick what to copy</h3>
            <p class="mt-1 text-muted">Select stack directories, custom paths, and Server Settings.</p>
          </li>
          <li class="p-4 sm:p-5">
            <Clock class="size-4 text-muted" aria-hidden="true" />
            <h3 class="mt-2.5 font-semibold">3. Schedule and verify</h3>
            <p class="mt-1 text-muted">Backups run automatically with weekly repository integrity checks.</p>
          </li>
        </ol>
        <div class="mt-6 flex flex-wrap items-center justify-center gap-3">
          {#if dests.length === 0}
            <button type="button" class="btn btn-primary" onclick={() => (destForm = { destination: null })}>
              Add Destination
            </button>
            <button
              type="button"
              class="link cursor-pointer px-2 py-1 font-medium"
              onclick={() => selectTab("destinations")}
            >
              View Destinations
            </button>
          {:else}
            <button
              type="button"
              class="btn btn-primary"
              onclick={() => (form = { backup: null, preselect: missing.map((m) => m.stack) })}
            >
              Add Backup
            </button>
            <button type="button" class="btn" onclick={() => (destForm = { destination: null })}>
              Add Destination
            </button>
          {/if}
        </div>
      </div>
    {:else if list.length > 0}
      <div class="relative mt-4 overflow-x-auto rounded-lg border border-line bg-surface">
        <table class="w-full border-collapse text-left md:min-w-[760px]">
          <thead>
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-2">Backup</th>
              <th scope="col" class="label px-3 py-2 max-sm:hidden">
                <Help label="Last 14 Days">
                  One mark per day, for its latest run. A full green bar is a good run, a shorter amber bar a partly failed or stopped one, a short red
                  bar a failed one, a pulsing bar one in progress, an empty one a day without a run. A mark opens that day's run.
                </Help>
              </th>
              <th scope="col" class="label px-3 py-2 max-sm:hidden">Last Run</th>
              <th scope="col" class="label px-3 py-2 max-md:hidden">Next Run</th>
              <th scope="col" class="label px-3 py-2 max-md:hidden">Schedule</th>
              <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {#each list as b (b.id)}
              {@const st = backupState(b)}
              {@const last = b.last_run}
              {@const days = dayMarks(b.recent_runs)}
              {@const problems = setupProblems(b)}
              <tr class="border-b border-line align-top last:border-0">
                <td class="px-3 py-2.5">
                  <a class="link" href="/backups/{b.id}">{b.name}</a>
                  {#each problems as p (p)}<div class="text-xs text-warn">{p}</div>{/each}
                  <!-- On a phone the strip and the state sit under the name. -->
                  <div class="mt-2 flex flex-col items-start gap-1.5 sm:hidden">
                    <RunStrip {days} href={runHref(b)} name={b.name} />
                    <Pill tone={st.tone}>{st.label}</Pill>
                    {#if b.running && last}
                      <LiveProgress runId={last.id} />
                    {:else if last}
                      {@render lastRun(last)}
                      {#if last.error && last.result !== "cancelled" && st.tone !== "ok" && st.tone !== "idle"}<div class="text-xs break-words text-bad">{last.error}</div>{/if}
                    {/if}
                  </div>
                  <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs">
                    {#if b.destinations.length > 0}
                      <dt class="text-muted">Destinations</dt>
                      <dd class="min-w-0 break-words">{goesTo(b)}</dd>
                    {/if}
                    <dt class="text-muted md:hidden">Next Run</dt>
                    <dd class="md:hidden" title={stamp(b.next_run)}>{b.next_run ? ago(b.next_run) : "–"}</dd>
                    <dt class="text-muted md:hidden">Schedule</dt>
                    <dd class="md:hidden"><Schedule cron={b.schedule} /></dd>
                  </dl>
                </td>
                <td class="px-3 py-2.5 max-sm:hidden"><RunStrip {days} href={runHref(b)} name={b.name} /></td>
                <td class="px-3 py-2.5 max-sm:hidden">
                  <Pill tone={st.tone}>{st.label}</Pill>
                  {#if b.running && last}
                    <LiveProgress runId={last.id} />
                  {:else if last}
                    {@render lastRun(last)}
                    {#if last.error && last.result !== "cancelled" && st.tone !== "ok" && st.tone !== "idle"}
                      <div class="mt-1 max-w-64 text-xs break-words text-bad">{last.error}</div>
                    {/if}
                  {/if}
                </td>
                <td class="px-3 py-2.5 whitespace-nowrap max-md:hidden" title={stamp(b.next_run)}>{b.next_run ? ago(b.next_run) : "–"}</td>
                <td class="px-3 py-2.5 max-md:hidden"><Schedule cron={b.schedule} /></td>
                <td class="w-px px-3 py-2.5 whitespace-nowrap">
                  <div class="flex flex-nowrap items-center justify-end gap-1.5 sm:gap-2">
                    <button
                      type="button"
                      role="switch"
                      aria-checked={b.enabled}
                      aria-label="{b.name} enabled"
                      disabled={op.isPending}
                      onclick={() => setEnabled(b, !b.enabled)}
                      class="relative h-4 w-7 shrink-0 rounded-full transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50 {b.enabled ? 'bg-accent' : 'bg-line'}"
                    >
                      <span aria-hidden="true" class="absolute top-0.5 size-3 rounded-full bg-surface transition-[left] {b.enabled ? 'left-3.5' : 'left-0.5'}"></span>
                    </button>
                    {#if busy(b)}
                      <button type="button" class="btn btn-sm whitespace-nowrap" disabled={op.isPending} onclick={() => askStop(b)}>{b.previewing ? "Stop Preview" : "Stop Run"}</button>
                    {:else}
                      <button type="button" class="btn btn-sm whitespace-nowrap" disabled={op.isPending} onclick={() => runNow(b)}>Run Now</button>
                    {/if}
                    <RowMenu
                      name={b.name}
                      items={[
                        { label: "Edit Backup", onSelect: () => (form = { backup: b, preselect: [] }) },
                        { label: "Preview Run", disabled: busy(b) || !canPreview(b), onSelect: () => preview(b) },
                        { label: "Delete Backup", danger: true, disabled: busy(b), onSelect: () => askDeleteBackup(b) },
                      ]}
                    />
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else if !backups.error}
      <p class="mt-4 text-muted">Loading…</p>
    {/if}
  </div>
{:else if activeTab === "destinations"}
  <div id="panel-destinations" role="tabpanel" aria-labelledby="tab-destinations">
    {#if destinations.error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(destinations.error)}</p>
    {/if}
    {#if destinations.data && dests.length === 0}
      <div class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
        <p>No destinations configured.</p>
        <button type="button" class="btn btn-sm" onclick={() => (destForm = { destination: null })}>Add Destination</button>
      </div>
    {:else if dests.length > 0}
      <ul class="mt-4 grid gap-3" aria-label="Destinations">
        {#each dests as d (d.id)}
          {@const t = tests[d.id]}
          {@const st = destinationState(d, t)}
          {@const where = destinationWhere(d)}
          <li class="card">
            <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-2">
              <div class="min-w-0 flex-1 basis-56">
                <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
                  {#if d.kind === "restic"}
                    <h2 class="min-w-0 text-base font-semibold break-words"><a class="link" href="/backups/destinations/{d.id}">{d.name}</a></h2>
                  {:else}
                    <h2 class="min-w-0 text-base font-semibold break-words">{d.name}</h2>
                  {/if}
                  <Pill tone={st.tone}>{st.label}</Pill>
                </div>
                {#if d.kind === "restic" && !d.password_confirmed}
                  <p class="mt-1 text-xs text-warn">The recovery kit is not saved.</p>
                {/if}
                {#if t && t !== "running"}
                  <p role="status" class="mt-1 max-w-prose text-xs break-words {t.ok ? 'text-muted' : 'text-bad'}">{t.detail}</p>
                {/if}
              </div>
              <div class="ml-auto flex shrink-0 flex-nowrap items-center gap-2">
                {#if d.kind === "restic"}
                  <a class="btn btn-sm whitespace-nowrap" href="/backups/destinations/{d.id}">Browse Backups</a>
                {:else}
                  <button type="button" class="btn btn-sm whitespace-nowrap" onclick={() => (destForm = { destination: d })}>Edit Destination</button>
                {/if}
                <RowMenu
                  name={d.name}
                  items={[
                    ...(d.kind === "restic" ? [{ label: "Edit Destination", onSelect: () => (destForm = { destination: d }) }] : []),
                    { label: "Test Destination", disabled: t === "running", onSelect: () => void test(d) },
                    ...(d.kind === "restic"
                      ? [
                          {
                            label: "Restore Stacks",
                            disabled: latestRestore?.result === "running" || op.isPending,
                            title: latestRestore?.result === "running" ? "Another restore is running." : undefined,
                            onSelect: () => (restoreDest = d),
                          },
                          {
                            label: "Refresh Summary",
                            disabled: op.isPending,
                            onSelect: () => refreshDestSummary(d),
                          },
                          {
                            label: "Check Repository",
                            disabled: !d.password_confirmed || d.last_check?.result === "running" || op.isPending,
                            title: !d.password_confirmed ? "Confirm the recovery kit first." : undefined,
                            onSelect: () => checkDest(d),
                          },
                          {
                            label: d.password_confirmed ? "Recovery Kit" : "Save Recovery Kit",
                            onSelect: () => (password = { destination: d, generated: "", recoveryKit: "" }),
                          },
                          { label: "Change Password", onSelect: () => (changePassword = d) },
                        ]
                      : []),
                    { label: "Duplicate Destination", disabled: op.isPending, onSelect: () => duplicate(d) },
                    {
                      label: "Remove Destination",
                      danger: true,
                      disabled: d.used_by.length > 0,
                      title: d.used_by.length > 0 ? "Backups use this destination." : undefined,
                      onSelect: () => askDeleteDestination(d),
                    },
                  ]}
                />
              </div>
            </div>

            <dl class="mt-3 grid grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-4 gap-y-1.5 text-xs">
              <dt class="label">Backup Format</dt>
              <dd>{d.kind === "s3" ? "S3" : "Restic"}</dd>

              <dt class="label">Restore Support</dt>
              <dd>
                {#if d.kind === "s3"}
                  <Help label="No">S3 copies folders as files and keeps no restic snapshots, so there is nothing to restore.</Help>
                {:else}
                  Yes
                {/if}
              </dd>

              <dt class="label">URL</dt>
              <dd class="flex min-w-0 items-center gap-2 self-center">
                <span class="min-w-0 flex-1 truncate" title={where}>{where}</span>
                <button
                  type="button"
                  class="btn btn-sm shrink-0"
                  title="Copy URL"
                  aria-label="Copy URL for {d.name}"
                  onclick={() => copyUrl(d)}
                >
                  {copiedUrl === d.id ? "Copied" : "Copy"}
                </button>
              </dd>

              <dt class="label">Retention Rule</dt>
              <dd>
                {#if d.kind === "restic"}
                  <span class="tabular-nums" title={describeKeep(d.keep)}>{describeKeepShort(d.keep)}</span>
                {:else}
                  <span
                    class="text-muted"
                    title={d.delete_removed
                      ? "Removed files: Deleted. Removed or skipped files are deleted at the destination."
                      : "Removed files: Kept. Removed or skipped files stay at the destination."}
                  >N/A</span>
                {/if}
              </dd>

              <dt class="label">Used By</dt>
              <dd>
                {#if d.used_by.length > 0}
                  <span class="flex flex-wrap gap-1">{@render backupChips(d.used_by)}</span>
                {:else}
                  <span class="text-muted">N/A</span>
                {/if}
              </dd>
            </dl>

            <div class="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 border-t border-line pt-2.5 text-xs">
              {#if d.kind === "restic" && d.summary && d.summary.servers.length > 0}
                {#each d.summary.servers as srv (srv.server_id)}
                  <div class="inline-flex flex-wrap items-center gap-x-4 gap-y-1">
                    <span class="inline-flex items-center gap-1.5">
                      <span class="label">Contents</span>
                      <span class="font-medium text-fg">{srv.server_name}</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                      <span class="label">Stacks</span>
                      <span class="tabular-nums">{srv.stacks}</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                      <span class="label">Last Backup</span>
                      <span class="whitespace-nowrap" title={stamp(srv.last_backup)}>{ago(srv.last_backup)}</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                      <span class="label">Ext. version</span>
                      {#if srv.core_version}
                        <span>{srv.core_version}</span>
                      {:else}
                        <span class="text-muted">N/A</span>
                      {/if}
                    </span>
                  </div>
                {/each}
              {:else}
                <div class="inline-flex flex-wrap items-center gap-x-4 gap-y-1">
                  <span class="inline-flex items-center gap-1.5">
                    <span class="label">Contents</span>
                    {#if d.kind === "restic"}
                      <span class="text-muted">{d.summary ? "Empty" : "Not read"}</span>
                    {:else}
                      <span class="text-muted">N/A</span>
                    {/if}
                  </span>
                  <span class="inline-flex items-center gap-1.5">
                    <span class="label">Stacks</span>
                    <span class="text-muted">N/A</span>
                  </span>
                  <span class="inline-flex items-center gap-1.5">
                    <span class="label">Last Backup</span>
                    <span class="text-muted">N/A</span>
                  </span>
                  <span class="inline-flex items-center gap-1.5">
                    <span class="label">Ext. version</span>
                    <span class="text-muted">N/A</span>
                  </span>
                </div>
              {/if}
              <span class="ml-auto inline-flex items-center gap-1.5">
                {#if d.kind === "restic"}
                  <span class="label">
                    <Help label="Last Check">
                      Each restic destination checks its repository and reads 5% of its data every week. A failure opens a problem.
                    </Help>
                  </span>
                {:else}
                  <span class="label">Last Check</span>
                {/if}
                <span class="inline-flex items-center gap-1.5">{@render lastCheck(d)}</span>
              </span>
            </div>
            {#if d.kind === "restic" && d.last_check?.result === "failure" && d.last_check.error}
              <p class="mt-1.5 max-w-prose text-xs break-words text-bad">{d.last_check.error}</p>
            {/if}
          </li>
        {/each}
      </ul>
    {:else if !destinations.error}
      <p class="mt-4 text-muted">Loading…</p>
    {/if}
  </div>
{:else}
  <div id="panel-settings" role="tabpanel" aria-labelledby="tab-settings" class="mt-5 w-full max-w-4xl">
    {#if settings.error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
    {:else if settings.data}
      {#key JSON.stringify(settings.data)}
        <BackupSettingsCard class="scroll-mt-16 py-8 first:pt-0 last:pb-0" settings={settings.data} onSaved={onSettingsSaved} />
      {/key}
    {:else}
      <p class="text-muted">Loading…</p>
    {/if}
  </div>
{/if}

{#if form}
  {#key form}
    <BackupForm
      backup={form.backup}
      preselect={form.preselect}
      coverage={coverage.data}
      destinations={dests}
      stackTitle={title}
      onSaved={() => {
        form = null;
        void refresh();
      }}
      onClose={() => (form = null)}
      onDelete={askDeleteBackup}
      onConfirmPassword={(d) => (password = { destination: d, generated: "", recoveryKit: "" })}
    />
  {/key}
{/if}

{#if destForm}
  <DestinationForm destination={destForm.destination} initialIntent={destForm.intent} onSaved={destinationSaved} onClose={() => (destForm = null)} />
{/if}

{#if restoreDest}
  <RestoreDialog
    destination={restoreDest}
    onStarted={() => {
      restoreDest = null;
      dismissedRestoreId = 0;
      selectTab("backups");
      void markStale(client, "backups", "stacks");
    }}
    onClose={() => (restoreDest = null)}
  />
{/if}

{#if changePassword}
  <ChangePasswordDialog
    destination={changePassword}
    onChanged={(res) => {
      changePassword = null;
      void refresh();
      password = { destination: res.destination, generated: res.generated_password ?? "", recoveryKit: res.recovery_kit, changed: true };
    }}
    onClose={() => (changePassword = null)}
  />
{/if}

{#if password}
  <PasswordDialog
    destination={password.destination}
    generated={password.generated}
    recoveryKit={password.recoveryKit}
    changed={password.changed}
    onDone={() => {
      password = null;
      void refresh();
    }}
  />
{/if}

{#if confirm}
  {@const c = confirm}
  <Modal open={true} onOpenChange={(o) => !o && (confirm = null)} title={c.title} description={c.body}>
    {#if error}<p class="text-bad">{error}</p>{/if}
    {#snippet actions()}
      <button type="button" class="btn btn-danger" disabled={op.isPending} onclick={() => op.mutate(c.run)}>{c.label}</button>
    {/snippet}
  </Modal>
{/if}
