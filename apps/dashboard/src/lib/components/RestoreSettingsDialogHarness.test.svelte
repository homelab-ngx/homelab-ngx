<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import RestoreSettingsDialog from "./RestoreSettingsDialog.svelte";
  import type { BrowseSnapshotDetail } from "#lib/backups.ts";

  let { client, snapshot }: { client: QueryClient; snapshot: BrowseSnapshotDetail } = $props();
</script>

<QueryClientProvider {client}>
  <RestoreSettingsDialog open destinationId={3} {snapshot} onClose={() => {}} />
</QueryClientProvider>
