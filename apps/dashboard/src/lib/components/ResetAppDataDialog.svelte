<script lang="ts">
  import { useQueryClient } from "@tanstack/svelte-query";
  import { untrack } from "svelte";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { stackTitle } from "#lib/stacks.ts";
  import { browseHref } from "#lib/storage.ts";

  interface Props {
    stack: Stack;
    onClose: () => void;
  }
  let { stack, onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let typed = $state("");
  let backup = $state(untrack(() => Boolean(stack.reset_app_data?.backup_destination)));
  let error = $state("");
  let pending = $state(false);

  const folders = $derived(stack.reset_app_data?.folders ?? []);
  const hasFolders = $derived(folders.length > 0);
  const foldersReady = $derived(folders.every((f) => !!f.path && !f.error));
  const canBackup = $derived(Boolean(stack.reset_app_data?.backup_destination));
  const ready = $derived(hasFolders && foldersReady && typed === stack.name);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!ready || pending) return;
    pending = true;
    error = "";
    try {
      await call(
        api.POST("/stacks/{name}/reset-app-data", {
          params: { path: { name: stack.name } },
          body: { backup: backup && canBackup },
        }),
      );
      await markStale(client, "stacks", "backups");
      onClose();
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<Modal
  open={true}
  onOpenChange={(o) => !o && !pending && onClose()}
  title={`Reset App Data of "${stackTitle(stack)}"`}
>
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    {#if !hasFolders}
      <p>This stack declares no data folders.</p>
      <p><a class="link" href={browseHref(stack.app_data?.path ?? "/")}>Browse Stack Directories</a></p>
    {:else}
      <p>These directories will be emptied:</p>
      <ul class="grid gap-1.5">
        {#each folders as f (f.key)}
          <li>
            <span class="font-medium">{f.label}</span>
            {#if f.path}<span class="block text-xs text-muted [overflow-wrap:anywhere]">{f.path}</span>{/if}
            {#if f.error}
              <span class="block text-xs text-bad">{f.error}</span>
            {:else if !f.path}
              <span class="block text-xs text-bad">Could not resolve this directory.</span>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}

    <div class="grid gap-1 text-muted">
      <p>The app starts fresh.</p>
      <p>Environment defaults, such as admin user and password, apply again.</p>
      <p>Variables and secrets are not changed.</p>
    </div>

    {#if canBackup}
      <div class="grid gap-1">
        <label class="flex items-center gap-2">
          <input type="checkbox" bind:checked={backup} />
          Take a backup snapshot first
        </label>
        <p class="text-xs text-muted">Backup destination: {stack.reset_app_data?.backup_destination}</p>
      </div>
    {:else if hasFolders}
      <p class="text-xs text-muted">No backup destination is configured.</p>
    {/if}

    {#if hasFolders}
      <div class="grid gap-1">
        <label for="{id}-typed" class="text-muted">Type {stack.name} to confirm</label>
        <input id="{id}-typed" class="input" autocomplete="off" spellcheck="false" bind:value={typed} />
      </div>
    {/if}

    {#if pending}<p role="status" class="text-muted">Resetting the stack and waiting for health.</p>{/if}
    {#if error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
  </form>

  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-danger" disabled={!ready || pending}>
      {pending ? "Resetting…" : "Reset App Data"}
    </button>
  {/snippet}
</Modal>
