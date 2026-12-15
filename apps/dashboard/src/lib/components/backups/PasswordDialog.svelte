<script lang="ts">
  import { api, call, describe } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import type { Destination } from "#lib/backups.ts";

  interface Props {
    destination: Destination;
    /** The password the daemon just generated. Without it the operator asks to see the stored recovery kit. */
    generated?: string;
    /** The recovery kit text generated on create, when available. */
    recoveryKit?: string;
    /** The kit follows a password change: the old kit still works. */
    changed?: boolean;
    /** Called when the dialog is done; saved is true when the kit was confirmed as saved. */
    onDone: (saved: boolean) => void;
  }
  let { destination, generated = "", recoveryKit = "", changed = false, onDone }: Props = $props();

  const id = $props.id();
  let revealedPassword = $state("");
  let revealedKit = $state("");
  let typed = $state("");
  let error = $state("");
  let pending = $state(false);
  let copied = $state(false);

  const password = $derived(generated || revealedPassword);
  const kit = $derived.by(() => {
    const raw = recoveryKit || revealedKit;
    if (raw) return raw;
    if (!password) return "";
    return [
      `# homelab-ngx backup recovery kit: ${destination.name}`,
      "# Without this repository location, credentials and password, the backup cannot be read.",
      `RESTIC_REPOSITORY=${destination.restic?.repository ?? ""}`,
      `RESTIC_PASSWORD=${password}`,
      "",
    ].join("\n");
  });
  const mustConfirm = $derived(!destination.password_confirmed);
  /** The kit was just made, by a create or a password change, rather than asked for again. */
  const fresh = $derived(!!(generated || recoveryKit));
  const at = () => ({ params: { path: { id: destination.id } } });

  async function reveal(e: SubmitEvent) {
    e.preventDefault();
    pending = true;
    error = "";
    try {
      const res = await call(api.POST("/backup-destinations/{id}/reveal-password", { ...at(), body: { confirm: typed.trim() } }));
      revealedPassword = res.password;
      revealedKit = res.recovery_kit;
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }

  async function confirm() {
    pending = true;
    error = "";
    try {
      await call(api.POST("/backup-destinations/{id}/confirm-password", at()));
      onDone(true);
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(kit);
      copied = true;
    } catch {
      error = "Copying failed in this browser. Select the text and copy it manually.";
    }
  }

  const fileHref = $derived(`data:text/plain;charset=utf-8,${encodeURIComponent(kit)}`);
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && onDone(false)}
  title={kit ? `Save Recovery Kit for "${destination.name}"` : `Recovery Kit for "${destination.name}"`}
  locked={fresh && mustConfirm}
>
  {#if kit}
    <div class="grid gap-3">
      <p>Without this recovery kit, snapshots in {destination.name} cannot be decrypted or restored.</p>
      <p>Save the file off this host, for example in a password manager.</p>
      <pre class="overflow-x-auto rounded-md border border-line bg-sunken px-3 py-2 font-mono text-xs select-all" aria-label="Recovery kit">{kit}</pre>
      <div class="flex flex-wrap gap-2">
        <a class="btn" href={fileHref} download="{destination.name}-recovery-kit.txt">Download Recovery Kit</a>
        <button type="button" class="btn" onclick={copy}>{copied ? "Copied" : "Copy Recovery Kit"}</button>
      </div>
      {#if changed}
        <p>The previous recovery kit still opens the repository.</p>
      {/if}
      {#if fresh}
        <p class="text-xs text-muted">It can be downloaded again from the destination's menu.</p>
      {/if}
      {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
    </div>
  {:else}
    <form id="{id}-reveal" class="grid gap-1.5" onsubmit={reveal}>
      <label for="{id}-name" class="text-muted">Type {destination.name} to confirm</label>
      <input id="{id}-name" class="input" autocomplete="off" bind:value={typed} />
      {#if error}<p role="alert" class="text-bad">{error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    {#if !kit}
      <button type="submit" form="{id}-reveal" class="btn btn-primary" disabled={pending || typed.trim() !== destination.name}>Show Recovery Kit</button>
    {:else if mustConfirm}
      <button type="button" class="btn btn-primary" disabled={pending} onclick={confirm}>I Have Saved It</button>
    {/if}
  {/snippet}
</Modal>
