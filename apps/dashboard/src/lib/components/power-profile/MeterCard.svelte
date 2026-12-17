<script lang="ts">
  import { api, call, describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { meterState, type PowerMeter, type PowerMeterTest } from "#lib/power-meter.ts";
  import { watts } from "#lib/power-profile.ts";

  interface Props {
    current: PowerMeter;
    onSaved: (m: PowerMeter) => void;
  }
  let { current, onSaved }: Props = $props();
  const id = $props.id();

  const STATE_LABEL: Record<PowerMeter["state"], string> = {
    connected: "Connected",
    connecting: "Connecting",
    auth_failed: "Refused",
    error: "Error",
    off: "Off",
  };

  let configuring = $state(false);
  let disconnecting = $state(false);
  let url = $state("");
  let entity = $state("");
  let token = $state("");

  let testing = $state(false);
  let pageTest = $state<PowerMeterTest | null>(null);
  let pageTestError = $state("");

  let modalTesting = $state(false);
  let modalTest = $state<PowerMeterTest | null>(null);
  let modalTestError = $state("");
  let saving = $state(false);
  let saveError = $state("");
  let disconnectPending = $state(false);
  let disconnectError = $state("");

  const mark = $derived(meterState(current));
  const configured = $derived(Boolean(current.url || current.entity));
  const problem = $derived(
    !url.trim()
      ? "Enter the Home Assistant address."
      : !entity.trim()
        ? "Enter the power entity."
        : !current.has_token && !token.trim()
          ? "Enter an access token."
          : "",
  );
  const draftBody = () => ({
    url: url.trim(),
    entity: entity.trim(),
    token: token.trim() ? token.trim() : undefined,
    idle_only: current.idle_only,
  });

  function openConfigure() {
    url = current.url;
    entity = current.entity;
    token = "";
    modalTest = null;
    modalTestError = "";
    saveError = "";
    configuring = true;
  }

  async function runPageTest() {
    testing = true;
    pageTest = null;
    pageTestError = "";
    try {
      pageTest = await call<PowerMeterTest>(
        api.POST("/system/power-meter/test", {
          body: { url: current.url, entity: current.entity, idle_only: current.idle_only },
        }),
      );
    } catch (err) {
      pageTestError = describe(err);
    } finally {
      testing = false;
    }
  }

  async function runModalTest() {
    if (problem) return;
    modalTesting = true;
    modalTest = null;
    modalTestError = "";
    try {
      modalTest = await call<PowerMeterTest>(api.POST("/system/power-meter/test", { body: draftBody() }));
    } catch (err) {
      modalTestError = describe(err);
    } finally {
      modalTesting = false;
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (problem) return;
    saving = true;
    saveError = "";
    try {
      onSaved(await call<PowerMeter>(api.PUT("/system/power-meter", { body: draftBody() })));
      token = "";
      pageTest = null;
      pageTestError = "";
      configuring = false;
    } catch (err) {
      saveError = describe(err);
    } finally {
      saving = false;
    }
  }

  async function disconnect() {
    disconnectPending = true;
    disconnectError = "";
    try {
      onSaved(await call<PowerMeter>(api.PUT("/system/power-meter", { body: { url: "", entity: "", idle_only: current.idle_only } })));
      pageTest = null;
      pageTestError = "";
      disconnecting = false;
    } catch (err) {
      disconnectError = describe(err);
    } finally {
      disconnectPending = false;
    }
  }
</script>

<section id="meter" class="scroll-mt-16" aria-labelledby="{id}-h">
  <div class="min-w-0">
    <h2 id="{id}-h" class="text-base font-semibold tracking-tight md:text-lg">
      <Help label="Power Meter">
        The daemon reads a power sensor from Home Assistant, such as the plug this host is plugged into, to show its draw at the wall. Create a long-lived
        access token on your Home Assistant profile page.
      </Help>
    </h2>
    <p class="mt-1 text-xs text-muted">A smart plug in Home Assistant.</p>
  </div>

  {#if current.detail}
    <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{current.detail}</p>
  {/if}

  <div class="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line bg-surface px-4 py-3">
    <div class="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
      <Pill tone={mark.tone}>{STATE_LABEL[current.state]}</Pill>
      {#if configured}
        {#if current.state === "connected" && current.watts !== null}
          <span class="font-semibold tabular-nums">{watts(current.watts)}</span>
        {/if}
        <span class="min-w-0 truncate text-muted" title={current.name || current.entity}>{current.name || current.entity}</span>
      {:else}
        <span class="text-muted">Not configured</span>
      {/if}
    </div>
    <div class="flex shrink-0 flex-wrap items-center gap-2">
      {#if configured}
        <button
          type="button"
          class="btn btn-sm"
          disabled={testing || !current.has_token}
          title={!current.has_token ? "Enter an access token under Configure." : undefined}
          onclick={runPageTest}
        >
          {testing ? "Testing…" : "Test"}
        </button>
        <button type="button" class="btn btn-sm" onclick={openConfigure}>Configure</button>
        <button
          type="button"
          class="btn btn-sm btn-danger"
          onclick={() => {
            disconnectError = "";
            disconnecting = true;
          }}>Disconnect</button
        >
      {:else}
        <button type="button" class="btn" onclick={openConfigure}>Configure</button>
      {/if}
    </div>
  </div>

  {#if pageTest?.ok}
    <p role="status" class="mt-3 rounded-md bg-ok-soft px-3 py-2 text-ok">
      {pageTest.name || current.entity}: {pageTest.watts === null ? "No reading" : watts(pageTest.watts)}
    </p>
  {:else if pageTest}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{pageTest.error}</p>
  {:else if pageTestError}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{pageTestError}</p>
  {/if}
</section>

<Modal
  open={configuring}
  onOpenChange={(o) => !o && !saving && !modalTesting && (configuring = false)}
  title="Configure Meter"
  description="Connect a Home Assistant power sensor."
>
  <form id="{id}-form" class="grid gap-4" onsubmit={save}>
    {#if current.detail}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{current.detail}</p>
    {/if}
    <div class="grid gap-1">
      <label for="{id}-url" class="text-muted">Address</label>
      <input id="{id}-url" class="input" type="url" bind:value={url} placeholder="http://homeassistant.local:8123" autocomplete="off" />
    </div>
    <div class="grid gap-1">
      <label for="{id}-entity" class="text-muted">Power Entity</label>
      <input id="{id}-entity" class="input" bind:value={entity} placeholder="sensor.server_plug_power" autocomplete="off" spellcheck="false" />
    </div>
    <div class="grid gap-1">
      <label for="{id}-token" class="text-muted">Access Token</label>
      <input
        id="{id}-token"
        class="input"
        type="password"
        bind:value={token}
        placeholder={current.has_token ? "Stored; enter to replace" : ""}
        autocomplete="off"
      />
    </div>
    {#if modalTest?.ok}
      <p role="status" class="rounded-md bg-ok-soft px-3 py-2 text-ok">
        {modalTest.name || entity.trim()}: {modalTest.watts === null ? "No reading" : watts(modalTest.watts)}
      </p>
    {:else if modalTest}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{modalTest.error}</p>
    {:else if modalTestError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{modalTestError}</p>
    {/if}
    {#if saveError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{saveError}</p>
    {:else if problem}
      <p class="text-muted">{problem}</p>
    {/if}
  </form>
  {#snippet actions()}
    <button type="button" class="btn" disabled={modalTesting || saving || !!problem} title={problem || undefined} onclick={runModalTest}>
      {modalTesting ? "Testing…" : "Test"}
    </button>
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={saving || modalTesting || !!problem} title={problem || undefined}>
      {saving ? "Saving…" : "Save"}
    </button>
  {/snippet}
</Modal>

<Modal
  open={disconnecting}
  onOpenChange={(o) => !o && !disconnectPending && (disconnecting = false)}
  title="Disconnect Power Meter"
  description="The Home Assistant connection and token will be removed. Recorded power history is retained."
>
  {#if disconnectError}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{disconnectError}</p>
  {/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={disconnectPending} onclick={disconnect}>
      {disconnectPending ? "Disconnecting…" : "Disconnect"}
    </button>
  {/snippet}
</Modal>
