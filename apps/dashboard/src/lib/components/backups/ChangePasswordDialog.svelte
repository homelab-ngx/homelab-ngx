<script lang="ts">
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import { newPasswordProblem, type Destination } from "#lib/backups.ts";

  interface Props {
    destination: Destination;
    /** Called with the destination and its new recovery kit once the password is changed. */
    onChanged: (res: Schema<"DestinationPasswordChanged">) => void;
    onClose: () => void;
  }
  let { destination, onChanged, onClose }: Props = $props();

  const id = $props.id();
  let typed = $state("");
  let newPassword = $state("");
  let error = $state("");
  let pending = $state(false);

  const problem = $derived(newPasswordProblem(newPassword));

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (problem || typed.trim() !== destination.name) return;
    pending = true;
    error = "";
    try {
      const res = await call(
        api.POST("/backup-destinations/{id}/change-password", {
          params: { path: { id: destination.id } },
          body: { confirm: typed.trim(), ...(newPassword ? { password: newPassword } : {}) },
        }),
      );
      onChanged(res);
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && !pending && onClose()} title={`Change Password of "${destination.name}"`} locked={pending}>
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    <p>Existing snapshots remain unchanged. The old password and old recovery kits continue to work.</p>
    <div class="grid gap-1">
      <label for="{id}-password" class="text-muted">
        <Help label="New Password">Leave empty to have one generated. 12 to 128 letters, digits or - _ . + = @ % : , /</Help>
      </label>
      <input id="{id}-password" class="input" type="password" autocomplete="new-password" placeholder="Generated" bind:value={newPassword} />
    </div>
    <div class="grid gap-1">
      <label for="{id}-name" class="text-muted">Type {destination.name} to confirm</label>
      <input id="{id}-name" class="input" autocomplete="off" bind:value={typed} />
    </div>
    {#if pending}<p role="status" class="text-muted">Adding the new key to the repository.</p>{/if}
    {#if error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
    {#if problem}<p class="text-muted">{problem}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!problem || typed.trim() !== destination.name}>
      {pending ? "Changing…" : "Change Password"}
    </button>
  {/snippet}
</Modal>
