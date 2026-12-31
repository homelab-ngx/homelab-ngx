<script lang="ts">
  import { api, call, describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import type { HostSettings } from "#lib/host.ts";

  interface Props {
    anchor?: string;
    class?: string;
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  type TLSMode = "starttls" | "tls" | "none";

  let { anchor, class: className = "", settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();

  const TLS_OPTIONS: { value: TLSMode; label: string }[] = [
    { value: "starttls", label: "STARTTLS" },
    { value: "tls", label: "Implicit TLS" },
    { value: "none", label: "Plaintext" },
  ];
  const TLS_LABEL: Record<TLSMode, string> = {
    starttls: "STARTTLS",
    tls: "Implicit TLS",
    none: "Plaintext",
  };

  const smtp = $derived(settings.smtp);
  const storedTls = $derived<TLSMode>(smtp.tls === "tls" || smtp.tls === "none" ? smtp.tls : "starttls");
  const storedPort = $derived(smtp.port || (storedTls === "tls" ? 465 : 587));
  const configured = $derived(Boolean(smtp.host));
  const active = $derived(smtp.enabled && configured);
  const summary = $derived(configured ? `${smtp.host}:${storedPort} (${TLS_LABEL[storedTls]})` : "");

  let configuring = $state(false);
  let enableOnSave = $state(true);
  let toggling = $state(false);
  let toggleError = $state("");
  let saving = $state(false);
  let saveError = $state("");
  let draft = $state({
    host: "",
    port: 587,
    tls: "starttls" as TLSMode,
    username: "",
    password: "",
  });

  const userTrim = $derived(draft.username.trim());
  const needPassword = $derived(userTrim !== "" && (!smtp.password_set || userTrim !== (smtp.username ?? "")));
  const problem = $derived.by(() => {
    if (!draft.host.trim()) return "Enter an upstream SMTP host.";
    const p = Number(draft.port);
    if (!Number.isInteger(p) || p < 1 || p > 65535) return "Port must be between 1 and 65535.";
    if (userTrim !== "" && draft.tls === "none") return "Authentication needs STARTTLS or implicit TLS.";
    if (needPassword && draft.password === "") return "Enter the SMTP password.";
    return "";
  });

  function openModal(enable: boolean) {
    enableOnSave = enable;
    draft = {
      host: smtp.host ?? "",
      port: storedPort,
      tls: storedTls,
      username: smtp.username ?? "",
      password: "",
    };
    saveError = "";
    configuring = true;
  }

  function onSecurityChange() {
    if (draft.tls === "tls" && Number(draft.port) === 587) draft.port = 465;
    else if (draft.tls === "starttls" && Number(draft.port) === 465) draft.port = 587;
  }

  async function toggleEnabled(on: boolean) {
    if (readOnly) return;
    if (on && !configured) {
      openModal(true);
      return;
    }
    toggling = true;
    toggleError = "";
    try {
      onSaved(
        await call(
          api.PUT("/host-settings/smtp", {
            body: {
              enabled: on,
              host: smtp.host ?? "",
              port: storedPort,
              tls: storedTls,
              username: smtp.username ?? "",
            },
          }),
        ),
      );
    } catch (err) {
      toggleError = describe(err);
    } finally {
      toggling = false;
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (problem || readOnly) return;
    saving = true;
    saveError = "";
    try {
      onSaved(
        await call(
          api.PUT("/host-settings/smtp", {
            body: {
              enabled: enableOnSave,
              host: draft.host.trim(),
              port: Number(draft.port),
              tls: draft.tls,
              username: userTrim,
              password: draft.password !== "" ? draft.password : undefined,
            },
          }),
        ),
      );
      configuring = false;
    } catch (err) {
      saveError = describe(err);
    } finally {
      saving = false;
    }
  }
</script>

<SettingsSection
  {anchor}
  title="Mail Relay"
  description="Relays outbound mail for the host and stacks on port 25."
  class={className}
>
  {#snippet status()}
    <Pill tone={active ? "ok" : "idle"}>{active ? "On" : "Off"}</Pill>
  {/snippet}
  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow label="Enable Mail Relay" description={configured ? summary : "Not configured"}>
      {#snippet control()}
        <Switch checked={active} label="Enable Mail Relay" disabled={readOnly || toggling} onChange={toggleEnabled} />
        {#if !readOnly}
          <button type="button" class="btn" disabled={toggling} onclick={() => openModal(configured ? smtp.enabled : true)}>Configure</button>
        {/if}
      {/snippet}
    </SettingsRow>
  </div>

  {#if toggleError}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{toggleError}</p>
  {/if}
</SettingsSection>

<Modal
  open={configuring}
  onOpenChange={(o) => !o && !saving && (configuring = false)}
  title="Configure Mail Relay"
  description="Relays outbound mail for the host and stacks on port 25."
>
  <form id="{id}-form" class="grid gap-4" onsubmit={save}>
    <div class="flex flex-wrap gap-3 sm:flex-nowrap">
      <div class="grid min-w-0 flex-1 gap-1">
        <label for="{id}-host" class="text-muted">Host</label>
        <input id="{id}-host" class="input" autocomplete="off" placeholder="smtp.example.com" bind:value={draft.host} />
      </div>
      <div class="grid w-28 shrink-0 gap-1">
        <label for="{id}-port" class="text-muted">Port</label>
        <input id="{id}-port" class="input tabular-nums" type="number" min="1" max="65535" bind:value={draft.port} />
      </div>
    </div>

    <div class="grid max-w-xs gap-1">
      <label for="{id}-tls" class="text-muted">
        <Help label="Security">How the host connects to the upstream mail server: STARTTLS on port 587, implicit TLS on 465, or no TLS.</Help>
      </label>
      <select id="{id}-tls" class="input w-full" bind:value={draft.tls} onchange={onSecurityChange}>
        {#each TLS_OPTIONS as o (o.value)}<option value={o.value}>{o.label}</option>{/each}
      </select>
    </div>

    <div class="grid gap-3 sm:grid-cols-2">
      <div class="grid gap-1">
        <div class="flex items-baseline justify-between gap-2">
          <label for="{id}-user" class="text-muted">Username</label>
          <span class="text-xs text-muted">(optional)</span>
        </div>
        <input id="{id}-user" class="input" autocomplete="off" bind:value={draft.username} />
      </div>
      <div class="grid gap-1">
        <div class="flex items-baseline justify-between gap-2">
          <label for="{id}-pass" class="text-muted">Password</label>
          <span class="text-xs text-muted">(optional)</span>
        </div>
        <input
          id="{id}-pass"
          class="input"
          type="password"
          autocomplete="new-password"
          placeholder={smtp.password_set ? "Stored; type to replace" : ""}
          bind:value={draft.password}
        />
      </div>
    </div>

    {#if saveError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{saveError}</p>
    {:else if problem}
      <p class="text-muted">{problem}</p>
    {/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={!!problem || saving} title={problem || undefined}>
      {saving ? "Saving…" : "Save"}
    </button>
  {/snippet}
</Modal>
