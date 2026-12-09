<script lang="ts">
  import { keys, markStale } from "#lib/api/queries.ts";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import StorageSettingsCard from "#lib/components/storage/StorageSettingsCard.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";

  type StorageSettings = Schema<"StorageSettings">;

  const client = useQueryClient();
  const settings = createQuery(() => ({
    queryKey: keys.storageSettings,
    queryFn: () => call<StorageSettings>(api.GET("/storage-settings")),
  }));
  function onSaved(next: StorageSettings) {
    client.setQueryData(keys.storageSettings, next);
    void markStale(client, "storageSettings");
  }
</script>

<SettingsHead title="Storage">
  {#snippet help()}
    How the host checks its Caches and Pools. The arrays themselves are on <a class="link" href="/storage">Storage</a>.
  {/snippet}
</SettingsHead>

{#if settings.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
{:else if settings.data}
  <div class="mt-5 max-w-4xl">
    {#key JSON.stringify(settings.data)}<StorageSettingsCard settings={settings.data} {onSaved} />{/key}
  </div>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}
