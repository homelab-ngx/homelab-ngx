<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import LogViewer, { type LogUnit } from "./LogViewer.svelte";

  interface Props {
    client: QueryClient;
    units: LogUnit[];
    initial: string;
    boxed?: boolean;
  }
  let { client, units, initial, boxed = false }: Props = $props();
</script>

<QueryClientProvider {client}>
  <LogViewer {units} {initial} {boxed} />
</QueryClientProvider>
