<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import { Tooltip } from "bits-ui";
  import type { Schema, Stack } from "#lib/api/client.ts";
  import StackSource from "./StackSource.svelte";

  let {
    client,
    stack,
    files,
  }: { client: QueryClient; stack: Stack; files: Schema<"StackFiles"> } = $props();
</script>

<QueryClientProvider {client}>
  <Tooltip.Provider delayDuration={250}>
    <StackSource {stack} {files} />
  </Tooltip.Provider>
</QueryClientProvider>
