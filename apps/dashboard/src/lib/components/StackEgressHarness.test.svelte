<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "#lib/api/client.ts";
  import StackEgress from "./StackEgress.svelte";

  let { client, stack }: { client: QueryClient; stack: Stack } = $props();
</script>

<QueryClientProvider {client}>
  <StackEgress {stack} />
</QueryClientProvider>
