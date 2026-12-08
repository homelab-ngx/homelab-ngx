<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { page } from "$app/state";
  import { describe } from "#lib/api/client.ts";
  import { stackQuery } from "#lib/api/queries.ts";
  import ResealVariablesDialog from "#lib/components/ResealVariablesDialog.svelte";
  import StackMappings from "#lib/components/StackMappings.svelte";
  import StackNixpkgs from "#lib/components/StackNixpkgs.svelte";
  import { stackTitle } from "#lib/stacks.ts";
  import { missingVariables } from "#lib/variables.ts";

  const name = $derived(page.params.name ?? "");
  const stack = createQuery(() => stackQuery(name));
  let resealing = $state(false);
</script>

<svelte:head><title>Settings · {stack.data ? stackTitle(stack.data) : name} · Homelab-ngx</title></svelte:head>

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
  <StackMappings stack={s} />
  <div class="card mt-4">
    <StackNixpkgs stack={s} />
  </div>
  {#if resealing}<ResealVariablesDialog stack={s} onClose={() => (resealing = false)} />{/if}
{:else}
  <p class="text-muted">Loading…</p>
{/if}
