<script lang="ts">
  import ClockCard from "#lib/components/host/ClockCard.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
</script>

<HostSettingsPage
  title="Clock"
  section={(s) => s.time}
>
  {#snippet card(p)}<ClockCard {...p} />{/snippet}
</HostSettingsPage>
