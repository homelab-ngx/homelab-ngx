<script lang="ts">
  import DomainCard from "#lib/components/host/DomainCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="Domain"
  section={(s) => s.domain}
>
  {#snippet card(p)}<DomainCard {...p} />{/snippet}
</HostSettingsPage>
