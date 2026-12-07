<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import { shortRev } from "#lib/format.ts";
  import {
    dependentsOf,
    grantMayFail,
    grantRequiresRestart,
    isRequiredService,
    joinNames,
    mayFailKinds,
    needsOf,
    resolvedServices,
    serviceDisplayName,
    serviceToggleCascade,
    serviceUnitsLine,
    variablesReadyWithDeclined,
    wouldDisableAll,
    type ServiceCascade,
  } from "#lib/stack-wizard.ts";
  import { packageChannelLabel, runningNixpkgs, serviceIcon, stackTitle, updateReasons } from "#lib/stacks.ts";
  import { missingVariables } from "#lib/variables.ts";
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
  let choiceKey = $state("");
  let uncheckedServicesRaw = $state<string[]>([]);
  let uncheckedGrantsRaw = $state<string[]>([]);
  let serviceCascadeRaw = $state<ServiceCascade | null>(null);

  const reviewKey = $derived(stack ? `${stack.name}:${stack.fetched.rev}` : "");
  const uncheckedServices = $derived(choiceKey === reviewKey ? uncheckedServicesRaw : []);
  const uncheckedGrants = $derived(choiceKey === reviewKey ? uncheckedGrantsRaw : []);
  const serviceCascade = $derived(choiceKey === reviewKey ? serviceCascadeRaw : null);

  const fetchedSvcs = $derived(stack ? resolvedServices(stack.fetched) : []);
  const fetchedByUnit = $derived(new Map(fetchedSvcs.map((svc) => [svc.unit, svc])));
  const newSvcs = $derived(stack?.new_services ?? []);
  const newSvcUnits = $derived(new Set(newSvcs.map((svc) => svc.unit)));
  const newGrants = $derived(stack?.new_grants ?? []);
  const grantChanges = $derived(stack?.grant_changes ?? []);
  const uncheckedSvcSet = $derived(new Set(uncheckedServices));
  const uncheckedGrantSet = $derived(new Set(uncheckedGrants));
  const storedDeclinedSet = $derived(new Set(stack?.declined_grants ?? []));

  /** Full disabled set if approved now: stored disables + unchecked new services, minus needs of checked new services. */
  const effectiveDisabled = $derived.by(() => {
    const set = new Set((stack?.disabled_services ?? []).filter((u) => fetchedByUnit.has(u)));
    for (const u of uncheckedServices) set.add(u);
    for (const svc of newSvcs) {
      if (uncheckedSvcSet.has(svc.unit)) continue;
      set.delete(svc.unit);
      for (const n of needsOf(fetchedSvcs, [svc.unit])) set.delete(n);
    }
    return set;
  });

  /** Existing disabled services that will be re-enabled because a checked new service needs them. */
  const autoEnabledHint = $derived.by(() => {
    if (!stack || newSvcs.length === 0) return "";
    const stored = new Set(stack.disabled_services ?? []);
    const enabled = [...stored].filter((u) => fetchedByUnit.has(u) && !effectiveDisabled.has(u));
    if (enabled.length === 0) return "";
    const names = joinNames(enabled.map((u) => serviceDisplayName(fetchedByUnit.get(u) ?? { unit: u }, stack.name)));
    return `${names} will be enabled too.`;
  });

  const effectiveDeclined = $derived.by(() => {
    const newKeys = new Set(newGrants.map((g) => g.key));
    const kept = (stack?.declined_grants ?? []).filter((k) => !newKeys.has(k));
    return new Set([...kept, ...uncheckedGrants]);
  });

  const grantRows = $derived.by<GrantRow[]>(() => {
    if (grantChanges.length > 0) {
      return grantChanges.map((c) => {
        const selectable = c.change !== "removed" && Boolean(c.needs_approval);
        return {
          key: c.key,
          kind: c.kind,
          subject: c.subject,
          fields: c.fields ?? [],
          reason: c.reason,
          mayFail: grantMayFail(c),
          requiresRestart: grantRequiresRestart(c),
          change: c.change,
          selectable,
          declined: selectable ? uncheckedGrantSet.has(c.key) : storedDeclinedSet.has(c.key),
        };
      });
    }
    return newGrants.map((g) => ({
      key: g.key,
      kind: g.kind,
      subject: g.subject,
      fields: g.fields ?? [],
      reason: g.reason,
      mayFail: grantMayFail(g),
      requiresRestart: grantRequiresRestart(g),
      change: "added" as const,
      selectable: true,
      declined: uncheckedGrantSet.has(g.key),
    }));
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
  const declinedMayFail = $derived(mayFailKinds(newGrants.filter((g) => uncheckedGrantSet.has(g.key))));

  function onToggleService(unit: string, checked: boolean) {
    if (!stack) return;
    choiceKey = reviewKey;
    const next = new Set(uncheckedServices);
    let cascaded: string[] = [];
    if (!checked) {
      if (isRequiredService(fetchedSvcs, unit) || wouldDisableAll(fetchedSvcs, effectiveDisabled, unit)) return;
      cascaded = dependentsOf(fetchedSvcs, [unit]).filter((d) => newSvcUnits.has(d) && !next.has(d));
      next.add(unit);
      for (const d of cascaded) next.add(d);
    } else {
      cascaded = needsOf(fetchedSvcs, [unit]).filter((n) => newSvcUnits.has(n) && next.has(n));
      next.delete(unit);
      for (const n of cascaded) next.delete(n);
    }
    uncheckedServicesRaw = [...next];
    serviceCascadeRaw = serviceToggleCascade(fetchedSvcs, unit, checked, cascaded, stack.name);
  }

  function onToggleGrant(key: string, checked: boolean) {
    choiceKey = reviewKey;
    const next = new Set(uncheckedGrants);
    if (checked) next.delete(key);
    else next.add(key);
    uncheckedGrantsRaw = [...next];
  }

  function close() {
    error = "";
    choiceKey = "";
    uncheckedServicesRaw = [];
    uncheckedGrantsRaw = [];
    serviceCascadeRaw = null;
    onClose();
  }

  /** Approve the fetched commit with any declined new grants or disabled new services, then update if installed. */
  const approve = createMutation(() => ({
    mutationFn: async (s: Stack) => {
      const body: Schema<"StackApprove"> = { rev: s.fetched.rev };
      if ((s.new_services?.length ?? 0) > 0) body.disabled = [...effectiveDisabled];
      if (s.new_grants.length > 0) body.declined = [...effectiveDeclined];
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
  {@const missing = missingVariables(s, effectiveDeclined)}
  {@const ready = variablesReadyWithDeclined(s, effectiveDeclined)}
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
              {@const checked = !uncheckedSvcSet.has(svc.unit)}
              {@const required = isRequiredService(fetchedSvcs, svc.unit)}
              {@const lastOne = !required && checked && wouldDisableAll(fetchedSvcs, effectiveDisabled, svc.unit)}
              {@const locked = required || lastOne}
              {@const label = serviceDisplayName(svc, s.name)}
              {@const sub = serviceUnitsLine(svc, fetchedByUnit, s.name)}
              <li>
                <label class="flex items-center gap-3 py-2 {locked ? 'cursor-default' : 'cursor-pointer'}">
                  <input
                    type="checkbox"
                    class="size-4 shrink-0 accent-accent disabled:opacity-55"
                    {checked}
                    disabled={locked}
                    onchange={(e) => onToggleService(svc.unit, e.currentTarget.checked)}
                  />
                  <StackIcon src={serviceIcon(s, svc)} name={label} size="sm" dim={!checked} />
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
          {:else if autoEnabledHint}
            <p class="mt-1.5 text-xs text-muted">{autoEnabledHint}</p>
          {/if}
        </section>
      {/if}

      {#if grantRows.length > 0}
        <section aria-labelledby="review-access">
          <h3 id="review-access" class="label">
            Access{#if accessSummary}<span class="ml-1.5 font-normal normal-case tracking-normal">{accessSummary}</span>{/if}
          </h3>
          <div class="mt-2">
            <GrantsTable rows={grantRows} mode="select" onToggle={(row, approved) => onToggleGrant(row.key, approved)} />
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
      {#if !ready}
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
        disabled={approve.isPending || !ready}
        title={!ready ? "Set required values in Settings first" : undefined}
        onclick={() => approve.mutate(s)}
      >
        {approve.isPending ? "Approving…" : s.generation > 0 ? "Approve and update" : "Approve"}
      </button>
    {/snippet}
  </Modal>
{/if}
