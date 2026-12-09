<script lang="ts">
  import { api, describe } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";

  interface Props {
    onClose: () => void;
  }
  let { onClose }: Props = $props();

  const id = $props.id();
  const MIN_LEN = 8;

  let passphrase = $state("");
  let confirm = $state("");
  let show = $state(false);
  let pending = $state(false);
  let error = $state("");

  const reason = $derived.by(() => {
    if (passphrase.length === 0) return "Enter a passphrase of at least 8 characters.";
    if (passphrase.length < MIN_LEN) return "Use at least 8 characters.";
    if (confirm !== passphrase) return "Passphrases do not match.";
    return "";
  });

  function filenameFromHeader(header: string | null): string {
    const match = header?.match(/filename="([^"]+)"/);
    if (match?.[1]) return match[1];
    const day = new Date().toISOString().slice(0, 10);
    return `homelab-stacks-${day}.age`;
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (pending || reason) return;
    pending = true;
    error = "";
    try {
      const { data, error: apiErr, response } = await api.POST("/stacks-backup", {
        body: { passphrase },
        parseAs: "blob",
      });
      if (apiErr) {
        error = describe(apiErr);
        return;
      }
      if (!data) {
        error = "Backup download failed.";
        return;
      }
      const blob = data instanceof Blob ? data : new Blob([data as BlobPart]);
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = filenameFromHeader(response.headers.get("Content-Disposition"));
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      onClose();
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title="Backup Stacks">
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    <p class="text-muted">Exports stack definitions, variables, secrets, links and drafts in an encrypted archive.</p>
    <p class="text-xs text-muted">App data folders stay under Backups.</p>

    <div class="grid gap-1">
      <div class="flex items-center justify-between gap-2">
        <label for="{id}-pass" class="text-muted">Passphrase</label>
        <button type="button" class="text-xs underline" onclick={() => (show = !show)}>{show ? "Hide" : "Show"}</button>
      </div>
      <input
        id="{id}-pass"
        type={show ? "text" : "password"}
        class="input"
        autocomplete="new-password"
        bind:value={passphrase}
      />
    </div>

    <div class="grid gap-1">
      <label for="{id}-confirm" class="text-muted">Confirm Passphrase</label>
      <input
        id="{id}-confirm"
        type={show ? "text" : "password"}
        class="input"
        autocomplete="new-password"
        bind:value={confirm}
      />
    </div>

    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {:else if reason}
      <p class="text-xs text-muted">{reason}</p>
    {/if}
  </form>

  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!reason} title={reason || undefined}>
      {pending ? "Creating Backup…" : "Download Backup"}
    </button>
  {/snippet}
</Modal>
