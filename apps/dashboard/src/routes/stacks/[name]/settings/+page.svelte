<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { page } from "$app/state";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import { keys, markStale, stackQuery } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import ResealVariablesDialog from "#lib/components/ResealVariablesDialog.svelte";
  import StackMappings from "#lib/components/StackMappings.svelte";
  import StackNixpkgs from "#lib/components/StackNixpkgs.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { stackTitle } from "#lib/stacks.ts";
  import { missingVariables } from "#lib/variables.ts";

  const name = $derived(page.params.name ?? "");
  const client = useQueryClient();
  const stack = createQuery(() => stackQuery(name));
  let resealing = $state(false);
  let actionError = $state<{ stack: string; message: string } | null>(null);
  const error = $derived(actionError?.stack === name ? actionError.message : "");

  const path = () => ({ params: { path: { name } } });
  const refresh = () => markStale(client);
  const setError = (e: unknown) => (actionError = { stack: name, message: describe(e) });

  const autostart = createMutation(() => ({
    mutationFn: (on: boolean) => call<Stack>(api.PATCH("/stacks/{name}", { ...path(), body: { autostart: on } })),
    onMutate: () => (actionError = null),
    onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
    onError: setError,
    onSettled: refresh,
  }));
  const quiet = createMutation(() => ({
    mutationFn: (v: Stack["quiet_updates"]) => call<Stack>(api.PATCH("/stacks/{name}", { ...path(), body: { quiet_updates: v } })),
    onMutate: () => (actionError = null),
    onSuccess: (s: Stack) => client.setQueryData(keys.stack(name), s),
    onError: setError,
    onSettled: refresh,
  }));

  let scrolledFor = "";
  $effect(() => {
    const hash = page.url.hash;
    if (hash !== "#runtime" || !stack.data || scrolledFor === `${name}:${hash}`) return;
    const target = document.getElementById("runtime");
    if (target) {
      scrolledFor = `${name}:${hash}`;
      target.scrollIntoView?.({ behavior: "smooth", block: "start" });
    }
  });
</script>

<svelte:head><title>Settings · {stack.data ? stackTitle(stack.data) : name} · Homelab-ngx</title></svelte:head>

<div class="max-w-4xl">
  {#if stack.error}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stack.error)}</p>
  {:else if stack.data}
    {@const s = stack.data}
    <h1 class="sr-only">{stackTitle(s)} settings</h1>
    {#if !s.variables_ready}
      {@const missing = missingVariables(s)}
      <p role="alert" class="mb-4 rounded-md bg-warn-soft px-3 py-2 text-warn">
        {#if s.variables_key_mismatch}
          The variables are sealed to another host's key.
          <button type="button" class="underline" onclick={() => (resealing = true)}>Unlock Variables</button>
        {:else if s.variables_error}
          {s.variables_error}
        {:else if missing.length}
          The stack needs values before it can update: {missing.join(", ")}.
        {:else}
          The variables could not be read. See the daemon's log.
        {/if}
      </p>
    {/if}

    <StackMappings stack={s} flat />

    <section id="runtime" aria-labelledby="runtime-h" class="mt-8 border-t border-line pt-6 scroll-mt-6">
      <h2 id="runtime-h" class="text-base md:text-lg font-semibold tracking-tight">Runtime &amp; Updates</h2>
      <p class="mt-1 text-xs text-muted">Startup behavior, automatic updates, and NixOS package channel.</p>

      {#if error}
        <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
      {/if}

      <div class="mt-4 rounded-lg border border-line bg-surface divide-y divide-line px-4">
        <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 py-3.5">
          <Help label="Autostart">Automatically starts the stack when the host boots.</Help>
          <Switch checked={s.autostart} label="Autostart" disabled={autostart.isPending} onChange={(on) => autostart.mutate(on)} />
        </div>

        <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 py-3.5">
          <Help label="Quiet Updates">Dependency-only updates, at night, at most weekly.</Help>
          <select
            id="quiet-updates"
            aria-label="Quiet Updates"
            class="input w-auto sm:w-56"
            disabled={quiet.isPending}
            value={s.quiet_updates}
            onchange={(e) => quiet.mutate(e.currentTarget.value as Stack["quiet_updates"])}
          >
            <option value="default">Host setting</option>
            <option value="on">On</option>
            <option value="off">Off</option>
          </select>
        </div>

        <div class="py-3.5">
          <StackNixpkgs stack={s} flat />
        </div>
      </div>
    </section>

    {#if resealing}<ResealVariablesDialog stack={s} onClose={() => (resealing = false)} />{/if}
  {:else}
    <p class="text-muted">Loading…</p>
  {/if}
</div>
