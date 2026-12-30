<script lang="ts">
  import { page } from "$app/state";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe } from "#lib/api/client.ts";
  import { fetchAssistant, keys, markStale, poll } from "#lib/api/queries.ts";
  import { session } from "#lib/auth.svelte.ts";
  import AssistantForm from "#lib/components/AssistantForm.svelte";
  import PasswordForm from "#lib/components/PasswordForm.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import PowerDialog from "#lib/components/PowerDialog.svelte";
  import AppliedStatus from "#lib/components/host/AppliedStatus.svelte";
  import BasicsCard from "#lib/components/host/BasicsCard.svelte";
  import ClockCard from "#lib/components/host/ClockCard.svelte";
  import ConsoleCard from "#lib/components/host/ConsoleCard.svelte";
  import NotificationsSettings from "#lib/components/settings/NotificationsSettings.svelte";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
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
  <section id="host" class="scroll-mt-16 pb-8">
    {#if h}
      <!-- Keyed by the stored section: an Apply mounts the card afresh on the new values. -->
      {#key JSON.stringify([h.host.hostname, h.host.timezone])}<BasicsCard settings={h} {readOnly} onSaved={onHostSaved} />{/key}
    {:else if !host.error}
      <p class="text-muted">Loading…</p>
    {/if}
  </section>

  <section id="account" class="scroll-mt-16 py-8" aria-labelledby="account-h">
    <h2 id="account-h" class="text-base font-semibold tracking-tight md:text-lg">Account</h2>
    <p class="mt-1 text-xs text-muted">Browser theme, dashboard password, and session sign-out.</p>

    <div class="mt-4 divide-y divide-line rounded-lg border border-line bg-surface">
      <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
        <span id="theme-h" class="font-medium">Theme</span>
        <span class="flex overflow-hidden rounded-md border border-line" role="radiogroup" aria-labelledby="theme-h">
          {#each ["system", "light", "dark"] as const as t (t)}
            <button
              type="button"
              role="radio"
              aria-checked={theme === t}
              class="cursor-pointer px-2.5 py-1 font-medium transition-colors not-first:border-l not-first:border-line hover:bg-sunken focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent aria-checked:bg-accent-soft aria-checked:text-accent"
              onclick={() => setTheme(t)}
            >
              {t[0]!.toUpperCase() + t.slice(1)}
            </button>
          {/each}
        </span>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3">
        <div class="min-w-0">
          <p class="font-medium">Dashboard Password</p>
          <p class="text-xs text-muted">Change the password used to sign in to this dashboard.</p>
        </div>
        <button
          type="button"
          class="btn shrink-0"
          onclick={() => {
            passwordChanged = false;
            passwordOpen = true;
          }}
        >
          Change Password
        </button>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3">
        <div class="min-w-0">
          <p class="font-medium">Session</p>
          <p class="text-xs text-muted">Sign out of the dashboard on this browser.</p>
        </div>
        <button type="button" class="btn shrink-0" disabled={signingOut} onclick={signOut}>
          {signingOut ? "Signing out…" : "Sign Out"}
        </button>
      </div>
    </div>

    {#if passwordChanged}
      <p role="status" class="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-md bg-ok-soft px-3 py-2 text-ok">
        <span>Password changed. Other browsers have been signed out.</span>
        <button type="button" class="btn btn-sm" onclick={() => (passwordChanged = false)}>Dismiss</button>
      </p>
    {/if}
    {#if signOutError}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{signOutError}</p>{/if}
  </section>

  {#if h}
    <section id="clock" class="scroll-mt-16 py-8">
      {#key JSON.stringify(h.time)}<ClockCard settings={h} {readOnly} onSaved={onHostSaved} />{/key}
    </section>

    <section id="console" class="scroll-mt-16 py-8">
      {#key JSON.stringify(h.console)}<ConsoleCard settings={h} {readOnly} onSaved={onHostSaved} />{/key}
    </section>
  {/if}

  <NotificationsSettings settings={h} {readOnly} onSaved={onHostSaved} />

  <section id="assistant" class="scroll-mt-16 py-8" aria-labelledby="assistant-h">
    <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-2">
      <div class="min-w-0">
        <h2 id="assistant-h" class="text-base font-semibold tracking-tight md:text-lg">Assistant</h2>
        <p class="mt-1 text-xs text-muted">Optional language model for the stack editor, log questions, and security audits.</p>
      </div>
      {#if assistant.data}
        <Pill tone={assistant.data.provider !== "none" ? "ok" : "idle"}>
          {assistant.data.provider !== "none" ? "Configured" : "Off"}
        </Pill>
      {/if}
    </div>
    {#if assistant.error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(assistant.error)}</p>
    {:else if assistant.data}
      <AssistantForm current={assistant.data} />
    {:else}
      <p class="mt-4 text-muted">Loading…</p>
    {/if}
  </section>

  <section id="power" class="scroll-mt-16 pt-8" aria-labelledby="power-h">
    <h2 id="power-h" class="text-base font-semibold tracking-tight md:text-lg">Power Actions</h2>
    <p class="mt-1 text-xs text-muted">Stop running stacks cleanly, unmount arrays, and reboot or shut down the host.</p>
    {#if powerError}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{powerError}</p>{/if}
    {#if deferred}
      <p role="status" class="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
        <span class="grow">
          {deferred.action === "reboot" ? "Waiting to Reboot" : "Waiting to Shut Down"}
          {#if deferred.wait?.detail}: {deferred.wait.detail}{/if}
        </span>
        <a href="/jobs" class="btn btn-sm">View Jobs</a>
        <button type="button" class="btn btn-sm" disabled={cancelDeferred.isPending} onclick={() => cancelDeferred.mutate()}>{deferred.action === "reboot" ? "Cancel Reboot" : "Cancel Shutdown"}</button>
      </p>
    {/if}
    {#if scheduled}
      <p role="status" class="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-core-soft px-3 py-2 text-core">
        <span class="grow">{scheduled.action === "reboot" ? "Scheduled Reboot" : "Scheduled Shutdown"} <span class="tabular-nums">{clockTime(scheduled.at)}</span></span>
        <button type="button" class="btn btn-sm" disabled={cancel.isPending} onclick={() => cancel.mutate()}>{scheduled.action === "reboot" ? "Cancel Reboot" : "Cancel Shutdown"}</button>
      </p>
    {/if}
    <div class="mt-4 divide-y divide-line rounded-lg border border-line bg-surface">
      <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3">
        <div class="min-w-0">
          <p class="font-medium">Reboot Host</p>
          <p class="text-xs text-muted">Stops all stacks and restarts the machine.</p>
        </div>
        <button type="button" class="btn shrink-0" onclick={() => (action = "reboot")}>Reboot Host</button>
      </div>
      <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3">
        <div class="min-w-0">
          <p class="font-medium">Shut Down Host</p>
          <p class="text-xs text-muted">Stops all stacks and powers off the machine.</p>
        </div>
        <button type="button" class="btn btn-danger shrink-0" onclick={() => (action = "poweroff")}>Shut Down Host</button>
      </div>
    </div>
  </section>
</div>

<PasswordForm open={passwordOpen} onOpenChange={(o) => (passwordOpen = o)} onSaved={() => (passwordChanged = true)} />
{#if action}<PowerDialog {action} onClose={() => (action = null)} />{/if}
