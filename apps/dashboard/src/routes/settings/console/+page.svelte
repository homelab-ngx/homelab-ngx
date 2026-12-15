<script lang="ts">
  import ConsoleCard from "#lib/components/host/ConsoleCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="Console"
  section={(s) => s.console}
>
  {#snippet card(p)}<ConsoleCard {...p} />{/snippet}
</HostSettingsPage>
