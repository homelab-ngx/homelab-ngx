<script lang="ts" module>
  import { storageBlocked } from "#lib/stacks.ts";
  import type { Stack } from "#lib/api/client.ts";
  import type { MenuItem } from "./RowMenu.svelte";

  /** Why a stack cannot be force updated now, or "". */
  function forceUpdateBlocked(s: Stack, working: boolean, checking: boolean): string {
    if (working) return "The stack is busy.";
    if (checking) return "Checking for updates.";
    if (s.frozen) return "Thaw the stack first.";
    if (s.invalid) return "The stack's manifest cannot be read.";
    if (storageBlocked(s)) return "The stack's app data is unavailable.";
    if (!s.variables_ready) return "The stack needs values first.";
    if (s.update_blocker) {
      const disabled = s.update_blocker.disabled.join(", ");
      return disabled ? `Enable ${disabled} before updating.` : "Enable the services it needs first.";
    }
    return "";
  }

  /** The Force Update item of a stack's menu; none before the stack is installed. */
  export function forceUpdateItems(s: Stack, working: boolean, checking: boolean, onSelect: () => void): MenuItem[] {
    if (s.generation <= 0 || !s.approved) return [];
    const blocked = forceUpdateBlocked(s, working, checking);
    const help = s.running
      ? "Build the approved version again and restart the stack."
      : "Build the approved version again. The stack stays stopped.";
    return [
      {
        label: "Force Update",
        disabled: blocked !== "",
        title: blocked || help,
        onSelect,
      },
    ];
  }
</script>

<script lang="ts">
  import { createMutation, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe } from "#lib/api/client.ts";
  import { busy, keys, markStale } from "#lib/api/queries.ts";
  import { shortRev } from "#lib/format.ts";
  import { stackTitle } from "#lib/stacks.ts";
  import Modal from "./Modal.svelte";

  interface Props {
    stack: Stack;
    onClose: () => void;
  }
  let { stack, onClose }: Props = $props();

  const client = useQueryClient();
  const update = createMutation(() => ({
    mutationFn: () => call<Stack>(api.POST("/stacks/{name}/update", { params: { path: { name: stack.name } }, body: { force: true } })),
    onSuccess: (s: Stack) => {
      client.setQueryData(keys.stack(stack.name), s);
      onClose();
    },
    onSettled: () => markStale(client),
  }));
</script>

<Modal open={true} onOpenChange={(o) => !o && !update.isPending && onClose()} title={`Force Update "${stackTitle(stack)}"`}>
  <div class="space-y-3">
    {#if stack.running}
      <p>Rebuilds the approved version and restarts the stack, even when it is up to date.</p>
    {:else}
      <p>Rebuilds the approved version, even when it is up to date. The stack stays stopped.</p>
    {/if}
    {#if stack.approved}
      <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 tabular-nums">
        <dt class="text-muted">Approved Version</dt>
        <dd>{shortRev(stack.approved.rev)}</dd>
      </dl>
    {/if}
    {#if update.error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(update.error)}</p>{/if}
  </div>
  {#snippet actions()}
    <button type="button" class="btn btn-primary" disabled={update.isPending || busy(stack)} onclick={() => update.mutate()}>
      {update.isPending ? "Starting…" : "Force Update"}
    </button>
  {/snippet}
</Modal>
