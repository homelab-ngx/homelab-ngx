<script lang="ts">
  import NetworkCard from "#lib/components/host/NetworkCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="LAN"
  section={(s) => s.network}
>
  {#snippet card(p)}<NetworkCard {...p} />{/snippet}
</HostSettingsPage>
