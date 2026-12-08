<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "../api/client.ts";
  import { setStackCalls, type StackCalls } from "../check-session.svelte.ts";
  import StackGrants from "./StackGrants.svelte";

  let { client, calls, stack }: { client: QueryClient; calls: StackCalls; stack: Stack } = $props();
  // svelte-ignore state_referenced_locally
  setStackCalls(calls);
</script>

<QueryClientProvider {client}>
  <StackGrants {stack} />
</QueryClientProvider>
