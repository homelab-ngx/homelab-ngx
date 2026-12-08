<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { ServiceInfo, Stack } from "../api/client.ts";
  import { setStackCalls, type StackCalls } from "../check-session.svelte.ts";
  import ServicesTable from "./ServicesTable.svelte";

  let { client, calls, stack, services }: { client: QueryClient; calls: StackCalls; stack: Stack; services: ServiceInfo[] } = $props();
  // svelte-ignore state_referenced_locally
  setStackCalls(calls);
</script>

<QueryClientProvider {client}>
  <ServicesTable {stack} {services} />
</QueryClientProvider>
