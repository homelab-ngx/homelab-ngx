<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { ExternalLink, Play, RotateCcw, Snowflake, Square, SquareTerminal } from "@lucide/svelte";
  import { onMount } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { busy, fetchUpdates, keys, markStale, poll, routesQuery, servicesQuery, stackQuery } from "#lib/api/queries.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import { GRANT_KIND_LABEL } from "#lib/components/GrantsTable.svelte";
  import Help from "#lib/components/Help.svelte";
  import HistoryTable from "#lib/components/HistoryTable.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import OperationCard from "#lib/components/OperationCard.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RenameStack from "#lib/components/RenameStack.svelte";
  import ResealVariablesDialog from "#lib/components/ResealVariablesDialog.svelte";
  import ReviewDialog from "#lib/components/ReviewDialog.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import ServicesTable from "#lib/components/ServicesTable.svelte";
  import StackIconTip from "#lib/components/StackIconTip.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import UpdateChip from "#lib/components/UpdateChip.svelte";
  import { bytes, cpu, shortRev, stamp } from "#lib/format.ts";
  import { hostRouteLinks } from "#lib/routes.ts";
  import { serviceDisplayName } from "#lib/stack-wizard.ts";
  import {
    isActionableIdleReason,
    routeLinks,
    servicesOf,
    setupUnfinished,
    stackMark,
    stackSlug,
    stackTitle,
    storageBlocked,
    updateBanner,
    type StackIdleReasonCode,
    type UpdateAccessChange,
    type UpdateBannerKind,
  } from "#lib/stacks.ts";
  import { openShellWindow } from "#lib/shell.ts";
  import { missingVariables } from "#lib/variables.ts";

  const name = $derived(page.params.name ?? "");
  const client = useQueryClient();

  const stack = createQuery(() => stackQuery(name));
  const services = createQuery(() => servicesQuery(client));
  const routes = createQuery(() => routesQuery());
  /** The latest attempt, for the operation card's package changes; the History tab reads the same list. */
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

  let error = $state("");
  let rollbackError = $state("");
  let removing = $state(false);
  let removingPrevious = $state(false);
  let swappingPrevious = $state(false);
  let renaming = $state(false);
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
  const op = (fn: () => Promise<Stack>) =>
    createMutation(() => ({
      mutationFn: fn,
      onMutate: () => (error = ""),
      onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
      onError: (e: unknown) => (error = describe(e)),
      onSettled: refresh,
    }));
  const path = () => ({ params: { path: { name } } });
  const start = op(() => call<Stack>(api.POST("/stacks/{name}/start", path())));
  const stop = op(() => call<Stack>(api.POST("/stacks/{name}/stop", path())));
  const restart = op(() => call<Stack>(api.POST("/stacks/{name}/restart", path())));
  const update = op(() => call<Stack>(api.POST("/stacks/{name}/update", path())));
  const freeze = op(() => call<Stack>(api.POST("/stacks/{name}/freeze", path())));
  const thaw = op(() => call<Stack>(api.POST("/stacks/{name}/thaw", path())));
  const autostart = createMutation(() => ({
    mutationFn: (on: boolean) => call(api.PATCH("/stacks/{name}", { ...path(), body: { autostart: on } })),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: refresh,
  }));
  const quiet = createMutation(() => ({
    mutationFn: (v: Stack["quiet_updates"]) => call(api.PATCH("/stacks/{name}", { ...path(), body: { quiet_updates: v } })),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: refresh,
  }));
  const rollback = createMutation(() => ({
    mutationFn: (generation: number) => call(api.POST("/stacks/{name}/rollback", { ...path(), body: { generation } })),
    onMutate: () => (rollbackError = ""),
    onError: (e: unknown) => (rollbackError = describe(e)),
    onSettled: refresh,
  }));
  const remove = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/stacks/{name}", path())),
    onError: (e: unknown) => (error = describe(e)),
    onSuccess: async () => {
      removing = false;
      // Leave first: this page's own queries would ask for the stack that
      // is gone.
      await goto("/stacks");
      client.removeQueries({ queryKey: keys.stack(name) });
      client.removeQueries({ queryKey: keys.updates(name) });
      await refresh();
    },
  }));

  const removePrevious = createMutation(() => ({
    mutationFn: () => call<Stack>(api.DELETE("/stacks/{name}/previous-copy", path())),
    onMutate: () => (error = ""),
    onSuccess: (s: Stack) => {
      removingPrevious = false;
      client.setQueryData(keys.stack(name), s);
    },
    onError: (e: unknown) => {
      removingPrevious = false;
      error = describe(e);
    },
    onSettled: () => markStale(client, "stacks"),
  }));
  const swapPrevious = createMutation(() => ({
    mutationFn: () => call<Stack>(api.POST("/stacks/{name}/previous-copy/swap", path())),
    onMutate: () => (error = ""),
    onSuccess: (s: Stack) => {
      swappingPrevious = false;
      client.setQueryData(keys.stack(name), s);
    },
    onError: (e: unknown) => {
      swappingPrevious = false;
      error = describe(e);
    },
    onSettled: () => markStale(client, "stacks"),
  }));

  const working = $derived(
    start.isPending ||
      stop.isPending ||
      restart.isPending ||
      update.isPending ||
      freeze.isPending ||
      thaw.isPending ||
      rollback.isPending ||
      removePrevious.isPending ||
      swapPrevious.isPending ||
      (stack.data ? busy(stack.data) : false),
  );

  /** The Controls card's menu: the rarer actions, Remove last. A fork starts in the Source Code tab; versions open from Details. */
  function menu() {
    return [
      { label: "Rename Stack", onSelect: () => (renaming = true) },
      { label: "Remove Stack", danger: true, disabled: working, onSelect: () => (removing = true) },
    ];
  }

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

  /** The host directories a removal leaves alone: the paths' values and the added folders. */
  function keptPaths(s: Stack): string[] {
    const chosen = s.variables.filter((v) => v.kind === "path" && v.value).map((v) => v.value!);
    const added = (s.folders ?? []).map((f) => f.path);
    return [...new Set([...chosen, ...added])];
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
  {@const mark = stackMark(s)}
  {@const gen = s.generations.find((g) => g.id === s.generation)}
  {@const links = routes.data !== undefined ? hostRouteLinks(routes.data, s.name) : routeLinks(s.approved, s.declined_grants)}
  {@const routesDim = !s.running || s.frozen}
  {@const showVersions = Boolean(gen || (attempts.data?.length ?? 0) > 0)}
  <div class="flex flex-wrap items-start gap-4">
    <div class="flex min-w-0 flex-[999_1_32rem] flex-col gap-4">
      <section aria-labelledby="stack-h" class="overflow-hidden rounded-lg border border-line bg-surface">
        <div class="p-4">
          <div class="flex items-start gap-3.5 sm:gap-4">
            <StackIconTip stack={s} size="lg" />
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-1.5">
                <h1 id="stack-h" class="text-xl leading-tight font-semibold">{title}</h1>
                <div class="flex flex-wrap items-center gap-2.5">
                  <UpdateChip stack={s} />
                  <Pill tone={mark.tone}>
                    {mark.label}
                  </Pill>
                </div>
              </div>
              {#if links.length > 0}
                <ul class="mt-2.5 flex flex-wrap gap-2" aria-label="Web routes">
                  {#each links as l (l)}
                    <li>
                      <a
                        href={l}
                        target="_blank"
                        rel="noreferrer"
                        class="inline-flex min-h-8 items-center gap-1.5 rounded-md border border-accent/40 bg-accent-soft px-2.5 py-1 font-medium text-accent transition-colors hover:border-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {routesDim
                          ? 'opacity-60'
                          : ''}"
                        ><span>{l.slice(8)}</span><ExternalLink class="size-3.5 shrink-0" aria-hidden="true" /></a
                      >
                    </li>
                  {/each}
                </ul>
              {/if}
            </div>
          </div>
        </div>
        {#if s.update_state !== "up_to_date" && s.generation > 0 && !busy(s)}
          {@const banner = updateBanner(s)}
          <div class="border-t border-accent/40 bg-accent-soft px-4 py-2.5">
            <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
              <div class="min-w-48 flex-1">
                <span class="font-semibold">{BANNER_HEADING[banner.kind]}</span>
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
                <button type="button" class="btn btn-primary" disabled={working || storageBlocked(s) || !s.variables_ready || Boolean(s.update_blocker)} onclick={() => update.mutate()}>
                  {banner.action === "rebuild" ? "Rebuild" : "Update"}
                </button>
              {/if}
            </div>
            {#if s.commits.length > 0}
              <Disclosure label="Commits" summary={String(s.commits.length)} class="mt-1.5">
                <ul class="text-xs">
                  {#each s.commits as c (c.rev)}
                    <li class="truncate"><span class="text-muted">{shortRev(c.rev)}</span> {c.subject}</li>
                  {/each}
                </ul>
              </Disclosure>
            {/if}
          </div>
        {/if}
      </section>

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

      <section aria-labelledby="services-h" class="overflow-hidden rounded-lg border border-line bg-surface">
        <div class="flex items-baseline gap-2 border-b border-line bg-sunken px-4 py-2">
          <h2 id="services-h" class="font-semibold">Services</h2>
          {#if serviceCounts.total > 0}<span class="text-muted tabular-nums">{serviceCounts.active} of {serviceCounts.total} active</span>{/if}
        </div>
        <ServicesTable stack={s} services={own} />
      </section>
    </div>

    <aside aria-labelledby="controls-h" class="card flex min-w-0 flex-[1_1_18rem] flex-col gap-4">
      <div class="flex items-center justify-between gap-2">
        <h2 id="controls-h" class="font-semibold">Controls</h2>
        <RowMenu name={title} items={menu()} vertical />
      </div>
      <div class="flex flex-wrap gap-2">
        {#if s.frozen}
          <button type="button" class="btn btn-primary" disabled={working} onclick={() => thaw.mutate()}><Play class="size-3.5" aria-hidden="true" />Thaw</button>
          <button type="button" class="btn" disabled={working} onclick={() => stop.mutate()}><Square class="size-3.5" aria-hidden="true" />Stop</button>
        {:else if s.running}
          <button type="button" class="btn" disabled={working} onclick={() => restart.mutate()}><RotateCcw class="size-3.5" aria-hidden="true" />Restart</button>
          <button type="button" class="btn" disabled={working} onclick={() => stop.mutate()}><Square class="size-3.5" aria-hidden="true" />Stop</button>
          <button type="button" class="btn" disabled={working} onclick={() => freeze.mutate()}><Snowflake class="size-3.5" aria-hidden="true" />Freeze</button>
          <button type="button" class="btn" onclick={() => openShellWindow(name)}><SquareTerminal class="size-3.5" aria-hidden="true" />Open Shell</button>
        {:else if setupUnfinished(s)}
          <a class="btn btn-primary" href="/stacks/add?stack={encodeURIComponent(s.name)}">Continue Setup</a>
          <button type="button" class="btn" disabled={working} onclick={() => (removing = true)}>Remove</button>
        {:else}
          <button type="button" class="btn btn-primary" disabled={working || !s.approved || storageBlocked(s)} onclick={() => start.mutate()}><Play class="size-3.5" aria-hidden="true" />Start</button>
        {/if}
      </div>

      <div class="-mx-4 flex flex-col gap-3 border-y border-line px-4 py-4">
        <div class="flex items-center justify-between gap-3">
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

      <h3 id="details-h" class="label -mb-2">Details</h3>
      <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1.5 tabular-nums" aria-labelledby="details-h">
        {#if slug}
          <dt class="text-muted">Name</dt>
          <dd class="truncate" title={slug}>{slug}</dd>
        {/if}
        {#if gen}
          <dt class="text-muted">Version</dt>
          <dd>{shortRev(gen.rev)}</dd>
          <dt class="text-muted">Built</dt>
          <dd>{stamp(gen.built_at)}</dd>
        {/if}
        {#if src.name}
          <dt class="text-muted">Source</dt>
          <dd class="break-words">
            {#if src.web_url}<a class="link" href={src.web_url} target="_blank" rel="noreferrer">{src.name}</a>{:else}{src.name}{/if}
          </dd>
        {/if}
        {#if src.folder}
          <dt class="text-muted">Directory</dt>
          <dd class="break-words">{src.folder}</dd>
        {/if}
        <dt class="text-muted">Branch</dt>
        <dd class="break-words">{src.branch ?? (src.local ? "checked-out branch" : "default branch")}</dd>
        {#if s.approved && s.approved.rev !== gen?.rev}
          <dt class="text-muted">Approved Version</dt>
          <dd>{shortRev(s.approved.rev)}</dd>
        {/if}
        {#if s.app_versions?.length}
          <dt class="text-muted">Apps</dt>
          <dd class="break-words">{s.app_versions.map((a) => `${a.name} ${a.version}`).join(", ")}</dd>
        {/if}
        <dt class="text-muted">CPU</dt>
        <dd>{s.running ? cpu(s.usage?.cpu_percent) : "–"}</dd>
        <dt class="text-muted">Memory</dt>
        <dd>{s.running ? bytes(s.usage?.memory_bytes) : "–"}</dd>
        {#if s.address}
          <dt class="text-muted">Address</dt>
          <dd class="truncate" title={s.address}>{s.address}</dd>
        {/if}
        {#if s.app_data}
          <dt class="text-muted">App Data</dt>
          <dd class="break-words">
            {#if s.app_data.path}
              {s.app_data.path}{#if s.app_data.on_system}<span class="text-muted"> (system disk)</span>{/if}
            {:else if s.app_data.state === "waiting"}
              <span class="text-warn">Waiting for {s.app_data.array || "storage"}</span>
            {:else}
              <span class="text-bad">Missing</span>
            {/if}
          </dd>
        {/if}
      </dl>
      {#if showVersions}
        <button type="button" class="link -mt-2 self-start" onclick={() => (versionsOpen = true)}>View Versions</button>
      {/if}
    </aside>
  </div>

  <Modal open={versionsOpen} onOpenChange={(o) => (versionsOpen = o)} wide title="Versions of {title}">
    {#if rollbackError}<p role="alert" class="mb-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{rollbackError}</p>{/if}
    <HistoryTable stack={s} attempts={attempts.data ?? []} {working} onRollback={(g) => rollback.mutate(g)} />
  </Modal>

  <Modal open={removing} onOpenChange={(o) => (removing = o)} title={`Remove Stack "${title}"`}>
    {@const kept = keptPaths(s)}
    <div class="space-y-3">
      <p>Deletes the stack's container, routes, firewall rules, versions and history.</p>
      {#if kept.length > 0}
        <div>
          <p>The data directory, stack variables and these host directories are retained:</p>
          <ul class="mt-1">{#each kept as p (p)}<li class="break-words">{p}</li>{/each}</ul>
        </div>
      {:else}
        <p>The data directory and stack variables are retained.</p>
      {/if}
      {#if s.running}<p class="text-warn">Stop the stack before removing it.</p>{/if}
    </div>
    {#snippet actions()}
      <button type="button" class="btn btn-danger" disabled={s.running || remove.isPending} onclick={() => remove.mutate()}>Remove</button>
    {/snippet}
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
  {#if renaming}<RenameStack stack={s} onClose={() => (renaming = false)} />{/if}
  {#if resealing}<ResealVariablesDialog stack={s} onClose={() => (resealing = false)} />{/if}
{:else}
  <p class="text-muted">Loading…</p>
{/if}
