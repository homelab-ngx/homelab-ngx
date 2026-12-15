<script lang="ts">
  import { markStale, poll } from "#lib/api/queries.ts";
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import ChannelForm from "#lib/components/ChannelForm.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import { stamp } from "#lib/format.ts";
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

<svelte:head><title>Notifications · Settings · Homelab-ngx</title></svelte:head>

<p class="text-muted"><a class="link" href="/settings">Settings</a> /</p>
<h1 class="mt-1 text-xl font-semibold">
  <Help label="Notifications">
    Where notifications are delivered when something needs attention. The bell in the header shows open problems and history.
  </Help>
</h1>

<div class="mt-5 grid max-w-4xl gap-4">
  {#if failing.length > 0}
    <section class="card" aria-labelledby="failing-h">
      <h2 id="failing-h" class="font-semibold">Failing Channels</h2>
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
    </section>
  {/if}

  <section class="card" aria-labelledby="channels-h">
    <div class="flex flex-wrap items-baseline gap-2">
      <h2 id="channels-h" class="min-w-0 flex-1 font-semibold">
        <Help label="Channels">Each enabled channel receives notifications allowed by its filter. Open problems and resolutions always deliver. Failing channels appear above.</Help>
      </h2>
      <button type="button" class="btn btn-primary" onclick={() => (form = { channel: null })}>Add Channel</button>
    </div>
    {#if channels.error}
      <p class="mt-1 text-bad">{describe(channels.error)}</p>
    {:else if channels.data && chans.length === 0}
      <p class="mt-1 text-muted">No notification channels configured. Notifications appear only in the tray.</p>
    {:else if chans.length > 0}
      <table class="mt-2 w-full border-collapse text-left max-sm:block">
        <thead class="max-sm:hidden">
          <tr class="border-b border-line">
            <th scope="col" class="label py-1.5 pr-3">Name</th>
            <th scope="col" class="label py-1.5 pr-3">Kind</th>
            <th scope="col" class="label py-1.5 pr-3">Destination</th>
            <th scope="col" class="label py-1.5 pr-3">Sends</th>
            <th scope="col" class="label py-1.5 pr-3">Muted</th>
            <th scope="col" class="label py-1.5 pr-3">State</th>
            <th scope="col" class="py-1.5"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody class="max-sm:block max-sm:divide-y max-sm:divide-line">
          {#each chans as c (c.id)}
            {@const t = tests[c.id]}
            {@const st = channelState(c, !!snapshot.data?.failing_channels[c.name], t)}
            {@const filter = channelFilter(c)}
            {@const where = channelWhere(c)}
            <tr
              class="border-b border-line align-middle last:border-0 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:items-center max-sm:gap-x-2 max-sm:gap-y-1 max-sm:border-0 max-sm:py-2.5"
            >
              <td class="max-w-40 py-1.5 pr-3 max-sm:col-start-1 max-sm:row-start-1 max-sm:max-w-none max-sm:p-0">
                <span class="block truncate" title={c.name}>{c.name}</span>
                {#if t && t !== "running" && !t.ok}<span class="block text-xs break-words text-bad">{t.error}</span>{/if}
              </td>
              <td class="py-1.5 pr-3 text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                <span class="label sm:hidden">Kind</span><span>{KIND_LABEL[c.kind]}</span>
              </td>
              <td class="max-w-56 py-1.5 pr-3 text-muted max-sm:col-span-full max-sm:grid max-sm:max-w-none max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                <span class="label sm:hidden">Destination</span><span class="block truncate" title={where}>{where}</span>
              </td>
              <td class="py-1.5 pr-3 text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                <span class="label sm:hidden">Sends</span><span>{filter.alertsOnly ? "Warnings and errors" : "All notifications"}</span>
              </td>
              <td class="py-1.5 pr-3 text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                <span class="label sm:hidden">Muted</span><span>{filter.muted.length ? filter.muted.join(", ") : "None muted"}</span>
              </td>
              <td class="py-1.5 pr-3 whitespace-nowrap max-sm:col-start-2 max-sm:row-start-1 max-sm:p-0">
                <Pill tone={st.tone}>{st.label}</Pill>
              </td>
              <td class="py-1.5 text-right whitespace-nowrap max-sm:col-span-full max-sm:p-0 max-sm:text-left">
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
    {/if}
    {#if actionError}<p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError}</p>{/if}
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
