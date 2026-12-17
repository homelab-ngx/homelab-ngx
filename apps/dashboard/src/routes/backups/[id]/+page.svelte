<script lang="ts">
  import { markStale, poll } from "#lib/api/queries.ts";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe } from "#lib/api/client.ts";
  import BackupForm from "#lib/components/backups/BackupForm.svelte";
  import PasswordDialog from "#lib/components/backups/PasswordDialog.svelte";
  import PreviewView from "#lib/components/backups/PreviewView.svelte";
  import RunsDialog from "#lib/components/backups/RunsDialog.svelte";
  import RunStrip from "#lib/components/backups/RunStrip.svelte";
  import RunView from "#lib/components/backups/RunView.svelte";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import Schedule from "#lib/components/backups/Schedule.svelte";
  import { ago, stamp } from "#lib/format.ts";
  import { backupKeys, backupState, busy, canPreview, covers, dayMarks, KIND_LABEL, type Backup, type Coverage, type Destination } from "#lib/backups.ts";

  const id = $derived(Number(page.params.id));
  const client = useQueryClient();

  // The list is the overview's own query: one read serves both pages, and it
  // carries the last 14 days of runs.
  const backups = createQuery(() => ({
    queryKey: backupKeys.list,
    queryFn: () => call(api.GET("/backups")) as Promise<Backup[]>,
    refetchInterval: (q) => (q.state.data?.some(busy) ? poll.live : poll.normal),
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

  const backup = $derived(backups.data?.find((b) => b.id === id) ?? null);
  const days = $derived(dayMarks(backup?.recent_runs ?? []));

  /** The run on show: the one the address names, else the newest (the one in flight, while one is). */
  const asked = $derived(Number(page.url.searchParams.get("run")) || null);
  const shown = $derived(asked ?? backup?.last_run?.id ?? null);
  const newest = $derived(shown !== null && shown === backup?.last_run?.id);
  const shownDay = $derived(days.find((d) => d.run?.id === shown) ?? null);

  const runHref = (run: number) => `/backups/${id}?run=${run}`;
  const open = (run: number) => goto(runHref(run), { replace: true, reset: false });

  let error = $state("");
  let editing = $state(false);
  let allRuns = $state(false);
  let deleting = $state(false);
  let stopping = $state(false);
  let password = $state<Destination | null>(null);

  /** The fold's summary: how many destinations. */
  const destinationCount = (b: Backup) => (b.destinations.length === 1 ? "1 destination" : `${b.destinations.length || "No"} destinations`);

  const refresh = () => markStale(client, "backups");
  const at = () => ({ params: { path: { id } } });

  const run = createMutation(() => ({
    mutationFn: () => call(api.POST("/backups/{id}/run", at())),
    onMutate: () => (error = ""),
    onSuccess: (started) => open(started.run_id),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: refresh,
  }));
  const preview = createMutation(() => ({
    mutationFn: () => call(api.POST("/backups/{id}/preview", at())),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: refresh,
  }));
  /** Stops the run or the preview in flight; the answer comes when it has stopped. */
  const stop = createMutation(() => ({
    mutationFn: () => call(api.POST("/backups/{id}/cancel", at())),
    onMutate: () => (error = ""),
    onSuccess: () => (stopping = false),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: refresh,
  }));
  const remove = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/backups/{id}", at())),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = describe(e)),
    onSuccess: async () => {
      deleting = false;
      // Leave first, so this page does not ask for a backup that is gone.
      await goto("/backups");
      await refresh();
    },
  }));
</script>

<svelte:head><title>{backup?.name ?? "Backup"} · Backups · Homelab-ngx</title></svelte:head>

<p class="text-muted"><a class="link" href="/backups">Backups</a> /</p>

{#if backups.error}
  <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(backups.error)}</p>
{:else if !backups.data}
  <p class="mt-3 text-muted">Loading…</p>
{:else if !backup}
  <div class="card mt-3">
    <h1 class="text-2xl md:text-3xl font-semibold tracking-tight">This backup does not exist.</h1>
    <p class="mt-3"><a class="btn" href="/backups">Go to Backups</a></p>
  </div>
{:else}
  {@const b = backup}
  {@const st = backupState(b)}
  <div class="mt-1 flex flex-wrap items-center justify-between gap-3">
    <h1 class="flex flex-wrap items-center gap-3 text-2xl md:text-3xl font-semibold tracking-tight">
      {b.name}
      <Pill tone={st.tone}>{st.label}</Pill>
    </h1>
    <div class="flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={() => (editing = true)}>Edit Backup</button>
      {#if busy(b)}
        <button type="button" class="btn" onclick={() => (stopping = true)}>{b.previewing ? "Stop Preview" : "Stop Run"}</button>
      {:else}
        <button
          type="button"
          class="btn"
          disabled={!canPreview(b) || preview.isPending || run.isPending}
          title={canPreview(b) ? "Compares directories with destinations and copies nothing." : "Only S3 destinations can be previewed."}
          onclick={() => preview.mutate()}
        >
          Preview Run
        </button>
        <button type="button" class="btn btn-primary" disabled={run.isPending || preview.isPending} onclick={() => run.mutate()}>Run Now</button>
      {/if}
    </div>
  </div>

  {#if error && !deleting && !stopping}
    <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}

  <section class="card mt-4" aria-labelledby="days-heading">
    <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
      <h2 id="days-heading" class="min-w-0 flex-1 font-semibold">
        <Help label="Last 14 Days">
          One mark per day, for its latest run. A full green bar is a good run, a shorter amber bar a partly failed or stopped one, a short red
          bar a failed one, a pulsing bar one in progress, an empty one a day without a run. A mark shows that day's run below.
        </Help>
      </h2>
      <dl class="flex gap-1.5 text-xs">
        <dt class="text-muted">Next Run</dt>
        <dd title={stamp(b.next_run)}>{b.next_run ? ago(b.next_run) : "–"}</dd>
      </dl>
    </div>
    <div class="mt-3 flex flex-wrap items-end justify-between gap-3">
      <RunStrip {days} href={runHref} selected={shown} name={b.name} large />
      <button type="button" class="btn btn-sm" onclick={() => (allRuns = true)}>View All Runs</button>
    </div>
  </section>

  <section class="mt-5" aria-labelledby="run-heading">
    <h2 id="run-heading" class="font-semibold">
      {#if shown === null}Runs{:else if newest}Latest Run{:else if shownDay}Run on {shownDay.label.split(":")[0]}{:else}Earlier Run{/if}
    </h2>
    <div class="mt-2">
      {#if shown === null}
        <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">
          No runs.
        </p>
      {:else}
        {#key shown}<RunView runId={shown} />{/key}
      {/if}
    </div>
  </section>

  <PreviewView backupId={b.id} has={b.has_preview} previewing={b.previewing} />

  <!-- Looked at rarely: closed until opened, and an opened one stays open on this device. -->
  <section class="card mt-4" aria-label="Sources">
    <Disclosure section label="Sources" summary={covers(b.sources)} remember="backup-what">
      <ul class="divide-y divide-line">
        {#each b.sources as s (s.kind + s.stack + s.path)}
          <li class="py-1.5">
            {#if s.kind === "server"}
              Server Settings
            {:else if s.kind === "path"}
              <span class="block truncate" title={s.path}>{s.path}</span>
            {:else}
              <span class="font-semibold">{s.label}</span>
              {#if s.folders.length > 0}
                <ul class="mt-1 grid gap-0.5 pl-4 text-xs">
                  {#each s.folders as f (f.key)}
                    <li>
                      <span class={f.skipped ? "text-muted line-through" : ""}>{f.label}</span>
                      {#if f.skipped}<span class="ml-1 text-muted">Skipped</span>{/if}
                      {#if !f.skipped && f.host_path}<span class="ml-2 text-muted">{f.host_path}</span>{/if}
                      {#if !f.skipped && f.problem}<div class="text-warn">{f.problem}</div>{/if}
                    </li>
                  {/each}
                </ul>
              {:else if !s.problem}
                <span class="block text-xs text-muted">Settings only</span>
              {/if}
            {/if}
            {#if s.problem}<div class="text-xs text-warn">{s.problem}</div>{/if}
          </li>
        {:else}
          <li class="py-1.5 text-warn">No sources. Edit the backup to pick what to copy.</li>
        {/each}
      </ul>
    </Disclosure>
  </section>

  <section class="card mt-4" aria-label="Destinations and schedule">
    <Disclosure section label="Destinations & Schedule" summary={destinationCount(b)} remember="backup-where">
      {#if b.destinations.length > 0}
        <table class="w-full border-collapse text-left">
          <thead>
            <tr class="border-b border-line">
              <th scope="col" class="label py-1.5 pr-3">Destination</th>
              <th scope="col" class="label py-1.5 pr-3">Kind</th>
              <th scope="col" class="label py-1.5">State</th>
            </tr>
          </thead>
          <tbody>
            {#each b.destinations as d (d.id)}
              <tr class="border-b border-line align-baseline last:border-0">
                <td class="py-1.5 pr-3">
                  {d.name}
                  {#if !d.ready}<div class="text-xs text-warn">Runs skip it until its password is saved.</div>{/if}
                </td>
                <td class="py-1.5 pr-3 text-muted">{KIND_LABEL[d.kind]}</td>
                <td class="py-1.5">{#if d.ready}<Pill tone="ok">Ready</Pill>{:else}<Pill tone="warn">Skipped</Pill>{/if}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      {:else}
        <p class="py-1.5 text-warn">No destination is set. Edit the backup to pick one.</p>
      {/if}
      <dl class="mt-3 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
        <dt class="text-muted">Schedule</dt>
        <dd><Schedule cron={b.schedule} /></dd>
        <dt class="text-muted">Enabled</dt>
        <dd>{b.enabled ? "Yes" : "No"}</dd>
      </dl>
    </Disclosure>
  </section>

  {#if editing}
    <BackupForm
      backup={b}
      coverage={coverage.data}
      destinations={destinations.data ?? []}
      onSaved={() => {
        editing = false;
        void refresh();
      }}
      onClose={() => (editing = false)}
      onDelete={() => {
        editing = false;
        deleting = true;
      }}
      onConfirmPassword={(d) => (password = d)}
    />
  {/if}

  {#if allRuns}
    <RunsDialog
      backup={b}
      onSelect={(r) => {
        allRuns = false;
        void open(r);
      }}
      onClose={() => (allRuns = false)}
    />
  {/if}

  {#if password}
    <PasswordDialog
      destination={password}
      generated=""
      onDone={() => {
        password = null;
        void refresh();
      }}
    />
  {/if}

  {#if stopping}
    <Modal
      open={true}
      onOpenChange={(o) => !o && (stopping = false)}
      title={b.previewing ? `Stop Preview of "${b.name}"` : `Stop Run of "${b.name}"`}
      description={b.previewing ? "The preview will end without a result." : "The run will stop now. Files already copied will be retained at the destination."}
    >
      {#if error}<p class="text-bad">{error}</p>{/if}
      {#snippet actions()}
        <button type="button" class="btn btn-danger" disabled={stop.isPending} onclick={() => stop.mutate()}>
          {stop.isPending ? "Stopping…" : b.previewing ? "Stop Preview" : "Stop Run"}
        </button>
      {/snippet}
    </Modal>
  {/if}

  {#if deleting}
    <Modal
      open={true}
      onOpenChange={(o) => !o && (deleting = false)}
      title={`Delete Backup "${b.name}"`}
      description="The backup configuration and schedule will be permanently deleted. Existing snapshots and copies will be retained."
    >
      {#if error}<p class="text-bad">{error}</p>{/if}
      {#snippet actions()}
        <button type="button" class="btn btn-danger" disabled={remove.isPending} onclick={() => remove.mutate()}>Delete</button>
      {/snippet}
    </Modal>
  {/if}
{/if}
