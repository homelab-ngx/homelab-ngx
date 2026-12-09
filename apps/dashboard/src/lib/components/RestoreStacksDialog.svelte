<script lang="ts">
  import { useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import Modal from "#lib/components/Modal.svelte";

  type StackRestore = Schema<"StackRestore">;
  type StackRestoreResult = Schema<"StackRestoreResult">;

  interface Props {
    onClose: () => void;
  }
  let { onClose }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  let lock = $state<{ version: number; stacks: NonNullable<StackRestore["stacks"]> } | null>(null);
  let lockFileName = $state("");
  let lockError = $state("");
  let ageKey = $state("");
  let keyFileName = $state("");
  let submitError = $state("");
  let pending = $state(false);
  let result = $state<StackRestoreResult | null>(null);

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
  const shownError = $derived(lockError || submitError);

  async function pickLockFile(e: Event) {
    const file = (e.currentTarget as HTMLInputElement).files?.[0];
    if (!file) return;
    lockError = "";
    submitError = "";
    try {
      const parsed = JSON.parse(await file.text()) as { version?: unknown; stacks?: unknown };
      if (typeof parsed?.version !== "number" || !Array.isArray(parsed?.stacks)) {
        lock = null;
        lockFileName = "";
        lockError = "Choose a valid stacks.lock.json file.";
        return;
      }
      lock = { version: parsed.version, stacks: parsed.stacks as NonNullable<StackRestore["stacks"]> };
      lockFileName = file.name;
    } catch {
      lock = null;
      lockFileName = "";
      lockError = "Could not read lock file JSON.";
    }
  }

  function clearLockFile() {
    lock = null;
    lockFileName = "";
    lockError = "";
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
    if (pending || lockError) return;
    pending = true;
    submitError = "";
    try {
      const body: StackRestore = lock ? { version: lock.version, stacks: lock.stacks } : { use_host_lock: true };
      const trimmed = ageKey.trim();
      if (trimmed) body.age_key = trimmed;
      result = await call<StackRestoreResult>(api.POST("/stacks-lock/restore", { body }));
      void markStale(client, "stacks");
      void markStale(client, "services");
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
      {#if result.restored.length === 0 && resealedList.length === 0 && skips.length === 0}
        <p class="text-muted">The lock lists no stacks to restore.</p>
      {/if}
      {#if result.restored.length}
        <div>
          <p class="label mb-1">Restored</p>
          <ul class="list-disc pl-5">
            {#each result.restored as name (name)}<li>{name}</li>{/each}
          </ul>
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
          <label for="{id}-lock" class="text-muted">Lock File</label>
          {#if lock}
            <button type="button" class="text-xs underline" onclick={clearLockFile}>Use Host Lock</button>
          {/if}
        </div>
        <input id="{id}-lock" type="file" accept=".json,application/json" onchange={pickLockFile} />
        <p class="text-xs text-muted">
          {lock ? `${lockFileName} · ${lock.stacks.length} ${lock.stacks.length === 1 ? "stack" : "stacks"}` : "default: host stacks.lock.json"}
        </p>
      </div>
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
      {#if shownError}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{shownError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    {#if result}
      <button type="button" class="btn btn-primary" onclick={onClose}>Done</button>
    {:else}
      <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!lockError}>
        {pending ? "Restoring…" : "Restore"}
      </button>
    {/if}
  {/snippet}
</Modal>
