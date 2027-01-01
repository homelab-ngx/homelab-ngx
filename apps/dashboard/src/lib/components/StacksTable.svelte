<script lang="ts">
  import { ChevronDown, ChevronRight, ChevronsDownUp, ChevronsUpDown, ExternalLink } from "@lucide/svelte";
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { DropdownMenu, Tooltip as BitsTooltip } from "bits-ui";
  import { SvelteSet } from "svelte/reactivity";
  import { goto } from "$app/navigation";
  import { api, call, describe, type ServiceInfo, type Stack } from "#lib/api/client.ts";
  import { busy, markStale } from "#lib/api/queries.ts";
  import { poll } from "#lib/api/sync.ts";
  import { bytes, cpu } from "#lib/format.ts";
  import { hostRouteLinks, type HostRoute } from "#lib/routes.ts";
  import {
    logId,
    operationWord,
    routeLinks,
    serviceVersion,
    servicesOf,
    setupUnfinished,
    shortName,
    stackDiskBytes,
    stackMark,
    stackSlug,
    stackTitle,
    stackUptime,
    storageBlocked,
    unitIcon,
    unitUptime,
    unitTone,
    unitWord,
  } from "#lib/stacks.ts";
  import { StackChecks } from "#lib/stackChecks.svelte.ts";
  import ForceUpdateDialog, { forceUpdateItems } from "./ForceUpdateDialog.svelte";
  import Pill from "./Pill.svelte";
  import RowMenu, { type MenuItem } from "./RowMenu.svelte";
  import StackIcon from "./StackIcon.svelte";
  import StackIconTip from "./StackIconTip.svelte";
  import StatusMark from "./StatusMark.svelte";
  import Tooltip from "./Tooltip.svelte";
  import UpdateChip from "./UpdateChip.svelte";

  interface Props {
    stacks: Stack[];
    services: ServiceInfo[];
    routes?: readonly HostRoute[] | undefined;
  }
  let { stacks, services, routes }: Props = $props();

  const client = useQueryClient();
  /** Stacks are expanded by default; this set holds collapsed stack names. */
  const collapsed = new SvelteSet<string>();
  let actionError = $state("");
  const checks = new StackChecks(client);
  const failedChecks = $derived(stacks.filter((s) => checks.error(s.name)));
  /** The stack whose Force Update dialog is open. */
  let forcing = $state("");
  const forced = $derived(stacks.find((s) => s.name === forcing));

  // Uptime is counted here between reads of the stacks; a minute is its finest step.
  let now = $state(Date.now());
  $effect(() => {
    const id = setInterval(() => (now = Date.now()), poll.slow);
    return () => clearInterval(id);
  });

  const rows = $derived(
    stacks.map((s) => {
      const units = servicesOf(services, s.name);
      return {
        stack: s,
        units,
        health: s.health,
        links: routes !== undefined ? hostRouteLinks(routes, s.name) : routeLinks(s.approved, s.declined_grants),
        disk: stackDiskBytes(units),
      };
    }),
  );

  const expandable = $derived(rows.filter((r) => r.units.length > 0).map((r) => r.stack.name));
  const anyExpanded = $derived(expandable.some((name) => !collapsed.has(name)));

  function toggleStack(name: string) {
    if (collapsed.has(name)) collapsed.delete(name);
    else collapsed.add(name);
  }

  function toggleAll() {
    if (anyExpanded) {
      for (const name of expandable) collapsed.add(name);
    } else {
      collapsed.clear();
    }
  }

  const stackAction = createMutation(() => ({
    mutationFn: ({ name, verb }: { name: string; verb: "start" | "stop" | "restart" | "thaw" }) => {
      const params = { params: { path: { name } } };
      if (verb === "start") return call(api.POST("/stacks/{name}/start", params));
      if (verb === "stop") return call(api.POST("/stacks/{name}/stop", params));
      if (verb === "thaw") return call(api.POST("/stacks/{name}/thaw", params));
      return call(api.POST("/stacks/{name}/restart", params));
    },
    onMutate: () => (actionError = ""),
    onError: (e) => (actionError = describe(e)),
    onSettled: () => markStale(client),
  }));

  const unitAction = createMutation(() => ({
    mutationFn: ({ unit, verb }: { unit: string; verb: "start" | "stop" | "restart" }) => {
      const params = { params: { path: { unit } } };
      if (verb === "start") return call(api.POST("/services/{unit}/start", params));
      if (verb === "stop") return call(api.POST("/services/{unit}/stop", params));
      return call(api.POST("/services/{unit}/restart", params));
    },
    onMutate: () => (actionError = ""),
    onError: (e) => (actionError = describe(e)),
    onSettled: () => markStale(client),
  }));

  function stackItems(s: Stack): MenuItem[] {
    const working = stackAction.isPending || busy(s);
    const items: MenuItem[] = [];
    if (s.frozen) {
      items.push(
        { label: "Thaw", disabled: working, onSelect: () => stackAction.mutate({ name: s.name, verb: "thaw" }) },
        { label: "Stop", disabled: working, onSelect: () => stackAction.mutate({ name: s.name, verb: "stop" }) },
      );
    } else if (s.running) {
      items.push(
        { label: "Restart", disabled: working, onSelect: () => stackAction.mutate({ name: s.name, verb: "restart" }) },
        { label: "Stop", disabled: working, onSelect: () => stackAction.mutate({ name: s.name, verb: "stop" }) },
      );
    } else if (s.approved && !s.invalid) {
      items.push({ label: "Start", disabled: working || storageBlocked(s), onSelect: () => stackAction.mutate({ name: s.name, verb: "start" }) });
    }
    items.push({ label: "View Logs", onSelect: () => void goto(`/stacks/${s.name}/logs`) });
    if (!setupUnfinished(s)) {
      const checking = checks.checking(s.name);
      items.push(
        {
          label: "Check for Updates",
          separatorBefore: true,
          disabled: working || checking,
          title: working ? "The stack is busy." : checking ? "Checking for updates." : undefined,
          onSelect: () => void checks.check(s.name),
        },
        ...forceUpdateItems(s, working, checking, () => (forcing = s.name)),
      );
    }
    return items;
  }

  function serviceItems(s: Stack, u: ServiceInfo): MenuItem[] {
    if (u.masked) {
      return [{ label: "View Logs", onSelect: () => void goto(`/stacks/${s.name}/logs?unit=${encodeURIComponent(logId(u.name))}`) }];
    }
    const items: MenuItem[] =
      u.active_state === "active"
        ? [
            { label: "Restart", disabled: unitAction.isPending, onSelect: () => unitAction.mutate({ unit: u.name, verb: "restart" }) },
            { label: "Stop", disabled: unitAction.isPending, onSelect: () => unitAction.mutate({ unit: u.name, verb: "stop" }) },
          ]
        : [
            {
              label: "Start",
              disabled: unitAction.isPending || !s.running,
              onSelect: () => unitAction.mutate({ unit: u.name, verb: "start" }),
            },
          ];
    items.push({ label: "View Logs", onSelect: () => void goto(`/stacks/${s.name}/logs?unit=${encodeURIComponent(logId(u.name))}`) });
    return items;
  }
</script>

{#if actionError}
  <p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError}</p>
{/if}
{#each failedChecks as s (s.name)}
  <p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">Could not check {stackTitle(s)} for updates: {checks.error(s.name)}</p>
{/each}

<!-- Hierarchical Grid view of all stacks and their services, matching the
     stack detail page's Services table. Stacks start expanded; collapsing one
     shows its service icons inline on the stack row. -->
<BitsTooltip.Provider delayDuration={250}>
  <div class="overflow-hidden rounded-lg border border-line bg-surface">
    <div class="relative overflow-x-auto">
      <table class="w-full border-collapse text-left tabular-nums">
        <thead>
          <tr class="border-b border-line bg-sunken">
            <th scope="col" class="py-2 pr-3 pl-3">
              <div class="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={expandable.length === 0}
                  onclick={toggleAll}
                  aria-label={anyExpanded ? "Collapse all stacks" : "Expand all stacks"}
                  title={anyExpanded ? "Collapse all" : "Expand all"}
                  class="inline-flex size-6 shrink-0 items-center justify-center rounded text-muted hover:bg-surface hover:text-fg focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40"
                >
                  {#if anyExpanded}
                    <ChevronsDownUp class="size-3.5" aria-hidden="true" />
                  {:else}
                    <ChevronsUpDown class="size-3.5" aria-hidden="true" />
                  {/if}
                </button>
                <span class="label">Stack</span>
              </div>
            </th>
            <th scope="col" class="label px-3 py-2">State</th>
            <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">Uptime</th>
            <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">CPU</th>
            <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">Memory</th>
            <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">Disk</th>
            <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#each rows as { stack: s, units, health: h, links, disk } (s.name)}
            {@const title = stackTitle(s)}
            {@const slug = stackSlug(s)}
            {@const expanded = units.length > 0 && !collapsed.has(s.name)}
            {@const up = stackUptime(s, now)}
            <tr class="border-b border-line last:border-0">
              <td class="py-2 pr-3 pl-3">
                <div class="flex min-w-0 items-center gap-2">
                  {#if units.length > 0}
                    <button
                      type="button"
                      onclick={() => toggleStack(s.name)}
                      aria-expanded={expanded}
                      aria-label={expanded ? `Collapse services for ${title}` : `Expand services for ${title}`}
                      class="inline-flex size-6 shrink-0 items-center justify-center rounded text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                    >
                      {#if expanded}
                        <ChevronDown class="size-4" aria-hidden="true" />
                      {:else}
                        <ChevronRight class="size-4" aria-hidden="true" />
                      {/if}
                    </button>
                  {:else}
                    <span class="inline-block size-6 shrink-0" aria-hidden="true"></span>
                  {/if}
                  <StackIconTip stack={s} size="sm" {now} />
                  <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                      <a
                        href="/stacks/{s.name}"
                        class="truncate rounded-sm font-semibold text-fg hover:text-accent hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                      >
                        {title}
                      </a>
                      {#if slug}
                        <span class="truncate text-xs text-muted">{slug}</span>
                      {/if}
                      {#if !expanded && units.length > 0}
                        <ul class="flex flex-wrap items-center gap-1.5" aria-label="Services of {title}">
                          {#each units as u (u.name)}
                            {@const tone = unitTone(u)}
                            {@const label = shortName(s.name, u.name)}
                            {@const ver = serviceVersion(s, u)}
                            <li class="relative inline-flex">
                              <Tooltip class="relative inline-flex">
                                <StackIcon src={unitIcon(s, u)} name={label} size="sm" dim={tone === "idle"} />
                                {#if tone === "bad" || tone === "info" || tone === "running" || tone === "warn"}
                                  <span class="absolute -right-1 -bottom-1 inline-flex rounded-full bg-surface p-px"><StatusMark {tone} /></span>
                                {/if}
                                {#snippet content()}
                                  <p class="font-medium">{label}</p>
                                  <dl class="mt-0.5 grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 tabular-nums">
                                    <dt class="text-muted">State</dt>
                                    <dd>{unitWord(u)}</dd>
                                    {#if ver}
                                      <dt class="text-muted">Version</dt>
                                      <dd>{ver}</dd>
                                    {/if}
                                  </dl>
                                {/snippet}
                              </Tooltip>
                              <span class="sr-only">{label}: {unitWord(u)}</span>
                            </li>
                          {/each}
                        </ul>
                      {/if}
                    </div>
                    {#if s.running && s.usage}
                      <div class="flex gap-x-3 text-xs tabular-nums sm:hidden">
                        <span><span class="text-muted">CPU</span> {cpu(s.usage.cpu_percent)}</span>
                        <span><span class="text-muted">Memory</span> {bytes(s.usage.memory_bytes)}</span>
                      </div>
                    {/if}
                  </div>
                </div>
              </td>
              <td class="px-3 py-2">
                <div class="flex flex-wrap items-center gap-2">
                  {#if s.operation && !s.operation.finished_at}
                    <Pill tone="running">{operationWord[s.operation.kind]}…</Pill>
                  {:else if s.invalid}
                    <Pill tone="bad">Invalid</Pill>
                  {:else if !s.running && s.app_data?.state === "waiting"}
                    <Pill tone="warn">Waiting for {s.app_data.array || "storage"}</Pill>
                  {:else if !s.running && s.app_data?.state === "read_only"}
                    <Pill tone="bad">Stopped: {s.app_data.array || "storage"} is read-only</Pill>
                  {:else if !s.running && s.app_data?.state === "missing"}
                    <Pill tone="bad">State missing</Pill>
                  {:else}
                    {@const mark = stackMark(s)}
                    <Pill tone={mark.tone}>
                      {mark.label}{#if s.running && h.active < h.total}&nbsp;<span class="text-muted">{h.active}/{h.total}</span>{/if}
                    </Pill>
                  {/if}
                  {#if checks.checking(s.name)}
                    <span role="status" class="inline-flex"><Pill tone="running">Checking…</Pill></span>
                  {:else if checks.upToDate(s)}
                    <span role="status" class="inline-flex"><Pill tone="ok">Up to date</Pill></span>
                  {:else}
                    <UpdateChip stack={s} />
                  {/if}
                </div>
                {#if up}<div class="mt-0.5 text-xs whitespace-nowrap text-muted tabular-nums sm:hidden">Up {up}</div>{/if}
              </td>
              <td class="px-3 py-2 text-right whitespace-nowrap max-sm:hidden">{up || "–"}</td>
              <td class="px-3 py-2 text-right max-sm:hidden">{s.running ? cpu(s.usage?.cpu_percent) : "–"}</td>
              <td class="px-3 py-2 text-right max-sm:hidden">{s.running ? bytes(s.usage?.memory_bytes) : "–"}</td>
              <td class="px-3 py-2 text-right max-sm:hidden">{bytes(disk)}</td>
              <td class="px-3 py-2 text-right">
                <div class="inline-flex items-center justify-end gap-1">
                  {#if links.length === 1}
                    <a
                      href={links[0]}
                      target="_blank"
                      rel="noreferrer"
                      aria-label="Open Web UI"
                      title="Open {links[0]!.slice(8)}"
                      class="btn btn-sm px-1.5 text-muted hover:text-accent"
                    >
                      <ExternalLink class="size-3.5" aria-hidden="true" />
                    </a>
                  {:else if links.length > 1}
                    <DropdownMenu.Root>
                      <DropdownMenu.Trigger
                        aria-label="Open Web Routes for {title}"
                        title="Open Web Routes"
                        class="btn btn-sm gap-1 px-1.5 text-muted hover:text-accent data-[state=open]:bg-sunken data-[state=open]:text-accent"
                      >
                        <ExternalLink class="size-3.5 shrink-0" aria-hidden="true" />
                        <span class="text-xs font-medium tabular-nums" aria-hidden="true">{links.length}</span>
                        <ChevronDown class="size-3 shrink-0" aria-hidden="true" />
                      </DropdownMenu.Trigger>
                      <DropdownMenu.Portal>
                        <DropdownMenu.Content align="end" sideOffset={6} class="z-50 min-w-44 rounded-md border border-line bg-surface p-1 shadow-lg">
                          {#each links as l (l)}
                            <DropdownMenu.Item>
                              {#snippet child({ props })}
                                <a
                                  {...props}
                                  href={l}
                                  target="_blank"
                                  rel="noreferrer"
                                  class="flex items-center justify-between gap-2 rounded-sm px-2.5 py-1.5 text-fg outline-none hover:bg-sunken hover:text-accent data-highlighted:bg-sunken data-highlighted:text-accent"
                                >
                                  <span>{l.slice(8)}</span>
                                  <ExternalLink class="size-3 shrink-0 text-muted" aria-hidden="true" />
                                </a>
                              {/snippet}
                            </DropdownMenu.Item>
                          {/each}
                        </DropdownMenu.Content>
                      </DropdownMenu.Portal>
                    </DropdownMenu.Root>
                  {/if}
                  <RowMenu name={title} items={stackItems(s)} />
                </div>
              </td>
            </tr>
            {#if expanded}
              {#each units as u (u.name)}
                {@const tone = unitTone(u)}
                {@const label = shortName(s.name, u.name)}
                {@const ver = serviceVersion(s, u)}
                <tr class="border-b border-line last:border-0 {tone === 'bad' ? 'bg-bad-soft' : 'bg-sunken/50 dark:bg-bg/65'} {tone === 'idle' ? 'text-muted' : ''}">
                  <td class="py-1.5 pr-3 pl-11">
                    <div class="flex min-w-0 items-center gap-2.5">
                      <Tooltip disabled={!ver} class="inline-flex min-w-0 items-center gap-2.5">
                        <StackIcon src={unitIcon(s, u)} name={label} size="sm" dim={tone === "idle"} />
                        <div class="min-w-0">
                          <div class="truncate">{label}</div>
                          {#if u.usage?.cpu_percent !== undefined || u.usage?.memory_bytes !== undefined}
                            <div class="flex gap-x-3 text-xs tabular-nums sm:hidden">
                              {#if u.usage?.cpu_percent !== undefined}<span><span class="text-muted">CPU</span> {cpu(u.usage.cpu_percent)}</span>{/if}
                              {#if u.usage?.memory_bytes !== undefined}<span><span class="text-muted">Memory</span> {bytes(u.usage.memory_bytes)}</span>{/if}
                            </div>
                          {/if}
                        </div>
                        {#snippet content()}
                          <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 tabular-nums">
                            <dt class="text-muted">Version</dt>
                            <dd>{ver}</dd>
                          </dl>
                        {/snippet}
                      </Tooltip>
                    </div>
                  </td>
                  <td class="px-3 py-1.5"><Pill {tone}>{unitWord(u)}</Pill></td>
                  <td class="px-3 py-1.5 text-right whitespace-nowrap max-sm:hidden">{unitUptime(u, now) || "–"}</td>
                  <td class="px-3 py-1.5 text-right max-sm:hidden">{cpu(u.usage?.cpu_percent)}</td>
                  <td class="px-3 py-1.5 text-right max-sm:hidden">{bytes(u.usage?.memory_bytes)}</td>
                  <td class="px-3 py-1.5 text-right max-sm:hidden">{bytes(u.disk_bytes)}</td>
                  <td class="px-3 py-1.5 text-right">
                    <RowMenu name={label} items={serviceItems(s, u)} />
                  </td>
                </tr>
              {/each}
            {/if}
          {/each}
        </tbody>
      </table>
    </div>
  </div>
</BitsTooltip.Provider>

{#if forced}<ForceUpdateDialog stack={forced} onClose={() => (forcing = "")} />{/if}
