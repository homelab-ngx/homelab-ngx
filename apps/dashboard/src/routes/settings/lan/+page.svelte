<script lang="ts">
  import { page } from "$app/state";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { describe } from "#lib/api/client.ts";
  import { markStale } from "#lib/api/queries.ts";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import FirewallCard from "#lib/components/host/FirewallCard.svelte";
  import NetworkCard from "#lib/components/host/NetworkCard.svelte";
  import SshCard from "#lib/components/host/SshCard.svelte";
  import StackKeysCard from "#lib/components/host/StackKeysCard.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import { fetchHostSettings, hostKeys, type HostSettings } from "#lib/host.ts";

  const client = useQueryClient();
  const settings = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
  }));
  const s = $derived(settings.data);
  const readOnly = $derived(s?.managed === "nixos");

  let scrolledFor = "";
  $effect(() => {
    const hash = page.url.hash.slice(1);
    if (!hash || !s || scrolledFor === hash) return;
    const target = document.getElementById(hash);
    if (target) {
      scrolledFor = hash;
      target.scrollIntoView?.({ block: "start" });
    }
  });

  function onSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "settings");
  }
</script>

<SettingsHead title="LAN & Firewall" />

{#if settings.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
{:else if s}
  <AppliedStatus settings={s} />

  <div class="mt-6 divide-y divide-line">
    <section id="lan" class="scroll-mt-16 pb-8">
      {#key JSON.stringify(s.network)}
        <NetworkCard settings={s} {readOnly} {onSaved} />
      {/key}
    </section>

    <section id="firewall" class="scroll-mt-16 py-8">
      {#key JSON.stringify(s.firewall)}
        <FirewallCard settings={s} {readOnly} {onSaved} />
      {/key}
    </section>

    <section id="ssh" class="scroll-mt-16 py-8">
      {#key JSON.stringify(s.host.ssh_keys)}
        <SshCard settings={s} {readOnly} {onSaved} />
      {/key}
    </section>

    <section id="stack-keys" class="scroll-mt-16 pt-8" aria-labelledby="stack-keys-h">
      <StackKeysCard />
    </section>
  </div>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}
