<script lang="ts">
    import VpnCard from "#lib/components/host/VpnCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="WireGuard VPN"
  section={(s) => [s.wireguard, s.ddns.enabled, s.ddns.name]}
>
  {#snippet card(p)}<VpnCard {...p} />{/snippet}
</HostSettingsPage>
