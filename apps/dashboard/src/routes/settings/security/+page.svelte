<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type SecurityAudit } from "#lib/api/client.ts";
  import { fetchAssistant, keys, markStale, poll } from "#lib/api/queries.ts";
  import AuditProgress from "#lib/components/security/AuditProgress.svelte";
  import AuditReport from "#lib/components/security/AuditReport.svelte";
  import AuditsDialog from "#lib/components/security/AuditsDialog.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import { fetchAudit, fetchAudits, securityKeys } from "#lib/security.ts";

  const client = useQueryClient();
  const assistant = createQuery(() => ({ queryKey: keys.assistant, queryFn: fetchAssistant }));
  const assistantOn = $derived(!!assistant.data && assistant.data.provider !== "none");

  const audits = createQuery(() => ({
    queryKey: securityKeys.audits,
    queryFn: fetchAudits,
    refetchInterval: (q) => (q.state.data?.some((a) => a.result === "running") ? poll.live : poll.normal),
  }));
  const latest = $derived(audits.data?.[0]);
  const running = $derived(audits.data?.some((a) => a.result === "running") ?? false);

  /** The audit shown: one picked from the past ones, else the newest. */
  let picked = $state<number | null>(null);
  const shownId = $derived(picked ?? audits.data?.[0]?.id ?? null);
  const shown = createQuery(() => ({
    queryKey: securityKeys.audit(shownId ?? 0),
    queryFn: () => fetchAudit(shownId!),
    enabled: shownId !== null,
    refetchInterval: (q) => (q.state.data?.result === "running" ? poll.live : false),
  }));
  let past = $state(false);

  const start = createMutation(() => ({
    mutationFn: () => call<SecurityAudit>(api.POST("/security/audits")),
    onSuccess: (a: SecurityAudit) => {
      picked = null;
      client.setQueryData(securityKeys.audit(a.id), a);
    },
    onSettled: () => markStale(client, "security"),
  }));
  const blocked = $derived(!assistantOn ? "Set up the assistant first." : running ? "An audit is running." : "");
</script>

<SettingsHead title="Security">
  {#snippet actions()}
    {#if (audits.data?.length ?? 0) > 1}
      <button type="button" class="btn" onclick={() => (past = true)}>View Past Audits</button>
    {/if}
    <button
      type="button"
      class="btn btn-primary"
      disabled={!!blocked || start.isPending}
      title={blocked || undefined}
      onclick={() => start.mutate()}
    >
      {start.isPending ? "Gathering…" : "Run Audit"}
    </button>
  {/snippet}
</SettingsHead>

{#if !assistantOn && assistant.data}
  <div class="mt-4 flex flex-wrap items-center justify-between gap-x-4 gap-y-2 rounded-lg border border-line bg-surface px-4 py-3">
    <p class="min-w-0 text-muted">Security Audit requires an Assistant to review the host.</p>
    <a class="link shrink-0" href="/settings/system#assistant">Configure Assistant</a>
  </div>
{/if}

<div class="mt-6 divide-y divide-line">
  {#if start.error}
    <div class="scroll-mt-16 py-8 first:pt-0"><p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(start.error)}</p></div>
  {/if}
  {#if audits.error}
    <div class="scroll-mt-16 py-8 first:pt-0"><p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(audits.error)}</p></div>
  {:else if audits.data && !latest && !running}
    <div class="scroll-mt-16 py-8 first:pt-0"><p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No audits have been run.</p></div>
  {/if}
  {#if shown.data}
    {#if shown.data.result === "running"}<AuditProgress audit={shown.data} />{/if}
    {#if shown.data.result !== "running" || shown.data.progress.done > 0}<AuditReport audit={shown.data} />{/if}
  {:else if shown.error}
    <div class="scroll-mt-16 py-8 first:pt-0"><p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(shown.error)}</p></div>
  {/if}
</div>

{#if past && audits.data}
  <AuditsDialog
    audits={audits.data}
    onSelect={(id) => {
      picked = id;
      past = false;
    }}
    onClose={() => (past = false)}
  />
{/if}
