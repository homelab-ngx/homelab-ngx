<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Schema } from "../../api/client.ts";
  import CreatePoolDialog from "./CreatePoolDialog.svelte";
  import DeletePoolDialog from "./DeletePoolDialog.svelte";
  import ImportDialog from "./ImportDialog.svelte";
  import RenameArrayDialog from "./RenameArrayDialog.svelte";

  interface Props {
    client: QueryClient;
    spare?: Schema<"Disk">[];
    pool?: Schema<"Pool">;
    users?: string[];
    /** The arrays there are, for Create's mount path. */
    pools?: Pick<Schema<"Pool">, "mount_path" | "mountdir">[];
    initial?: string[];
    found?: Schema<"Found">;
    /** Renders the rename dialog for pool instead of the delete one. */
    rename?: boolean;
    onClose: () => void;
  }
  let { client, spare, pool, users = [], pools = [], initial, found, rename = false, onClose }: Props = $props();
</script>

<QueryClientProvider {client}>
  {#if found}
    <ImportDialog {found} {pools} {onClose} />
  {:else if pool && rename}
    <RenameArrayDialog {pool} {onClose} />
  {:else if pool}
    <DeletePoolDialog {pool} {users} {onClose} />
  {:else}
    <CreatePoolDialog spare={spare ?? []} {pools} {initial} {onClose} />
  {/if}
</QueryClientProvider>
