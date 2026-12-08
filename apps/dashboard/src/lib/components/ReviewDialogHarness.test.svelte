<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Stack } from "../api/client.ts";
  import { setStackCalls, type StackCalls } from "../check-session.svelte.ts";
  import ReviewDialog from "./ReviewDialog.svelte";

  let { client, calls, stack, onClose }: { client: QueryClient; calls: StackCalls; stack: Stack | null; onClose: () => void } = $props();
  // svelte-ignore state_referenced_locally
  setStackCalls(calls);
</script>

<QueryClientProvider {client}>
  <ReviewDialog {stack} {onClose} />
</QueryClientProvider>
