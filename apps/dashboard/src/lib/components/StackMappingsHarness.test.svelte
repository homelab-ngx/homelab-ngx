<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "../api/client.ts";
  import StackMappings from "./StackMappings.svelte";

  let { client, stack, flat = false }: { client: QueryClient; stack: Stack; flat?: boolean } = $props();
</script>

<QueryClientProvider {client}>
  <StackMappings {stack} {flat} />
</QueryClientProvider>
