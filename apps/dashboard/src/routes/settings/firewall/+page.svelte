<script lang="ts">
  import FirewallCard from "#lib/components/host/FirewallCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="Firewall"
  section={(s) => s.firewall}
>
  {#snippet card(p)}<FirewallCard {...p} />{/snippet}
</HostSettingsPage>
