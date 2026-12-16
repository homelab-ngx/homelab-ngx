<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import { Tooltip } from "bits-ui";
  import { setStackCalls, type StackCalls } from "#lib/check-session.svelte.ts";
  import StackLayout from "./+layout.svelte";
  import StackPage from "./+page.svelte";

  let { client, calls, showOverview = true }: { client: QueryClient; calls?: StackCalls; showOverview?: boolean } = $props();

  // svelte-ignore state_referenced_locally
  if (calls) setStackCalls(calls);
</script>

<QueryClientProvider {client}>
  <Tooltip.Provider delayDuration={250}>
    <StackLayout>
      {#if showOverview}
        <StackPage />
      {/if}
    </StackLayout>
  </Tooltip.Provider>
</QueryClientProvider>
