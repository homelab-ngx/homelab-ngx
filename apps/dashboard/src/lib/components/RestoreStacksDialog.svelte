<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { fetchStacksLock, markStale } from "#lib/api/queries.ts";
  import { keys } from "#lib/api/sync.ts";
  import Modal from "#lib/components/Modal.svelte";
  import { bytes } from "#lib/format.ts";

  type StackRestore = Schema<"StackRestore">;
  type StackRestoreResult = Schema<"StackRestoreResult">;

  interface Props {
    onClose: () => void;
  }
  let { onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let lock = $state<{ version: number; stacks: NonNullable<StackRestore["stacks"]> } | null>(null);
  let bundle = $state<{ name: string; size: number; base64: string } | null>(null);
  let fileName = $state("");
  let fileError = $state("");
  let passphrase = $state("");
  let showPassphrase = $state(false);
  let ageKey = $state("");
  let keyFileName = $state("");
  let submitError = $state("");
  let pending = $state(false);
  let result = $state<StackRestoreResult | null>(null);
  /** Stacks the operator unticked: every other listed stack starts. */
  let leftStopped = $state<string[]>([]);

  // Without a chosen file the restore reads the host's lock: list its stacks.
  // A backup archive is sealed, so its stacks are not listed: all of them start.
  const hostLock = createQuery(() => ({
    queryKey: keys.stacksLock,
    queryFn: fetchStacksLock,
    enabled: !lock && !bundle,
    retry: false,
  }));
  const listed = $derived(bundle ? [] : (lock ? lock.stacks : (hostLock.data?.stacks ?? [])).map((s) => s.name));

  type Skip = Schema<"StackRestoreSkip">;
  const SKIP_LABEL: Record<Skip["code"], string> = {
    installed: "Already installed",
    failed: "Not restored",
    not_started: "Restored, not started",
    resealed_not_started: "Variables resealed, not started",
  };
  // A daemon older than skips sends only skipped, with the reason in words: shown as it is.
  const skips = $derived<{ stack: string; label: string; error?: string }[]>(
    !result
      ? []
      : result.skips
        ? result.skips.map((s) => ({ stack: s.stack, label: SKIP_LABEL[s.code] ?? s.code, error: s.error }))
        : Object.entries(result.skipped ?? {}).map(([stack, why]) => ({ stack, label: why })),
  );
  const resealedList = $derived(result?.resealed ?? []);
  const restoredVarsList = $derived(result?.restored_variables ?? []);
  const restoredDraftsList = $derived(result?.restored_drafts ?? []);
  const restoredLinks = $derived(result?.restored_links ?? 0);
  const shownError = $derived(fileError || submitError);
  const disabledReason = $derived(bundle && !passphrase ? "Enter the backup passphrase." : "");

  function bytesToBase64(buf: Uint8Array): string {
    let bin = "";
    const chunk = 0x8000;
    for (let i = 0; i < buf.length; i += chunk) {
      bin += String.fromCharCode(...buf.subarray(i, i + chunk));
    }
    return btoa(bin);
  }

  async function pickBackupOrLock(e: Event) {
    const file = (e.currentTarget as HTMLInputElement).files?.[0];
    if (!file) return;
    fileError = "";
    submitError = "";
    lock = null;
    bundle = null;
    fileName = "";
    leftStopped = [];

    const looksJson = file.name.toLowerCase().endsWith(".json") || file.type === "application/json";
    if (looksJson) {
      try {
        const parsed = JSON.parse(await file.text()) as { version?: unknown; stacks?: unknown };
        if (typeof parsed?.version !== "number" || !Array.isArray(parsed?.stacks)) {
          fileError = "Choose a valid stacks.lock.json file.";
          return;
        }
        lock = { version: parsed.version, stacks: parsed.stacks as NonNullable<StackRestore["stacks"]> };
        fileName = file.name;
      } catch {
        fileError = "Could not read lock file JSON.";
      }
      return;
    }

    try {
      const buf = new Uint8Array(await file.arrayBuffer());
      if (buf.length === 0) {
        fileError = "Backup file is empty.";
        return;
      }
      bundle = { name: file.name, size: file.size, base64: bytesToBase64(buf) };
      fileName = file.name;
    } catch (err) {
      fileError = err instanceof Error ? err.message : String(err);
    }
  }

  function clearPickedFile() {
    leftStopped = [];
    lock = null;
    bundle = null;
    fileName = "";
    fileError = "";
    passphrase = "";
  }

  async function pickKeyFile(e: Event) {
    const file = (e.currentTarget as HTMLInputElement).files?.[0];
    if (!file) return;
    submitError = "";
    try {
      ageKey = await file.text();
      keyFileName = file.name;
    } catch (err) {
      submitError = err instanceof Error ? err.message : String(err);
    }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (pending || fileError || disabledReason) return;
    pending = true;
    submitError = "";
    try {
      if (bundle) {
        result = await call<StackRestoreResult>(
          api.POST("/stacks-backup/restore", {
            body: { bundle: bundle.base64, passphrase },
          }),
        );
      } else {
        const body: StackRestore = lock ? { version: lock.version, stacks: lock.stacks } : { use_host_lock: true };
        const trimmed = ageKey.trim();
        if (trimmed) body.age_key = trimmed;
        // Every stack starts unless one was unticked.
        if (leftStopped.length) body.start = listed.filter((n) => !leftStopped.includes(n));
        result = await call<StackRestoreResult>(api.POST("/stacks-lock/restore", { body }));
      }
      void markStale(client, "stacks");
      void markStale(client, "services");
      void markStale(client, "drafts");
    } catch (err) {
      submitError = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<Modal open={true} onOpenChange={(o) => !o && onClose()} title="Restore Stacks">
  {#if result}
    <div class="grid gap-3">
      {#if result.restored.length === 0 && resealedList.length === 0 && restoredVarsList.length === 0 && restoredDraftsList.length === 0 && restoredLinks === 0 && skips.length === 0}
        <p class="text-muted">The backup lists no stacks to restore.</p>
      {/if}
      {#if result.restored.length}
        <div>
          <p class="label mb-1">Restored Stacks</p>
          <ul class="list-disc pl-5">
            {#each result.restored as name (name)}<li>{name}</li>{/each}
          </ul>
        </div>
      {/if}
      {#if result.starting?.length}
        <div>
          <p class="label mb-1">Starting in Order</p>
          <ol class="list-decimal pl-5">
            {#each result.starting as name (name)}<li>{name}</li>{/each}
          </ol>
        </div>
      {/if}
      {#if restoredVarsList.length}
        <div>
          <p class="label mb-1">Restored Variables</p>
          <ul class="list-disc pl-5">
            {#each restoredVarsList as name (name)}<li>{name}</li>{/each}
          </ul>
        </div>
      {/if}
      {#if restoredDraftsList.length}
        <div>
          <p class="label mb-1">Restored Drafts</p>
          <ul class="list-disc pl-5">
            {#each restoredDraftsList as name (name)}<li>{name}</li>{/each}
          </ul>
        </div>
      {/if}
      {#if restoredLinks > 0}
        <div>
          <p class="label mb-1">Restored Links</p>
          <p>{restoredLinks} {restoredLinks === 1 ? "link" : "links"}</p>
        </div>
      {/if}
      {#if resealedList.length}
        <div>
          <p class="label mb-1">Resealed Variables</p>
          <ul class="list-disc pl-5">
            {#each resealedList as name (name)}<li>{name}</li>{/each}
          </ul>
        </div>
      {/if}
      {#if skips.length}
        <div>
          <p class="label mb-1 text-warn">Skipped</p>
          <table class="w-full text-left">
            <thead class="text-muted">
              <tr><th class="py-1 pr-3 font-normal">Stack</th><th class="py-1 pr-3 font-normal">Reason</th><th class="py-1 font-normal">Error</th></tr>
            </thead>
            <tbody>
              {#each skips as s (s.stack)}
                <tr class="border-t border-line align-top">
                  <td class="py-1 pr-3">{s.stack}</td>
                  <td class="py-1 pr-3 text-warn">{s.label}</td>
                  <td class="py-1 text-muted break-words">{s.error ?? ""}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </div>
  {:else}
    <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
      <div class="grid gap-1">
        <div class="flex items-center justify-between gap-2">
          <label for="{id}-lock" class="text-muted">Backup or Lock File</label>
          {#if lock || bundle}
            <button type="button" class="text-xs underline" onclick={clearPickedFile}>Use Host Lock</button>
          {/if}
        </div>
        <input id="{id}-lock" type="file" accept=".age,.json,application/json,application/octet-stream" onchange={pickBackupOrLock} />
        <p class="text-xs text-muted">
          {#if bundle}
            {bundle.name} · {bytes(bundle.size)}
          {:else if lock}
            {fileName} · {lock.stacks.length} {lock.stacks.length === 1 ? "stack" : "stacks"}
          {:else}
            default: host stacks.lock.json
          {/if}
        </p>
      </div>

      {#if bundle}
        <div class="grid gap-1">
          <div class="flex items-center justify-between gap-2">
            <label for="{id}-passphrase" class="text-muted">Backup Passphrase</label>
            <button type="button" class="text-xs underline" onclick={() => (showPassphrase = !showPassphrase)}>
              {showPassphrase ? "Hide" : "Show"}
            </button>
          </div>
          <input
            id="{id}-passphrase"
            type={showPassphrase ? "text" : "password"}
            class="input"
            autocomplete="current-password"
            bind:value={passphrase}
          />
        </div>
      {:else}
        {#if listed.length}
          <fieldset class="grid gap-1">
            <legend class="text-muted">Start After Restore</legend>
            <div class="flex flex-wrap gap-x-4 gap-y-2">
              {#each listed as name (name)}
                <label class="flex cursor-pointer items-center gap-1.5">
                  <input
                    type="checkbox"
                    class="accent-accent"
                    checked={!leftStopped.includes(name)}
                    onchange={(e) => {
                      const on = (e.currentTarget as HTMLInputElement).checked;
                      leftStopped = on ? leftStopped.filter((n) => n !== name) : [...leftStopped, name];
                    }}
                  />
                  <span>{name}</span>
                </label>
              {/each}
            </div>
          </fieldset>
        {/if}
        <div class="grid gap-1">
          <div class="flex items-baseline justify-between gap-2">
            <label for="{id}-key-file" class="text-muted">Previous Host Age Key File</label>
            <span class="text-xs text-muted">optional</span>
          </div>
          <input id="{id}-key-file" type="file" accept=".txt,text/plain" onchange={pickKeyFile} />
          {#if keyFileName}<p class="text-xs text-muted">Loaded {keyFileName}.</p>{/if}
        </div>
        <div class="grid gap-1">
          <label for="{id}-key" class="text-muted">Age Key</label>
          <textarea
            id="{id}-key"
            class="input min-h-24"
            rows="4"
            autocomplete="off"
            spellcheck={false}
            placeholder="AGE-SECRET-KEY-1..."
            bind:value={ageKey}
          ></textarea>
        </div>
      {/if}

      {#if shownError}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{shownError}</p>
      {:else if disabledReason}
        <p class="text-xs text-muted">{disabledReason}</p>
      {/if}
    </form>
  {/if}
  {#snippet actions()}
    {#if result}
      <button type="button" class="btn btn-primary" onclick={onClose}>Done</button>
    {:else}
      <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!fileError || !!disabledReason} title={disabledReason || undefined}>
        {pending ? "Restoring…" : "Restore"}
      </button>
    {/if}
  {/snippet}
</Modal>
