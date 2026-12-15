<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { PowerAction } from "#lib/power.ts";
  import PowerDialog from "./PowerDialog.svelte";

  let { client, action, onClose }: { client: QueryClient; action: PowerAction; onClose: () => void } = $props();
</script>

<QueryClientProvider {client}>
  <PowerDialog {action} {onClose} />
</QueryClientProvider>
