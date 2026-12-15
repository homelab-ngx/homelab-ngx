<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { tick, untrack } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, ProblemError, type Draft, type MarketplaceSearchApp, type Stack } from "#lib/api/client.ts";
  import { busy, fetchStack, fetchUpdates, keys, markStale, poll } from "#lib/api/queries.ts";
  import { AddWizard, STEPS } from "#lib/add-wizard.svelte.ts";
  import { CheckSession, stackCalls } from "#lib/check-session.svelte.ts";
  import GrantsTable, { GRANT_KIND_LABEL } from "#lib/components/GrantsTable.svelte";
  import Help from "#lib/components/Help.svelte";
  import MarketplaceSearch from "#lib/components/MarketplaceSearch.svelte";
  import MarketplacesDialog from "#lib/components/MarketplacesDialog.svelte";
  import OperationCard from "#lib/components/OperationCard.svelte";
  import PathInput from "#lib/components/PathInput.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StackIcon from "#lib/components/StackIcon.svelte";
  import StackMappings from "#lib/components/StackMappings.svelte";
  import { marketplaceAppKey } from "#lib/marketplace.ts";
  import { serviceDisplayName, serviceUnitParts } from "#lib/stack-wizard.ts";
  import { serviceIcon, stackTitle, validStackName } from "#lib/stacks.ts";

  type Kind = "marketplace" | "git" | "folder" | "write";
  const KINDS: [Kind, string][] = [
    ["marketplace", "Marketplace"],
    ["git", "Git Repository"],
    ["folder", "Local Directory"],
    ["write", "Write a Stack"],
  ];

  const client = useQueryClient();
  const calls = stackCalls();
  const session = new CheckSession(calls, client);
  const wizard = new AddWizard(session, calls, client);

  let kind = $state<Kind>("marketplace");
  let searchQuery = $state("");
  let marketplaceSource = $state<string | null>(null);
  let marketplacePickedUnit = $state<string | null>(null);
  let addingKey = $state<string | null>(null);
  let marketplacesOpen = $state(false);
  /** The marketplace app's name was taken: its step asks for another one. */
  let askName = $state(false);
  let url = $state("");
  let folder = $state("");
  /** The name to install under; empty takes the one the stack suggests. */
  let chosenName = $state("");
  let nameInput = $state<HTMLInputElement | null>(null);
  /** Errors of reading a source or starting a draft; the session keeps its own. */
  let pageError = $state("");
  let writing = $state(false);

  interface PrivateKeyPrompt {
    source: string;
    publicKey: string;
    fingerprint: string;
    deployKeyUrl: string;
  }
  let privateKey = $state<PrivateKeyPrompt | null>(null);
  let copied = $state(false);

  /** The added stack: the one the wizard read, or ?stack= when a written or listed stack continues here. */
  const name = $derived(wizard.name ?? page.url.searchParams.get("stack"));
  const error = $derived(pageError || session.error);
  const working = $derived(wizard.working || writing);
  const answer = $derived(session.answer);

  /** What goes to the daemon as the source: the text as typed. It reads it, and says why when it cannot. */
  const source = $derived(
    kind === "marketplace"
      ? marketplaceSource
      : kind === "git"
        ? url.trim() || null
        : kind === "folder"
          ? folder.trim() || null
          : null,
  );
  const shownKey = $derived(privateKey && privateKey.source === source ? privateKey : null);

  const nameHint = $derived(
    chosenName.trim() && !validStackName(chosenName.trim())
      ? "Up to 32 lowercase letters, digits and dashes, starting with a letter."
      : "",
  );

  const stack = createQuery(() => ({
    queryKey: keys.stack(name ?? ""),
    queryFn: () => fetchStack(name!),
    enabled: name !== null,
    refetchInterval: (q) => (q.state.data && busy(q.state.data) ? poll.live : false),
  }));
  const attempts = createQuery(() => ({
    queryKey: keys.updates(name ?? ""),
    queryFn: () => fetchUpdates(name!, 1),
    enabled: wizard.installing,
    refetchInterval: stack.data && busy(stack.data) ? poll.live : false,
  }));

  const svcByUnit = $derived(new Map(session.services.map((svc) => [svc.unit, svc])));
  const declinedGrants = $derived(answer?.declined ?? []);
  const hasLastLocked = $derived(session.services.some((svc) => svc.lock_reason === "last_service"));

  // A stack that loads here is opened (?stack=), and checked again when its variables change.
  $effect(() => {
    const s = stack.data;
    if (s) untrack(() => wizard.seen(s));
  });

  /** Starts a draft from the template and opens the editor. */
  async function write() {
    const n = chosenName.trim();
    if (!validStackName(n)) return;
    pageError = "";
    writing = true;
    try {
      const d = await call<Draft>(api.POST("/drafts", { body: { name: n } }));
      client.setQueryData(keys.draft(d.name), d);
      await markStale(client, "drafts");
      await goto(`/stacks/drafts/${encodeURIComponent(d.name)}`);
    } catch (err) {
      pageError = describe(err);
    } finally {
      writing = false;
    }
  }

  async function submitSource(src: string, requestedName: string, fromMarketplace: boolean, pickedUnit: string | null = null) {
    pageError = "";
    addingKey = fromMarketplace ? marketplaceAppKey({ source: src, unit: pickedUnit ?? "" }) : null;
    try {
      await wizard.read(src, requestedName, pickedUnit);
      privateKey = null;
    } catch (err) {
      if (err instanceof ProblemError && err.code === "private_repo" && typeof err.extra.public_key === "string" && err.extra.public_key) {
        privateKey = {
          source: src,
          publicKey: err.extra.public_key,
          fingerprint: typeof err.extra.fingerprint === "string" ? err.extra.fingerprint : "",
          deployKeyUrl: typeof err.extra.deploy_key_url === "string" ? err.extra.deploy_key_url : "",
        };
        copied = false;
      } else if (err instanceof ProblemError && (err.code === "stack_exists" || err.code === "iface_taken")) {
        privateKey = null;
        pageError = `${describe(err)}. Set another name below.`;
        // The step stays as it is, the picked app with it: only the name changes.
        if (fromMarketplace) askName = true;
        await tick();
        nameInput?.focus();
      } else {
        privateKey = null;
        pageError = describe(err);
      }
    } finally {
      addingKey = null;
    }
  }

  async function submitAdd() {
    const market = kind === "marketplace";
    if (!source || ((!market || askName) && nameHint)) return;
    const requested = !market || askName ? chosenName.trim() : "";
    await submitSource(source, requested, market, market ? marketplacePickedUnit : null);
  }

  async function addFromMarketplace(app: MarketplaceSearchApp) {
    // A stack with no apps has no unit: nothing is preselected.
    const unit = app.unit || null;
    // The app just added under a name of the operator's: the same stack again.
    const named = wizard.nameReadFor(app.source, unit);
    if (named) {
      await submitSource(app.source, named, true, unit);
      return;
    }
    marketplaceSource = app.source;
    marketplacePickedUnit = unit;
    askName = false;
    chosenName = "";
    await submitSource(app.source, "", true, unit);
  }

  /** Another kind of source drops a name asked for the last one. */
  function leaveNameRetry() {
    if (!askName) return;
    askName = false;
    chosenName = "";
    pageError = "";
  }

  async function copyKey() {
    if (!shownKey) return;
    try {
      if (navigator.clipboard) await navigator.clipboard.writeText(shownKey.publicKey);
      copied = true;
    } catch {
      copied = false;
    }
  }

  async function add(e: SubmitEvent) {
    e.preventDefault();
    if (kind === "write") return write();
    await submitAdd();
  }

  function back() {
    pageError = "";
    wizard.back();
  }

  function next() {
    pageError = "";
    wizard.next();
  }

  /** Leaves the wizard; a stack it added and did not install is removed. */
  async function cancel() {
    pageError = "";
    try {
      await wizard.cancel();
      await goto("/stacks");
    } catch (e) {
      pageError = `Cancel: ${describe(e)}`;
    }
  }
</script>

{#snippet stackFacts(s: Stack)}
  <dl class="mt-1 flex flex-wrap gap-x-4 gap-y-0.5 text-xs">
    <div class="flex min-w-0 gap-1.5"><dt class="text-muted">Stack</dt><dd class="truncate">{stackTitle(s)}</dd></div>
    <div class="flex min-w-0 gap-1.5">
      <dt class="text-muted">Source</dt>
      <dd class="truncate">{s.draft ? "written in the dashboard" : s.source_parts.name}</dd>
    </div>
    {#if s.source_parts.folder}
      <div class="flex min-w-0 gap-1.5"><dt class="text-muted">Directory</dt><dd class="truncate">{s.source_parts.folder}</dd></div>
    {/if}
    <div class="flex gap-1.5"><dt class="text-muted">Revision</dt><dd class="tabular-nums">{s.fetched.rev.slice(0, 7)}</dd></div>
  </dl>
{/snippet}

{#snippet deployKeyCard()}
  {#if shownKey}
    <section class="card mt-4 max-w-2xl" aria-labelledby="deploy-key-h">
      <h2 id="deploy-key-h" class="font-semibold">Deploy Key Needed</h2>
      <p class="mt-1 text-muted">The repository is private. Add this read-only deploy key to it, then retry.</p>
      <pre class="mt-3 overflow-x-auto rounded-md bg-sunken p-3 text-xs">{shownKey.publicKey}</pre>
      {#if shownKey.fingerprint}<p class="mt-1.5 text-xs text-muted">{shownKey.fingerprint}</p>{/if}
      <div class="mt-3 flex flex-wrap items-center gap-2">
        <button type="button" class="btn" onclick={copyKey}>{copied ? "Copied" : "Copy Key"}</button>
        {#if shownKey.deployKeyUrl}
          <a class="btn" href={shownKey.deployKeyUrl} target="_blank" rel="noopener noreferrer">Open Deploy Keys</a>
        {/if}
        <button type="button" class="btn btn-primary" disabled={working} onclick={() => void submitAdd()}>
          {working ? "Retrying…" : "Retry"}
        </button>
      </div>
    </section>
  {/if}
{/snippet}

<svelte:head><title>Add Stack · Homelab-ngx</title></svelte:head>

<p class="text-muted"><a class="link" href="/stacks">Stacks</a> /</p>
<h1 class="mt-1 text-xl font-semibold">Add Stack</h1>

<ol class="mt-4 flex flex-wrap gap-2" aria-label="Steps">
  {#each STEPS as label, i (label)}
    {@const st = wizard.status(i)}
    <li
      aria-current={st === "current" ? "step" : undefined}
      class="rounded-full border px-3 py-0.5 text-xs {st === 'current'
        ? 'border-accent font-semibold text-accent'
        : st === 'done'
          ? 'border-line text-ok'
          : 'border-line text-muted'}"
    >
      {i + 1} · {label}
    </li>
  {/each}
</ol>

{#if error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
{/if}

{#if wizard.installing && stack.data?.operation}
  {@const s = stack.data}
  <div class="mt-5 max-w-2xl"><OperationCard stack={s} attempt={attempts.data?.[0]} /></div>
  <a class="btn mt-3 {!busy(s) && !s.operation?.error ? 'btn-primary' : ''}" href="/stacks/{s.name}">Open Stack</a>
{:else if wizard.step === 0}
  <fieldset class="mt-5 grid max-w-4xl grid-cols-2 gap-3 sm:grid-cols-4">
    <legend class="label mb-2">
      <Help label="Source">
        Search configured marketplaces, paste a git repository URL (private repositories use an SSH deploy key), pick a
        git checkout on this host, or write a stack in the dashboard.
      </Help>
    </legend>
    {#each KINDS as [value, label] (value)}
      <label class="card flex cursor-pointer items-center gap-2.5 px-3 py-2.5 has-checked:border-accent">
        <input type="radio" name="kind" {value} bind:group={kind} onchange={leaveNameRetry} class="accent-accent" />
        {label}
      </label>
    {/each}
  </fieldset>

  {#if kind === "marketplace"}
    {@render deployKeyCard()}

    {#if askName && marketplaceSource}
      <form
        class="mt-4 flex max-w-2xl flex-col gap-1"
        onsubmit={(e) => {
          e.preventDefault();
          void submitAdd();
        }}
      >
        <span class="label">Name</span>
        <div class="flex max-w-md gap-2">
          <input
            bind:this={nameInput}
            class="input min-w-0 flex-1"
            bind:value={chosenName}
            aria-label="Name"
            autocomplete="off"
            spellcheck="false"
            required
            aria-invalid={!!nameHint}
          />
          <button type="submit" class="btn btn-primary" disabled={!chosenName.trim() || !!nameHint || working}>
            {working ? "Reading…" : "Add"}
          </button>
        </div>
        {#if nameHint}<p class="text-warn">{nameHint}</p>{/if}
      </form>
    {/if}

    <MarketplaceSearch
      query={searchQuery}
      onQueryChange={(q) => (searchQuery = q)}
      {working}
      {addingKey}
      onAdd={(app) => void addFromMarketplace(app)}
      onOpenMarketplaces={() => (marketplacesOpen = true)}
    />
  {:else}
    <form class="mt-4 flex max-w-2xl flex-col gap-4" onsubmit={add}>
      {#if kind === "git"}
        <div class="flex flex-col gap-1">
          <span class="label">
            <Help label="URL">For a branch, paste its page (…/tree/dev) or add ?ref=dev to a git+https:// URL.</Help>
          </span>
          <input class="input" bind:value={url} aria-label="URL" placeholder="https://github.com/owner/homelab-paperless" autocomplete="off" spellcheck="false" required />
        </div>
      {:else if kind === "folder"}
        <label class="flex flex-col gap-1">
          <span class="label">Path</span>
          <PathInput bind:value={folder} placeholder="/srv/stacks/paperless" required />
        </label>
      {/if}

      <div class="flex max-w-xs flex-col gap-1">
        <span class="label">
          <Help label="Name">
            The stack's services and directories are named after it, so it cannot change later; its label on the dashboard can.
            {#if kind !== "write"}Empty uses the stack's own name. Another name installs the same stack a second time.{/if}
          </Help>
        </span>
        <input
          bind:this={nameInput}
          class="input"
          bind:value={chosenName}
          aria-label="Name"
          placeholder={kind === "write" ? "mysite" : "default: the stack's own"}
          autocomplete="off"
          spellcheck="false"
          required={kind === "write"}
          aria-invalid={!!nameHint}
        />
      </div>
      {#if nameHint}<p class="text-warn">{nameHint}</p>{/if}

      <div>
        {#if kind === "write"}
          <button type="submit" class="btn btn-primary" disabled={!validStackName(chosenName.trim()) || working}>
            {working ? "Starting…" : "Start Writing"}
          </button>
        {:else}
          <button type="submit" class="btn btn-primary" disabled={!source || !!nameHint || working}>{working ? "Reading…" : "Read Source"}</button>
        {/if}
      </div>
    </form>
    {@render deployKeyCard()}
  {/if}
  <MarketplacesDialog open={marketplacesOpen} onOpenChange={(o) => (marketplacesOpen = o)} />
{:else if stack.data && answer}
  {@const s = stack.data}
  {#if wizard.step === 1}
    <section class="card mt-5 max-w-2xl" aria-labelledby="services-step-h">
      <h2 id="services-step-h" class="font-semibold">
        <Help label="Services">
          Services this stack runs. Unchecked ones start disabled and stay stopped across restarts and updates. They can be enabled later on the stack page.
        </Help>
      </h2>
      {@render stackFacts(s)}
      <ul class="mt-2 divide-y divide-line">
        {#each session.services as svc (svc.unit)}
          {@const checked = svc.on}
          {@const required = svc.lock_reason === "required"}
          {@const lastOne = svc.lock_reason === "last_service"}
          {@const locked = svc.locked}
          {@const label = serviceDisplayName(svc, s.name)}
          {@const sub = serviceUnitParts(svc, svcByUnit, s.name)}
          <li>
            <label class="flex items-center gap-3 py-2 {locked ? 'cursor-default' : 'cursor-pointer'}">
              <input
                type="checkbox"
                class="size-4 shrink-0 accent-accent disabled:opacity-55"
                {checked}
                disabled={session.busy || locked}
                onchange={(e) => void session.toggle({ service: svc.unit, on: e.currentTarget.checked })}
              />
              <StackIcon src={serviceIcon(s, svc)} name={label} size="sm" dim={!checked} />
              <span class="min-w-0 flex-1">
                <span class="block truncate">{label}</span>
                <span class="block truncate text-xs text-muted">{sub.units.join(", ")}{#if sub.needs.length} · needs {sub.needs.join(", ")}{/if}</span>
              </span>
              {#if required}
                <span class="shrink-0 text-xs text-muted">required</span>
              {:else if lastOne}
                <span class="shrink-0 text-xs text-muted">last one</span>
              {:else if !checked}
                <Pill tone="idle">Disabled</Pill>
              {/if}
            </label>
          </li>
        {/each}
      </ul>
      {#if hasLastLocked}
        <p class="mt-2 text-xs text-muted">A stack runs at least one service.</p>
      {:else if session.cascade}
        {@const c = session.cascade}
        {@const many = c.affected.length > 1}
        <p class="mt-2 text-xs text-muted">
          {#if c.action === "disabled"}
            {c.affected.join(", ")} {many ? "are" : "is"} also off, since {many ? "they need" : "it needs"} {c.target}.
          {:else}
            {c.affected.join(", ")} {many ? "are" : "is"} also on, since {c.target} needs {many ? "them" : "it"}.
          {/if}
        </p>
      {/if}
    </section>
    <div class="mt-4 flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={back}>Back</button>
      <button type="button" class="btn" disabled={working} onclick={() => void cancel()}>Cancel</button>
      <button type="button" class="btn btn-primary" onclick={next}>Next</button>
    </div>
  {:else if wizard.step === 2}
    <section class="card mt-5 max-w-4xl" aria-labelledby="asks-h">
      <h2 id="asks-h" class="font-semibold">
        <Help label="Access">
          What the stack may reach outside its own container: host directories, web addresses, ports, the GPU. Unchecked grants are declined and can be changed later.
        </Help>
      </h2>
      {#if !wizard.hasServicesStep}{@render stackFacts(s)}{/if}
      <div class="mt-2">
        <GrantsTable rows={session.grantRows} mode="select" disabled={session.busy} onToggle={(row, approved) => void session.toggle({ grant: row.key, on: approved })} />
      </div>
      {#if session.declinedMayFail.length > 0}
        <p class="mt-2 text-xs text-warn">
          The stack may not start without {session.declinedMayFail.map((k) => GRANT_KIND_LABEL[k]).join(", ")}. A failed start rolls back.
        </p>
      {/if}
      {#if s.source_dirty}<p class="mt-2 text-xs text-warn">Uncommitted changes in the directory are not installed.</p>{/if}
    </section>
    <div class="mt-4 flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={back}>Back</button>
      <button type="button" class="btn" disabled={working} onclick={() => void cancel()}>Cancel</button>
      <button type="button" class="btn btn-primary" onclick={next}>Next</button>
    </div>
  {:else if wizard.step === 3}
    {@const missing = answer.missing_variables}
    {@const ready = session.ready}
    <div class="mt-5 max-w-2xl">
      <StackMappings stack={s} declinedGrants={declinedGrants} hideDeclinedPaths />
    </div>
    {#if !ready}
      <p class="mt-3 text-xs text-warn">
        {#if s.variables_key_mismatch}
          The variables are sealed to another host's key. Unlock them on the stack's page first.
        {:else if s.variables_error}
          {s.variables_error}
        {:else if missing.length}
          These variables must be set before install: {missing.join(", ")}.
        {:else}
          The stack's variables could not be read. See the daemon's log.
        {/if}
      </p>
    {/if}
    {#if !wizard.hasAccessStep && s.source_dirty}<p class="mt-2 text-xs text-warn">Uncommitted changes in the directory are not installed.</p>{/if}
    <div class="mt-4 flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={back}>Back</button>
      <a class="btn" href="/stacks/{s.name}">Install Later</a>
      <button type="button" class="btn" disabled={working} onclick={() => void cancel()}>Cancel</button>
      <button type="button" class="btn btn-primary" disabled={working || session.busy || !ready} onclick={() => void wizard.install()}>Approve and Install</button>
    </div>
  {/if}
{:else if name}
  <p class="mt-5 text-muted">Loading…</p>
{/if}
