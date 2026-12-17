<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import { Tooltip } from "bits-ui";
  import type { Schema } from "../../api/client.ts";
  import PhysicalDisksBox from "./PhysicalDisksBox.svelte";
  import PoolBox from "./PoolBox.svelte";
  import SubvolumeProfileDialog from "./SubvolumeProfileDialog.svelte";

  interface Props {
    client: QueryClient;
    pool: Schema<"Pool">;
    subvolume?: Schema<"Subvolume">;
    view?: "pool" | "disks";
    spare?: Schema<"Disk">[];
    busy?: boolean;
    onRename?: () => void;
    onRemoveDisk?: (pool: Schema<"Pool">, disk: Schema<"Disk">) => void;
    onClose?: () => void;
  }
  let {
    client,
    pool,
    subvolume,
    view = "pool",
    spare = [],
    busy = false,
    onRename = () => {},
    onRemoveDisk = () => {},
    onClose = () => {},
  }: Props = $props();
</script>

<QueryClientProvider {client}>
  <Tooltip.Provider>
    {#if subvolume}
      <SubvolumeProfileDialog {pool} {subvolume} {onClose} />
    {:else if view === "disks"}
      <PhysicalDisksBox pools={[pool]} {spare} {busy} {onRemoveDisk} onEndRemoval={() => {}} />
    {:else}
      <PoolBox
        {pool}
        folders={[]}
        {busy}
        mounting={false}
        onMount={() => {}}
        {onRename}
        onAutoMount={() => {}}
        onAddDisk={() => {}}
        onUnmount={() => {}}
        onDelete={() => {}}
        onEndRemoval={() => {}}
      />
    {/if}
  </Tooltip.Provider>
</QueryClientProvider>
