<script lang="ts">
  import { page } from "$app/state";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { markStale, poll } from "#lib/api/queries.ts";
  import ChannelForm from "#lib/components/ChannelForm.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import MailCard from "#lib/components/host/MailCard.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import { stamp } from "#lib/format.ts";
  import { fetchHostSettings, hostKeys, type HostSettings } from "#lib/host.ts";
  import { liveNotifications } from "#lib/live-notifications.svelte.ts";
  import {
    channelDraft,
    channelFilter,
    channelInput,
    channelKeys,
    channelState,
    channelWhere,
    failingOf,
    KIND_LABEL,
    notificationKeys,
    type Channel,
    type Snapshot,
  } from "#lib/notifications.ts";

  const client = useQueryClient();

  const channels = createQuery(() => ({
    queryKey: channelKeys.list,
    queryFn: () => call<Channel[]>(api.GET("/notification-channels")),
  }));
  const chans = $derived(channels.data ?? []);
  // The same query as the header's bell: a channel that starts failing shows here and there.
  const snapshot = createQuery(() => ({
    queryKey: notificationKeys.snapshot,
    queryFn: () => call<Snapshot>(api.GET("/notifications")),
    refetchInterval: () => (liveNotifications.connected ? false : poll.normal),
  }));
  const failing = $derived(failingOf(snapshot.data));

  const host = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
  }));
  const h = $derived(host.data);
  const readOnly = $derived(h?.managed === "nixos");

  function onHostSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "settings");
  }

  let scrolledFor = "";
  $effect(() => {
    const hash = page.url.hash.slice(1);
    if (!hash || (!channels.data && !h) || scrolledFor === hash) return;
    const target = document.getElementById(hash);
    if (target) {
      scrolledFor = hash;
      target.scrollIntoView?.({ block: "start" });
    }
  });

  /** The channel form: a channel to edit, or null to add one. */
  let form = $state<{ channel: Channel | null } | null>(null);
  let removing = $state<Channel | null>(null);
  let actionError = $state("");
  let tests = $state<Record<number, Schema<"ChannelTest"> | "running">>({});
  const at = (id: number) => ({ params: { path: { id } } });

  async function refresh() {
    await markStale(client, "notifications");
  }
  async function act(run: () => Promise<unknown>) {
    actionError = "";
    try {
      await run();
    } catch (err) {
      actionError = describe(err);
    }
    await refresh();
  }
  async function test(c: Channel) {
    tests[c.id] = "running";
    try {
      tests[c.id] = await call(api.POST("/notification-channels/{id}/test", at(c.id)));
    } catch (err) {
      tests[c.id] = { ok: false, error: describe(err) };
    }
  }
  const toggle = (c: Channel) =>
    act(() => call(api.PUT("/notification-channels/{id}", { ...at(c.id), body: { ...channelInput(channelDraft(c)), enabled: !c.enabled } })));
</script>

<SettingsHead title="Notifications & Mail" />

<div class="mt-6 divide-y divide-line">
  <section id="channels" class="scroll-mt-16 space-y-4 pb-8" aria-labelledby="channels-h">
    {#if failing.length > 0}
      <div class="rounded-lg border border-line bg-surface p-4" aria-labelledby="failing-h">
        <h3 id="failing-h" class="font-semibold">Failing Channels</h3>
        <ul class="mt-2 flex flex-col divide-y divide-line">
          {#each failing as f (f.name)}
            <li class="py-1.5">
              <span class="flex flex-wrap items-baseline gap-x-2">
                <Pill tone="bad">Failing</Pill>
                <span>{f.name}</span>
              </span>
              <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
                <dt class="text-muted">Since</dt>
                <dd>{stamp(f.since)}</dd>
                {#if f.error}
                  <dt class="text-muted">Error</dt>
                  <dd class="break-words">{f.error}</dd>
                {/if}
              </dl>
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    <div>
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0">
          <h2 id="channels-h" class="text-base font-semibold tracking-tight md:text-lg">
            <Help label="Notification Channels">Each enabled channel receives notifications allowed by its filter. Open problems and resolutions always deliver. Failing channels appear above.</Help>
          </h2>
          <p class="mt-1 text-xs text-muted">External topics and webhooks that receive host notifications.</p>
        </div>
        <button type="button" class="btn btn-primary" onclick={() => (form = { channel: null })}>Add Channel</button>
      </div>

      {#if channels.error}
        <p class="mt-3 text-bad">{describe(channels.error)}</p>
      {:else if channels.data && chans.length === 0}
        <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No notification channels configured. Notifications appear only in the tray.</p>
      {:else if chans.length > 0}
        <div class="mt-3 overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full border-collapse text-left max-sm:block">
            <thead class="max-sm:hidden">
              <tr class="border-b border-line bg-sunken">
                <th scope="col" class="label px-3 py-2">Name</th>
                <th scope="col" class="label px-3 py-2">Kind</th>
                <th scope="col" class="label px-3 py-2">Destination</th>
                <th scope="col" class="label px-3 py-2">Sends</th>
                <th scope="col" class="label px-3 py-2">Muted</th>
                <th scope="col" class="label px-3 py-2">State</th>
                <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody class="max-sm:block max-sm:divide-y max-sm:divide-line">
              {#each chans as c (c.id)}
                {@const t = tests[c.id]}
                {@const st = channelState(c, !!snapshot.data?.failing_channels[c.name], t)}
                {@const filter = channelFilter(c)}
                {@const where = channelWhere(c)}
                <tr
                  class="border-t border-line align-middle first:border-t-0 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:items-center max-sm:gap-x-2 max-sm:gap-y-1 max-sm:border-0 max-sm:px-3 max-sm:py-2.5"
                >
                  <td class="max-w-40 px-3 py-2.5 max-sm:col-start-1 max-sm:row-start-1 max-sm:max-w-none max-sm:p-0">
                    <span class="block truncate" title={c.name}>{c.name}</span>
                    {#if t && t !== "running" && !t.ok}<span class="block text-xs break-words text-bad">{t.error}</span>{/if}
                  </td>
                  <td class="px-3 py-2.5 text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                    <span class="label sm:hidden">Kind</span><span>{KIND_LABEL[c.kind]}</span>
                  </td>
                  <td class="max-w-56 px-3 py-2.5 text-muted max-sm:col-span-full max-sm:grid max-sm:max-w-none max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                    <span class="label sm:hidden">Destination</span><span class="block truncate" title={where}>{where}</span>
                  </td>
                  <td class="px-3 py-2.5 text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                    <span class="label sm:hidden">Sends</span><span>{filter.alertsOnly ? "Warnings and errors" : "All notifications"}</span>
                  </td>
                  <td class="px-3 py-2.5 text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                    <span class="label sm:hidden">Muted</span><span>{filter.muted.length ? filter.muted.join(", ") : "None muted"}</span>
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap max-sm:col-start-2 max-sm:row-start-1 max-sm:p-0">
                    <Pill tone={st.tone}>{st.label}</Pill>
                  </td>
                  <td class="px-3 py-2.5 text-right whitespace-nowrap max-sm:col-span-full max-sm:p-0 max-sm:text-left">
                    <span class="inline-flex items-center gap-2">
                      <button type="button" class="btn btn-sm" disabled={t === "running"} onclick={() => test(c)}>Send Test</button>
                      <RowMenu
                        name={c.name}
                        items={[
                          { label: "Edit Channel", onSelect: () => (form = { channel: c }) },
                          { label: c.enabled ? "Disable" : "Enable", onSelect: () => toggle(c) },
                          { label: "Remove Channel", danger: true, onSelect: () => (removing = c) },
                        ]}
                      />
                    </span>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
      {#if actionError}<p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError}</p>{/if}
    </div>
  </section>

  <section id="mail" class="scroll-mt-16 pt-8">
    {#if host.error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(host.error)}</p>
    {:else if h}
      <div class="mb-4">
        <AppliedStatus settings={h} />
      </div>
      {#key JSON.stringify(h.smtp)}
        <MailCard settings={h} {readOnly} onSaved={onHostSaved} />
      {/key}
    {:else}
      <p class="text-muted">Loading…</p>
    {/if}
  </section>
</div>

{#if form}
  <ChannelForm
    channel={form.channel}
    onSaved={() => {
      form = null;
      refresh();
    }}
    onClose={() => (form = null)}
  />
{/if}

{#if removing}
  {@const c = removing}
  <Modal open={true} onOpenChange={(o) => !o && (removing = null)} title={`Remove Channel "${c.name}"`}
    description={`The "${c.name}" channel will be removed. Notification history will be retained.`}>
    {#snippet children()}{/snippet}
    {#snippet actions()}
      <button
        type="button"
        class="btn btn-danger"
        onclick={() => {
          removing = null;
          act(() => call(api.DELETE("/notification-channels/{id}", at(c.id))));
        }}>Remove</button
      >
    {/snippet}
  </Modal>
{/if}
