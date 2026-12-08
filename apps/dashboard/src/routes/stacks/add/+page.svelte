<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { tick } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, ProblemError, type Draft, type MarketplaceSearchApp, type Schema, type Stack } from "#lib/api/client.ts";
  import { busy, checkStackEnabled, fetchStack, fetchUpdates, keys, markStale, poll } from "#lib/api/queries.ts";
  import GrantsTable, { GRANT_KIND_LABEL, type GrantRow } from "#lib/components/GrantsTable.svelte";
  import Help from "#lib/components/Help.svelte";
  import MarketplaceSearch from "#lib/components/MarketplaceSearch.svelte";
  import MarketplacesDialog from "#lib/components/MarketplacesDialog.svelte";
  import OperationCard from "#lib/components/OperationCard.svelte";
  import PathInput from "#lib/components/PathInput.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StackIcon from "#lib/components/StackIcon.svelte";
  import StackMappings from "#lib/components/StackMappings.svelte";
  import { marketplaceAppKey, marketplaceSourceGitUrl, preselectedDisabled } from "#lib/marketplace.ts";
  import {
    mayFailKinds,
    serviceDisplayName,
    serviceToggleCascade,
    serviceUnitsLine,
    type ServiceCascade,
    type StackEnabledCheck,
  } from "#lib/stack-wizard.ts";
  import { describeSource, draftOf, folderSource, gitSource, serviceIcon, stackTitle, validStackName } from "#lib/stacks.ts";

  type Kind = "marketplace" | "git" | "folder" | "write";
  type Step = 0 | 1 | 2 | 3;
  const STEPS = ["Source", "Services", "Access", "Configure"] as const;
  const KINDS: [Kind, string][] = [
    ["marketplace", "Marketplace"],
    ["git", "Git repository"],
    ["folder", "Local folder"],
    ["write", "Write it here"],
  ];

  const client = useQueryClient();
  let kind = $state<Kind>("marketplace");
  let searchQuery = $state("");
  let marketplaceSource = $state<string | null>(null);
  let marketplacePickedUnit = $state<string | null>(null);
  let addingKey = $state<string | null>(null);
  let marketplacesOpen = $state(false);
  let url = $state("");
  let branch = $state("");
  let gitPickedUnit = $state<string | null>(null);
  let folder = $state("");
  /** The name to install under; empty takes the one the stack suggests. */
  let chosenName = $state("");
  let nameInput = $state<HTMLInputElement | null>(null);
  let error = $state("");
  let working = $state(false);
  let checking = $state(false);
  /** The added stack; set once the daemon has read its source, or from ?stack= when a written stack continues here. */
  let name = $state<string | null>(page.url.searchParams.get("stack"));
  let currentStep = $state<Step>(0);
  let installing = $state(false);
  let check = $state<StackEnabledCheck | null>(null);
  let serviceCascade = $state<ServiceCascade | null>(null);
  /** Remembers the last source submitted so Back → Next reuses the fetched stack. */
  let addedSource = $state<string | null>(null);
  let addedChosenName = $state("");
  let addedPickedUnit = $state<string | null>(null);
  let initializedFor = $state<string | null>(null);
  let lastVarsSig = $state("");
  let checkSeq = 0;

  interface PrivateKeyPrompt {
    source: string;
    publicKey: string;
    fingerprint: string;
    deployKeyUrl: string;
  }
  let privateKey = $state<PrivateKeyPrompt | null>(null);
  let copied = $state(false);

  const source = $derived(
    kind === "marketplace"
      ? marketplaceSource
      : kind === "git"
        ? gitSource(url, branch)
        : kind === "folder"
          ? folderSource(folder)
          : null,
  );
  const shownKey = $derived(privateKey && privateKey.source === source ? privateKey : null);
  const sourceHint = $derived(
    kind === "git"
      ? url.trim() && !source
        ? "Not a git URL. Use https://github.com/owner/repo, git@host:path or ssh://…"
        : ""
      : kind === "folder" && folder.trim() && !source
        ? "Not an absolute path."
        : "",
  );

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
    enabled: installing,
    refetchInterval: stack.data && busy(stack.data) ? poll.live : false,
  }));

  const svcList = $derived(check?.services ?? []);
  const svcByUnit = $derived(new Map(svcList.map((svc) => [svc.unit, svc])));
  const grantList = $derived(check?.grants ?? []);
  const hasServicesStep = $derived(svcList.length > 1);
  const hasAccessStep = $derived(grantList.length > 0);

  const declinedGrants = $derived(check?.declined ?? []);
  const declinedGrantItems = $derived(grantList.filter((g) => !g.on));
  const grantRows = $derived<GrantRow[]>(
    grantList.map((g) => ({
      key: g.key,
      kind: g.kind,
      subject: g.subject,
      fields: g.fields ?? [],
      reason: g.reason,
      mayFail: Boolean(g.may_fail),
      selectable: true,
      declined: !g.on,
    })),
  );
  const declinedMayFail = $derived(mayFailKinds(declinedGrantItems));
  const hasLastLocked = $derived(svcList.some((svc) => svc.lock_reason === "last_service"));

  function varsSignature(s: Stack): string {
    return (
      JSON.stringify(s.variables.map((v) => [v.name, v.source])) +
      `:${s.variables_ready}:${s.variables_key_mismatch ?? false}:${s.variables_error ?? ""}`
    );
  }

  /** First wizard step after Source for a given check response. */
  function firstStepAfterSource(res: StackEnabledCheck): Step {
    if (res.services.length > 1) return 1;
    if (res.grants.length > 0) return 2;
    return 3;
  }

  async function initFromStack(s: Stack) {
    const seq = ++checkSeq;
    checking = true;
    error = "";
    try {
      const res = await checkStackEnabled(s.name, { rev: s.fetched.rev });
      if (seq !== checkSeq) return;
      check = res;
      serviceCascade = null;
      lastVarsSig = varsSignature(s);
      if (!installing && currentStep === 0) currentStep = firstStepAfterSource(res);
    } catch (err) {
      if (seq === checkSeq) error = describe(err);
    } finally {
      if (seq === checkSeq) checking = false;
    }
  }

  // When opened via ?stack=<name> (e.g. from the draft editor), advance once the stack loads.
  $effect(() => {
    const s = stack.data;
    if (!s || initializedFor === s.name) return;
    initializedFor = s.name;
    void initFromStack(s);
  });

  // When variables are edited in Step 4, re-read the daemon's variables_ready and missing_variables.
  $effect(() => {
    const s = stack.data;
    if (!s || initializedFor !== s.name || !check || installing) return;
    const sig = varsSignature(s);
    if (sig === lastVarsSig) return;
    lastVarsSig = sig;
    const seq = ++checkSeq;
    checkStackEnabled(s.name, { rev: s.fetched.rev, disabled: check.disabled, declined: check.declined })
      .then((res) => {
        if (seq === checkSeq) check = res;
      })
      .catch(() => {});
  });

  function stepStatus(i: number): "done" | "current" | "upcoming" {
    if (installing) {
      if (i === 1 && !hasServicesStep) return "upcoming";
      if (i === 2 && !hasAccessStep) return "upcoming";
      return "done";
    }
    if (i === currentStep) return "current";
    if (i < currentStep) {
      if (i === 1 && !hasServicesStep) return "upcoming";
      if (i === 2 && !hasAccessStep) return "upcoming";
      return "done";
    }
    return "upcoming";
  }

  function goBack() {
    error = "";
    if (currentStep === 3) currentStep = hasAccessStep ? 2 : hasServicesStep ? 1 : 0;
    else if (currentStep === 2) currentStep = hasServicesStep ? 1 : 0;
    else if (currentStep === 1) currentStep = 0;
  }

  function goNext() {
    error = "";
    if (currentStep === 1) currentStep = hasAccessStep ? 2 : 3;
    else if (currentStep === 2) currentStep = 3;
  }

  async function onToggleService(unit: string, checked: boolean) {
    const s = stack.data;
    if (!s || !check) return;
    const seq = ++checkSeq;
    checking = true;
    error = "";
    try {
      const res = await checkStackEnabled(s.name, {
        rev: s.fetched.rev,
        disabled: check.disabled,
        declined: check.declined,
        toggle: { service: unit, on: checked },
      });
      if (seq !== checkSeq) return;
      check = res;
      serviceCascade = serviceToggleCascade(res.services, res.toggle_target ?? unit, checked, res.switched, s.name);
    } catch (err) {
      if (seq === checkSeq) error = describe(err);
    } finally {
      if (seq === checkSeq) checking = false;
    }
  }

  async function onToggleGrant(key: string, checked: boolean) {
    const s = stack.data;
    if (!s || !check) return;
    const seq = ++checkSeq;
    checking = true;
    error = "";
    try {
      const res = await checkStackEnabled(s.name, {
        rev: s.fetched.rev,
        disabled: check.disabled,
        declined: check.declined,
        toggle: { grant: key, on: checked },
      });
      if (seq !== checkSeq) return;
      check = res;
    } catch (err) {
      if (seq === checkSeq) error = describe(err);
    } finally {
      if (seq === checkSeq) checking = false;
    }
  }

  /** Starts a draft from the template and opens the editor. */
  async function write() {
    const n = chosenName.trim();
    if (!validStackName(n)) return;
    error = "";
    working = true;
    try {
      const d = await call<Draft>(api.POST("/drafts", { body: { name: n } }));
      client.setQueryData(keys.draft(d.name), d);
      await markStale(client, "drafts");
      await goto(`/stacks/drafts/${encodeURIComponent(d.name)}`);
    } catch (err) {
      error = describe(err);
    } finally {
      working = false;
    }
  }

  async function switchToGit(src: string, errMsg = "", pickedUnit: string | null = null) {
    const parsed = marketplaceSourceGitUrl(src);
    kind = "git";
    url = parsed.url;
    branch = parsed.branch;
    gitPickedUnit = pickedUnit;
    chosenName = "";
    privateKey = null;
    error = errMsg;
    await tick();
    nameInput?.focus();
  }

  async function applyPreselection(s: Stack, base: StackEnabledCheck, pickedUnit: string | null): Promise<StackEnabledCheck> {
    const disabled = preselectedDisabled(base.services, s.fetched.manifest.services ?? [], pickedUnit);
    if (disabled.length === 0) return base;
    try {
      return await checkStackEnabled(s.name, { rev: s.fetched.rev, disabled });
    } catch {
      return base;
    }
  }

  async function submitSource(src: string, requestedName: string, fromMarketplace: boolean, pickedUnit: string | null = null) {
    // Going Back to Source and continuing unchanged reuses the fetched stack.
    if (stack.data && check && addedSource === src && addedChosenName === requestedName) {
      error = "";
      if (pickedUnit !== addedPickedUnit) {
        const s = stack.data;
        const seq = ++checkSeq;
        working = true;
        addingKey = fromMarketplace && pickedUnit ? marketplaceAppKey({ source: src, unit: pickedUnit }) : null;
        try {
          const base = await checkStackEnabled(s.name, { rev: s.fetched.rev });
          const res = await applyPreselection(s, base, pickedUnit);
          if (seq !== checkSeq) return;
          check = res;
          addedPickedUnit = pickedUnit;
          serviceCascade = null;
          currentStep = firstStepAfterSource(res);
        } catch (err) {
          if (seq === checkSeq) error = describe(err);
        } finally {
          working = false;
          addingKey = null;
        }
        return;
      }
      currentStep = firstStepAfterSource(check);
      return;
    }
    error = "";
    working = true;
    addingKey = fromMarketplace && pickedUnit ? marketplaceAppKey({ source: src, unit: pickedUnit }) : null;
    try {
      const s = await call<Stack>(api.POST("/stacks", { body: { source: src, name: requestedName || undefined } }));
      const seq = ++checkSeq;
      const base = await checkStackEnabled(s.name, { rev: s.fetched.rev });
      const res = await applyPreselection(s, base, pickedUnit);
      if (seq !== checkSeq) return;
      privateKey = null;
      name = s.name;
      addedSource = src;
      addedChosenName = requestedName;
      addedPickedUnit = pickedUnit;
      initializedFor = s.name;
      lastVarsSig = varsSignature(s);
      check = res;
      serviceCascade = null;
      client.setQueryData(keys.stack(s.name), s);
      currentStep = firstStepAfterSource(res);
      await markStale(client, "stacks");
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
        const msg = `${describe(err)}. Set another name below.`;
        if (fromMarketplace) {
          await switchToGit(src, msg, pickedUnit);
        } else {
          privateKey = null;
          error = msg;
          nameInput?.focus();
        }
      } else {
        privateKey = null;
        error = describe(err);
      }
    } finally {
      working = false;
      addingKey = null;
    }
  }

  async function submitAdd() {
    if (!source || (kind !== "marketplace" && nameHint)) return;
    const pickedUnit = kind === "marketplace" ? marketplacePickedUnit : kind === "git" ? gitPickedUnit : null;
    await submitSource(source, kind === "marketplace" ? "" : chosenName.trim(), kind === "marketplace", pickedUnit);
  }

  async function addFromMarketplace(app: MarketplaceSearchApp) {
    marketplaceSource = app.source;
    marketplacePickedUnit = app.unit;
    await submitSource(app.source, "", true, app.unit);
  }

  async function continueStack(stackName: string, src: string) {
    marketplaceSource = src;
    error = "";
    privateKey = null;
    if (stack.data?.name === stackName && check) {
      currentStep = firstStepAfterSource(check);
    } else {
      name = stackName;
      initializedFor = null;
      check = null;
    }
    await goto(`/stacks/add?stack=${encodeURIComponent(stackName)}`);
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

  async function install(s: Stack) {
    error = "";
    working = true;
    try {
      const path = { params: { path: { name: s.name } } };
      const body: Schema<"StackApprove"> = {
        rev: s.fetched.rev,
        disabled: check?.disabled ?? [],
        declined: check?.declined ?? [],
      };
      await call(api.POST("/stacks/{name}/approve", { ...path, body }));
      await call(api.POST("/stacks/{name}/start", path));
      installing = true;
      await markStale(client);
    } catch (err) {
      error = describe(err);
    } finally {
      working = false;
    }
  }
</script>

{#snippet deployKeyCard()}
  {#if shownKey}
    <section class="card mt-4 max-w-2xl" aria-labelledby="deploy-key-h">
      <h2 id="deploy-key-h" class="font-semibold">Deploy key needed</h2>
      <p class="mt-1 text-muted">Add this read-only deploy key to the repository, then retry.</p>
      <pre class="mt-3 overflow-x-auto rounded-md bg-sunken p-3 text-xs">{shownKey.publicKey}</pre>
      {#if shownKey.fingerprint}<p class="mt-1.5 text-xs text-muted">{shownKey.fingerprint}</p>{/if}
      <div class="mt-3 flex flex-wrap items-center gap-2">
        <button type="button" class="btn" onclick={copyKey}>{copied ? "Copied" : "Copy key"}</button>
        {#if shownKey.deployKeyUrl}
          <a class="btn" href={shownKey.deployKeyUrl} target="_blank" rel="noopener noreferrer">Open deploy keys</a>
        {/if}
        <button type="button" class="btn btn-primary" disabled={working} onclick={() => void submitAdd()}>
          {working ? "Retrying…" : "Retry"}
        </button>
      </div>
    </section>
  {/if}
{/snippet}

<svelte:head><title>Add a stack · Homelab-ngx</title></svelte:head>

<p class="text-muted"><a class="link" href="/stacks">Stacks</a> /</p>
<h1 class="mt-1 text-xl font-semibold">Add a stack</h1>

<ol class="mt-4 flex flex-wrap gap-2" aria-label="Steps">
  {#each STEPS as label, i (label)}
    {@const st = stepStatus(i)}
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

{#if installing && stack.data?.operation}
  {@const s = stack.data}
  <div class="mt-5 max-w-2xl"><OperationCard stack={s} attempt={attempts.data?.[0]} /></div>
  <a class="btn mt-3 {!busy(s) && !s.operation?.error ? 'btn-primary' : ''}" href="/stacks/{s.name}">Open {s.name}</a>
{:else if currentStep === 0}
  <fieldset class="mt-5 grid max-w-4xl grid-cols-2 gap-3 sm:grid-cols-4">
    <legend class="label mb-2">
      <Help label="Source">
        Search configured marketplaces, paste a git repository URL (private repositories use an SSH deploy key), pick a
        git checkout on this host, or write a stack in the dashboard.
      </Help>
    </legend>
    {#each KINDS as [value, label] (value)}
      <label class="card flex cursor-pointer items-center gap-2.5 px-3 py-2.5 has-checked:border-accent">
        <input type="radio" name="kind" {value} bind:group={kind} class="accent-accent" />
        {label}
      </label>
    {/each}
  </fieldset>

  {#if kind === "marketplace"}
    {@render deployKeyCard()}

    <MarketplaceSearch
      query={searchQuery}
      onQueryChange={(q) => (searchQuery = q)}
      {working}
      {addingKey}
      onAdd={(app) => void addFromMarketplace(app)}
      onContinue={(stackName, src) => void continueStack(stackName, src)}
      onAddAnotherName={(app) => void switchToGit(app.source, "", app.unit)}
      onOpenMarketplaces={() => (marketplacesOpen = true)}
    />
  {:else}
    <form class="mt-4 flex max-w-2xl flex-col gap-4" onsubmit={add}>
      {#if kind === "git"}
        <div class="grid gap-3 sm:grid-cols-[minmax(0,1fr)_12rem]">
          <label class="flex flex-col gap-1">
            <span class="label">URL</span>
            <input class="input" bind:value={url} oninput={() => (gitPickedUnit = null)} placeholder="https://github.com/owner/homelab-paperless" autocomplete="off" spellcheck="false" required />
          </label>
          <label class="flex flex-col gap-1">
            <span class="label">Branch or tag (optional)</span>
            <input class="input" bind:value={branch} placeholder="default branch" autocomplete="off" spellcheck="false" />
          </label>
        </div>
      {:else if kind === "folder"}
        <label class="flex flex-col gap-1">
          <span class="label">Path</span>
          <PathInput bind:value={folder} placeholder="/srv/stacks/paperless" required />
        </label>
      {/if}
      {#if sourceHint}<p class="text-warn">{sourceHint}</p>{/if}

      <div class="flex max-w-xs flex-col gap-1">
        <span class="label">
          <Help label={kind === "write" ? "Name" : "Name (optional)"}>
            The stack's services and folders are named after it, so it cannot change later; its label on the dashboard can.
            {#if kind !== "write"}Empty uses the stack's own name. Another name installs the same stack a second time.{/if}
          </Help>
        </span>
        <input
          bind:this={nameInput}
          class="input"
          bind:value={chosenName}
          aria-label="Name"
          placeholder={kind === "write" ? "mysite" : "the stack's own"}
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
            {working ? "Starting…" : "Start writing"}
          </button>
        {:else}
          <button type="submit" class="btn btn-primary" disabled={!source || !!nameHint || working}>{working ? "Reading…" : "Read the repo"}</button>
        {/if}
      </div>
    </form>
    {@render deployKeyCard()}
  {/if}
  <MarketplacesDialog open={marketplacesOpen} onOpenChange={(o) => (marketplacesOpen = o)} />
{:else if stack.data && check}
  {@const s = stack.data}
  {@const summaryLine = `${stackTitle(s)} · ${draftOf(s.source) ? "written in the dashboard" : describeSource(s.source).repo} · ${s.fetched.rev.slice(0, 7)}`}
  {#if currentStep === 1}
    <section class="card mt-5 max-w-2xl" aria-labelledby="services-step-h">
      <h2 id="services-step-h" class="font-semibold">
        <Help label="Services">
          Services this stack runs. Unchecked ones start disabled and stay stopped across restarts and updates. They can be enabled later on the stack page.
        </Help>
      </h2>
      <p class="mt-0.5 text-xs text-muted">{summaryLine}</p>
      <ul class="mt-2 divide-y divide-line">
        {#each svcList as svc (svc.unit)}
          {@const checked = svc.on}
          {@const required = svc.lock_reason === "required"}
          {@const lastOne = svc.lock_reason === "last_service"}
          {@const locked = svc.locked}
          {@const label = serviceDisplayName(svc, s.name)}
          {@const sub = serviceUnitsLine(svc, svcByUnit, s.name)}
          <li>
            <label class="flex items-center gap-3 py-2 {locked ? 'cursor-default' : 'cursor-pointer'}">
              <input
                type="checkbox"
                class="size-4 shrink-0 accent-accent disabled:opacity-55"
                {checked}
                disabled={checking || locked}
                onchange={(e) => void onToggleService(svc.unit, e.currentTarget.checked)}
              />
              <StackIcon src={serviceIcon(s, svc)} name={label} size="sm" dim={!checked} />
              <span class="min-w-0 flex-1">
                <span class="block truncate">{label}</span>
                <span class="block truncate text-xs text-muted">{sub}</span>
              </span>
              {#if required}
                <span class="shrink-0 text-xs text-muted">required</span>
              {:else if lastOne}
                <span class="shrink-0 text-xs text-muted">last one</span>
              {:else if !checked}
                <Pill tone="idle">off</Pill>
              {/if}
            </label>
          </li>
        {/each}
      </ul>
      {#if hasLastLocked}
        <p class="mt-2 text-xs text-muted">A stack runs at least one service.</p>
      {:else if serviceCascade}
        <p class="mt-2 text-xs text-muted">
          {serviceCascade.affected.join(", ")} {serviceCascade.action === "disabled" ? "off" : "on"} · {serviceCascade.action === "disabled" ? "needs" : "needed by"} {serviceCascade.target}
        </p>
      {/if}
    </section>
    <div class="mt-4 flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={goBack}>Back</button>
      <button type="button" class="btn btn-primary" onclick={goNext}>Next</button>
    </div>
  {:else if currentStep === 2}
    <section class="card mt-5 max-w-4xl" aria-labelledby="asks-h">
      <h2 id="asks-h" class="font-semibold">
        <Help label="Access">
          What the stack may reach outside its own container: host folders, web addresses, ports, the GPU. Unchecked grants are declined and can be changed later.
        </Help>
      </h2>
      {#if !hasServicesStep}<p class="mt-0.5 text-xs text-muted">{summaryLine}</p>{/if}
      <div class="mt-2">
        <GrantsTable rows={grantRows} mode="select" disabled={checking} onToggle={(row, approved) => void onToggleGrant(row.key, approved)} />
      </div>
      {#if declinedMayFail.length > 0}
        <p class="mt-2 text-xs text-warn">
          May not start without {declinedMayFail.map((k) => GRANT_KIND_LABEL[k]).join(", ")}. Failed starts roll back.
        </p>
      {/if}
      {#if s.source_dirty}<p class="mt-2 text-xs text-warn">Uncommitted changes in the folder are not installed.</p>{/if}
    </section>
    <div class="mt-4 flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={goBack}>Back</button>
      <button type="button" class="btn btn-primary" onclick={goNext}>Next</button>
    </div>
  {:else if currentStep === 3}
    {@const missing = check.missing_variables}
    {@const ready = check.variables_ready && !check.blocker}
    <div class="mt-5 max-w-2xl">
      <StackMappings stack={s} declinedGrants={declinedGrants} hideDeclinedPaths />
    </div>
    {#if !ready}
      <p class="mt-3 text-xs text-warn">
        {#if s.variables_key_mismatch}
          Variables are sealed to another host's key. Unlock them from the stack page first.
        {:else if s.variables_error}
          {s.variables_error}
        {:else if missing.length}
          Required before install: {missing.join(", ")}.
        {:else}
          The stack's variables could not be read. See the daemon's log.
        {/if}
      </p>
    {/if}
    {#if !hasAccessStep && s.source_dirty}<p class="mt-2 text-xs text-warn">Uncommitted changes in the folder are not installed.</p>{/if}
    <div class="mt-4 flex flex-wrap gap-2">
      <button type="button" class="btn" onclick={goBack}>Back</button>
      <a class="btn" href="/stacks/{s.name}">Later</a>
      <button type="button" class="btn btn-primary" disabled={working || checking || !ready} onclick={() => install(s)}>Approve and install</button>
    </div>
  {/if}
{:else if name}
  <p class="mt-5 text-muted">Loading…</p>
{/if}
