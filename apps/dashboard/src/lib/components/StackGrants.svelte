<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { grantMayFail, grantRequiresRestart, mayFailKinds, revisionGrants } from "#lib/stack-wizard.ts";
  import GrantsTable, { type GrantRow } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let error = $state("");
  let restartHint = $state(false);

  const MAY_FAIL_LABEL: Record<string, string> = { storage: "storage", gpu: "GPU", containers: "containers" };
  const list = $derived(revisionGrants(stack.approved ?? stack.fetched));
  const declinedSet = $derived(new Set(stack.declined_grants ?? []));
  const declinedMayFail = $derived(mayFailKinds(list.filter((g) => declinedSet.has(g.key))));

  const rows = $derived<GrantRow[]>(
    list.map((g) => ({
      key: g.key,
      kind: g.kind,
      subject: g.subject,
      fields: g.fields ?? [],
      reason: g.reason,
      mayFail: grantMayFail(g),
      requiresRestart: grantRequiresRestart(g),
      declined: declinedSet.has(g.key),
    })),
  );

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

  function toggle(row: GrantRow, approved: boolean) {
    const next = new Set(declinedSet);
    if (approved) next.delete(row.key);
    else next.add(row.key);
    setGrants.mutate({ declined: [...next], needsRestart: Boolean(row.requiresRestart) });
  }
</script>

<section id="grants" class="card mt-4 scroll-mt-16" aria-labelledby="{id}-h">
  <h2 id="{id}-h" class="font-semibold">
    <Help label="Grants">
      What this stack may reach outside its container. Route, port, egress, discovery and announce changes apply live. Storage, GPU, containers and API changes apply at the next restart.
    </Help>
  </h2>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}

  {#if rows.length > 0}
    <div class="mt-2">
      <GrantsTable {rows} mode="manage" disabled={setGrants.isPending} onToggle={toggle} />
    </div>
    {#if declinedMayFail.length > 0 || restartHint}
      <p class="mt-2 text-xs text-warn">
        {#if declinedMayFail.length > 0}May not start without {declinedMayFail.map((k) => MAY_FAIL_LABEL[k] ?? k).join(", ")}.{/if}{#if declinedMayFail.length > 0 && restartHint}{" "}{/if}{#if restartHint}Applies on next restart.{/if}
      </p>
    {/if}
  {:else}
    <p class="mt-2 text-muted">None</p>
  {/if}
</section>
