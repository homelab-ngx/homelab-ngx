<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { fetchStacks, keys, markStale } from "#lib/api/queries.ts";
  import { actionLabel as jobActionLabel } from "#lib/components/JobLabels.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import { actionLabel, fetchPower, powerHref, powerKey, type PowerAction } from "#lib/power.ts";
  import { startPower } from "#lib/power-start.svelte.ts";

  interface Props {
    action: PowerAction;
    /** The version the host comes back on, when the reboot finishes an update. */
    to?: string;
    onClose: () => void;
  }
  let { action, to, onClose }: Props = $props();

  const client = useQueryClient();

  // Read when the dialog opens: what runs now is what a shutdown cuts off.
  const status = createQuery(() => ({ queryKey: powerKey, queryFn: fetchPower, staleTime: 0 }));
  const stacks = createQuery(() => ({ queryKey: keys.stacks, queryFn: fetchStacks }));
  const running = $derived((stacks.data ?? []).filter((s) => s.running).map((s) => s.label || s.name));
  const affectedJobs = $derived(status.data?.affected_jobs ?? []);
  const criticalJobs = $derived(affectedJobs.filter((j) => j.severity === "critical"));
  const warningJobs = $derived(affectedJobs.filter((j) => j.severity !== "critical"));
  const busy = $derived(affectedJobs.length === 0 ? (status.data?.busy ?? []) : []);
  const hasWork = $derived(affectedJobs.length > 0 || busy.length > 0);
  /** Frozen stacks lose what they hold: they are thawed and stop cleanly, or killed. */
  const frozen = $derived(status.data?.frozen ?? []);

  let pending = $state(false);
  let deferError = $state("");

  function consequenceOf(impact: Schema<"PowerAffectedJob">["impact"]): string {
    switch (impact) {
      case "restore":
        return "Stopping a restore leaves data incomplete and requires a manual retry.";
      case "disk_operation":
        return "Stopping a disk operation can leave array data unbalanced or incomplete.";
      case "backup":
        return "Stopping a backup ends the copy before completion.";
      case "host_update":
        return "Stopping a host update ends it before completion.";
      case "stack_operation":
        return "Stopping a stack operation ends the build or update.";
      default:
        return "Stopping this job ends it before completion.";
    }
  }

  function jobTitle(j: Schema<"PowerAffectedJob">): string {
    const label = jobActionLabel(j.action);
    return j.target_label ? `${label}: ${j.target_label}` : label;
  }

  const defer = createMutation(() => ({
    mutationFn: (thaw: boolean) => call(api.POST("/system/power", { body: { action, thaw, wait_for_jobs: true } })),
    onMutate: () => (deferError = ""),
    onSuccess: (next) => {
      client.setQueryData(powerKey, next);
      void markStale(client, "power");
      onClose();
    },
    onError: (e: unknown) => (deferError = describe(e)),
  }));

  // Immediate action: the page moves to the power page at once; that page shows
  // the daemon's answer, a refusal included.
  /** thaw: frozen stacks stop cleanly; without it they are killed (force). */
  function confirmImmediate(thaw: boolean) {
    const from = status.data?.boot_id;
    if (!from || pending) return;
    // Built before onClose: closing unsets the action the parent passed.
    const href = powerHref(action, from, page.url.pathname, { to, t: Date.now() });
    pending = true;
    startPower(from, action, hasWork || (frozen.length > 0 && !thaw), thaw);
    onClose();
    void goto(href);
  }

  const verb = $derived(actionLabel[action]);
  const waitLabel = $derived(frozen.length > 0 ? `Thaw and ${verb} When Jobs Finish` : `${verb} When Jobs Finish`);
  const immediateLabel = $derived(hasWork ? `${verb} Now` : `${verb} Host`);
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && onClose()}
  title="{verb} Host"
  description={action === "reboot"
    ? "The stacks stop and the pools unmount first. This page waits for the host."
    : "The stacks stop and the pools unmount first. Start it again with its power button."}
>
  {#snippet children()}
    <div class="grid gap-3">
      {#if running.length > 0}
        <p><span class="text-muted">Stops</span> {running.join(", ")}</p>
      {/if}
      {#if criticalJobs.length > 0}
        <div role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">
          <p class="font-medium">Critical work in progress</p>
          <ul class="mt-1 grid gap-1 list-inside list-disc">
            {#each criticalJobs as j (j.id)}
              <li>
                <span class="font-medium">{jobTitle(j)}</span> ({j.state}). {consequenceOf(j.impact)}
              </li>
            {/each}
          </ul>
        </div>
      {/if}
      {#if warningJobs.length > 0}
        <div role="status" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          <p class="font-medium">Active jobs affected</p>
          <ul class="mt-1 grid gap-1 list-inside list-disc">
            {#each warningJobs as j (j.id)}
              <li>
                <span class="font-medium">{jobTitle(j)}</span> ({j.state}). {consequenceOf(j.impact)}
              </li>
            {/each}
          </ul>
        </div>
      {/if}
      {#if busy.length > 0}
        <div role="status" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          <p>Interrupted:</p>
          <ul class="mt-1 list-inside list-disc">
            {#each busy as b (b)}<li>{b}</li>{/each}
          </ul>
        </div>
      {/if}
      {#if hasWork}
        <p class="text-sm text-muted">New scheduled jobs stay on hold while waiting.</p>
      {/if}
      {#if frozen.length > 0}
        <div role="status" class="rounded-md bg-warn-soft px-3 py-2 text-warn">
          <p>Frozen: {frozen.join(", ")}</p>
          <p class="mt-1">Without a thaw they are killed and lose their memory.</p>
        </div>
      {/if}
      {#if status.error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(status.error)}</p>{/if}
      {#if deferError}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{deferError}</p>{/if}
    </div>
  {/snippet}
  {#snippet actions()}
    {#if hasWork}
      {#if frozen.length > 0}
        <button type="button" class="btn btn-danger" disabled={pending || defer.isPending || !status.data} onclick={() => confirmImmediate(false)}>{verb} Without Thawing</button>
      {:else}
        <button type="button" class="btn btn-danger" disabled={pending || defer.isPending || !status.data} onclick={() => confirmImmediate(true)}>{immediateLabel}</button>
      {/if}
      <button type="button" class="btn btn-primary" disabled={pending || defer.isPending || !status.data} onclick={() => defer.mutate(frozen.length > 0)}>{waitLabel}</button>
    {:else if frozen.length > 0}
      <button type="button" class="btn btn-danger" disabled={pending || !status.data} onclick={() => confirmImmediate(false)}>{verb} Without Thawing</button>
      <button type="button" class="btn btn-primary" disabled={pending || !status.data} onclick={() => confirmImmediate(true)}>Thaw and {verb}</button>
    {:else}
      <button type="button" class="btn btn-danger" disabled={pending || !status.data} onclick={() => confirmImmediate(true)}>{immediateLabel}</button>
    {/if}
  {/snippet}
</Modal>
