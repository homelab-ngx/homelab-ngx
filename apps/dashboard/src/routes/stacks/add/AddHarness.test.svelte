<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import { setStackCalls, type StackCalls } from "#lib/check-session.svelte.ts";
  import AddPage from "./+page.svelte";

  let { client, calls }: { client: QueryClient; calls: StackCalls } = $props();

  // The page takes its daemon calls from context, so a parent sets the fake.
  // svelte-ignore state_referenced_locally
  setStackCalls(calls);
</script>

<QueryClientProvider {client}>
  <AddPage />
</QueryClientProvider>
