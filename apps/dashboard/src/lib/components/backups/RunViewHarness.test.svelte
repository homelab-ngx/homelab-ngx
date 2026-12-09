<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import RunView from "./RunView.svelte";

  let { client, runId }: { client: QueryClient; runId: number } = $props();
</script>

<QueryClientProvider {client}>
  <RunView {runId} />
</QueryClientProvider>
