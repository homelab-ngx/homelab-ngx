<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Stack, StackUpdate } from "../api/client.ts";
  import OperationCard from "./OperationCard.svelte";

  let { client, stack, attempt }: { client: QueryClient; stack: Stack; attempt?: StackUpdate } = $props();
</script>

<QueryClientProvider {client}>
  <OperationCard {stack} {attempt} />
</QueryClientProvider>
