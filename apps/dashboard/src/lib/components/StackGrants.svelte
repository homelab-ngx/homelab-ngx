<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { grantMayFail, grantRequiresRestart, mayFailHint, revisionGrants, type StackGrant } from "#lib/stack-wizard.ts";
  import Help from "./Help.svelte";
  import Pill from "./Pill.svelte";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let error = $state("");
  let restartHint = $state(false);

  const list = $derived(revisionGrants(stack.approved ?? stack.fetched));
  const declinedSet = $derived(new Set(stack.declined_grants ?? []));
  const declinedItems = $derived(list.filter((g) => declinedSet.has(g.key)));
  const warnText = $derived.by(() => {
    const parts = [mayFailHint(declinedItems, false), restartHint ? "Applies on next restart." : ""].filter(Boolean);
    return parts.join(" ");
  });

  const setGrants = createMutation(() => ({
    mutationFn: ({ declined }: { declined: string[]; needsRestart: boolean }) =>
      call<Stack>(api.PUT("/stacks/{name}/grants", { params: { path: { name: stack.name } }, body: { declined } })),
    onMutate: () => (error = ""),
    onSuccess: (s, vars) => {
      client.setQueryData(keys.stack(stack.name), s);
      if (vars.needsRestart) restartHint = true;
    },
    onError: (e) => (error = describe(e)),
    onSettled: () => markStale(client, "stacks"),
  }));

  function toggle(g: StackGrant) {
    const next = new Set(declinedSet);
    if (next.has(g.key)) next.delete(g.key);
    else next.add(g.key);
    setGrants.mutate({ declined: [...next], needsRestart: grantRequiresRestart(g) });
  }
</script>

<section id="grants" class="card mt-4" aria-labelledby="{id}-h">
  <h2 id="{id}-h" class="font-semibold">
    <Help label="Grants">
      What this stack may reach outside its container. Route, port, egress, discovery and announce changes apply live. Storage, GPU, containers and API changes apply at the next restart.
    </Help>
  </h2>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}

  {#if list.length > 0}
    <div class="mt-2 overflow-x-auto">
      <table class="w-full border-collapse text-left">
        <thead>
          <tr class="border-y border-line bg-sunken">
            <th scope="col" class="label px-3 py-2 max-sm:hidden">Kind</th>
            <th scope="col" class="label px-3 py-2">Grant</th>
            <th scope="col" class="label px-3 py-2 max-sm:hidden">Applies</th>
            <th scope="col" class="label px-3 py-2 max-sm:hidden">State</th>
            <th scope="col" class="px-3 py-2"><span class="sr-only">Action</span></th>
          </tr>
        </thead>
        <tbody>
          {#each list as g (g.key)}
            {@const declined = declinedSet.has(g.key)}
            {@const risky = grantMayFail(g)}
            {@const needsRestart = grantRequiresRestart(g)}
            {@const tone = declined ? (risky ? "warn" : "idle") : "ok"}
            <tr class="border-b border-line last:border-0">
              <td class="label px-3 py-2 align-top whitespace-nowrap max-sm:hidden">{g.kind}</td>
              <td class="px-3 py-2 wrap-anywhere">
                <span class="label mb-0.5 block sm:hidden">{g.kind}</span>
                <span>{g.detail}</span>
                {#if g.reason}<span class="mt-0.5 block text-xs text-muted">{g.reason}</span>{/if}
                <span class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 sm:hidden">
                  <Pill {tone}>{declined ? "declined" : "approved"}</Pill>
                  <span class="text-xs text-muted">{needsRestart ? "next restart" : "live"}</span>
                </span>
              </td>
              <td class="px-3 py-2 text-xs whitespace-nowrap text-muted max-sm:hidden">{needsRestart ? "next restart" : "live"}</td>
              <td class="px-3 py-2 whitespace-nowrap max-sm:hidden">
                <Pill {tone}>{declined ? "declined" : "approved"}</Pill>
              </td>
              <td class="px-3 py-2 text-right whitespace-nowrap">
                <button type="button" class="btn btn-sm" disabled={setGrants.isPending} onclick={() => toggle(g)}>
                  {declined ? "Approve" : "Decline"}
                </button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if warnText}
      <p class="mt-2 text-xs text-warn">{warnText}</p>
    {/if}
  {:else}
    <p class="mt-2 text-muted">None</p>
  {/if}
</section>
