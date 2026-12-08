<script lang="ts">
  import { untrack } from "svelte";
  import { useQueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "#lib/api/client.ts";
  import { CheckSession, stackCalls } from "#lib/check-session.svelte.ts";
  import { idleReasonLabel } from "#lib/stacks.ts";
  import GrantsTable, { GRANT_KIND_LABEL, type GrantRow } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const session = new CheckSession(stackCalls(), useQueryClient());

  // Re-opened when what runs changes, not on its own writes: those land in the
  // session's answer, and re-opening would drop the restart hint.
  const runningKey = $derived(`${stack.name}|${stack.generation}|${stack.approved?.rev ?? ""}`);
  $effect(() => {
    void runningKey;
    untrack(() => void session.open({ name: stack.name }));
  });

  const idleByKey = $derived(
    new Map(
      (stack.idle_grants ?? [])
        .filter((g): g is typeof g & { key: string } => Boolean(g.key))
        .map((g) => [g.key, idleReasonLabel(g.reason_code, g.variable) || g.reason || ""]),
    ),
  );
  const rows = $derived<GrantRow[]>(
    session.grantRows.map((r) => ({ ...r, idle: idleByKey.has(r.key), idleReason: idleByKey.get(r.key) || undefined })),
  );
  const declinedMayFail = $derived(session.declinedMayFail);
  const restartHint = $derived(session.restartNeeded);
</script>

<section id="grants" class="card mt-4 scroll-mt-16" aria-labelledby="{id}-h">
  <h2 id="{id}-h" class="font-semibold">
    <Help label="Grants">
      What this stack may reach outside its container. Route, port, egress, discovery and announce changes apply now. Storage, GPU, containers and API changes apply after a restart.
    </Help>
  </h2>

  {#if session.error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{session.error}</p>
  {/if}

  {#if rows.length > 0}
    <div class="mt-2">
      <GrantsTable
        {rows}
        mode="manage"
        disabled={session.busy}
        onToggle={(row, approved) => void session.toggle({ grant: row.key, on: approved })}
      />
    </div>
    {#if declinedMayFail.length > 0 || restartHint}
      <p class="mt-2 text-xs text-warn">
        {#if declinedMayFail.length > 0}The stack may not start without {declinedMayFail.map((k) => GRANT_KIND_LABEL[k]).join(", ")}.{/if}{#if declinedMayFail.length > 0 && restartHint}{" "}{/if}{#if restartHint}The change applies after a restart.{/if}
      </p>
    {/if}
  {:else if session.answer}
    <p class="mt-2 text-muted">No grants.</p>
  {/if}
</section>
