<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type AssistantModels, type AssistantSettings, type AssistantTest } from "#lib/api/client.ts";
  import { fetchAssistantLimits, keys, markStale } from "#lib/api/queries.ts";
  import { dateTime } from "#lib/format.ts";
  import { CLAUDE_MODELS, LIMIT_WINDOWS, OPENAI_EXAMPLES } from "#lib/assistant.ts";
  import UsageFacts from "./ask/UsageFacts.svelte";
  import Help from "./Help.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";
  import SettingsRow from "./settings/SettingsRow.svelte";
  import SettingsSection from "./settings/SettingsSection.svelte";

  interface Props {
    /** The stored setup; the modal edits its own draft copy when opened. */
    current: AssistantSettings;
    class?: string;
  }
  let { current, class: className = "" }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();

  let configureOpen = $state(false);
  let turnOffOpen = $state(false);

  let provider = $state<"anthropic" | "openai">("anthropic");
  let model = $state(CLAUDE_MODELS[0]!);
  let auditModel = $state("");
  let baseUrl = $state("");
  let apiKey = $state("");
  let formError = $state("");
  /** The server's model ids, once listed; null before. */
  let models = $state<string[] | null>(null);
  let modelsError = $state("");
  let listing = $state(false);

  let actionError = $state("");
  let turnOffError = $state("");
  let working = $state<"" | "save" | "test" | "off">("");
  let test = $state<AssistantTest | null>(null);

  /** Spent allowance, for a server that reports it (OpenCode Go). */
  const limits = createQuery(() => ({
    queryKey: keys.assistantLimits,
    queryFn: fetchAssistantLimits,
    enabled: current.provider === "openai",
    retry: false,
  }));

  const enabled = $derived(current.provider !== "none");
  const providerLabel = $derived(
    current.provider === "anthropic" ? "Claude" : current.provider === "openai" ? "OpenAI-compatible" : "",
  );
  const suggestions = $derived(models ?? (provider === "anthropic" ? CLAUDE_MODELS : []));

  /** A key is stored for the provider shown, so the field may stay empty. */
  const keyKept = $derived(current.key_set && current.provider === provider);
  const needsKey = $derived(provider === "anthropic" && !keyKept && !apiKey.trim() && !baseUrl.trim());

  const stored = $derived({
    provider: current.provider === "none" ? ("anthropic" as const) : current.provider,
    model: current.model || CLAUDE_MODELS[0]!,
    auditModel: current.audit_model,
    baseUrl: current.base_url,
  });
  const changed = $derived(
    current.provider === "none" ||
      provider !== stored.provider ||
      model.trim() !== stored.model ||
      auditModel.trim() !== stored.auditModel ||
      baseUrl.trim() !== stored.baseUrl ||
      !!apiKey.trim(),
  );
  const blocked = $derived(
    needsKey ? "Enter an API key for Claude." : provider === "openai" && !model.trim() ? "Enter a model name." : "",
  );

  function openConfigure() {
    const p = current.provider === "none" ? "anthropic" : current.provider;
    provider = p;
    model = current.model || (p === "anthropic" ? CLAUDE_MODELS[0]! : "");
    auditModel = current.audit_model;
    baseUrl = current.base_url;
    apiKey = "";
    formError = "";
    models = null;
    modelsError = "";
    configureOpen = true;
  }

  function handleConfigureOpenChange(next: boolean) {
    if (working === "save") return;
    configureOpen = next;
    if (!next) {
      apiKey = "";
      formError = "";
      modelsError = "";
    }
  }

  function handleTurnOffOpenChange(next: boolean) {
    if (working === "off") return;
    turnOffOpen = next;
    if (!next) turnOffError = "";
  }

  function pick(p: "anthropic" | "openai") {
    if (p === provider) return;
    provider = p;
    // Each provider has its own models and address.
    model = p === current.provider ? current.model || (p === "anthropic" ? CLAUDE_MODELS[0]! : "") : p === "anthropic" ? CLAUDE_MODELS[0]! : "";
    auditModel = p === current.provider ? current.audit_model : "";
    baseUrl = p === current.provider ? current.base_url : "";
    models = null;
    modelsError = "";
    formError = "";
  }

  /** Lists the server's models with the address and key in the form, applied or not. */
  async function listModels() {
    modelsError = "";
    listing = true;
    try {
      const r = await call<AssistantModels>(
        api.POST("/settings/assistant/models", {
          body: {
            provider,
            base_url: baseUrl.trim(),
            api_key: apiKey.trim() ? apiKey.trim() : undefined,
          },
        }),
      );
      models = r.models;
      if (!r.models.length) modelsError = "The server lists no models.";
    } catch (err) {
      modelsError = describe(err);
    } finally {
      listing = false;
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (blocked || !changed || working === "save") return;
    formError = "";
    actionError = "";
    working = "save";
    try {
      const s = await call<AssistantSettings>(
        api.PUT("/settings/assistant", {
          body: {
            provider,
            model: model.trim(),
            audit_model: auditModel.trim(),
            base_url: baseUrl.trim(),
            api_key: apiKey.trim() ? apiKey.trim() : undefined,
          },
        }),
      );
      client.setQueryData(keys.assistant, s);
      void markStale(client, "assistant", "settings");
      apiKey = "";
      test = null;
      configureOpen = false;
    } catch (err) {
      formError = describe(err);
    } finally {
      working = "";
    }
  }

  async function runTest() {
    actionError = "";
    test = null;
    working = "test";
    try {
      test = await call<AssistantTest>(api.POST("/settings/assistant/test"));
      void markStale(client, "assistant");
    } catch (err) {
      actionError = describe(err);
    } finally {
      working = "";
    }
  }

  async function confirmTurnOff() {
    turnOffError = "";
    actionError = "";
    working = "off";
    try {
      const s = await call<AssistantSettings>(api.PUT("/settings/assistant", { body: { provider: "none" } }));
      client.setQueryData(keys.assistant, s);
      void markStale(client, "assistant", "settings");
      test = null;
      turnOffOpen = false;
    } catch (err) {
      turnOffError = describe(err);
    } finally {
      working = "";
    }
  }
</script>

<SettingsSection
  anchor="assistant"
  title="Assistant"
  description="Optional language model for the stack editor, log questions, and security audits."
  class={className}
>
  {#snippet status()}
    <Pill tone={enabled ? "ok" : "idle"}>{enabled ? "Configured" : "Off"}</Pill>
  {/snippet}
  {#snippet actions()}
    <button type="button" class="btn" disabled={!!working} onclick={openConfigure}>
      {enabled ? "Configure" : "Configure Assistant"}
    </button>
  {/snippet}

  {#if !enabled}
    <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No provider configured.</p>
  {:else}
    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <SettingsRow label="Provider">
        {#snippet control()}
          <span class="font-medium">{providerLabel}</span>
        {/snippet}
      </SettingsRow>
      {#if current.model}
        <SettingsRow label="Model">
          {#snippet control()}
            <span class="block max-w-64 truncate" title={current.model}>{current.model}</span>
          {/snippet}
        </SettingsRow>
      {/if}
      {#if current.audit_model}
        <SettingsRow label="Audit Model">
          {#snippet control()}
            <span class="block max-w-64 truncate" title={current.audit_model}>{current.audit_model}</span>
          {/snippet}
        </SettingsRow>
      {/if}
      {#if current.base_url}
        <SettingsRow label="Address">
          {#snippet control()}
            <span class="block max-w-64 truncate" title={current.base_url}>{current.base_url}</span>
          {/snippet}
        </SettingsRow>
      {/if}
    </div>
    <div class="mt-4 flex flex-wrap items-center gap-2">
      <button type="button" class="btn" disabled={!!working} onclick={runTest}>
        {working === "test" ? "Testing…" : "Test Assistant"}
      </button>
      <button
        type="button"
        class="btn btn-danger"
        disabled={!!working}
        onclick={() => {
          turnOffError = "";
          turnOffOpen = true;
        }}
      >
        Turn Off
      </button>
    </div>
  {/if}

  {#if actionError}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError}</p>
  {/if}

  {#if test}
    <div class="mt-4 rounded-lg border border-line bg-surface px-4 py-3" role="status">
      <Pill tone={test.ok ? "ok" : "bad"}>{test.ok ? "Answered" : "No answer"}</Pill>
      <dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
        {#if test.model}
          <dt class="text-muted">Model</dt>
          <dd class="break-words">{test.model}</dd>
        {/if}
        <dt class="text-muted">Response Time</dt>
        <dd class="tabular-nums">{test.seconds} s</dd>
        <UsageFacts usage={test.usage} />
      </dl>
      {#if test.reply}<p class="mt-2 text-muted">“{test.reply}”</p>{/if}
      {#if test.error}<p class="mt-2 break-words text-bad">{test.error}</p>{/if}
    </div>
  {/if}

  {#if enabled && limits.data?.limits.length}
    <div class="mt-4 space-y-2" role="group" aria-labelledby="{id}-limits-h">
      <h3 id="{id}-limits-h" class="font-semibold">Usage</h3>
      <div class="overflow-x-auto rounded-lg border border-line bg-surface">
        <table class="w-full border-collapse text-left tabular-nums">
          <thead>
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-2">Window</th>
              <th scope="col" class="label px-3 py-2">State</th>
              <th scope="col" class="label px-3 py-2 text-right">Used</th>
              <th scope="col" class="label px-3 py-2">Resets</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-line">
            {#each limits.data.limits as l (l.window)}
              <tr>
                <td class="px-3 py-2">{LIMIT_WINDOWS[l.window] ?? l.window}</td>
                <td class="px-3 py-2">
                  <Pill tone={l.status === "ok" ? "ok" : "warn"}>
                    {l.status === "ok" ? "OK" : l.status ? l.status[0]!.toUpperCase() + l.status.slice(1) : l.status}
                  </Pill>
                </td>
                <td class="px-3 py-2 text-right">{Math.round(l.percent)}%</td>
                <td class="px-3 py-2 text-muted">
                  {l.resets_at ? dateTime(l.resets_at, { weekday: "short", hour: "2-digit", minute: "2-digit" }) : "–"}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {:else if enabled && limits.error}
    <p class="mt-3 text-xs break-words text-muted">Usage: {describe(limits.error)}</p>
  {/if}
</SettingsSection>

<Modal
  open={configureOpen}
  onOpenChange={handleConfigureOpenChange}
  locked={working === "save"}
  title="Configure Assistant"
  description="API keys are stored encrypted on this host."
>
  <form id="{id}-form" class="grid gap-4" onsubmit={save}>
    <fieldset class="grid gap-2">
      <legend class="mb-1 text-muted">
        <Help label="Provider">
          Sends the open and changed stack files, manifest, flake.nix, Check and Build output, and a writing guide, or
          logs for Ask. Never sends stack variable values.
        </Help>
      </legend>
      <div class="grid gap-2 sm:grid-cols-2">
        <label
          class="flex cursor-pointer items-start gap-2.5 rounded-md border px-3 py-2 transition-colors {provider === 'anthropic'
            ? 'border-accent bg-accent-soft'
            : 'border-line bg-surface hover:bg-sunken'}"
        >
          <input
            type="radio"
            name="{id}-provider"
            checked={provider === "anthropic"}
            onchange={() => pick("anthropic")}
            class="mt-0.5 accent-accent"
          />
          <span class="min-w-0">
            <span class="block font-medium">Claude</span>
            <span class="mt-0.5 block text-xs text-muted">Anthropic API key, pay per use</span>
          </span>
        </label>
        <label
          class="flex cursor-pointer items-start gap-2.5 rounded-md border px-3 py-2 transition-colors {provider === 'openai'
            ? 'border-accent bg-accent-soft'
            : 'border-line bg-surface hover:bg-sunken'}"
        >
          <input
            type="radio"
            name="{id}-provider"
            checked={provider === "openai"}
            onchange={() => pick("openai")}
            class="mt-0.5 accent-accent"
          />
          <span class="min-w-0">
            <span class="block font-medium">OpenAI-compatible</span>
            <span class="mt-0.5 block text-xs text-muted">OpenAI, OpenRouter, Ollama, LM Studio, vLLM</span>
          </span>
        </label>
      </div>
    </fieldset>

    <div class="grid gap-1">
      <div class="flex flex-wrap items-baseline justify-between gap-x-2">
        <label for="{id}-addr" class="sr-only">Address</label>
        <Help label="Address" class="text-muted">
          {#if provider === "anthropic"}
            Empty for Anthropic's own API. Set it for a proxy or gateway in front of it.
          {:else}
            Where the server answers, ending in /v1 for most.
            {#each OPENAI_EXAMPLES as ex (ex.name)}<br />{ex.name}: {ex.url}{/each}
          {/if}
        </Help>
        {#if provider === "anthropic"}<span class="text-xs text-muted">(optional)</span>{/if}
      </div>
      <input
        id="{id}-addr"
        class="input"
        bind:value={baseUrl}
        placeholder={provider === "anthropic" ? "https://api.anthropic.com" : "https://api.openai.com/v1"}
        autocomplete="off"
        spellcheck="false"
      />
    </div>

    <div class="grid gap-1">
      <label for="{id}-model" class="text-muted">Model</label>
      <div class="flex gap-2">
        <input
          id="{id}-model"
          class="input min-w-0 flex-1"
          bind:value={model}
          list="{id}-models"
          placeholder={provider === "anthropic" ? CLAUDE_MODELS[0] : "llama3.1, gpt-5, qwen2.5-coder…"}
          autocomplete="off"
          spellcheck="false"
          required={provider === "openai"}
        />
        <button type="button" class="btn shrink-0" disabled={listing || working === "save"} onclick={listModels}>
          {listing ? "Listing…" : "List Models"}
        </button>
      </div>
      <datalist id="{id}-models">
        {#each suggestions as m (m)}<option value={m}></option>{/each}
      </datalist>
      {#if modelsError}<p class="text-xs break-words text-bad">{modelsError}</p>
      {:else if models}<p class="text-xs text-muted">{models.length} models</p>{/if}
    </div>

    <div class="grid gap-1">
      <div class="flex flex-wrap items-baseline justify-between gap-x-2">
        <label for="{id}-audit-model" class="sr-only">Audit Model</label>
        <Help label="Audit Model" class="text-muted">
          A stronger model that reasons, for the security audit. Same provider and key. Empty uses the model above.
        </Help>
        <span class="text-xs text-muted">(optional)</span>
      </div>
      <input
        id="{id}-audit-model"
        class="input"
        bind:value={auditModel}
        list="{id}-models"
        placeholder={model.trim() || "Same as the model"}
        autocomplete="off"
        spellcheck="false"
      />
    </div>

    <div class="grid gap-1">
      <div class="flex items-baseline justify-between gap-2">
        <label for="{id}-key" class="text-muted">API Key</label>
        {#if provider === "openai"}<span class="text-xs text-muted">(optional)</span>{/if}
      </div>
      <input
        id="{id}-key"
        class="input"
        type="password"
        bind:value={apiKey}
        placeholder={keyKept ? "Leave empty to keep the stored key" : ""}
        autocomplete="off"
      />
    </div>

    {#if formError}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{formError}</p>{/if}
  </form>
  {#snippet notice()}
    {#if blocked}<p class="text-right text-xs text-muted">{blocked}</p>{/if}
  {/snippet}
  {#snippet actions()}
    <button
      type="submit"
      form="{id}-form"
      class="btn btn-primary"
      title={blocked || undefined}
      disabled={working === "save" || !!blocked || !changed}
    >
      {working === "save" ? "Saving…" : "Save"}
    </button>
  {/snippet}
</Modal>

<Modal
  open={turnOffOpen}
  onOpenChange={handleTurnOffOpenChange}
  locked={working === "off"}
  title="Turn Off Assistant"
>
  <p class="text-muted">The assistant configuration and stored API key will be removed from this host.</p>
  {#if turnOffError}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{turnOffError}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={working === "off"} onclick={confirmTurnOff}>
      {working === "off" ? "Turning off…" : "Turn Off"}
    </button>
  {/snippet}
</Modal>
