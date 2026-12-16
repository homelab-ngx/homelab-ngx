<script lang="ts">
  import { QueryClient, QueryClientProvider } from "@tanstack/svelte-query";
  import DeleteSubvolumeDialog from "./DeleteSubvolumeDialog.svelte";

  let { onClose }: { onClose: () => void } = $props();
  const client = new QueryClient();
</script>

<QueryClientProvider {client}>
  <DeleteSubvolumeDialog path="/pool/media" {onClose} />
</QueryClientProvider>
