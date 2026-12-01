<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { page } from "$app/state";
  import { describe } from "#lib/api/client.ts";
  import { stackQuery, stacksQuery } from "#lib/api/queries.ts";
  import AccessChart from "#lib/components/AccessChart.svelte";
  import Help from "#lib/components/Help.svelte";
  import StackEgress from "#lib/components/StackEgress.svelte";
  import StackLinks from "#lib/components/StackLinks.svelte";
  import { grants, stackTitle } from "#lib/stacks.ts";

  const name = $derived(page.params.name ?? "");
  const stack = createQuery(() => stackQuery(name));
  const allStacks = createQuery(() => stacksQuery());
</script>

<svelte:head><title>Network & grants · {stack.data ? stackTitle(stack.data) : name} · Homelab-ngx</title></svelte:head>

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

  <section id="grants" class="card mt-4" aria-labelledby="grants-h">
    <h2 id="grants-h" class="font-semibold">
      <Help label="Approved grants">
        What this stack may reach outside its own container: host folders, web addresses, outbound destinations, ports, the GPU. Each was approved here.
        Anything not listed is blocked, including the LAN and Tailscale.
      </Help>
    </h2>
    <ul class="mt-2 divide-y divide-line">
      {#each grants(s.approved?.manifest) as g (g.kind + g.detail)}
        <li class="flex gap-3 py-1.5">
          <span class="label w-20 shrink-0 pt-0.5">{g.kind}</span>
          <span class="break-all">{g.detail}</span>
        </li>
      {:else}
        <li class="py-1.5 text-muted">None</li>
      {/each}
    </ul>
  </section>
{:else}
  <p class="text-muted">Loading…</p>
{/if}
