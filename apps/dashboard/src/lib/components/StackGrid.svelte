<script lang="ts">
  import { ChevronDown, ExternalLink } from "@lucide/svelte";
  import { DropdownMenu, Tooltip as BitsTooltip } from "bits-ui";
  import type { ServiceInfo, Stack } from "#lib/api/client.ts";
  import { poll } from "#lib/api/sync.ts";
  import { bytes, cpu } from "#lib/format.ts";
  import { hostRouteLinks, type HostRoute } from "#lib/routes.ts";
  import {
    routeLinks,
    serviceVersion,
    servicesOf,
    shortName,
    stackMark,
    stackSlug,
    stackTitle,
    stackUptime,
    unitIcon,
    unitTone,
    unitWord,
  } from "#lib/stacks.ts";
  import type { StacksView } from "#lib/stacksView.svelte.ts";
  import Pill from "./Pill.svelte";
  import StackIcon from "./StackIcon.svelte";
  import StackIconTip from "./StackIconTip.svelte";
  import StatusMark from "./StatusMark.svelte";
  import Tooltip from "./Tooltip.svelte";
  import UpdateChip from "./UpdateChip.svelte";

  interface Props {
    stacks: Stack[];
    services: ServiceInfo[];
    routes?: readonly HostRoute[] | undefined;
    view: Exclude<StacksView, "grid">;
  }
  let { stacks, services, routes, view }: Props = $props();

  // Uptime is counted here between reads of the stacks; a minute is its finest step.
  let now = $state(Date.now());
  $effect(() => {
    const id = setInterval(() => (now = Date.now()), poll.slow);
    return () => clearInterval(id);
  });

  const cards = $derived(
    stacks.map((s) => {
      const units = servicesOf(services, s.name);
      const links = routes !== undefined ? hostRouteLinks(routes, s.name) : routeLinks(s.approved, s.declined_grants);
      return { stack: s, units, health: s.health, links };
    }),
  );
</script>

<!-- The Stacks overview card views: a card per stack, the whole
     card a link to its page. Minimal shows the services as a strip of
     icons, Detailed as a row each. -->
<BitsTooltip.Provider delayDuration={250}>
  <ul class="grid gap-4 [grid-template-columns:repeat(auto-fill,minmax(18rem,1fr))]">
    {#each cards as { stack: s, units, health: h, links } (s.name)}
      {@const title = stackTitle(s)}
      {@const slug = stackSlug(s)}
      {@const usage = view === "detailed" && s.running && s.usage ? s.usage : null}
      {@const sole = view === "minimal" && !slug && units.length === 1 ? shortName(s.name, units[0]!.name) : ""}
      {@const sub = view === "detailed" ? slug : slug || (sole.toLowerCase() !== title.toLowerCase() ? sole : "")}
      {@const up = stackUptime(s, now)}
      {@const hasSecondLine = Boolean(sub) || Boolean(usage) || (view === "minimal" && units.length > 1)}
      <li class="relative flex">
        <a
          href="/stacks/{s.name}"
          class="flex w-full flex-col overflow-hidden rounded-lg border border-line bg-surface text-fg transition-colors hover:border-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          <div
            class="flex gap-3.5 px-4 pt-4 {hasSecondLine ? 'items-start' : 'items-center'} {view === 'detailed' ? 'pb-3.5' : 'pb-3'} {links.length > 1
              ? 'pr-20'
              : links.length === 1
                ? 'pr-14'
                : ''}"
          >
            <StackIconTip stack={s} size="md" inLink {now} />
            <div class="flex min-w-0 flex-col gap-1.5 {hasSecondLine ? 'pt-px' : ''}">
              <span class="leading-tight font-semibold">{title}</span>
              {#if sub}<span class="-mt-1 truncate leading-tight text-muted">{sub}</span>{/if}
              {#if usage}<span class="-mt-1 truncate leading-tight text-muted tabular-nums">{cpu(usage.cpu_percent)} CPU · {bytes(usage.memory_bytes)} memory</span>{/if}
              {#if view === "minimal" && units.length > 1}
                <ul class="flex flex-wrap gap-1.5" aria-label="Services">
                  {#each units as u (u.name)}
                    {@const tone = unitTone(u)}
                    {@const label = shortName(s.name, u.name)}
                    {@const ver = serviceVersion(s, u)}
                    <li class="relative inline-flex">
                      <Tooltip inLink class="relative inline-flex">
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
          </div>
          {#if view === "detailed" && units.length > 0}
            <ul class="flex-1 divide-y divide-line border-y border-line bg-sunken/50 dark:bg-bg/65" aria-label="Services">
              {#each units as u (u.name)}
                {@const tone = unitTone(u)}
                {@const label = shortName(s.name, u.name)}
                {@const ver = serviceVersion(s, u)}
                <li class="flex items-center gap-2.5 py-1.5 pr-4 pl-8 {tone === 'bad' ? 'bg-bad-soft' : tone === 'idle' ? 'text-muted' : ''}">
                  <Tooltip inLink disabled={!ver} class="flex min-w-0 flex-1 items-center gap-2.5">
                    <StackIcon src={unitIcon(s, u)} name={label} size="sm" dim={tone === "idle"} />
                    <span class="min-w-0 flex-1 truncate">{label}</span>
                    {#snippet content()}
                      <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 tabular-nums">
                        <dt class="text-muted">Version</dt>
                        <dd>{ver}</dd>
                      </dl>
                    {/snippet}
                  </Tooltip>
                  <Pill {tone}>{unitWord(u)}</Pill>
                </li>
              {/each}
            </ul>
          {/if}
          <div
            class="flex min-h-6 flex-wrap items-center justify-between gap-2 px-4 {view === 'detailed'
              ? units.length > 0
                ? 'py-3'
                : 'mt-auto border-t border-line py-3'
              : 'mt-auto pb-4'}"
          >
            <div class="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
              {#if s.operation && !s.operation.finished_at}
                <Pill tone="running">{s.operation.kind[0]!.toUpperCase() + s.operation.kind.slice(1)}…</Pill>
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
              {#if up}<span class="text-muted tabular-nums">Up {up}</span>{/if}
            </div>
            <UpdateChip stack={s} />
          </div>
        </a>
        {#if links.length === 1}
          <a
            href={links[0]}
            target="_blank"
            rel="noreferrer"
            aria-label="Open Web UI"
            title="Open {links[0]!.slice(8)}"
            class="absolute top-3 right-3 z-10 inline-flex size-8 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <ExternalLink class="size-3.5" aria-hidden="true" />
          </a>
        {:else if links.length > 1}
          <DropdownMenu.Root>
            <DropdownMenu.Trigger
              aria-label="Open Web Routes for {title}"
              title="Open Web Routes"
              class="absolute top-3 right-3 z-10 inline-flex h-8 items-center justify-center gap-1 rounded-md px-2 text-muted hover:bg-sunken hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent data-[state=open]:bg-sunken data-[state=open]:text-accent"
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
      </li>
    {/each}
  </ul>
</BitsTooltip.Provider>
