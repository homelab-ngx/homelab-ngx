<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { ArrowLeft, Code, LayoutDashboard, ScrollText, Shield, SlidersHorizontal } from "@lucide/svelte";
  import type { Snippet } from "svelte";
  import { page } from "$app/state";
  import { stackQuery } from "#lib/api/queries.ts";
  import StackIcon from "#lib/components/StackIcon.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import { stackIcon, stackTitle } from "#lib/stacks.ts";

  let { children }: { children: Snippet } = $props();

  const name = $derived(page.params.name ?? "");
  const stack = createQuery(() => stackQuery(name));

  const base = $derived(`/stacks/${name}`);
  const tabs = $derived([
    { href: base, label: "Overview", Icon: LayoutDashboard },
    { href: `${base}/logs`, label: "Logs", Icon: ScrollText },
    { href: `${base}/settings`, label: "Settings", Icon: SlidersHorizontal },
    { href: `${base}/access`, label: "Network & grants", Icon: Shield },
    { href: `${base}/source`, label: "Source code", Icon: Code, separated: true },
  ]);
  /** Settings carries a warn mark while a value is missing. */
  const needsValues = $derived(stack.data ? !stack.data.variables_ready : false);

  let tabsEl = $state<HTMLDivElement | undefined>();
  $effect(() => {
    const path = page.url.pathname;
    if (!tabsEl || !path) return;
    tabsEl.querySelector<HTMLElement>('a[aria-current="page"]')?.scrollIntoView?.({
      inline: "nearest",
      block: "nearest",
    });
  });
</script>

<!-- A stack's page is tabs, each its own address. -->
<nav aria-label="Stack" class="border-b border-line sm:flex sm:items-stretch sm:overflow-x-auto">
  <div class="flex shrink-0 items-center max-sm:pb-2 sm:items-stretch">
    <a href="/stacks" class="flex shrink-0 items-center pr-3 text-muted hover:text-fg" aria-label="Back to Stacks">
      <ArrowLeft class="size-4" aria-hidden="true" />
    </a>
    <span class="mr-2 flex min-w-0 shrink-0 items-center gap-2 border-l border-line pl-3 pr-2 font-semibold">
      {#if stack.data}<StackIcon src={stackIcon(stack.data)} name={stackTitle(stack.data)} size="xs" />{/if}
      <span class="max-w-48 truncate sm:max-w-40">{stack.data ? stackTitle(stack.data) : name}</span>
    </span>
  </div>
  <div
    bind:this={tabsEl}
    class="-mb-px flex min-w-0 items-stretch overflow-x-auto max-sm:border-t max-sm:border-line/70 sm:overflow-visible"
  >
    {#each tabs as t (t.href)}
      {@const on = page.url.pathname === t.href}
      {#if t.separated}<span class="my-2 mx-0.5 shrink-0 border-l border-line sm:mx-1" aria-hidden="true"></span>{/if}
      <a
        href={t.href}
        aria-current={on ? "page" : undefined}
        class="flex shrink-0 items-center gap-1 border-b-2 px-1 py-2 font-medium whitespace-nowrap first:pl-0 last:pr-0 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent sm:gap-1.5 sm:px-3 sm:py-2.5 sm:first:pl-3 sm:last:pr-3 {on
          ? 'border-accent text-accent'
          : 'border-transparent text-muted hover:text-fg'}"
      >
        <t.Icon class="size-4 max-sm:hidden" aria-hidden="true" />{t.label}
        {#if t.label === "Settings" && needsValues}<StatusMark tone="warn" /><span class="sr-only">(needs values)</span>{/if}
      </a>
    {/each}
  </div>
</nav>

<div class="mt-5">{@render children()}</div>
