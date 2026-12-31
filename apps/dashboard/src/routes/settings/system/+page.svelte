<script lang="ts">
  import { page } from "$app/state";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe } from "#lib/api/client.ts";
  import { fetchAssistant, keys, markStale, poll } from "#lib/api/queries.ts";
  import { session } from "#lib/auth.svelte.ts";
  import AssistantForm from "#lib/components/AssistantForm.svelte";
  import PasswordForm from "#lib/components/PasswordForm.svelte";
  import PowerDialog from "#lib/components/PowerDialog.svelte";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import BasicsCard from "#lib/components/host/BasicsCard.svelte";
  import ClockCard from "#lib/components/host/ClockCard.svelte";
  import ConsoleCard from "#lib/components/host/ConsoleCard.svelte";
  import NotificationsSettings from "#lib/components/settings/NotificationsSettings.svelte";
  import SegmentedControl from "#lib/components/settings/SegmentedControl.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import { clockTime } from "#lib/format.ts";
  import { fetchHostSettings, hostKeys, type HostSettings } from "#lib/host.ts";
  import { fetchPower, powerKey, type PowerAction } from "#lib/power.ts";

  const client = useQueryClient();

  const host = createQuery(() => ({
    queryKey: hostKeys.settings,
    queryFn: fetchHostSettings,
    refetchInterval: (q: { state: { data?: HostSettings } }) => (q.state.data?.time_sync?.syncing ? poll.live : false),
  }));
  const h = $derived(host.data);
  const readOnly = $derived(h?.managed === "nixos");
  function onHostSaved(next: HostSettings) {
    client.setQueryData(hostKeys.settings, next);
    void markStale(client, "settings");
  }

  const assistant = createQuery(() => ({ queryKey: keys.assistant, queryFn: fetchAssistant }));

  let scrolledFor = "";
  $effect(() => {
    const hash = page.url.hash.slice(1);
    if (!hash || (!h && !assistant.data) || scrolledFor === hash) return;
    const target = document.getElementById(hash);
    if (target) {
      scrolledFor = hash;
      target.scrollIntoView?.({ block: "start" });
    }
  });

  let passwordOpen = $state(false);
  let passwordChanged = $state(false);
  let signingOut = $state(false);
  let signOutError = $state("");
  async function signOut() {
    if (signingOut) return;
    signingOut = true;
    signOutError = "";
    try {
      await session.signOut();
    } catch (e) {
      signOutError = describe(e);
    } finally {
      signingOut = false;
    }
  }

  type Theme = "system" | "light" | "dark";
  const readTheme = (): Theme => {
    try {
      return (localStorage.getItem("theme") as Theme | null) ?? "system";
    } catch {
      return "system";
    }
  };
  let theme = $state<Theme>(readTheme());

  function setTheme(t: Theme) {
    theme = t;
    try {
      localStorage.setItem("theme", t);
    } catch {
      // A private window: the choice lasts for this page only.
    }
    const dark = t === "dark" || (t === "system" && matchMedia("(prefers-color-scheme: dark)").matches);
    document.documentElement.classList.toggle("dark", dark);
  }

  const power = createQuery(() => ({ queryKey: powerKey, queryFn: fetchPower, refetchInterval: poll.normal }));
  const scheduled = $derived(power.data?.scheduled);
  const deferred = $derived(power.data?.deferred);
  let action = $state<PowerAction | null>(null);
  let powerError = $state("");
  const cancel = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/system/power/scheduled")),
    onMutate: () => (powerError = ""),
    onError: (e: unknown) => (powerError = `Cancel: ${describe(e)}`),
    onSettled: () => markStale(client, "power"),
  }));
  const cancelDeferred = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/system/power/deferred")),
    onMutate: () => (powerError = ""),
    onError: (e: unknown) => (powerError = `Cancel: ${describe(e)}`),
    onSettled: () => markStale(client, "power"),
  }));
</script>

<SettingsHead title="General" />

{#if host.error}
  <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(host.error)}</p>
{:else if h}
  <AppliedStatus settings={h} />
{/if}

<div class="mt-6 divide-y divide-line">
  {#if h}
    <!-- Keyed by the stored section: an Apply mounts the card afresh on the new values. -->
    {#key JSON.stringify([h.host.hostname, h.host.timezone])}
      <BasicsCard anchor="host" class="scroll-mt-16 py-8 first:pt-0" settings={h} {readOnly} onSaved={onHostSaved} />
    {/key}
  {:else if !host.error}
    <p class="scroll-mt-16 py-8 first:pt-0 text-muted">Loading…</p>
  {/if}

  <SettingsSection anchor="account" title="Account" description="Browser theme, dashboard password, and session sign-out." class="scroll-mt-16 py-8">
    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <SettingsRow label="Theme" description="Used on this browser.">
        {#snippet control()}
          <SegmentedControl
            label="Theme"
            value={theme}
            options={[
              { value: "system", label: "System" },
              { value: "light", label: "Light" },
              { value: "dark", label: "Dark" },
            ]}
            onChange={(v) => setTheme(v as Theme)}
          />
        {/snippet}
      </SettingsRow>
      <SettingsRow label="Dashboard Password" description="Change the password used to sign in to this dashboard.">
        {#snippet control()}
          <button
            type="button"
            class="btn"
            onclick={() => {
              passwordChanged = false;
              passwordOpen = true;
            }}
          >
            Change Password
          </button>
        {/snippet}
      </SettingsRow>
      <SettingsRow label="Session" description="Sign out of the dashboard on this browser.">
        {#snippet control()}
          <button type="button" class="btn" disabled={signingOut} onclick={signOut}>
            {signingOut ? "Signing out…" : "Sign Out"}
          </button>
        {/snippet}
      </SettingsRow>
    </div>

    {#if passwordChanged}
      <p role="status" class="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-md bg-ok-soft px-3 py-2 text-ok">
        <span>Password changed. Other browsers have been signed out.</span>
        <button type="button" class="btn btn-sm" onclick={() => (passwordChanged = false)}>Dismiss</button>
      </p>
    {/if}
    {#if signOutError}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{signOutError}</p>{/if}
  </SettingsSection>

  {#if h}
    {#key JSON.stringify(h.time)}
      <ClockCard anchor="clock" class="scroll-mt-16 py-8" settings={h} {readOnly} onSaved={onHostSaved} />
    {/key}

    {#key JSON.stringify(h.console)}
      <ConsoleCard anchor="console" class="scroll-mt-16 py-8" settings={h} {readOnly} onSaved={onHostSaved} />
    {/key}
  {/if}

  <NotificationsSettings settings={h} {readOnly} onSaved={onHostSaved} />

  {#if assistant.error}
    <SettingsSection
      anchor="assistant"
      title="Assistant"
      description="Optional language model for the stack editor, log questions, and security audits."
      class="scroll-mt-16 py-8"
    >
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(assistant.error)}</p>
    </SettingsSection>
  {:else if assistant.data}
    <AssistantForm current={assistant.data} class="scroll-mt-16 py-8" />
  {:else}
    <SettingsSection
      anchor="assistant"
      title="Assistant"
      description="Optional language model for the stack editor, log questions, and security audits."
      class="scroll-mt-16 py-8"
    >
      <p class="text-muted">Loading…</p>
    </SettingsSection>
  {/if}

  <SettingsSection
    anchor="power"
    title="Power Actions"
    description="Stop running stacks cleanly, unmount arrays, and reboot or shut down the host."
    class="scroll-mt-16 py-8 last:pb-0"
  >
    {#if powerError}<p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{powerError}</p>{/if}
    {#if deferred}
      <p role="status" class="mb-3 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
        <span class="grow">
          {deferred.action === "reboot" ? "Waiting to Reboot" : "Waiting to Shut Down"}
          {#if deferred.wait?.detail}: {deferred.wait.detail}{/if}
        </span>
        <a href="/jobs" class="btn btn-sm">View Jobs</a>
        <button type="button" class="btn btn-sm" disabled={cancelDeferred.isPending} onclick={() => cancelDeferred.mutate()}>{deferred.action === "reboot" ? "Cancel Reboot" : "Cancel Shutdown"}</button>
      </p>
    {/if}
    {#if scheduled}
      <p role="status" class="mb-3 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-core-soft px-3 py-2 text-core">
        <span class="grow">{scheduled.action === "reboot" ? "Scheduled Reboot" : "Scheduled Shutdown"} <span class="tabular-nums">{clockTime(scheduled.at)}</span></span>
        <button type="button" class="btn btn-sm" disabled={cancel.isPending} onclick={() => cancel.mutate()}>{scheduled.action === "reboot" ? "Cancel Reboot" : "Cancel Shutdown"}</button>
      </p>
    {/if}
    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <SettingsRow label="Reboot Host" description="Stops all stacks and restarts the machine.">
        {#snippet control()}
          <button type="button" class="btn" onclick={() => (action = "reboot")}>Reboot Host</button>
        {/snippet}
      </SettingsRow>
      <SettingsRow label="Shut Down Host" description="Stops all stacks and powers off the machine.">
        {#snippet control()}
          <button type="button" class="btn btn-danger" onclick={() => (action = "poweroff")}>Shut Down Host</button>
        {/snippet}
      </SettingsRow>
    </div>
  </SettingsSection>
</div>

<PasswordForm open={passwordOpen} onOpenChange={(o) => (passwordOpen = o)} onSaved={() => (passwordChanged = true)} />
{#if action}<PowerDialog {action} onClose={() => (action = null)} />{/if}
