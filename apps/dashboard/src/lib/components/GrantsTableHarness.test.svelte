<script lang="ts">
  import GrantsTable, { type GrantRow } from "./GrantsTable.svelte";

  interface Props {
    rows: readonly GrantRow[];
    mode: "select" | "manage";
    disabled?: boolean;
    onToggle?: (row: GrantRow, approved: boolean) => void;
  }
  let { rows, mode, disabled = false, onToggle }: Props = $props();
</script>

<GrantsTable {rows} {mode} {disabled} {onToggle} />
