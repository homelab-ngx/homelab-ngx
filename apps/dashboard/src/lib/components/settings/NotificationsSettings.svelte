<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import { markStale, poll } from "#lib/api/queries.ts";
  import ChannelForm from "#lib/components/ChannelForm.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu from "#lib/components/RowMenu.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import MailCard from "#lib/components/host/MailCard.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import { stamp } from "#lib/format.ts";
  import type { HostSettings } from "#lib/host.ts";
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

  interface Props {
    settings?: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { settings, readOnly, onSaved }: Props = $props();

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
  let toggling = $state<Record<number, boolean>>({});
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
  async function toggle(c: Channel, on: boolean) {
    toggling[c.id] = true;
    try {
      await act(() => call(api.PUT("/notification-channels/{id}", { ...at(c.id), body: { ...channelInput(channelDraft(c)), enabled: on } })));
    } finally {
      toggling[c.id] = false;
    }
  }
</script>

<SettingsSection
  anchor="notifications"
  title="Notifications"
  description="External channels that receive host notifications."
  class="scroll-mt-16 py-8"
>
  {#snippet actions()}
    <button type="button" class="btn btn-primary" onclick={() => (form = { channel: null })}>Add Channel</button>
  {/snippet}

  <div id="channels" class="scroll-mt-16 space-y-4">
    {#if failing.length > 0}
      <div role="alert" class="rounded-lg border border-bad/40 bg-bad-soft p-4 text-bad" aria-labelledby="failing-h">
        <h3 id="failing-h" class="font-semibold">Failing Channels</h3>
        <ul class="mt-2 flex flex-col divide-y divide-bad/20">
          {#each failing as f (f.name)}
            <li class="py-1.5 first:pt-0 last:pb-0">
              <span class="flex flex-wrap items-baseline gap-x-2">
                <Pill tone="bad">Failing</Pill>
                <span class="font-medium">{f.name}</span>
              </span>
              <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
                <dt class="opacity-80">Since</dt>
                <dd>{stamp(f.since)}</dd>
                {#if f.error}
                  <dt class="opacity-80">Error</dt>
                  <dd class="break-words">{f.error}</dd>
                {/if}
              </dl>
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    {#if channels.error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(channels.error)}</p>
    {:else if channels.data && chans.length === 0}
      <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No notification channels configured. Notifications appear only in the tray.</p>
    {:else if chans.length > 0}
      <div class="relative overflow-x-auto rounded-lg border border-line bg-surface">
        <table class="w-full table-fixed border-collapse text-left max-sm:block">
          <thead class="max-sm:hidden">
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-2">Name</th>
              <th scope="col" class="label w-44 px-3 py-2">Destination</th>
              <th scope="col" class="label w-24 px-3 py-2">State</th>
              <th scope="col" class="w-52 px-3 py-2"><span class="sr-only">Actions</span></th>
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
                <td class="px-3 py-2.5 max-sm:col-start-1 max-sm:row-start-1 max-sm:p-0">
                  <span class="block truncate font-medium" title={c.name}>{c.name}</span>
                  {#if t && t !== "running" && !t.ok}<span class="block text-xs break-words text-bad">{t.error}</span>{/if}
                  <dl class="mt-1 flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-xs text-muted">
                    <div class="flex items-baseline gap-1">
                      <dt>Kind</dt>
                      <dd>{KIND_LABEL[c.kind]}</dd>
                    </div>
                    <div class="flex items-baseline gap-1">
                      <dt>Sends</dt>
                      <dd>{filter.alertsOnly ? "Warnings and errors" : "All notifications"}</dd>
                    </div>
                    <div class="flex items-baseline gap-1">
                      <dt>Muted</dt>
                      <dd>{filter.muted.length ? filter.muted.join(", ") : "None"}</dd>
                    </div>
                  </dl>
                </td>
                <td class="px-3 py-2.5 text-muted max-sm:col-span-full max-sm:row-start-2 max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0 max-sm:text-xs">
                  <span class="label sm:hidden">Destination</span>
                  <span class="block truncate" title={where}>{where}</span>
                </td>
                <td class="whitespace-nowrap px-3 py-2.5 max-sm:col-start-2 max-sm:row-start-1 max-sm:p-0">
                  <Pill tone={st.tone}>{st.label}</Pill>
                </td>
                <td class="px-3 py-2.5 text-right whitespace-nowrap max-sm:col-span-full max-sm:row-start-3 max-sm:p-0 max-sm:text-left">
                  <span class="inline-flex flex-wrap items-center justify-end gap-2 max-sm:justify-start">
                    <Switch checked={c.enabled} label="Enable {c.name}" disabled={!!toggling[c.id]} onChange={(on) => toggle(c, on)} />
                    <button type="button" class="btn btn-sm" disabled={t === "running"} onclick={() => test(c)}>Send Test</button>
                    <RowMenu
                      name={c.name}
                      items={[
                        { label: "Edit Channel", onSelect: () => (form = { channel: c }) },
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
    {#if actionError}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError}</p>{/if}
  </div>
</SettingsSection>

{#if settings}
  <MailCard anchor="mail" class="scroll-mt-16 py-8" {settings} {readOnly} onSaved={onSaved} />
{/if}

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
