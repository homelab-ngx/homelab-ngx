<script lang="ts">
  import DomainCard from "#lib/components/host/DomainCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="Domain"
  help="Domains served by this host, each with its own wildcard certificate. The primary domain serves the dashboard and stack routes."
  section={(s) => s.domain}
>
  {#snippet card(p)}<DomainCard {...p} />{/snippet}
</HostSettingsPage>
