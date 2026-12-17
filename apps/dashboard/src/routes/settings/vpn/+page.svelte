<script lang="ts">
  import { page } from "$app/state";
  import { ChevronDown } from "@lucide/svelte";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { DropdownMenu } from "bits-ui";
  import { api, call, describe } from "#lib/api/client.ts";
  import { markStale, poll, reread } from "#lib/api/queries.ts";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import TailscaleCard from "#lib/components/host/TailscaleCard.svelte";
  import TailscaleDevices from "#lib/components/host/TailscaleDevices.svelte";
  import VpnCard from "#lib/components/host/VpnCard.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import {
    fetchHostSettings,
    fetchTailscale,
    hostKeys,
    tailscaleNeedsPoll,
    tailscalePending,
    tailscaleState,
    type HostSettings,
    type TailscaleLoginInput,
    type TailscaleStatus,
  } from "#lib/host.ts";

  const client = useQueryClient();

  const settings = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
    // Dynamic DNS reports its first check a moment after it is turned on.
    refetchInterval: (q: { state: { data?: HostSettings } }) => (q.state.data?.ddns.enabled && !q.state.data.ddns.status ? poll.live : false),
  }));
  const s = $derived(settings.data);
  const readOnly = $derived(s?.managed === "nixos");

  const status = createQuery(() => ({
    queryKey: hostKeys.tailscale,
    queryFn: fetchTailscale,
    refetchInterval: (q: { state: { data?: TailscaleStatus } }) => tailscaleNeedsPoll(q.state.data),
  }));
  const st = $derived(status.data);
  const mark = $derived(tailscaleState(st));
  const pending = $derived(tailscalePending(st));
  const pendingItems = $derived(
    pending.device
      ? ["this device"]
      : [
          ...(pending.routes > 0 ? [`${pending.routes} ${pending.routes === 1 ? "subnet" : "subnets"}`] : []),
          ...(pending.exitNode ? ["exit node"] : []),
        ],
  );
  const loggedIn = $derived(
    st !== undefined && (st.state === "running" || st.state === "needs-approval" || st.state === "stopped" || st.state === "expired"),
  );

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

  function onHostSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "settings");
  }

  let loginPending = $state(false);
  let loginError = $state("");
  let confirmLogout = $state(false);

  async function runLogin(input: TailscaleLoginInput): Promise<boolean> {
    loginPending = true;
    loginError = "";
    try {
      const next = await call<TailscaleStatus>(api.POST("/host-settings/tailscale/login", { body: input }));
      client.setQueryData(hostKeys.tailscale, next);
      await markStale(client, "hostSettings");
      return true;
    } catch (e) {
      loginError = describe(e);
      return false;
    } finally {
      loginPending = false;
    }
  }

  async function runLogout() {
    loginPending = true;
    loginError = "";
    try {
      const next = await call<TailscaleStatus>(api.POST("/host-settings/tailscale/logout"));
      client.setQueryData(hostKeys.tailscale, next);
      await markStale(client, "settings");
    } catch (e) {
      loginError = describe(e);
    } finally {
      loginPending = false;
      confirmLogout = false;
    }
  }
</script>

<SettingsHead title="VPN & Tailscale" />

{#if settings.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(settings.error)}</p>
{:else if s}
  <AppliedStatus settings={s} />

  <div class="mt-6 divide-y divide-line">
    <section id="tailscale" class="scroll-mt-16 pb-8">
      {#key JSON.stringify(s.tailscale)}
        <TailscaleCard
          settings={s}
          {readOnly}
          onSaved={(next) => {
            onHostSaved(next);
            void reread(client, hostKeys.tailscale);
          }}
          status={st}
          {loginPending}
          {loginError}
          onLogin={runLogin}
        >
          {#snippet headerStatus()}
            <Pill tone={mark.tone}>{mark.word}</Pill>
          {/snippet}
          {#snippet headerActions()}
            {#if loggedIn && (!readOnly || st?.admin_url)}
              <DropdownMenu.Root>
                <DropdownMenu.Trigger class="btn">
                  More
                  <ChevronDown class="size-3.5 text-muted" aria-hidden="true" />
                </DropdownMenu.Trigger>
                <DropdownMenu.Portal>
                  <DropdownMenu.Content align="end" sideOffset={6} class="z-50 min-w-44 rounded-md border border-line bg-surface p-1 shadow-lg">
                    {#if !readOnly}
                      <DropdownMenu.Item
                        disabled={loginPending}
                        onSelect={() => void runLogin({ force_reauth: true })}
                        class="cursor-default rounded-sm px-2.5 py-1.5 outline-none data-disabled:opacity-50 data-highlighted:bg-sunken"
                      >
                        Log In Again
                      </DropdownMenu.Item>
                    {/if}
                    {#if st?.admin_url}
                      <DropdownMenu.Item>
                        {#snippet child({ props })}
                          <a
                            {...props}
                            href={st.admin_url}
                            target="_blank"
                            rel="noopener noreferrer"
                            class="block rounded-sm px-2.5 py-1.5 text-fg outline-none hover:bg-sunken data-highlighted:bg-sunken"
                          >
                            Open Admin Console
                          </a>
                        {/snippet}
                      </DropdownMenu.Item>
                    {/if}
                    {#if !readOnly}
                      <DropdownMenu.Separator class="my-1 border-t border-line" />
                      <DropdownMenu.Item
                        disabled={loginPending}
                        onSelect={() => (confirmLogout = true)}
                        class="cursor-default rounded-sm px-2.5 py-1.5 text-bad outline-none data-disabled:opacity-50 data-highlighted:bg-bad-soft"
                      >
                        Log Out…
                      </DropdownMenu.Item>
                    {/if}
                  </DropdownMenu.Content>
                </DropdownMenu.Portal>
              </DropdownMenu.Root>
            {/if}
          {/snippet}
          {#snippet banner()}
            {#if pending.any && st}
              <div role="status" class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line bg-surface px-3 py-2.5">
                <div class="flex items-start gap-2">
                  <StatusMark tone="warn" class="mt-1" />
                  <div class="grid gap-0.5">
                    <span class="font-medium">Awaiting approval</span>
                    {#if pending.device}
                      <span class="text-xs text-muted">Approve this host in the tailnet admin console so devices can reach it.</span>
                    {:else}
                      <span class="text-xs text-muted">Approve {pendingItems.join(", ")} in the tailnet admin console to activate.</span>
                    {/if}
                  </div>
                </div>
                {#if st.admin_url}
                  <a class="btn btn-sm" href={st.admin_url} target="_blank" rel="noopener noreferrer">Open Admin Console</a>
                {/if}
              </div>
            {/if}
          {/snippet}
        </TailscaleCard>
      {/key}

      {#if st?.state === "running" || (st?.total_peers ?? 0) > 0}
        <div class="mt-4">
          <TailscaleDevices status={st} />
        </div>
      {/if}
    </section>

    <section id="wireguard" class="scroll-mt-16 pt-8">
      {#key JSON.stringify([s.wireguard, s.ddns.enabled, s.ddns.name])}
        <VpnCard settings={s} {readOnly} onSaved={onHostSaved} />
      {/key}
    </section>
  </div>
{:else}
  <p class="mt-4 text-muted">Loading…</p>
{/if}

<Modal open={confirmLogout} onOpenChange={(o) => (confirmLogout = o)} title="Log Out of Tailscale">
  <p>You are about to log the host out of Tailscale.</p>
  <p class="mt-2">The tailnet's devices cannot reach the host until it logs in again.</p>
  <p class="mt-2 text-muted">The subnet, exit node and DNS settings are kept.</p>
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={loginPending} onclick={() => void runLogout()}>Log Out</button>
  {/snippet}
</Modal>
