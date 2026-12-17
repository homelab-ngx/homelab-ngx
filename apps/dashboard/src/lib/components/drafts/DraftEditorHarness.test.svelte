<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import { Tooltip } from "bits-ui";
  import type { Draft } from "#lib/api/client.ts";
  import DraftEditor from "./DraftEditor.svelte";

  let { client, draft, embedded = false }: { client: QueryClient; draft: Draft; embedded?: boolean } = $props();
</script>

<QueryClientProvider {client}>
  <Tooltip.Provider delayDuration={250}>
    <DraftEditor {draft} {embedded} />
  </Tooltip.Provider>
</QueryClientProvider>
