<script lang="ts">
  import { untrack } from "svelte";
  import { useQueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "#lib/api/client.ts";
  import { CheckSession, stackCalls } from "#lib/check-session.svelte.ts";
  import { shortRev } from "#lib/format.ts";
  import { serviceDisplayName, serviceUnitParts } from "#lib/stack-wizard.ts";
  import { packageChannelLabel, runningNixpkgs, serviceIcon, stackTitle, updateReasons } from "#lib/stacks.ts";
  import GrantsTable, { GRANT_KIND_LABEL } from "./GrantsTable.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";
  import StackIcon from "./StackIcon.svelte";

  interface Props {
    /** The stack whose fetched commit to review; null closes the dialog. */
    stack: Stack | null;
    onClose: () => void;
  }
  let { stack, onClose }: Props = $props();

  const session = new CheckSession(stackCalls(), useQueryClient());

  const reviewKey = $derived(stack ? `${stack.name}:${stack.fetched.rev}` : "");

  $effect(() => {
    if (!reviewKey) {
      untrack(() => session.close());
      return;
    }
    untrack(() => {
      if (stack) void session.open({ name: stack.name, rev: stack.fetched.rev });
    });
  });

  const currentCheck = $derived(session.answer);
  const verdictByUnit = $derived(new Map(session.services.map((v) => [v.unit, v])));

  const accessSummary = $derived.by(() => {
    let added = 0;
    let changed = 0;
    let removed = 0;
    for (const r of session.grantRows) {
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

  function close() {
    session.close();
    onClose();
  }

  /** Approves the fetched commit with the proposal, then updates it if installed. */
  async function approve(s: Stack) {
    if (await session.approve(s.generation > 0 ? "update" : undefined)) close();
  }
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
    title={`${s.generation > 0 ? "Update" : "Approve"} Stack "${stackTitle(s)}"`}
    description="Nothing is built before approval."
  >
    <div class="flex flex-col gap-4">
      <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-0.5 tabular-nums">
        <dt class="text-muted">Commit</dt>
        <dd>{#if s.generation > 0 && s.approved}{shortRev(s.approved.rev)} → {/if}{shortRev(s.fetched.rev)}</dd>
      </dl>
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

      {#if session.addedServices.length > 0}
        <section aria-labelledby="review-services">
          <h3 id="review-services" class="label">New Services</h3>
          <ul class="mt-1 divide-y divide-line">
            {#each session.addedServices as v (v.unit)}
              {@const checked = v.on}
              {@const locked = v.locked}
              {@const required = v.lock_reason === "required"}
              {@const lastOne = v.lock_reason === "last_service"}
              {@const label = serviceDisplayName(v, s.name)}
              {@const sub = serviceUnitParts(v, verdictByUnit, s.name)}
              <li>
                <label class="flex items-center gap-3 py-2 {locked ? 'cursor-default' : 'cursor-pointer'}">
                  <input
                    type="checkbox"
                    class="size-4 shrink-0 accent-accent disabled:opacity-55"
                    {checked}
                    disabled={session.busy || locked}
                    onchange={(e) => void session.toggle({ service: v.unit, on: e.currentTarget.checked })}
                  />
                  <StackIcon src={serviceIcon(s, v)} name={label} size="sm" dim={!checked} />
                  <span class="min-w-0 flex-1">
                    <span class="block truncate">{label}</span>
                    <span class="block truncate text-xs text-muted">{sub.units.join(", ")}{#if sub.needs.length}{" · "}needs {sub.needs.join(", ")}{/if}</span>
                  </span>
                  {#if required}
                    <span class="shrink-0 text-xs text-muted">required</span>
                  {:else if lastOne}
                    <span class="shrink-0 text-xs text-muted">last one</span>
                  {:else if !checked}
                    <Pill tone="idle">Disabled</Pill>
                  {/if}
                </label>
              </li>
            {/each}
          </ul>
          {#if session.cascade}
            {@const cascade = session.cascade}
            <p class="mt-1.5 text-xs text-muted">
              {#if cascade.action === "disabled"}
                {cascade.affected.join(", ")} {cascade.affected.length === 1 ? "is" : "are"} turned off too: {cascade.affected.length === 1 ? "it needs" : "they need"} {cascade.target}.
              {:else}
                {cascade.affected.join(", ")} {cascade.affected.length === 1 ? "is" : "are"} turned on too: {cascade.target} needs {cascade.affected.length === 1 ? "it" : "them"}.
              {/if}
            </p>
          {/if}
        </section>
      {/if}

      {#if session.grantRows.length > 0}
        <section aria-labelledby="review-access">
          <h3 id="review-access" class="label">
            Access{#if accessSummary}<span class="ml-1.5 font-normal normal-case tracking-normal">{accessSummary}</span>{/if}
          </h3>
          <div class="mt-2">
            <GrantsTable
              rows={session.grantRows}
              mode="select"
              disabled={session.busy || !currentCheck}
              onToggle={(row, approved) => void session.toggle({ grant: row.key, on: approved })}
            />
          </div>
          {#if session.declinedMayFail.length > 0}
            <p class="mt-2 text-xs text-warn">
              The stack may not start without {session.declinedMayFail.map((k) => GRANT_KIND_LABEL[k]).join(", ")}. A failed start rolls back.
            </p>
          {/if}
        </section>
      {/if}

      {#if updateReasons(s).some((r) => r === "packages" || r === "app" || r === "dependencies")}
        <section aria-labelledby="review-packages">
          <h3 id="review-packages" class="label">Package Update</h3>
          <dl class="mt-1.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-0.5 text-xs tabular-nums">
            <dt class="text-muted">Channel</dt>
            <dd>{packageChannelLabel(s)}</dd>
            <dt class="text-muted">nixpkgs</dt>
            <dd>{shortRev(runningNixpkgs(s))} → {shortRev(s.nixpkgs_rev)}</dd>
          </dl>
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
            {#if missing.length}The stack needs values first: {missing.join(", ")}.{:else}The stack needs values first.{/if}
          {/if}
          <a class="underline" href="/stacks/{s.name}/settings" onclick={close}>Go to Settings</a>
        </p>
      {/if}
      {#if session.error}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{session.error}</p>
      {/if}
    </div>
    {#snippet actions()}
      <button
        type="button"
        class="btn btn-primary"
        disabled={session.busy || !currentCheck || !ready}
        title={!ready ? "Set the required values in Settings first." : undefined}
        onclick={() => void approve(s)}
      >
        {session.writing ? "Approving…" : s.generation > 0 ? "Approve and Update" : "Approve"}
      </button>
    {/snippet}
  </Modal>
{/if}
