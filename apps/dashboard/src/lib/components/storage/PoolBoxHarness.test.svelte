<script lang="ts">
  import { Tooltip } from "bits-ui";
  import type { ComponentProps } from "svelte";
  import PoolBox from "./PoolBox.svelte";

  let props: ComponentProps<typeof PoolBox> = $props();
</script>

<Tooltip.Provider>
  <PoolBox {...props} />
</Tooltip.Provider>
