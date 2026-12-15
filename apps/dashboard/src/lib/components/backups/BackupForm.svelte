<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import PathInput from "#lib/components/PathInput.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import {
    draftOf,
    draftProblem,
    inputOf,
    KIND_LABEL,
    newSource,
    allTicked,
    parseSchedule,
    selectableStacks,
    tickStacks,
    toCron,
    WEEKDAYS,
    type Backup,
    type Coverage,
    type Destination,
    type SourceDraft,
  } from "#lib/backups.ts";

  interface Props {
    /** The backup to change; null makes a new one. */
    backup: Backup | null;
    coverage: Coverage | undefined;
    destinations: Destination[];
    /** Stacks to tick when the form opens. */
    preselect?: string[];
    onSaved: () => void;
    onClose: () => void;
    onDelete?: (b: Backup) => void;
    /** The operator wants to confirm a restic destination's password. */
    onConfirmPassword: (d: Destination) => void;
    /** What a stack is called on the dashboard; its name by default. */
    stackTitle?: (stack: string) => string;
  }
  let { backup, coverage, destinations, preselect = [], onSaved, onClose, onDelete, onConfirmPassword, stackTitle = (n) => n }: Props =
    $props();

  const id = $props.id();
  /** The editable copy; the form is mounted anew for each backup. */
  let draft = $state(
    untrack(() => {
      const d = draftOf(backup);
      for (const stack of preselect) {
        if (!d.sources.some((s) => s.kind === "stack" && s.stack === stack)) {
          d.sources.push(newSource("stack", { stack }));
        }
      }
      return d;
    }),
  );
  let error = $state("");
  let pending = $state(false);

  const problem = $derived(draftProblem(draft));
  const allStacks = $derived(coverage?.stacks ?? []);
  const stackOf = (name: string) => allStacks.find((s) => s.stack === name);
  /** Stacks this backup already included when opened: kept visible even when stopped. */
  const initialStacks = untrack(() => new Set(draft.sources.filter((s) => s.kind === "stack").map((s) => s.stack)));
  /** Stacks this backup includes that are no longer installed. */
  const orphans = $derived(draft.sources.filter((s) => s.kind === "stack" && !stackOf(s.stack)));
  const custom = $derived(draft.sources.filter((s) => s.kind === "path"));
  const hasServer = $derived(draft.sources.some((s) => s.kind === "server"));
  const stackSource = (name: string) => draft.sources.find((s) => s.kind === "stack" && s.stack === name);
  /** Running stacks, plus any stopped stack that this backup already includes. */
  const stacks = $derived(allStacks.filter((st) => st.running || initialStacks.has(st.stack) || !!stackSource(st.stack)));

  function setServer(on: boolean) {
    if (on && !hasServer) draft.sources.unshift(newSource("server"));
    if (!on) draft.sources = draft.sources.filter((s) => s.kind !== "server");
  }
  /** Settings of stacks unticked in this dialog, so ticking one again brings them back. */
  const parked = new Map<string, SourceDraft>();
  function setStacks(names: string[], on: boolean) {
    draft.sources = tickStacks(draft.sources, names, on, parked);
  }
  const setStack = (name: string, on: boolean) => setStacks([name], on);
  function setFolderIncluded(src: SourceDraft, key: string, include: boolean) {
    if (include) src.skipFolders = src.skipFolders.filter((k) => k !== key);
    else if (!src.skipFolders.includes(key)) src.skipFolders.push(key);
  }
  const selectable = $derived(selectableStacks(stacks));
  const everything = $derived(allTicked(draft.sources, selectable));
  function remove(s: SourceDraft) {
    draft.sources = draft.sources.filter((x) => x !== s);
  }
  function setDestination(destId: number, on: boolean) {
    if (on && !draft.destinations.includes(destId)) draft.destinations.push(destId);
    if (!on) draft.destinations = draft.destinations.filter((d) => d !== destId);
  }

  /** Others that already include a stack, leaving this backup out. */
  const alsoIn = (names: string[]) => names.filter((n) => n !== backup?.name);

  function sourceLabel(s: SourceDraft): string {
    if (s.kind === "server") return "Server Settings";
    if (s.kind === "path") return s.path;
    return stackTitle(s.stack);
  }
  function defaultRemote(s: SourceDraft): string {
    return s.kind === "path" ? s.path.replace(/^\/+/, "") : "";
  }
  function declaredExcludes(s: SourceDraft) {
    if (s.kind !== "stack") return [];
    const st = stackOf(s.stack);
    if (!st) return [];
    return st.folders
      .filter((f) => !s.skipFolders.includes(f.key))
      .flatMap((f) => f.excludes.map((e) => ({ folder: f.label, ...e })));
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (problem) return;
    pending = true;
    error = "";
    try {
      const body = inputOf(draft);
      if (backup) await call(api.PATCH("/backups/{id}", { params: { path: { id: backup.id } }, body }));
      else await call(api.POST("/backups", { body }));
      onSaved();
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title={backup ? `Edit Backup "${backup.name}"` : "New Backup"} wide>
  <form id="{id}-form" class="grid gap-6" onsubmit={submit}>
    <div class="grid gap-1 sm:max-w-sm">
      <label for="{id}-name" class="text-muted">Name</label>
      <input id="{id}-name" class="input" autocomplete="off" placeholder="Everything important" bind:value={draft.name} />
    </div>

    <fieldset class="grid gap-3">
      <legend class="mb-2 font-semibold">What to Back Up</legend>

      <div class="flex flex-wrap items-center gap-x-2">
        <input type="checkbox" class="accent-accent" aria-label="Server Settings" checked={hasServer} onchange={(e) => setServer(e.currentTarget.checked)} />
        <Help label="Server Settings">
          Backup configurations, destinations, notification channels, host settings, array roles and stack deploy keys. Needed to restore settings on a rebuilt server.
        </Help>
      </div>

      {#if selectable.length > 1}
        <div class="flex flex-wrap items-center gap-2">
          <span class="text-muted">Stacks</span>
          <button type="button" class="btn btn-sm" aria-label="{everything ? 'Deselect' : 'Select'} all stacks" onclick={() => setStacks(selectable, !everything)}>
            {everything ? "Deselect All" : "Select All"}
          </button>
        </div>
      {/if}

      {#if stacks.length > 0}
        <ul class="grid gap-2">
          {#each stacks as st (st.stack)}
            {@const src = stackSource(st.stack)}
            {@const others = alsoIn(st.covered_by)}
            <li class="rounded-md border border-line px-3 py-2">
              <label class="flex items-start gap-2">
                <input
                  type="checkbox"
                  class="mt-0.5 accent-accent"
                  aria-label={stackTitle(st.stack)}
                  checked={!!src}
                  onchange={(e) => setStack(st.stack, e.currentTarget.checked)}
                />
                <span class="min-w-0 flex-1">
                  <span class="font-semibold">{stackTitle(st.stack)}</span>
                  {#if st.folders.length === 0}
                    <span class="block text-xs text-muted">Settings only</span>
                  {:else if !src}
                    <span class="block truncate text-xs text-muted">{st.folders.map((f) => f.label).join(", ")}</span>
                  {/if}
                  {#if others.length > 0}<span class="block text-xs text-muted">Also in {others.join(", ")}</span>{/if}
                </span>
              </label>
              {#if src && st.folders.length > 0}
                <ul class="mt-2 ml-6 grid gap-1.5 border-l border-line pl-3">
                  {#each st.folders as f (f.key)}
                    {@const included = !src.skipFolders.includes(f.key)}
                    <li>
                      <label class="flex items-start gap-2">
                        <input
                          type="checkbox"
                          class="mt-0.5 accent-accent"
                          aria-label="{stackTitle(st.stack)}: {f.label}"
                          checked={included}
                          onchange={(e) => setFolderIncluded(src, f.key, e.currentTarget.checked)}
                        />
                        <span class="min-w-0 flex-1">
                          <span class={included ? "" : "text-muted line-through"}>{f.label}</span>
                          {#if !included}<span class="ml-1.5 text-xs text-muted">Skipped</span>{/if}
                          <span class="block truncate text-xs text-muted" title={f.host_path || undefined}>{f.host_path || "–"}</span>
                          {#if f.problem && included}<span class="block text-xs text-warn">{f.problem}</span>{/if}
                        </span>
                      </label>
                    </li>
                  {/each}
                </ul>
              {/if}
            </li>
          {/each}
        </ul>
      {:else}
        <p class="text-muted">No stacks installed yet.</p>
      {/if}

      {#if orphans.length > 0}
        <div>
          <h3 class="font-semibold">
            <Help label="Removed Stacks">
              These stacks are no longer installed. Each run reports them as failed until they are removed here.
            </Help>
          </h3>
          <ul class="mt-1 grid gap-1.5">
            {#each orphans as s (s.stack)}
              <li class="flex flex-wrap items-center gap-3">
                <span class="min-w-0 truncate" title={s.stack}>{s.stack}</span>
                <Pill tone="warn">Missing</Pill>
                <button type="button" class="btn btn-sm" onclick={() => remove(s)}>Remove Stack</button>
              </li>
            {/each}
          </ul>
        </div>
      {/if}

      <div>
        <h3 class="font-semibold">
          <Help label="Other Directories">Any directory on the host, as its full path. For data that belongs to no stack.</Help>
        </h3>
        <div class="mt-1 grid gap-1.5">
          {#each custom as s, i (i)}
            <div class="flex items-center gap-1.5">
              <PathInput class="flex-1" aria-label="Directory path" placeholder="/var/mnt/pool/documents" bind:value={s.path} />
              <button type="button" class="btn btn-sm" aria-label="Remove {s.path || 'this directory'}" onclick={() => remove(s)}>Remove Directory</button>
            </div>
          {/each}
          <div><button type="button" class="btn btn-sm" onclick={() => draft.sources.push(newSource("path"))}>Add Directory</button></div>
        </div>
      </div>
    </fieldset>

    <fieldset class="grid gap-1.5">
      <legend class="mb-2 font-semibold">
        <Help label="Destinations">Several destinations keep copies in several places. A run shows the result for each.</Help>
      </legend>
      {#each destinations as d (d.id)}
        {@const ready = d.kind !== "restic" || d.password_confirmed}
        <div class="flex flex-wrap items-center gap-2">
          <label class="flex items-center gap-2">
            <input type="checkbox" class="accent-accent" checked={draft.destinations.includes(d.id)} onchange={(e) => setDestination(d.id, e.currentTarget.checked)} />
            {d.name}
            <span class="text-muted">{d.kind === "s3" ? `${KIND_LABEL.s3}, cannot be restored` : KIND_LABEL[d.kind]}</span>
          </label>
          {#if !ready}
            <Pill tone="warn">Skipped</Pill>
            <button type="button" class="btn btn-sm" onclick={() => onConfirmPassword(d)}>Save Recovery Kit</button>
          {/if}
        </div>
      {:else}
        <p class="text-muted">No destinations. Add one under Destinations first.</p>
      {/each}
    </fieldset>

    <fieldset class="grid gap-2">
      <legend class="mb-2 font-semibold">Schedule</legend>
      <label class="flex flex-wrap items-center gap-2">
        <input type="radio" class="accent-accent" name="{id}-when" value="daily" bind:group={draft.schedule.mode} />
        Every day
      </label>
      <label class="flex flex-wrap items-center gap-2">
        <input type="radio" class="accent-accent" name="{id}-when" value="weekly" bind:group={draft.schedule.mode} />
        Every week
      </label>
      <label class="flex flex-wrap items-center gap-2">
        <input type="radio" class="accent-accent" name="{id}-when" value="manual" bind:group={draft.schedule.mode} />
        Manual only
      </label>
      {#if draft.schedule.mode === "custom"}
        <label class="flex flex-wrap items-center gap-2">
          <input type="radio" class="accent-accent" name="{id}-when" value="custom" bind:group={draft.schedule.mode} />
          Custom <span class="text-muted">{draft.schedule.cron} (under Advanced)</span>
        </label>
      {/if}
      {#if draft.schedule.mode === "daily" || draft.schedule.mode === "weekly"}
        <div class="flex flex-wrap items-end gap-3">
          {#if draft.schedule.mode === "weekly"}
            <div class="grid gap-1">
              <label for="{id}-weekday" class="text-muted">Day</label>
              <select id="{id}-weekday" class="input w-auto" bind:value={draft.schedule.weekday}>
                {#each WEEKDAYS as day, i (day)}<option value={i}>{day}</option>{/each}
              </select>
            </div>
          {/if}
          <div class="grid gap-1">
            <label for="{id}-time" class="text-muted">Time</label>
            <input id="{id}-time" class="input w-auto" type="time" required bind:value={draft.schedule.time} />
          </div>
        </div>
      {/if}
      <div class="mt-1 flex flex-wrap items-center gap-x-2">
        <input type="checkbox" class="accent-accent" aria-label="Enabled" bind:checked={draft.enabled} />
        <Help label="Enabled">When disabled, the backup does not run on its schedule, and nothing warns that it has stopped.</Help>
      </div>
    </fieldset>

    <Disclosure label="Advanced" boxed>
      <div class="mt-1 grid gap-5">
        <div class="grid gap-1 sm:max-w-sm">
          <label for="{id}-cron" class="text-muted">
            <Help label="Schedule as Cron">
              Five parts: minute, hour, day of month, month, day of week. 0 */6 * * * runs every six hours. The choice under Schedule rewrites this.
            </Help>
          </label>
          <input
            id="{id}-cron"
            class="input"
            autocomplete="off"
            placeholder="0 4 * * *"
            bind:value={
              () => (draft.schedule.mode === "custom" ? draft.schedule.cron : toCron(draft.schedule)),
              (v) => {
                const p = parseSchedule(v);
                draft.schedule = p.mode === "custom" ? { ...p, cron: v } : p;
              }
            }
          />
        </div>

        {#if draft.sources.some((s) => s.kind === "stack" || (s.kind === "path" && s.path.trim()))}
          <div class="grid gap-3">
            <h3 class="font-semibold">Per Source</h3>
            {#each draft.sources as s, i (i)}
              {#if s.kind === "stack" || (s.kind === "path" && s.path.trim())}
                {@const declared = declaredExcludes(s)}
                <div class="grid gap-2 rounded-md border border-line px-3 py-2">
                  <h4 class="truncate font-semibold" title={sourceLabel(s)}>{sourceLabel(s)}</h4>
                  {#if s.kind === "path"}
                    <div class="grid gap-1">
                      <div class="flex items-baseline justify-between gap-2">
                        <label for="{id}-remote-{i}" class="text-muted">
                          <Help label="Directory at Destination">
                            Where this directory goes at an S3 destination. Empty keeps the path it has on the host; / is the top of the destination.
                          </Help>
                        </label>
                        <span class="text-xs text-muted">optional</span>
                      </div>
                      <input id="{id}-remote-{i}" class="input" autocomplete="off" placeholder={defaultRemote(s) || "Same as on the host"} bind:value={s.remote} />
                    </div>
                  {/if}
                  <div class="flex flex-wrap items-center gap-x-2">
                    <input type="checkbox" class="accent-accent" aria-label="Compare by Size Only" bind:checked={s.sizeOnly} />
                    <Help label="Compare by Size Only">
                      Treats a file as unchanged when its size is the same, whatever its date. For a directory first uploaded with another tool. S3 only.
                    </Help>
                  </div>
                  <div class="grid gap-1.5">
                    <span class="text-muted">
                      <Help label="Skip Patterns">
                        Leaves files out, such as caches. A pattern starts with / (top of the directory) or **/ (anywhere) and may use * and ?. A destination
                        that deletes removed files deletes skipped ones too.
                      </Help>
                    </span>
                    {#if declared.length > 0}
                      <table class="w-full border-collapse text-left text-xs">
                        <thead>
                          <tr class="border-b border-line">
                            <th scope="col" class="label py-1 pr-3">Set by the Stack</th>
                            <th scope="col" class="label py-1">Reason</th>
                          </tr>
                        </thead>
                        <tbody>
                          {#each declared as e, j (`${e.folder}-${e.pattern}-${j}`)}
                            <tr class="align-baseline">
                              <td class="py-0.5 pr-3">{e.pattern}</td>
                              <td class="py-0.5 text-muted">{e.reason || "–"}</td>
                            </tr>
                          {/each}
                        </tbody>
                      </table>
                    {/if}
                    {#each s.excludes as e, j (j)}
                      <div class="flex flex-wrap items-center gap-1.5">
                        <input class="input min-w-0 flex-1 basis-28" aria-label="Skip pattern" autocomplete="off" placeholder="/cache/**" bind:value={e.pattern} />
                        <input class="input min-w-0 flex-1 basis-28" aria-label="Why it is skipped" autocomplete="off" placeholder="Reason" bind:value={e.reason} />
                        <button type="button" class="btn btn-sm" aria-label="Remove the pattern {e.pattern}" onclick={() => s.excludes.splice(j, 1)}>Remove Pattern</button>
                      </div>
                    {/each}
                    <div><button type="button" class="btn btn-sm" onclick={() => s.excludes.push({ pattern: "", reason: "" })}>Add Skip Pattern</button></div>
                  </div>
                </div>
              {/if}
            {/each}
          </div>
        {/if}

        <div class="grid gap-3 sm:grid-cols-2">
          <div class="grid content-start gap-1">
            <div class="flex items-baseline justify-between gap-2">
              <label for="{id}-bwlimit" class="text-muted">
                <Help label="Upload Speed Limit">An amount per second with K, M or G: 4M is four megabytes a second.</Help>
              </label>
              <span class="text-xs text-muted">optional</span>
            </div>
            <input id="{id}-bwlimit" class="input" autocomplete="off" placeholder="No limit" bind:value={draft.bwlimit} />
          </div>
          <div class="grid content-start gap-1">
            <label for="{id}-transfers" class="text-muted">
              <Help label="Files Sent at Once">How many files upload at the same time. 0 lets the tool decide (usually 4). No effect on restic.</Help>
            </label>
            <input id="{id}-transfers" class="input" type="number" min="0" max="64" bind:value={draft.transfers} />
          </div>
        </div>

        <div class="grid gap-1">
          <div class="flex items-baseline justify-between gap-2">
            <label for="{id}-hc" class="text-muted">
              <Help label="Healthcheck Ping">
                A ping address from a service such as Healthchecks.io, or its check id. Called when a run starts and ends, so that service can warn when the
                host goes quiet.
              </Help>
            </label>
            <span class="text-xs text-muted">optional</span>
          </div>
          <input id="{id}-hc" class="input" autocomplete="off" placeholder="https://hc-ping.com/…" bind:value={draft.healthcheck} />
        </div>
      </div>
    </Disclosure>

    {#if error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
    <!-- A disabled button's title does not show on a phone: say what is missing. -->
    {#if problem}<p class="text-muted">{problem}</p>{/if}
  </form>
  {#snippet actions()}
    {#if backup && onDelete}
      <button type="button" class="btn btn-danger" disabled={backup.running} title={backup.running ? "Wait for the run to end." : ""} onclick={() => onDelete(backup)}>Delete Backup</button>
    {/if}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!problem} title={problem}>
      {backup ? "Save" : "Create Backup"}
    </button>
  {/snippet}
</Modal>
