<script lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";

  interface Props {
    partition: Schema<"Partition">;
    busy: boolean;
    error: string;
    onMount: (partition: Schema<"Partition">, name: string, readOnly: boolean) => void;
    onClose: () => void;
  }
  let { partition, busy, error, onMount, onClose }: Props = $props();

  const id = $props.id();
  let name = $state("");
  let readOnly = $state(false);

  function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!busy) onMount(partition, name.trim(), readOnly);
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title={`Mount Partition "${partition.label || partition.path}"`}>
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    <div class="grid gap-1">
      <label for="{id}-name" class="text-muted">Mount Point</label>
      <div class="flex items-center gap-1.5">
        <span class="text-muted">/var/mnt/</span>
        <input
          id="{id}-name"
          class="input min-w-0 flex-1"
          autocomplete="off"
          spellcheck="false"
          pattern="[a-z0-9][a-z0-9\-]*"
          title="Lowercase letters, numbers and hyphens"
          maxlength="31"
          placeholder={partition.mount_name}
          bind:value={name}
        />
      </div>
      <p class="text-xs text-muted">Use lowercase letters, numbers and hyphens. Start with a letter or number.</p>
    </div>
    <label class="flex items-center gap-2"><input type="checkbox" bind:checked={readOnly} /> Read-only</label>
    {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={busy}>{busy ? "Mounting…" : "Mount Partition"}</button>
  {/snippet}
</Modal>
