<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { page } from "$app/state";
  import { describe } from "#lib/api/client.ts";
  import { stackQuery, stacksQuery } from "#lib/api/queries.ts";
  import AccessChart from "#lib/components/AccessChart.svelte";
  import StackEgress from "#lib/components/StackEgress.svelte";
  import StackGrants from "#lib/components/StackGrants.svelte";
  import StackLinks from "#lib/components/StackLinks.svelte";
  import { stackTitle } from "#lib/stacks.ts";

  const name = $derived(page.params.name ?? "");
  const stack = createQuery(() => stackQuery(name));
  const allStacks = createQuery(() => stacksQuery());
</script>

<svelte:head><title>Network & Grants · {stack.data ? stackTitle(stack.data) : name} · Homelab-ngx</title></svelte:head>

{#if stack.error}
  <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stack.error)}</p>
{:else if stack.data}
  {@const s = stack.data}
  <h1 class="sr-only">{stackTitle(s)} network and grants</h1>

  <AccessChart stack={s} />

  <div class="mt-4 grid gap-4 lg:grid-cols-2 lg:items-start">
    <StackLinks stack={s} stacks={allStacks.data ?? []} />
    <StackEgress stack={s} />
  </div>

  <StackGrants stack={s} />

  <div class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface px-4 py-3">
    <span class="text-muted">Proxy rules are managed in Settings.</span>
    <a class="link" href="/settings/proxy-rules?stack={encodeURIComponent(s.name)}">Manage Proxy Rules</a>
  </div>
{:else}
  <p class="text-muted">Loading…</p>
{/if}
