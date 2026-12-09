<script lang="ts">
  import { QueryClient, QueryClientProvider } from "@tanstack/svelte-query";
  import type { ServiceInfo, Stack } from "#lib/api/client.ts";
  import StacksTable from "./StacksTable.svelte";

  interface Props {
    client: QueryClient;
    stacks: Stack[];
    services: ServiceInfo[];
  }
  let { client, stacks, services }: Props = $props();
</script>

<QueryClientProvider {client}>
  <StacksTable {stacks} {services} />
</QueryClientProvider>
