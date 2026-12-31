<script lang="ts">
  import { Plus } from "@lucide/svelte";
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import { changed, type HostSettings } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";

  interface Props {
    anchor?: string;
    class?: string;
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { anchor, class: className = "", settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();

  const stored = () => (settings.host.ssh_keys ?? []).map((k) => k.trim()).filter(Boolean);
  let keys = $state<string[]>(untrack(stored));

  let addOpen = $state(false);
  let pasteText = $state("");
  let modalError = $state("");

  const parsedPaste = $derived(
    pasteText
      .split("\n")
      .map((k) => k.trim())
      .filter(Boolean),
  );

  function parseSshKey(raw: string, index: number) {
    const line = raw.trim();
    const parts = line.split(/\s+/);
    const type = parts[0] ?? "";
    const body = parts[1] ?? "";
    const comment = parts.length >= 3 ? parts.slice(2).join(" ") : `Key ${index + 1}`;
    const preview = body.length > 24 ? `${body.slice(0, 14)}…${body.slice(-8)}` : body || line;
    return { raw: line, type, comment, preview };
  }

  function openAdd() {
    pasteText = "";
    modalError = "";
    addOpen = true;
  }

  function addKeys(e: SubmitEvent) {
    e.preventDefault();
    if (parsedPaste.length === 0) {
      modalError = "Paste at least one public key.";
      return;
    }
    for (const line of parsedPaste) {
      if (!keys.includes(line)) keys.push(line);
    }
    addOpen = false;
    pasteText = "";
    modalError = "";
  }
</script>

<HostCard
  flat
  {anchor}
  class={className}
  title="SSH"
  subtitle="Keys that may log in as root."
  {readOnly}
  dirty={changed(keys, stored())}
  apply={async () => onSaved(await call(api.PUT("/host-settings/ssh", { body: { keys } })))}
  reset={() => (keys = stored())}
>
  {#snippet headerActions()}
    {#if !readOnly}
      <button type="button" class="btn" onclick={openAdd}>
        <Plus class="size-4 shrink-0" aria-hidden="true" />
        <span>Add SSH Key</span>
      </button>
    {/if}
  {/snippet}

  {#if keys.length === 0}
    <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No SSH keys configured.</p>
  {:else}
    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      {#each keys as raw, i (`${i}-${raw}`)}
        {@const parsed = parseSshKey(raw, i)}
        <SettingsRow label={parsed.comment}>
          {#snippet detail()}
            <div class="flex min-w-0 flex-wrap items-center gap-2">
              {#if parsed.type}
                <span class="rounded border border-line bg-sunken px-1.5 py-0.5 text-xs text-muted">{parsed.type}</span>
              {/if}
              <span class="min-w-0 max-w-full truncate text-xs text-muted tabular-nums" title={parsed.raw}>{parsed.preview}</span>
            </div>
          {/snippet}
          {#snippet control()}
            {#if !readOnly}
              <button type="button" class="btn btn-sm shrink-0" aria-label="Remove {parsed.comment}" onclick={() => keys.splice(i, 1)}>
                Remove
              </button>
            {/if}
          {/snippet}
        </SettingsRow>
      {/each}
    </div>
  {/if}
</HostCard>

<Modal
  open={addOpen}
  onOpenChange={(o) => {
    addOpen = o;
    if (!o) {
      pasteText = "";
      modalError = "";
    }
  }}
  title="Add SSH Key"
>
  <form id="{id}-add-ssh" class="grid gap-1.5" onsubmit={addKeys}>
    <label for="{id}-paste" class="text-muted">Public Keys</label>
    <textarea
      id="{id}-paste"
      class="input min-h-28"
      autocomplete="off"
      spellcheck="false"
      placeholder="ssh-ed25519 AAAA… user@laptop"
      value={pasteText}
      oninput={(e) => {
        pasteText = e.currentTarget.value;
        if (modalError && parsedPaste.length > 0) modalError = "";
      }}
    ></textarea>
    <p class="text-xs text-muted">Paste one OpenSSH public key per line.</p>
  </form>

  {#snippet notice()}
    {#if modalError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{modalError}</p>
    {/if}
  {/snippet}

  {#snippet actions()}
    <button type="submit" form="{id}-add-ssh" class="btn btn-primary">Add Key</button>
  {/snippet}
</Modal>
