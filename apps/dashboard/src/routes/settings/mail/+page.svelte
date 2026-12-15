<script lang="ts">
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
  import MailCard from "#lib/components/host/MailCard.svelte";
</script>

<HostSettingsPage
  title="Mail Relay"
  section={(s) => s.smtp}
>
  {#snippet card(p)}<MailCard {...p} />{/snippet}
</HostSettingsPage>
