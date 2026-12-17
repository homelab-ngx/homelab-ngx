<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { getContext, onDestroy, onMount } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { busy, fetchUpdates, keys, markStale, poll, servicesQuery, stackQuery } from "#lib/api/queries.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import { GRANT_KIND_LABEL } from "#lib/components/GrantsTable.svelte";
  import Help from "#lib/components/Help.svelte";
  import HistoryTable from "#lib/components/HistoryTable.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import OperationCard from "#lib/components/OperationCard.svelte";
  import ResealVariablesDialog from "#lib/components/ResealVariablesDialog.svelte";
  import ReviewDialog from "#lib/components/ReviewDialog.svelte";
  import ServicesTable from "#lib/components/ServicesTable.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { bytes, cpu, shortRev, stamp } from "#lib/format.ts";
  import { serviceDisplayName } from "#lib/stack-wizard.ts";
  import {
    isActionableIdleReason,
    servicesOf,
    setupUnfinished,
    stackSlug,
    stackTitle,
    stackUptime,
    storageBlocked,
    updateBanner,
    type StackIdleReasonCode,
    type UpdateAccessChange,
    type UpdateBannerKind,
  } from "#lib/stacks.ts";
  import { missingVariables } from "#lib/variables.ts";

  interface StackDetailContext {
    readonly working: boolean;
    bindOverviewBusy(fn: () => boolean): () => void;
  }

  const name = $derived(page.params.name ?? "");
  const client = useQueryClient();

  const stack = createQuery(() => stackQuery(name));
  const services = createQuery(() => servicesQuery(client));
  /** The latest attempt, for the operation card's package changes; the Versions dialog reads the same list. */
  const attempts = createQuery(() => ({
    queryKey: keys.updates(name),
    queryFn: () => fetchUpdates(name, 100),
    refetchInterval: stack.data && busy(stack.data) ? poll.live : poll.normal,
  }));

  // The card of an operation this page saw run stays once it is done, so
  // its outcome can be read. Leaving the page lets it go.
  let watched = $state("");
  $effect(() => {
    const s = stack.data;
    if (s?.operation && busy(s)) watched = s.operation.started_at;
  });

  // Live uptime ticks client-side each minute while this page is open.
  let nowMs = $state(Date.now());
  $effect(() => {
    const id = setInterval(() => (nowMs = Date.now()), poll.slow);
    return () => clearInterval(id);
  });

  // An old link to a service's logs (?logs=<unit>) goes to the Logs tab;
  // ?versions=1 (including redirects from /history) opens the Versions dialog.
  onMount(() => {
    const unit = page.url.searchParams.get("logs");
    if (unit) {
      void goto(`/stacks/${name}/logs?unit=${encodeURIComponent(unit)}`, { replaceState: true });
      return;
    }
    if (page.url.searchParams.has("versions")) {
      versionsOpen = true;
      void goto(`/stacks/${name}`, { replaceState: true });
    }
  });

  let actionError = $state<{ stack: string; message: string } | null>(null);
  const error = $derived(actionError?.stack === name ? actionError.message : "");
  let rollbackActionError = $state<{ stack: string; message: string } | null>(null);
  const rollbackError = $derived(rollbackActionError?.stack === name ? rollbackActionError.message : "");

  let removingPrevious = $state(false);
  let swappingPrevious = $state(false);
  let resealing = $state(false);
  let versionsOpen = $state(false);
  let reviewing = $state<Stack | null>(null);

  const own = $derived(servicesOf(services.data, name));
  const serviceCounts = $derived(
    own.length > 0
      ? {
          active: own.filter((u) => !u.masked && !u.skipped && u.active_state === "active").length,
          total: own.length,
        }
      : stack.data
        ? { active: stack.data.health.active, total: stack.data.health.total }
        : { active: 0, total: 0 },
  );

  const refresh = () => markStale(client);
  const setError = (e: unknown) => (actionError = { stack: name, message: describe(e) });
  const op = (fn: () => Promise<Stack>) =>
    createMutation(() => ({
      mutationFn: fn,
      onMutate: () => (actionError = null),
      onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
      onError: setError,
      onSettled: refresh,
    }));
  const path = () => ({ params: { path: { name } } });
  const restart = op(() => call<Stack>(api.POST("/stacks/{name}/restart", path())));
  const update = op(() => call<Stack>(api.POST("/stacks/{name}/update", path())));

  const autostart = createMutation(() => ({
    mutationFn: (on: boolean) => call<Stack>(api.PATCH("/stacks/{name}", { ...path(), body: { autostart: on } })),
    onMutate: () => (actionError = null),
    onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
    onError: setError,
    onSettled: refresh,
  }));
  const quiet = createMutation(() => ({
    mutationFn: (v: Stack["quiet_updates"]) => call<Stack>(api.PATCH("/stacks/{name}", { ...path(), body: { quiet_updates: v } })),
    onMutate: () => (actionError = null),
    onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
    onError: setError,
    onSettled: refresh,
  }));
  const rollback = createMutation(() => ({
    mutationFn: (generation: number) => call(api.POST("/stacks/{name}/rollback", { ...path(), body: { generation } })),
    onMutate: () => (rollbackActionError = null),
    onError: (e: unknown) => (rollbackActionError = { stack: name, message: describe(e) }),
    onSettled: refresh,
  }));
  const removePrevious = createMutation(() => ({
    mutationFn: () => call<Stack>(api.DELETE("/stacks/{name}/previous-copy", path())),
    onMutate: () => (actionError = null),
    onSuccess: (s: Stack) => {
      removingPrevious = false;
      client.setQueryData(keys.stack(name), s);
    },
    onError: (e: unknown) => {
      removingPrevious = false;
      setError(e);
    },
    onSettled: () => markStale(client, "stacks"),
  }));
  const swapPrevious = createMutation(() => ({
    mutationFn: () => call<Stack>(api.POST("/stacks/{name}/previous-copy/swap", path())),
    onMutate: () => (actionError = null),
    onSuccess: (s: Stack) => {
      swappingPrevious = false;
      client.setQueryData(keys.stack(name), s);
    },
    onError: (e: unknown) => {
      swappingPrevious = false;
      setError(e);
    },
    onSettled: () => markStale(client, "stacks"),
  }));

  const layoutCtx = getContext<StackDetailContext | undefined>("homelab:stack-detail");
  const pagePending = $derived(
    restart.isPending || update.isPending || rollback.isPending || removePrevious.isPending || swapPrevious.isPending,
  );
  if (layoutCtx) onDestroy(layoutCtx.bindOverviewBusy(() => pagePending));
  const working = $derived(pagePending || (layoutCtx?.working ?? false) || (stack.data ? busy(stack.data) : false));

  const BANNER_HEADING: Record<UpdateBannerKind, string> = {
    definition_app: "Definition and App Update",
    definition_packages: "Definition and Package Update",
    definition: "Definition Update",
    app: "App Update",
    dependencies: "Dependency Update",
    packages: "Package Update",
    owners: "Rebuild Needed",
    ready: "Update Ready",
  };

  const ACCESS_CHANGE_LABEL: Record<UpdateAccessChange, string> = {
    new_services_and_access: "new services and grants",
    new_services: "new services",
    new_access: "new grants",
    less_access: "fewer grants",
    unchanged: "unchanged",
  };

  /** Why an idle grant opens nothing now, as a sentence. */
  function idleSentence(code: StackIdleReasonCode | undefined, variable: string | undefined, fallback: string): string {
    switch (code) {
      case "no_lan":
        return "The LAN subnet is not set.";
      case "vpn_off":
        return "The VPN is off.";
      case "no_tailnet":
        return "Tailscale is not set up.";
      case "variable_unset":
        return `${variable ?? "A variable"} is not set.`;
      case "variable_invalid":
        return `${variable ?? "A variable"} is not valid.`;
      case "stack_stopped":
        return "The stack it reaches is stopped.";
      case "stack_frozen":
        return "The stack it reaches is frozen.";
      default:
        return fallback;
    }
  }
</script>

<svelte:head><title>{stack.data ? stackTitle(stack.data) : name} · Stacks · Homelab-ngx</title></svelte:head>

{#if stack.error}
  <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stack.error)}</p>
{:else if stack.data}
  {@const s = stack.data}
  {@const src = s.source_parts}
  {@const title = stackTitle(s)}
  {@const slug = stackSlug(s)}
  {@const gen = s.generations.find((g) => g.id === s.generation)}
  {@const showVersions = Boolean(gen || (attempts.data?.length ?? 0) > 0)}

  <div class="flex flex-col gap-4">
    {#if s.update_state !== "up_to_date" && s.generation > 0 && !busy(s)}
      {@const banner = updateBanner(s)}
      <section aria-labelledby="update-h" class="rounded-lg border border-accent/40 bg-accent-soft px-4 py-3">
        <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
          <div class="min-w-48 flex-1">
            <h2 id="update-h" class="text-base md:text-lg font-semibold tracking-tight text-fg">{BANNER_HEADING[banner.kind]}</h2>
            <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs tabular-nums">
              {#if banner.definition}
                {@const def = banner.definition}
                <dt class="label self-baseline">Definition</dt>
                <dd class="min-w-0 text-muted">{shortRev(def.from)} → {shortRev(def.to)}</dd>
                <dt class="label self-baseline">Access</dt>
                <dd class="min-w-0 text-muted">{ACCESS_CHANGE_LABEL[def.access]}</dd>
              {/if}
              {#if s.update_state === "needs_approval" && s.new_grants.length > 0}
                <dt class="label self-baseline">New Grants</dt>
                <dd class="min-w-0 break-words text-fg">
                  {s.new_grants.map((g) => `${GRANT_KIND_LABEL[g.kind]} ${g.subject}`).join(", ")}
                </dd>
              {/if}
              {#if s.update_state === "needs_approval" && (s.new_services?.length ?? 0) > 0}
                <dt class="label self-baseline">New Services</dt>
                <dd class="min-w-0 break-words text-fg">
                  {s.new_services.map((svc) => serviceDisplayName(svc, s.name)).join(", ")}
                </dd>
              {/if}
              {#each banner.apps as a (a.name)}
                <dt class="label self-baseline">{a.name}</dt>
                <dd class="min-w-0 text-muted">{a.from} → {a.to}</dd>
              {/each}
              {#if banner.packages}
                {@const pkg = banner.packages}
                <dt class="label self-baseline">Packages</dt>
                <dd class="min-w-0 text-muted">{shortRev(pkg.from)} → {shortRev(pkg.to)}</dd>
                <dt class="label self-baseline">Channel</dt>
                <dd class="min-w-0 text-muted">{pkg.channel}</dd>
              {/if}
              {#if banner.ownersChanged}
                <dt class="label self-baseline">Owners</dt>
                <dd class="min-w-0 text-muted">Directory owners changed</dd>
              {/if}
            </dl>
          </div>
          {#if banner.action === "review"}
            <button type="button" class="btn btn-primary" onclick={() => (reviewing = s)}>Review Update</button>
          {:else}
            <button
              type="button"
              class="btn btn-primary"
              disabled={working || storageBlocked(s) || !s.variables_ready || Boolean(s.update_blocker)}
              onclick={() => update.mutate()}
            >
              {banner.action === "rebuild" ? "Rebuild" : "Update"}
            </button>
          {/if}
        </div>
        {#if s.commits.length > 0}
          <Disclosure
            label="What Changed"
            summary="{s.commits.length} {s.commits.length === 1 ? 'commit' : 'commits'}"
            class="mt-2"
          >
            <ul class="text-xs">
              {#each s.commits as c (c.rev)}
                <li class="truncate"><span class="text-muted">{shortRev(c.rev)}</span> {c.subject}</li>
              {/each}
            </ul>
          </Disclosure>
        {/if}
      </section>
    {/if}

    {#if s.invalid}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">
        {#if s.invalid.code === "manifest_too_new"}
          {#if s.invalid.declared_version}The stack needs manifest version {s.invalid.declared_version}, and this host reads up to {s.invalid.readable_version}.{:else}The stack needs a newer manifest version than this host reads.{/if}
          Update the host or remove the stack.
        {:else}
          The stack's manifest cannot be read. Remove the stack and add it again.
        {/if}
      </p>
    {/if}
    {#if setupUnfinished(s)}
      <p role="status" class="rounded-md bg-warn-soft px-3 py-2 text-warn">Setup was not finished. Continue it to approve and install the stack, or remove it.</p>
    {/if}
    {#if s.frozen}
      <p role="status" class="rounded-md bg-accent-soft px-3 py-2 text-accent">The stack is frozen. Its addresses do not answer, and a reboot loses its memory.</p>
    {/if}
    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {/if}
    {#if s.update_blocker}
      <p role="alert" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
        Enable {s.update_blocker.disabled.join(", ")} before updating.
      </p>
    {/if}
    {#if s.app_data?.state === "waiting"}
      <p role="alert" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
        Waiting for {s.app_data.array || "storage"}. <a class="underline" href="/storage">Go to Storage</a>
      </p>
    {:else if s.app_data?.state === "read_only"}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">
        Stopped: {s.app_data.array || "storage"} is read-only. <a class="underline" href="/storage">Go to Storage</a>
      </p>
    {:else if s.app_data?.state === "missing"}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">
        State directory is missing. Restore it before starting.
      </p>
    {/if}
    {#if !s.variables_ready && !storageBlocked(s)}
      {@const missing = missingVariables(s)}
      <p role="alert" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
        {#if s.variables_key_mismatch}
          The variables are sealed to another host's key.
          <button type="button" class="underline" onclick={() => (resealing = true)}>Unlock Variables</button>
        {:else if s.variables_error}
          {s.variables_error}
        {:else if missing.length}
          The stack needs values before it can update: {missing.join(", ")}. <a class="underline" href="/stacks/{name}/settings">Go to Settings</a>
        {:else}
          The variables could not be read. See the daemon's log.
        {/if}
      </p>
    {/if}
    {#if s.previous_copy}
      <div role="status" class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface px-4 py-2.5">
        <p class="min-w-0">
          Previous copy from {stamp(s.previous_copy.created_at)}, {bytes(s.previous_copy.size_bytes)}
        </p>
        <div class="flex flex-wrap gap-2">
          <button
            type="button"
            class="btn btn-sm"
            disabled={working || storageBlocked(s) || s.frozen}
            onclick={() => (swappingPrevious = true)}
          >Swap Back</button>
          <button
            type="button"
            class="btn btn-sm btn-danger"
            disabled={working || storageBlocked(s)}
            onclick={() => (removingPrevious = true)}
          >Delete</button>
        </div>
      </div>
    {/if}
    {#if s.restart_needed}
      <div role="status" class="flex flex-wrap items-center justify-between gap-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
        <p>Changed variables, routes, directories or grants apply after a restart.</p>
        <button type="button" class="btn btn-sm" disabled={working} onclick={() => restart.mutate()}>Restart</button>
      </div>
    {/if}
    {#if s.idle_grants.length}
      {@const actionableIdle = s.idle_grants.some((g) => isActionableIdleReason(g.reason_code))}
      <div
        role="status"
        class="grid gap-1.5 rounded-lg px-4 py-2.5 {actionableIdle
          ? 'bg-warn-soft text-warn'
          : 'border border-line bg-surface'}"
      >
        <p class="flex items-center gap-1.5 font-medium {actionableIdle ? '' : 'text-fg'}">
          <StatusMark tone={actionableIdle ? "warn" : "idle"} />
          <span>Idle Grants</span>
        </p>
        <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs">
          {#each s.idle_grants as g (`${g.kind}:${g.key ?? g.subject}`)}
            <dt class="min-w-0">
              <span class="label {actionableIdle ? 'text-warn' : ''}">{g.kind === "link" ? "stack" : GRANT_KIND_LABEL[g.kind]}</span>
              {g.subject}
            </dt>
            <dd class="min-w-0 {actionableIdle ? '' : 'text-muted'}">{idleSentence(g.reason_code, g.variable, g.reason ?? "")}</dd>
          {/each}
        </dl>
        {#if s.idle_grants.some((g) => g.reason_code === "no_lan")}
          <p class="text-xs"><a class="underline" href="/settings/lan">Go to LAN Settings</a></p>
        {/if}
      </div>
    {/if}
    {#if s.operation && (busy(s) || s.operation.error || s.operation.started_at === watched)}
      <OperationCard stack={s} attempt={attempts.data?.[0]} />
    {/if}

    <dl
      aria-label="Runtime metrics"
      class="grid grid-cols-2 overflow-hidden rounded-lg border border-line bg-surface tabular-nums sm:grid-cols-4"
    >
      <div class="px-4 py-3">
        <dt class="label">CPU</dt>
        <dd class="mt-1 text-base font-semibold {s.running ? '' : 'text-muted'}">{s.running ? cpu(s.usage?.cpu_percent) : "–"}</dd>
      </div>
      <div class="border-l border-line px-4 py-3">
        <dt class="label">Memory</dt>
        <dd class="mt-1 text-base font-semibold {s.running ? '' : 'text-muted'}">{s.running ? bytes(s.usage?.memory_bytes) : "–"}</dd>
      </div>
      <div class="border-t border-line px-4 py-3 sm:border-t-0 sm:border-l">
        <dt class="label">Uptime</dt>
        <dd
          class="mt-1 text-base font-semibold {s.running && !s.frozen ? '' : 'text-muted'}"
          title={s.running && !s.frozen && s.started_at ? `Started ${stamp(s.started_at)}` : undefined}
        >
          {#if s.frozen}
            Frozen
          {:else if !s.running}
            Stopped
          {:else}
            {stackUptime(s, nowMs) || "–"}
          {/if}
        </dd>
      </div>
      <div class="border-t border-l border-line px-4 py-3 sm:border-t-0">
        <dt class="label">Address</dt>
        <dd class="mt-1 truncate text-base font-semibold {s.address ? '' : 'text-muted'}" title={s.address || undefined}>
          {s.address || "–"}
        </dd>
      </div>
    </dl>

    <section aria-labelledby="services-h" class="overflow-hidden rounded-lg border border-line bg-surface">
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line px-4 py-2.5">
        <div class="flex items-baseline gap-2">
          <h2 id="services-h" class="text-base md:text-lg font-semibold tracking-tight">Services</h2>
          {#if serviceCounts.total > 0}
            <span class="text-xs text-muted tabular-nums">{serviceCounts.active} of {serviceCounts.total} active</span>
          {/if}
        </div>
        <a class="link text-xs font-medium" href="/stacks/{name}/logs">View Logs</a>
      </div>
      <ServicesTable stack={s} services={own} />
    </section>

    <section aria-labelledby="details-h" class="overflow-hidden rounded-lg border border-line bg-surface">
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line px-4 py-2.5">
        <h2 id="details-h" class="text-base md:text-lg font-semibold tracking-tight">Details &amp; Runtime</h2>
        {#if showVersions}
          <button type="button" class="link text-xs font-medium" onclick={() => (versionsOpen = true)}>View Versions</button>
        {/if}
      </div>
      <div class="grid grid-cols-1 divide-y divide-line md:grid-cols-2 md:divide-x md:divide-y-0">
        <div class="p-4">
          <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 tabular-nums" aria-labelledby="details-h">
            {#if src.name}
              <dt class="text-muted">Source</dt>
              <dd class="min-w-0 break-words">
                {#if src.web_url}<a class="link" href={src.web_url} target="_blank" rel="noreferrer">{src.name}</a>{:else}{src.name}{/if}
              </dd>
            {/if}
            {#if gen}
              <dt class="text-muted">Version</dt>
              <dd>{shortRev(gen.rev)}</dd>
            {/if}
            {#if s.approved && s.approved.rev !== gen?.rev}
              <dt class="text-muted">Approved Version</dt>
              <dd>{shortRev(s.approved.rev)}</dd>
            {/if}
            {#if gen}
              <dt class="text-muted">Built</dt>
              <dd>{stamp(gen.built_at)}</dd>
            {/if}
            <dt class="text-muted">Branch</dt>
            <dd class="min-w-0 break-words">{src.branch ?? (src.local ? "checked-out branch" : "default branch")}</dd>
            {#if src.folder}
              <dt class="text-muted">Directory</dt>
              <dd class="min-w-0 break-words">{src.folder}</dd>
            {/if}
            {#if slug}
              <dt class="text-muted">Name</dt>
              <dd class="truncate" title={slug}>{slug}</dd>
            {/if}
          </dl>
        </div>

        <div class="flex flex-col gap-4 p-4">
          {#if s.app_data || s.app_versions?.length}
            <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 tabular-nums">
              {#if s.app_data}
                <dt class="text-muted">App Data</dt>
                <dd class="min-w-0 break-words">
                  {#if s.app_data.path}
                    {s.app_data.path}{#if s.app_data.on_system}<span class="text-muted"> (system disk)</span>{/if}
                  {:else if s.app_data.state === "waiting"}
                    <span class="text-warn">Waiting for {s.app_data.array || "storage"}</span>
                  {:else}
                    <span class="text-bad">Missing</span>
                  {/if}
                </dd>
              {/if}
              {#if s.app_versions?.length}
                <dt class="text-muted">Apps</dt>
                <dd class="min-w-0 break-words">{s.app_versions.map((a) => `${a.name} ${a.version}`).join(", ")}</dd>
              {/if}
            </dl>
          {/if}
          <div class="flex flex-col gap-3 {s.app_data || s.app_versions?.length ? 'border-t border-line pt-3' : ''}">
            <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
              <Help label="Autostart">Automatically starts the stack when the host boots.</Help>
              <Switch checked={s.autostart} label="Autostart" disabled={autostart.isPending} onChange={(on) => autostart.mutate(on)} />
            </div>
            <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
              <Help label="Quiet Updates">Dependency-only updates, at night, at most weekly.</Help>
              <select
                id="quiet-updates"
                aria-label="Quiet Updates"
                class="input w-auto"
                disabled={quiet.isPending}
                value={s.quiet_updates}
                onchange={(e) => quiet.mutate(e.currentTarget.value as Stack["quiet_updates"])}
              >
                <option value="default">Host setting</option>
                <option value="on">On</option>
                <option value="off">Off</option>
              </select>
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>

  <Modal open={versionsOpen} onOpenChange={(o) => (versionsOpen = o)} wide title="Versions of {title}">
    {#if rollbackError}<p role="alert" class="mb-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{rollbackError}</p>{/if}
    <HistoryTable stack={s} attempts={attempts.data ?? []} {working} onRollback={(g) => rollback.mutate(g)} />
  </Modal>

  <Modal open={removingPrevious} onOpenChange={(o) => (removingPrevious = o)} title={`Delete Previous Copy of "${title}"`}>
    <div class="space-y-3">
      <p>Permanently deletes the previous state copy from the last restore.</p>
      <p class="text-muted">The stack's current state is retained.</p>
    </div>
    {#snippet actions()}
      <button type="button" class="btn btn-danger" disabled={removePrevious.isPending} onclick={() => removePrevious.mutate()}>Delete</button>
    {/snippet}
  </Modal>

  <Modal open={swappingPrevious} onOpenChange={(o) => (swappingPrevious = o)} title={`Swap Back "${title}"`}>
    <div class="space-y-3">
      <p>You are about to swap the stack's current state with the previous copy.</p>
      {#if s.running}<p class="text-muted">The stack stops during the swap and starts again afterwards.</p>{/if}
      <p class="text-muted">The current state stays as the previous copy until removed.</p>
    </div>
    {#snippet actions()}
      <button type="button" class="btn btn-primary" disabled={swapPrevious.isPending} onclick={() => swapPrevious.mutate()}>Swap Back</button>
    {/snippet}
  </Modal>

  <ReviewDialog stack={reviewing} onClose={() => (reviewing = null)} />
  {#if resealing}<ResealVariablesDialog stack={s} onClose={() => (resealing = false)} />{/if}
{:else}
  <p class="text-muted">Loading…</p>
{/if}
