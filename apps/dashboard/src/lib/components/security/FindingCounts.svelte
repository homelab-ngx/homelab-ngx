<script lang="ts">
  import type { SecurityAuditItem } from "#lib/api/client.ts";
  import { severityCounts } from "#lib/security.ts";

  interface Props {
    counts: SecurityAuditItem["counts"];
  }
  let { counts }: Props = $props();
  const parts = $derived(severityCounts(counts));
</script>

<!-- The findings by severity, most severe first: "2 high, 1 low". -->
{#if parts.length}{parts.map((p) => `${p.count} ${p.severity}`).join(", ")}{:else}No findings{/if}
