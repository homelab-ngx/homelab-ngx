<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
  import { checkStackEnabled, markStale } from "#lib/api/queries.ts";
  import { shortRev } from "#lib/format.ts";
  import {
    mayFailKinds,
    serviceDisplayName,
    serviceToggleCascade,
    serviceUnitsLine,
    type ServiceCascade,
    type StackEnabledCheck,
  } from "#lib/stack-wizard.ts";
  import { packageChannelLabel, runningNixpkgs, serviceIcon, stackTitle, updateReasons } from "#lib/stacks.ts";
  import GrantsTable, { type GrantRow } from "./GrantsTable.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";
  import StackIcon from "./StackIcon.svelte";

  interface Props {
    /** The stack whose fetched commit to review; null closes the dialog. */
    stack: Stack | null;
    onClose: () => void;
  }
  let { stack, onClose }: Props = $props();

  const client = useQueryClient();
  let error = $state("");
  let checking = $state(false);
  let checkFor = $state("");
  let checkRaw = $state<StackEnabledCheck | null>(null);
  let serviceCascadeRaw = $state<ServiceCascade | null>(null);
  let checkSeq = 0;

  const reviewKey = $derived(stack ? `${stack.name}:${stack.fetched.rev}` : "");
  const currentCheck = $derived(checkFor === reviewKey ? checkRaw : null);
  const serviceCascade = $derived(checkFor === reviewKey ? serviceCascadeRaw : null);

  $effect(() => {
    const s = stack;
    const key = reviewKey;
    if (!s || !key) return;
    const seq = ++checkSeq;
    checking = true;
    error = "";
    serviceCascadeRaw = null;
    checkStackEnabled(s.name, { rev: s.fetched.rev })
      .then((res) => {
        if (seq !== checkSeq) return;
        checkRaw = res;
        checkFor = key;
      })
      .catch((err) => {
        if (seq !== checkSeq) return;
        error = describe(err);
      })
      .finally(() => {
        if (seq === checkSeq) checking = false;
      });
  });

  const verdicts = $derived(currentCheck?.services ?? []);
  const verdictByUnit = $derived(new Map(verdicts.map((v) => [v.unit, v])));
  const newSvcs = $derived(stack?.new_services ?? []);
  const newGrants = $derived(stack?.new_grants ?? []);
  const grantChanges = $derived(stack?.grant_changes ?? []);
  const grantVerdictByKey = $derived(new Map((currentCheck?.grants ?? []).map((g) => [g.key, g])));
  const declinedSet = $derived(new Set(currentCheck?.declined ?? stack?.declined_grants ?? []));

  const grantRows = $derived.by<GrantRow[]>(() => {
    if (grantChanges.length > 0) {
      return grantChanges.map((c) => {
        const selectable = c.change !== "removed" && Boolean(c.needs_approval);
        const v = grantVerdictByKey.get(c.key);
        return {
          key: c.key,
          kind: c.kind,
          subject: c.subject,
          fields: c.fields ?? [],
          reason: c.reason,
          mayFail: Boolean(v?.may_fail ?? c.may_fail),
          requiresRestart: Boolean(v?.needs_restart ?? c.requires_restart),
          change: c.change,
          selectable,
          declined: v ? !v.on : declinedSet.has(c.key),
        };
      });
    }
    return newGrants.map((g) => {
      const v = grantVerdictByKey.get(g.key);
      return {
        key: g.key,
        kind: g.kind,
        subject: g.subject,
        fields: g.fields ?? [],
        reason: g.reason,
        mayFail: Boolean(v?.may_fail ?? g.may_fail),
        requiresRestart: Boolean(v?.needs_restart ?? g.requires_restart),
        change: "added" as const,
        selectable: true,
        declined: v ? !v.on : declinedSet.has(g.key),
      };
    });
  });

  const accessSummary = $derived.by(() => {
    let added = 0;
    let changed = 0;
    let removed = 0;
    for (const r of grantRows) {
      if (r.change === "removed") removed++;
      else if (r.change === "changed") changed++;
      else added++;
    }
    const parts: string[] = [];
    if (changed > 0) parts.push(`${changed} changed`);
    if (added > 0) parts.push(`${added} added`);
    if (removed > 0) parts.push(`${removed} removed`);
    return parts.join(", ");
  });

  const MAY_FAIL_LABEL: Record<string, string> = { storage: "storage", gpu: "GPU", containers: "containers" };
  const declinedMayFail = $derived(mayFailKinds(newGrants.filter((g) => declinedSet.has(g.key))));

  async function onToggleService(unit: string, checked: boolean) {
    if (!stack || !currentCheck) return;
    const s = stack;
    const key = reviewKey;
    const seq = ++checkSeq;
    checking = true;
    error = "";
    try {
      const res = await checkStackEnabled(s.name, {
        rev: s.fetched.rev,
        disabled: currentCheck.disabled,
        declined: currentCheck.declined,
        toggle: { service: unit, on: checked },
      });
      if (seq !== checkSeq) return;
      checkRaw = res;
      checkFor = key;
      serviceCascadeRaw = serviceToggleCascade(res.services, res.toggle_target ?? unit, checked, res.switched, s.name);
    } catch (err) {
      if (seq === checkSeq) error = describe(err);
    } finally {
      if (seq === checkSeq) checking = false;
    }
  }

  async function onToggleGrant(grantKey: string, checked: boolean) {
    if (!stack || !currentCheck) return;
    const s = stack;
    const key = reviewKey;
    const seq = ++checkSeq;
    checking = true;
    error = "";
    try {
      const res = await checkStackEnabled(s.name, {
        rev: s.fetched.rev,
        disabled: currentCheck.disabled,
        declined: currentCheck.declined,
        toggle: { grant: grantKey, on: checked },
      });
      if (seq !== checkSeq) return;
      checkRaw = res;
      checkFor = key;
    } catch (err) {
      if (seq === checkSeq) error = describe(err);
    } finally {
      if (seq === checkSeq) checking = false;
    }
  }

  function close() {
    checkSeq++;
    error = "";
    checking = false;
    checkFor = "";
    checkRaw = null;
    serviceCascadeRaw = null;
    onClose();
  }

  /** Approve the fetched commit with any declined new grants or disabled new services, then update if installed. */
  const approve = createMutation(() => ({
    mutationFn: async (s: Stack) => {
      const body: Schema<"StackApprove"> = { rev: s.fetched.rev };
      if (currentCheck) {
        if ((s.new_services?.length ?? 0) > 0) body.disabled = currentCheck.disabled;
        if (s.new_grants.length > 0) body.declined = currentCheck.declined;
      }
      await call(api.POST("/stacks/{name}/approve", { params: { path: { name: s.name } }, body }));
      if (s.generation > 0) await call(api.POST("/stacks/{name}/update", { params: { path: { name: s.name } } }));
    },
    onMutate: () => (error = ""),
    onSuccess: () => close(),
    onError: (e: unknown) => (error = describe(e)),
    onSettled: () => markStale(client),
  }));
</script>

{#if stack}
  {@const s = stack}
  {@const missing = currentCheck ? currentCheck.missing_variables : []}
  {@const varsReady = currentCheck ? currentCheck.variables_ready : s.variables_ready}
  {@const blocked = Boolean(currentCheck?.blocker)}
  {@const ready = varsReady && !blocked}
  <Modal
    open={true}
    wide
    onOpenChange={(o) => !o && close()}
    title="{s.generation > 0 ? 'Update' : 'Approve'} {stackTitle(s)} · {shortRev(s.fetched.rev)}"
    description="Nothing is built before approval."
  >
    <div class="flex flex-col gap-4">
      {#if s.commits.length > 0}
        <section aria-labelledby="review-commits">
          <h3 id="review-commits" class="label">Commits <span class="ml-1.5 font-normal">{s.commits.length}</span></h3>
          <ul class="mt-1.5 text-xs">
            {#each s.commits as c (c.rev)}
              <li class="truncate py-0.5"><span class="text-muted">{shortRev(c.rev)}</span> {c.subject}</li>
            {/each}
          </ul>
        </section>
      {/if}

      {#if newSvcs.length > 0}
        <section aria-labelledby="review-services">
          <h3 id="review-services" class="label">New services</h3>
          <ul class="mt-1 divide-y divide-line">
            {#each newSvcs as svc (svc.unit)}
              {@const v = verdictByUnit.get(svc.unit)}
              {@const checked = v ? v.on : true}
              {@const locked = v ? v.locked : false}
              {@const required = v?.lock_reason === "required"}
              {@const lastOne = v?.lock_reason === "last_service"}
              {@const label = serviceDisplayName(v ?? svc, s.name)}
              {@const sub = serviceUnitsLine(v ?? svc, verdictByUnit, s.name)}
              <li>
                <label class="flex items-center gap-3 py-2 {locked ? 'cursor-default' : 'cursor-pointer'}">
                  <input
                    type="checkbox"
                    class="size-4 shrink-0 accent-accent disabled:opacity-55"
                    {checked}
                    disabled={checking || !v || locked}
                    onchange={(e) => void onToggleService(svc.unit, e.currentTarget.checked)}
                  />
                  <StackIcon src={serviceIcon(s, v ?? svc)} name={label} size="sm" dim={!checked} />
                  <span class="min-w-0 flex-1">
                    <span class="block truncate">{label}</span>
                    <span class="block truncate text-xs text-muted">{sub}</span>
                  </span>
                  {#if required}
                    <span class="shrink-0 text-xs text-muted">required</span>
                  {:else if lastOne}
                    <span class="shrink-0 text-xs text-muted">last one</span>
                  {:else if !checked}
                    <Pill tone="idle">off</Pill>
                  {/if}
                </label>
              </li>
            {/each}
          </ul>
          {#if serviceCascade}
            <p class="mt-1.5 text-xs text-muted">
              {serviceCascade.affected.join(", ")} {serviceCascade.action === "disabled" ? "off" : "on"} · {serviceCascade.action === "disabled" ? "needs" : "needed by"} {serviceCascade.target}
            </p>
          {/if}
        </section>
      {/if}

      {#if grantRows.length > 0}
        <section aria-labelledby="review-access">
          <h3 id="review-access" class="label">
            Access{#if accessSummary}<span class="ml-1.5 font-normal normal-case tracking-normal">{accessSummary}</span>{/if}
          </h3>
          <div class="mt-2">
            <GrantsTable rows={grantRows} mode="select" disabled={checking || !currentCheck} onToggle={(row, approved) => void onToggleGrant(row.key, approved)} />
          </div>
          {#if declinedMayFail.length > 0}
            <p class="mt-2 text-xs text-warn">
              May not start without {declinedMayFail.map((k) => MAY_FAIL_LABEL[k] ?? k).join(", ")}. Failed starts roll back.
            </p>
          {/if}
        </section>
      {/if}

      {#if updateReasons(s).some((r) => r === "packages" || r === "app" || r === "dependencies")}
        <section aria-labelledby="review-packages">
          <h3 id="review-packages" class="label">Package update</h3>
          <p class="mt-1.5 text-xs">{packageChannelLabel(s)} · {shortRev(runningNixpkgs(s))} → {shortRev(s.nixpkgs_rev)}</p>
        </section>
      {/if}
      {#if currentCheck?.blocker}
        <p class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          Enable {currentCheck.blocker.disabled.join(", ")} before approving.
        </p>
      {/if}
      {#if !varsReady}
        <p class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          {#if s.variables_key_mismatch}
            Variables are sealed to another host's key.
          {:else if s.variables_error}
            {s.variables_error}
          {:else}
            Needs values first: {missing.join(", ") || "its variables"}.
          {/if}
          <a class="underline" href="/stacks/{s.name}/settings" onclick={close}>Open settings</a>
        </p>
      {/if}
      {#if error}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
      {/if}
    </div>
    {#snippet actions()}
      <button
        type="button"
        class="btn btn-primary"
        disabled={approve.isPending || checking || !ready}
        title={!ready ? "Set required values in Settings first" : undefined}
        onclick={() => approve.mutate(s)}
      >
        {approve.isPending ? "Approving…" : s.generation > 0 ? "Approve and update" : "Approve"}
      </button>
    {/snippet}
  </Modal>
{/if}
