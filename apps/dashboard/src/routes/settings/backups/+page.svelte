<script lang="ts">
  import { keys, markStale } from "#lib/api/queries.ts";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import BackupSettingsCard from "#lib/components/backups/BackupSettingsCard.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";

  type BackupSettings = Schema<"BackupSettings">;

  const client = useQueryClient();
  const settings = createQuery(() => ({
    queryKey: keys.backups.settings,
    queryFn: () => call<BackupSettings>(api.GET("/backup-settings")),
  }));
  function onSaved(next: BackupSettings) {
    client.setQueryData(keys.backups.settings, next);
    void markStale(client, "backupSettings");
  }
</script>

<SettingsHead title="Backup Settings" section="Backups" sectionHref="/backups" />

{#if settings.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
{:else if settings.data}
  <div class="mt-5 max-w-4xl">
    {#key JSON.stringify(settings.data)}<BackupSettingsCard settings={settings.data} {onSaved} />{/key}
  </div>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}
