<script lang="ts">
  import { ExternalLink } from "@lucide/svelte";
  import { createQuery } from "@tanstack/svelte-query";
  import { page } from "$app/state";
  import { describe } from "#lib/api/client.ts";
  import { routesQuery, stackQuery, stacksQuery } from "#lib/api/queries.ts";
  import AccessChart from "#lib/components/AccessChart.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StackEgress from "#lib/components/StackEgress.svelte";
  import StackGrants from "#lib/components/StackGrants.svelte";
  import StackLinks from "#lib/components/StackLinks.svelte";
  import { stackTitle } from "#lib/stacks.ts";

  const name = $derived(page.params.name ?? "");
  const stack = createQuery(() => stackQuery(name));
  const allStacks = createQuery(() => stacksQuery());
  const routes = createQuery(() => routesQuery());
  const stackRoutes = $derived(stack.data ? (routes.data ?? []).filter((r) => r.stack === stack.data.name) : []);
</script>

<svelte:head><title>Network & Grants · {stack.data ? stackTitle(stack.data) : name} · Homelab-ngx</title></svelte:head>

{#if stack.error}
  <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stack.error)}</p>
{:else if stack.data}
  {@const s = stack.data}
  <h1 class="sr-only">{stackTitle(s)} network and grants</h1>

  <div class="flex flex-col gap-8">
    <AccessChart stack={s} />

    <section id="proxy-rules" class="border-t border-line pt-6 scroll-mt-16" aria-labelledby="proxy-rules-h">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h2 id="proxy-rules-h" class="text-base md:text-lg font-semibold tracking-tight">Proxy Rules</h2>
          <p class="mt-0.5 text-muted">Host routes forwarding traffic into this stack.</p>
        </div>
        <a class="btn btn-sm shrink-0" href="/settings/proxy-rules?stack={encodeURIComponent(s.name)}">Manage Proxy Rules</a>
      </div>

      {#if routes.error}
        <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(routes.error)}</p>
      {:else if routes.data === undefined}
        <p class="mt-3 text-muted">Loading…</p>
      {:else if stackRoutes.length > 0}
        <div class="mt-3 overflow-hidden rounded-lg border border-line bg-surface">
          <div class="overflow-x-auto">
            <table class="w-full border-collapse text-left max-sm:block">
              <thead class="max-sm:hidden">
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Address</th>
                  <th scope="col" class="label px-3 py-2">Port</th>
                  <th scope="col" class="label px-3 py-2">Access</th>
                  <th scope="col" class="label px-3 py-2">State</th>
                </tr>
              </thead>
              <tbody class="max-sm:block max-sm:divide-y max-sm:divide-line">
                {#each stackRoutes as r (r.id)}
                  <tr class="border-b border-line last:border-0 max-sm:grid max-sm:grid-cols-1 max-sm:gap-y-1 max-sm:border-0 max-sm:px-3 max-sm:py-2.5">
                    <td class="min-w-0 px-3 py-2.5 align-middle max-sm:p-0">
                      <a
                        href="https://{r.host}"
                        target="_blank"
                        rel="noreferrer"
                        class="link inline-flex items-center gap-1.5 font-medium {r.serving && !s.frozen ? '' : 'opacity-60'}"
                      >
                        <span>{r.host}</span>
                        <ExternalLink class="size-3.5 shrink-0" aria-hidden="true" />
                      </a>
                    </td>
                    <td class="px-3 py-2.5 align-middle tabular-nums max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0">
                      <span class="label sm:hidden">Port</span>
                      <span>{r.port}</span>
                    </td>
                    <td class="px-3 py-2.5 align-middle max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-center max-sm:gap-x-3 max-sm:p-0">
                      <span class="label sm:hidden">Access</span>
                      <span class="inline-flex flex-wrap items-center gap-x-2.5 gap-y-1">
                        {#if r.publish}
                          <Pill tone="info">Published</Pill>
                          {#if r.public}
                            <Pill tone="warn">Open to Anyone</Pill>
                          {/if}
                        {:else if r.require_signin}
                          <Pill tone="ok">Sign-in</Pill>
                        {:else}
                          <Pill tone="idle">LAN &amp; Tailnet</Pill>
                        {/if}
                      </span>
                    </td>
                    <td class="px-3 py-2.5 align-middle max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-center max-sm:gap-x-3 max-sm:p-0">
                      <span class="label sm:hidden">State</span>
                      {#if s.frozen}
                        <Pill tone="info">Frozen</Pill>
                      {:else if r.serving}
                        <Pill tone="ok">Active</Pill>
                      {:else}
                        <Pill tone="idle">Stopped</Pill>
                      {/if}
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        </div>
      {:else}
        <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No proxy rules for this stack.</p>
      {/if}
    </section>

    <StackGrants stack={s} />

    <StackLinks stack={s} stacks={allStacks.data ?? []} />

    <StackEgress stack={s} />
  </div>
{:else}
  <p class="text-muted">Loading…</p>
{/if}
