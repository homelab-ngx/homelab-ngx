<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import { Tooltip } from "bits-ui";
  import StoragePage from "./+page.svelte";

  let { client }: { client: QueryClient } = $props();
</script>

<QueryClientProvider {client}>
  <Tooltip.Provider>
    <StoragePage />
  </Tooltip.Provider>
</QueryClientProvider>
