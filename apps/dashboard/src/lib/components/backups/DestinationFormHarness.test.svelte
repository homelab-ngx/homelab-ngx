<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { ComponentProps } from "svelte";
  import DestinationForm from "./DestinationForm.svelte";

  let { client, ...rest }: { client: QueryClient } & ComponentProps<typeof DestinationForm> = $props();
</script>

<QueryClientProvider {client}>
  <DestinationForm {...rest} />
</QueryClientProvider>
