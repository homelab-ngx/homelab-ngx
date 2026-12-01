<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "../api/client.ts";
  import StackLinks from "./StackLinks.svelte";

  let { client, stack, stacks }: { client: QueryClient; stack: Stack; stacks: Pick<Stack, "name" | "label">[] } = $props();
</script>

<QueryClientProvider {client}>
  <StackLinks {stack} {stacks} />
</QueryClientProvider>
