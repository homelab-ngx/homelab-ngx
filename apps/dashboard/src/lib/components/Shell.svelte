<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import {
    Activity,
    Bell,
    ChevronDown,
    ChevronRight,
    CircleQuestionMark,
    Menu,
    PanelLeftClose,
    PanelLeftOpen,
    X,
  } from "@lucide/svelte";
  import type { Snippet } from "svelte";
  import { afterNavigate, goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, type Schema } from "#lib/api/client.ts";
  import { keys, poll, stacksQuery } from "#lib/api/queries.ts";
  import { clock, hostZone } from "#lib/clock.svelte.ts";
  import JobsDialog from "#lib/components/JobsDialog.svelte";
  import NotificationsDialog from "#lib/components/NotificationsDialog.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import { help, toggleHelp } from "#lib/help.svelte.ts";
  import { fetchHostSettings, hostKeys } from "#lib/host.ts";
  import { badgeTotal, fetchJobs, jobKeys, type JobListResponse } from "#lib/jobs.ts";
  import { jobsPanel, liveJobs } from "#lib/live-jobs.svelte.ts";
  import { liveNotifications } from "#lib/live-notifications.svelte.ts";
  import { uptime } from "#lib/metrics.ts";
  import { activeSettingsGroup, type NavItem } from "#lib/nav.ts";
  import { notificationsTray } from "#lib/notifications-tray.svelte.ts";
  import { attention, notificationKeys, problemCount, type Snapshot } from "#lib/notifications.ts";
  import { fetchPower, powerHref, powerKey, underWay } from "#lib/power.ts";
  import {
    fetchSettingsStatus,
    groupAttentionTone,
    notableState,
    SECTIONS,
    settingsStatusKey,
    tileLabel,
    tileStatus,
    type Section,
    type SettingsGroupId,
  } from "#lib/settings.ts";

  interface Props {
    active: string;
    nav: NavItem[];
    groups?: Section[];
    /** A workbench page (the stack editor): the full width, little margin. */
    wide?: boolean;
    /** A settings form/card page: centered narrow column. */
    narrow?: boolean;
    children: Snippet;
  }
  let { active, nav, groups = SECTIONS, wide = false, narrow = false, children }: Props = $props();

  const GROUPS_KEY = "homelab-sidebar-groups";
  type GroupOpenState = Record<SettingsGroupId, boolean>;

  function loadGroups(): GroupOpenState {
    try {
      const raw = localStorage.getItem(GROUPS_KEY);
      if (!raw) return { network: false, system: false };
      const parsed = JSON.parse(raw) as Partial<Record<SettingsGroupId, unknown>>;
      return { network: parsed.network === true, system: parsed.system === true };
    } catch {
      return { network: false, system: false };
    }
  }

  function saveGroups(next: GroupOpenState) {
    try {
      localStorage.setItem(GROUPS_KEY, JSON.stringify(next));
    } catch {
      // Private mode: group expansion still holds for this visit.
    }
  }

  let storedGroups = $state<GroupOpenState>(loadGroups());
  let userCollapsedFor = $state<{ group: SettingsGroupId; active: string } | null>(null);
  const activeGroup = $derived(activeSettingsGroup(active));

  function isGroupOpen(id: SettingsGroupId): boolean {
    if (storedGroups[id]) return true;
    if (activeGroup === id) {
      return !(userCollapsedFor?.group === id && userCollapsedFor.active === active);
    }
    return false;
  }

  function toggleGroup(id: SettingsGroupId) {
    const currentlyOpen = isGroupOpen(id);
    const next = { ...storedGroups, [id]: !currentlyOpen };
    storedGroups = next;
    saveGroups(next);
    userCollapsedFor = currentlyOpen && activeGroup === id ? { group: id, active } : null;
  }

  // Wide workbench routes auto-collapse the rail unless explicitly toggled on this mode.
  let railOverride = $state<{ wide: boolean; collapsed: boolean } | null>(null);
  const railCollapsed = $derived(railOverride?.wide === wide ? railOverride.collapsed : wide);

  function toggleRail() {
    railOverride = { wide, collapsed: !railCollapsed };
  }

  function openGroupFromRail(id: SettingsGroupId) {
    const next = { ...storedGroups, [id]: true };
    storedGroups = next;
    saveGroups(next);
    userCollapsedFor = null;
    railOverride = { wide, collapsed: false };
  }

  let drawerOpen = $state(false);
  afterNavigate(() => {
    drawerOpen = false;
    if (railOverride && railOverride.wide !== wide) railOverride = null;
  });

  // The host's own name heads every page, and its clock format and time
  // zone are every time's; saving them in Settings updates this query's data.
  const host = createQuery(() => ({ queryKey: hostKeys.settings, queryFn: fetchHostSettings }));
  $effect(() => {
    clock.format = host.data?.time.clock ?? "24h";
    clock.zone = hostZone(host.data?.host.timezone);
  });
  const hostname = $derived(host.data?.host.hostname || "homelab-ngx");

  const stacks = createQuery(() => stacksQuery());

  // A shutdown started anywhere (the CLI, the power button, an update's
  // reboot) takes every page to the power page.
  const power = createQuery(() => ({ queryKey: powerKey, queryFn: fetchPower, refetchInterval: poll.normal, retry: false }));
  $effect(() => {
    const s = power.data;
    if (!s || !underWay(s) || page.url.pathname === "/power") return;
    void goto(powerHref(s.action ?? "reboot", s.boot_id, page.url.pathname));
  });

  function onkeydown(e: KeyboardEvent) {
    if (e.key === "Escape" && drawerOpen) {
      e.preventDefault();
      drawerOpen = false;
      return;
    }
    if (e.key !== "F1") return;
    e.preventDefault();
    toggleHelp();
  }

  const client = useQueryClient();
  $effect(() => {
    liveNotifications.open(client);
    return () => liveNotifications.close();
  });

  $effect(() => {
    liveJobs.open(client);
    return () => liveJobs.close();
  });

  // The bell counts open problems, failing channels, and unread history entries.
  const notes = createQuery(() => ({
    queryKey: notificationKeys.snapshot,
    queryFn: () => call<Snapshot>(api.GET("/notifications")),
    refetchInterval: () => (liveNotifications.connected ? false : poll.normal),
  }));
  const problems = $derived(problemCount(notes.data));
  const count = $derived(attention(notes.data));
  const notifLabel = $derived(
    count > 0 ? (problems > 0 ? `Notifications, ${count} need attention` : `Notifications, ${count} unread`) : "Notifications",
  );

  const jobsSnapshot = createQuery(() => ({
    queryKey: jobKeys.snapshot,
    queryFn: (): Promise<JobListResponse> => fetchJobs("all"),
    refetchInterval: () => (liveJobs.connected ? false : poll.normal),
  }));
  const jobCounts = $derived(jobsSnapshot.data?.counts ?? { running: 0, queued: 0, unread_failed: 0 });
  const jobTotal = $derived(badgeTotal(jobCounts));
  const jobsLabel = $derived.by(() => {
    if (jobTotal === 0) return "Jobs";
    const parts: string[] = [];
    if (jobCounts.running > 0) parts.push(`${jobCounts.running} running`);
    if (jobCounts.queued > 0) parts.push(`${jobCounts.queued} queued`);
    if (jobCounts.unread_failed > 0) parts.push(`${jobCounts.unread_failed} unread failed`);
    return `Jobs, ${parts.join(", ")}`;
  });

  const settingsStatus = createQuery(() => ({
    queryKey: settingsStatusKey,
    queryFn: fetchSettingsStatus,
    refetchInterval: poll.normal,
  }));

  const toneHint = (tone: "bad" | "warn" | "info") =>
    tone === "bad" ? "needs attention" : tone === "warn" ? "warning" : "update ready";

  const pending = $derived((stacks.data ?? []).filter((s) => s.generation > 0 && s.update_state !== "up_to_date").length);

  // Global version and host boot time for the sidebar footer; uptime ticks client-side so
  // non-Overview pages never open the metrics stream.
  const version = createQuery(() => ({
    queryKey: keys.version,
    queryFn: () => call<Schema<"Version">>(api.GET("/version")),
    staleTime: poll.slow,
    retry: false,
  }));
  let nowMs = $state(Date.now());
  $effect(() => {
    const id = setInterval(() => (nowMs = Date.now()), poll.slow);
    return () => clearInterval(id);
  });
  const uiBuild = __DASHBOARD_BUILD__;
  const uptimeText = $derived(version.data?.booted_at ? uptime(version.data.booted_at, nowMs) : "");
</script>

<svelte:window {onkeydown} />

{#snippet brandMark()}
  <svg viewBox="0 0 18 18" class="size-4.5 shrink-0 text-fg" aria-hidden="true">
    <circle cx="3.5" cy="3.5" r="1.4" fill="currentColor" />
    <circle cx="9" cy="3.5" r="1.4" fill="currentColor" />
    <circle cx="14.5" cy="3.5" r="1.4" fill="currentColor" opacity="0.32" />
    <circle cx="3.5" cy="9" r="1.4" fill="currentColor" />
    <circle cx="9" cy="9" r="1.4" fill="currentColor" />
    <circle cx="14.5" cy="9" r="1.4" fill="currentColor" />
    <circle cx="3.5" cy="14.5" r="1.4" fill="currentColor" opacity="0.32" />
    <circle cx="9" cy="14.5" r="1.4" fill="currentColor" />
    <circle cx="14.5" cy="14.5" r="1.4" fill="currentColor" opacity="0.32" />
  </svg>
{/snippet}

{#snippet railBrand(onNavigate?: () => void)}
  <a
    href="/"
    class="flex min-w-0 flex-1 items-center gap-2 rounded-md py-0.5 focus-visible:outline-2 focus-visible:outline-accent"
    title={hostname}
    onclick={onNavigate}
  >
    {@render brandMark()}
    <span class="min-w-0 truncate font-semibold tracking-tight text-fg">{hostname}</span>
  </a>
  {#if version.data?.version}
    <span
      class="max-w-18 shrink-0 truncate rounded-full border border-line bg-surface px-1.5 py-0.5 text-xs leading-none text-muted tabular-nums"
      title="Live Extension {version.data.version}"
    >{version.data.version}</span>
  {/if}
{/snippet}

{#snippet expandedNav(scope: string, onNavigate?: () => void)}
  <nav aria-label="Main" class="min-h-0 flex-1 overflow-y-auto px-2.5 py-2.5">
    <ul class="flex flex-col gap-0.5">
      {#each nav as item (item.href)}
        {@const isActive = active === item.href}
        <li>
          <a
            href={item.href}
            aria-current={isActive ? "page" : undefined}
            onclick={onNavigate}
            class="relative flex items-center gap-2.5 rounded-md border px-2.5 py-1.5 font-semibold text-fg transition-colors focus-visible:outline-2 focus-visible:outline-accent {isActive
              ? 'border-accent/45 bg-surface'
              : 'border-transparent hover:bg-sunken'}"
          >
            {#if isActive}<span aria-hidden="true" class="absolute top-1.5 bottom-1.5 left-0 w-0.5 rounded-r bg-accent"></span>{/if}
            <item.icon class="size-4 shrink-0 {isActive ? 'text-accent' : 'text-muted'}" aria-hidden="true" />
            <span class="min-w-0 flex-1 truncate">{item.label}</span>
            {#if item.href === "/stacks" && pending > 0}
              <span
                class="rounded-full bg-warn-soft px-1.5 py-0.5 text-xs leading-none font-medium text-warn tabular-nums"
                aria-label="{pending} stacks with updates"
              >{pending}</span>
            {/if}
          </a>
        </li>
      {/each}
    </ul>

    <hr class="my-2.5 border-t border-line" />

    <div class="flex flex-col gap-1">
      {#each groups as section (section.id)}
        {@const open = isGroupOpen(section.id)}
        {@const groupTone = groupAttentionTone(section, settingsStatus.data)}
        {@const listId = `${scope}-group-${section.id}`}
        <div>
          <button
            type="button"
            class="flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-fg hover:bg-sunken focus-visible:outline-2 focus-visible:outline-accent"
            aria-expanded={open}
            aria-controls={listId}
            onclick={() => toggleGroup(section.id)}
          >
            <section.icon class="size-4 shrink-0 text-muted" aria-hidden="true" />
            <span class="min-w-0 flex-1 truncate text-left font-semibold">{section.title}</span>
            {#if groupTone}
              <StatusMark tone={groupTone} />
              <span class="sr-only">, {toneHint(groupTone)}</span>
            {/if}
            {#if open}
              <ChevronDown class="size-3.5 shrink-0 text-muted" aria-hidden="true" />
            {:else}
              <ChevronRight class="size-3.5 shrink-0 text-muted" aria-hidden="true" />
            {/if}
          </button>

          {#if open}
            <ul id={listId} class="mt-0.5 ml-4 flex flex-col gap-0.5 border-l border-line pl-2.5">
              {#each section.tiles as t (t.key)}
                {@const isActive = active === t.href}
                {@const st = tileStatus(t, settingsStatus.data)}
                {@const dot = notableState(st)}
                <li>
                  <a
                    href={t.href}
                    aria-current={isActive ? "page" : undefined}
                    aria-label={st?.state || st?.count !== undefined ? tileLabel(t, st) : undefined}
                    onclick={onNavigate}
                    class="relative flex items-center gap-2 rounded-md border px-2 py-1.5 transition-colors focus-visible:outline-2 focus-visible:outline-accent {isActive
                      ? 'border-accent/45 bg-surface font-medium text-fg'
                      : 'border-transparent text-muted hover:bg-sunken hover:text-fg'}"
                  >
                    {#if isActive}<span aria-hidden="true" class="absolute top-1.5 bottom-1.5 left-0 w-0.5 rounded-r bg-accent"></span>{/if}
                    <span class="min-w-0 flex-1 truncate">{t.name}</span>
                    {#if dot}<StatusMark tone={dot} />{/if}
                  </a>
                </li>
              {/each}
            </ul>
          {/if}
        </div>
      {/each}
    </div>
  </nav>
{/snippet}

{#snippet expandedFooter(onAction?: () => void)}
  <div class="shrink-0 border-t border-line p-2.5">
    <div class="flex flex-col gap-0.5">
      <button
        type="button"
        class="flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
        aria-label={jobsLabel}
        aria-expanded={jobsPanel.open}
        onclick={() => {
          onAction?.();
          jobsPanel.open = !jobsPanel.open;
        }}
      >
        <Activity class="size-4 shrink-0" aria-hidden="true" />
        <span class="min-w-0 flex-1 truncate text-left">Jobs</span>
        {#if jobTotal > 0}
          <span
            class="rounded-full px-1.5 py-0.5 text-xs leading-none font-semibold tabular-nums {jobCounts.unread_failed > 0 ? 'bg-bad-soft text-bad' : 'bg-accent-soft text-accent'}"
            aria-hidden="true"
          >{jobTotal}</span>
        {/if}
      </button>
      <button
        type="button"
        class="flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
        aria-label={notifLabel}
        aria-expanded={notificationsTray.open}
        onclick={() => {
          onAction?.();
          notificationsTray.open = !notificationsTray.open;
        }}
      >
        <Bell class="size-4 shrink-0" aria-hidden="true" />
        <span class="min-w-0 flex-1 truncate text-left">Notifications</span>
        {#if count > 0}
          <span
            class="rounded-full px-1.5 py-0.5 text-xs leading-none font-semibold tabular-nums {problems > 0 ? 'bg-bad-soft text-bad' : 'bg-accent-soft text-accent'}"
            aria-hidden="true"
          >{count}</span>
        {/if}
      </button>
      <button
        type="button"
        class="flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-pressed:bg-accent-soft aria-pressed:text-accent"
        aria-pressed={help.all}
        title="Show the help under every label (F1). A single label unfolds its own when clicked."
        onclick={toggleHelp}
      >
        <CircleQuestionMark class="size-4 shrink-0" aria-hidden="true" />
        <span class="min-w-0 flex-1 truncate text-left">Help</span>
        <span class="rounded border border-line bg-surface px-1 py-0.5 text-xs leading-none text-muted">F1</span>
      </button>
    </div>

    <footer class="mt-2.5 border-t border-line/70 px-2 pt-2.5 text-xs text-muted tabular-nums">
      <div class="font-medium text-fg">homelab-ngx</div>
      <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-2 gap-y-0.5">
        {#if version.data?.version}
          <dt>Live Extension</dt>
          <dd class="truncate text-right text-fg" title={version.data.version}>{version.data.version}</dd>
        {/if}
        <dt>Dashboard</dt>
        <dd class="truncate text-right text-fg" title={uiBuild}>{uiBuild}</dd>
        {#if uptimeText}
          <dt>Uptime</dt>
          <dd class="truncate text-right text-fg">{uptimeText}</dd>
        {/if}
      </dl>
    </footer>
  </div>
{/snippet}

<div class="flex min-h-dvh flex-col md:flex-row">
  <aside
    aria-label="Sidebar"
    class="hidden border-r border-line bg-sidebar transition-[width] duration-150 md:sticky md:top-0 md:flex md:h-dvh md:shrink-0 md:flex-col {railCollapsed
      ? 'w-13'
      : 'w-56'}"
  >
    {#if railCollapsed}
      <div class="flex shrink-0 flex-col items-center gap-2 border-b border-line/70 py-2.5">
        <button
          type="button"
          class="flex size-8 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
          aria-label="Expand sidebar"
          title="Expand sidebar"
          onclick={toggleRail}
        >
          <PanelLeftOpen class="size-4" aria-hidden="true" />
        </button>
        <a
          href="/"
          class="flex size-8 items-center justify-center rounded-md hover:bg-sunken focus-visible:outline-2 focus-visible:outline-accent"
          aria-label={hostname}
          title={hostname}
        >
          {@render brandMark()}
        </a>
      </div>

      <nav aria-label="Main" class="flex min-h-0 flex-1 flex-col items-center gap-1 overflow-y-auto py-2.5">
        {#each nav as item (item.href)}
          {@const isActive = active === item.href}
          <a
            href={item.href}
            aria-current={isActive ? "page" : undefined}
            aria-label={item.href === "/stacks" && pending > 0 ? `${item.label}, ${pending} stacks with updates` : item.label}
            title={item.label}
            class="relative flex size-9 items-center justify-center rounded-md border transition-colors focus-visible:outline-2 focus-visible:outline-accent {isActive
              ? 'border-accent/45 bg-surface text-accent'
              : 'border-transparent text-muted hover:bg-sunken hover:text-fg'}"
          >
            {#if isActive}<span aria-hidden="true" class="absolute top-1.5 bottom-1.5 left-0 w-0.5 rounded-r bg-accent"></span>{/if}
            <item.icon class="size-4" aria-hidden="true" />
            {#if item.href === "/stacks" && pending > 0}
              <span class="absolute top-0.5 right-0.5 size-2 rounded-full bg-warn" aria-hidden="true"></span>
            {/if}
          </a>
        {/each}

        <hr class="my-1.5 w-6 border-t border-line" />

        {#each groups as section (section.id)}
          {@const groupTone = groupAttentionTone(section, settingsStatus.data)}
          {@const groupActive = activeGroup === section.id}
          <button
            type="button"
            class="relative flex size-9 items-center justify-center rounded-md border transition-colors focus-visible:outline-2 focus-visible:outline-accent {groupActive
              ? 'border-accent/45 bg-surface text-accent'
              : 'border-transparent text-muted hover:bg-sunken hover:text-fg'}"
            aria-label={groupTone ? `${section.title}, ${toneHint(groupTone)}` : section.title}
            title={section.title}
            onclick={() => openGroupFromRail(section.id)}
          >
            {#if groupActive}<span aria-hidden="true" class="absolute top-1.5 bottom-1.5 left-0 w-0.5 rounded-r bg-accent"></span>{/if}
            <section.icon class="size-4" aria-hidden="true" />
            {#if groupTone}
              <span class="absolute top-1 right-1 flex"><StatusMark tone={groupTone} /></span>
            {/if}
          </button>
        {/each}
      </nav>

      <div class="mt-auto flex shrink-0 flex-col items-center gap-1 border-t border-line py-2.5">
        <button
          type="button"
          class="relative flex size-9 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
          aria-label={jobsLabel}
          aria-expanded={jobsPanel.open}
          title="Jobs"
          onclick={() => (jobsPanel.open = !jobsPanel.open)}
        >
          <Activity class="size-4" aria-hidden="true" />
          {#if jobTotal > 0}
            <span
              class="absolute top-1 right-1 min-w-3.5 rounded-full px-0.5 text-center text-xs leading-none font-semibold tabular-nums {jobCounts.unread_failed > 0 ? 'bg-bad-soft text-bad' : 'bg-accent-soft text-accent'}"
              aria-hidden="true"
            >{jobTotal}</span>
          {/if}
        </button>
        <button
          type="button"
          class="relative flex size-9 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
          aria-label={notifLabel}
          aria-expanded={notificationsTray.open}
          title="Notifications"
          onclick={() => (notificationsTray.open = !notificationsTray.open)}
        >
          <Bell class="size-4" aria-hidden="true" />
          {#if count > 0}
            <span
              class="absolute top-1 right-1 min-w-3.5 rounded-full px-0.5 text-center text-xs leading-none font-semibold tabular-nums {problems > 0 ? 'bg-bad-soft text-bad' : 'bg-accent-soft text-accent'}"
              aria-hidden="true"
            >{count}</span>
          {/if}
        </button>
        <button
          type="button"
          class="flex size-9 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-pressed:bg-accent-soft aria-pressed:text-accent"
          aria-pressed={help.all}
          aria-label="Help (F1)"
          title="Show the help under every label (F1). A single label unfolds its own when clicked."
          onclick={toggleHelp}
        >
          <CircleQuestionMark class="size-4" aria-hidden="true" />
        </button>
      </div>
    {:else}
      <div class="flex shrink-0 items-center gap-2 border-b border-line/70 px-3 py-2.5">
        {@render railBrand()}
        <button
          type="button"
          class="flex size-7 shrink-0 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
          aria-label="Collapse sidebar"
          title="Collapse sidebar"
          onclick={toggleRail}
        >
          <PanelLeftClose class="size-4" aria-hidden="true" />
        </button>
      </div>

      {@render expandedNav("rail")}
      {@render expandedFooter()}
    {/if}
  </aside>

  <div class="flex min-w-0 flex-1 flex-col">
    <header class="sticky top-0 z-30 flex items-center gap-2 border-b border-line bg-sidebar/95 px-3 py-2 backdrop-blur md:hidden">
      <button
        type="button"
        class="flex size-8 shrink-0 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
        aria-label="Open navigation"
        aria-expanded={drawerOpen}
        aria-controls="mobile-nav-drawer"
        onclick={() => (drawerOpen = true)}
      >
        <Menu class="size-4" aria-hidden="true" />
      </button>

      <a
        href="/"
        class="flex min-w-0 items-center gap-2 rounded-md py-0.5 focus-visible:outline-2 focus-visible:outline-accent"
        title={hostname}
      >
        {@render brandMark()}
        <span class="min-w-0 truncate font-semibold tracking-tight text-fg">{hostname}</span>
      </a>

      <div class="ml-auto flex shrink-0 items-center gap-1">
        <button
          type="button"
          class="relative flex shrink-0 items-center rounded-md py-1 pr-3 pl-2 text-muted hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
          aria-label={jobsLabel}
          aria-expanded={jobsPanel.open}
          onclick={() => (jobsPanel.open = !jobsPanel.open)}
        >
          <span class="relative">
            <Activity class="size-4" aria-hidden="true" />
            {#if jobTotal > 0}
              <span
                class="absolute -top-1.5 left-full ml-px text-xs leading-none font-semibold tabular-nums {jobCounts.unread_failed > 0 ? 'text-bad' : 'text-accent'}"
                aria-hidden="true"
              >{jobTotal}</span>
            {/if}
          </span>
        </button>
        <button
          type="button"
          class="relative flex shrink-0 items-center rounded-md py-1 pr-3 pl-2 text-muted hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-expanded:bg-accent-soft aria-expanded:text-accent"
          aria-label={notifLabel}
          aria-expanded={notificationsTray.open}
          onclick={() => (notificationsTray.open = !notificationsTray.open)}
        >
          <span class="relative">
            <Bell class="size-4" aria-hidden="true" />
            {#if count > 0}
              <span
                class="absolute -top-1.5 left-full ml-px text-xs leading-none font-semibold tabular-nums {problems > 0 ? 'text-bad' : 'text-accent'}"
                aria-hidden="true"
              >{count}</span>
            {/if}
          </span>
        </button>
        <button
          type="button"
          class="flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-xs text-muted hover:text-fg focus-visible:outline-2 focus-visible:outline-accent aria-pressed:bg-accent-soft aria-pressed:text-accent"
          aria-pressed={help.all}
          aria-label="Help (F1)"
          title="Show the help under every label (F1). A single label unfolds its own when clicked."
          onclick={toggleHelp}
        >
          <CircleQuestionMark class="size-4" aria-hidden="true" />
        </button>
      </div>
    </header>

    <main
      class="w-full min-w-0 flex-1 {wide
        ? 'px-2 py-2 sm:px-3'
        : narrow
          ? 'mx-auto max-w-4xl px-4 pt-4 pb-10 md:px-8 md:pt-6'
          : 'px-4 pt-4 pb-10 md:px-8 md:pt-6'}"
    >
      {@render children()}
    </main>
  </div>
</div>

{#if drawerOpen}
  <div class="fixed inset-0 z-40 md:hidden">
    <button
      type="button"
      tabindex="-1"
      aria-label="Close navigation"
      class="fixed inset-0 bg-black/50"
      onclick={() => (drawerOpen = false)}
    ></button>
    <div
      id="mobile-nav-drawer"
      role="dialog"
      aria-modal="true"
      aria-label="Navigation"
      class="fixed inset-y-0 left-0 z-50 flex w-64 max-w-[85vw] flex-col border-r border-line bg-sidebar shadow-xl"
    >
      <div class="flex shrink-0 items-center gap-2 border-b border-line/70 px-3 py-2.5">
        {@render railBrand(() => (drawerOpen = false))}
        <button
          type="button"
          class="flex size-7 shrink-0 items-center justify-center rounded-md text-muted hover:bg-sunken hover:text-fg focus-visible:outline-2 focus-visible:outline-accent"
          aria-label="Close navigation"
          onclick={() => (drawerOpen = false)}
        >
          <X class="size-4" aria-hidden="true" />
        </button>
      </div>

      {@render expandedNav("drawer", () => (drawerOpen = false))}
      {@render expandedFooter(() => (drawerOpen = false))}
    </div>
  </div>
{/if}

{#if notificationsTray.open}<NotificationsDialog snapshot={notes.data} onClose={() => (notificationsTray.open = false)} />{/if}
{#if jobsPanel.open}<JobsDialog snapshot={jobsSnapshot.data} onClose={() => (jobsPanel.open = false)} />{/if}
