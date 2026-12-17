<script lang="ts">
  import { untrack } from "svelte";
  import { useQueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "#lib/api/client.ts";
  import { CheckSession, stackCalls } from "#lib/check-session.svelte.ts";
  import GrantsTable, { GRANT_KIND_LABEL, idleReasonText, type GrantRow } from "./GrantsTable.svelte";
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
        .map((g) => [g.key, idleReasonText(g.reason_code, g.variable) || g.reason || ""]),
    ),
  );
  const rows = $derived<GrantRow[]>(
    session.grantRows.map((r) => ({ ...r, idle: idleByKey.has(r.key), idleReason: idleByKey.get(r.key) || undefined })),
  );
  const declinedMayFail = $derived(session.declinedMayFail);
  const restartHint = $derived(session.restartNeeded);
</script>

<section id="grants" class="border-t border-line pt-6 scroll-mt-16" aria-labelledby="{id}-h">
  <div>
    <h2 id="{id}-h" class="text-base md:text-lg font-semibold tracking-tight">
      <Help label="Grants">
        What this stack may reach outside its container. Route, port, outbound, discovery and announce changes apply now. Storage, GPU, containers and API changes apply after a restart.
      </Help>
    </h2>
    <p class="mt-0.5 text-muted">Permissions declared by the manifest.</p>
  </div>

  {#if session.error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{session.error}</p>
  {/if}

  {#if rows.length > 0}
    <div class="mt-3 overflow-hidden rounded-lg border border-line bg-surface">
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
    <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No grants.</p>
  {/if}
</section>
