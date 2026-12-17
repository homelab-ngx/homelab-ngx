<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import type { HostSettings } from "#lib/host.ts";
  import {
    canPublishOnDomain,
    publishToggleBlocked,
    routeFormProblem,
    routeStackChoices,
    signinToggleBlocked,
    type HostRoute,
  } from "#lib/routes.ts";

  interface Props {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    route: HostRoute | null;
    routes: readonly HostRoute[];
    domain: HostSettings["domain"];
    tunnel?: HostSettings["tunnel"];
    signin?: HostSettings["signin"];
    stacks: readonly Stack[] | undefined;
    defaultStack?: string;
    onSaved: (saved: HostRoute) => void;
  }
  let { open, onOpenChange, route, routes, domain, tunnel, signin, stacks, defaultStack = "", onSaved }: Props = $props();

  const choices = $derived(routeStackChoices(stacks));
  const domainNames = $derived(domain.domains.map((d) => d.name));

  const initialStack = untrack(() => {
    if (route) return route.stack;
    if (defaultStack && choices.some((c) => c.name === defaultStack)) return defaultStack;
    return choices[0]?.name ?? "";
  });
  const initialPort = untrack(() => {
    if (route) return route.port;
    const found = choices.find((c) => c.name === initialStack);
    return found?.ports[0] ?? 0;
  });

  let label = $state(untrack(() => route?.label ?? ""));
  let selectedDomain = $state(untrack(() => route?.domain ?? domainNames[0] ?? ""));
  let selectedStack = $state(initialStack);
  let selectedPort = $state(initialPort);
  let maxBody = $state(untrack(() => route?.max_body ?? ""));
  let publish = $state(untrack(() => Boolean(route?.publish)));
  let isPublic = $state(untrack(() => Boolean(route?.public)));
  let tunnelPath = $state(untrack(() => route?.tunnel_path ?? ""));
  let requireSignin = $state(untrack(() => Boolean(route?.require_signin)));
  let signinBypass = $state(untrack(() => route?.signin_bypass ?? ""));
  let saving = $state(false);
  let error = $state("");

  const activeChoice = $derived(choices.find((c) => c.name === selectedStack));
  const portOptions = $derived.by(() => {
    const ports = activeChoice?.ports ?? [];
    if (route && selectedPort > 0 && !ports.includes(selectedPort)) {
      return [...ports, selectedPort].sort((a, b) => a - b);
    }
    return ports;
  });

  const normalizedLabel = $derived(label.trim().toLowerCase());
  const domainPublishable = $derived(canPublishOnDomain(selectedDomain, tunnel));
  const showPublish = $derived(domainPublishable || publish);
  const publishBlocked = $derived(
    publishToggleBlocked({ domain: selectedDomain, publish, require_signin: requireSignin }, tunnel),
  );
  const signinBlocked = $derived(
    signinToggleBlocked({ id: route?.id ?? 0, publish, require_signin: requireSignin }, signin),
  );

  function handleStackChange(next: string) {
    selectedStack = next;
    const found = choices.find((c) => c.name === next);
    selectedPort = found?.ports[0] ?? 0;
  }

  const problem = $derived(
    routeFormProblem({
      label,
      domain: selectedDomain,
      stack: selectedStack,
      port: selectedPort,
      maxBody,
      publish,
      tunnelPath,
      tunnel,
      requireSignin,
      signinBypass,
      signin,
      editId: route?.id ?? null,
      existing: routes,
      domains: domain,
    }),
  );

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (problem || saving) return;
    saving = true;
    error = "";
    const trimmedLabel = label.trim().toLowerCase();
    const trimmedMaxBody = maxBody.trim();
    const trimmedPath = tunnelPath.trim();
    const trimmedBypass = signinBypass.trim();
    const tunnelBody = publish
      ? {
          publish: true,
          ...(isPublic ? { public: true } : {}),
          ...(trimmedPath ? { tunnel_path: trimmedPath } : {}),
        }
      : { publish: false };
    const signinBody = requireSignin
      ? {
          require_signin: true,
          ...(trimmedBypass ? { signin_bypass: trimmedBypass } : {}),
        }
      : { require_signin: false };
    try {
      let saved: HostRoute;
      if (route) {
        saved = await call<HostRoute>(
          api.PUT("/routes/{id}", {
            params: { path: { id: route.id } },
            body: {
              label: trimmedLabel,
              domain: selectedDomain,
              port: selectedPort,
              ...(trimmedMaxBody ? { max_body: trimmedMaxBody } : {}),
              ...tunnelBody,
              ...signinBody,
            },
          }),
        );
      } else {
        saved = await call<HostRoute>(
          api.POST("/routes", {
            body: {
              label: trimmedLabel,
              domain: selectedDomain,
              stack: selectedStack,
              port: selectedPort,
              ...(trimmedMaxBody ? { max_body: trimmedMaxBody } : {}),
              ...tunnelBody,
              ...signinBody,
            },
          }),
        );
      }
      onSaved(saved);
      onOpenChange(false);
    } catch (err) {
      error = describe(err);
    } finally {
      saving = false;
    }
  }
</script>

<Modal {open} {onOpenChange} title={route ? "Edit Proxy Rule" : "Add Proxy Rule"}>
  <form id="host-route-form" onsubmit={submit} class="space-y-4">
    <div class="grid gap-3 sm:grid-cols-2">
      <div>
        <label class="mb-1 block text-muted" for="host-route-label">Label</label>
        <input
          id="host-route-label"
          class="input w-full"
          placeholder="photos"
          autocomplete="off"
          bind:value={label}
        />
      </div>
      <div>
        <label class="mb-1 block text-muted" for="host-route-domain">Domain</label>
        <select id="host-route-domain" class="input w-full" bind:value={selectedDomain}>
          {#each domainNames as name (name)}
            <option value={name}>{name}</option>
          {/each}
        </select>
      </div>
    </div>
    {#if selectedDomain}
      <p class="-mt-2 text-xs text-muted">
        Address: <span class={normalizedLabel ? "text-fg" : "text-muted"}>https://{normalizedLabel || "…"}.{selectedDomain}</span>
      </p>
    {/if}

    <div class="grid gap-3 sm:grid-cols-2">
      <div>
        {#if route}
          <div class="mb-1 text-muted">Stack</div>
          <p class="rounded-md border border-line bg-surface px-2.5 py-1.5 font-medium text-fg">
            {activeChoice?.title ?? route.stack}
          </p>
        {:else}
          <label class="mb-1 block text-muted" for="host-route-stack">Stack</label>
          <select
            id="host-route-stack"
            class="input w-full"
            value={selectedStack}
            onchange={(e) => handleStackChange(e.currentTarget.value)}
          >
            {#each choices as c (c.name)}
              <option value={c.name}>{c.title}</option>
            {/each}
          </select>
        {/if}
      </div>
      <div>
        <div class="mb-1 flex flex-wrap items-baseline gap-x-2 text-muted">
          <label class="sr-only" for="host-route-port">Port</label>
          <Help label="Port">TCP port opened by one of the stack's approved route grants.</Help>
        </div>
        <select
          id="host-route-port"
          class="input w-full tabular-nums"
          value={String(selectedPort)}
          onchange={(e) => (selectedPort = Number(e.currentTarget.value))}
        >
          {#each portOptions as p (p)}
            <option value={String(p)}>{p}</option>
          {/each}
        </select>
      </div>
    </div>

    {#if showPublish}
      <div class="flex flex-wrap items-center justify-between gap-x-2">
        <Help label="Publish">Exposes this proxy rule on the internet through the Cloudflare tunnel.</Help>
        <Switch
          checked={publish}
          label="Publish"
          disabled={Boolean(publishBlocked)}
          title={publishBlocked || undefined}
          onChange={(on) => (publish = on)}
        />
      </div>
    {/if}

    <div class="flex flex-wrap items-center justify-between gap-x-2">
      <Help label="Require Sign-in">Requires sign-in through the host OIDC gate before reaching this proxy rule.</Help>
      <Switch
        checked={requireSignin}
        label="Require sign-in"
        disabled={Boolean(signinBlocked)}
        title={signinBlocked || undefined}
        onChange={(on) => (requireSignin = on)}
      />
    </div>

    <Disclosure label="Advanced" open={Boolean(maxBody || (publish && (isPublic || tunnelPath)) || (requireSignin && signinBypass))}>
      <div class="space-y-3">
        <div>
          <div class="mb-1 flex items-baseline justify-between gap-2">
            <label class="text-muted" for="host-route-max-body">Body Limit</label>
            <span class="text-xs text-muted">optional</span>
          </div>
          <input
            id="host-route-max-body"
            class="input w-full"
            placeholder="50GB"
            autocomplete="off"
            bind:value={maxBody}
          />
        </div>
        {#if publish}
          <div class="flex flex-wrap items-center justify-between gap-x-2">
            <Help label="Open to Anyone">Allows visitors without Cloudflare Access and clears the open warning.</Help>
            <Switch checked={isPublic} label="Open to Anyone" onChange={(on) => (isPublic = on)} />
          </div>
          <div>
            <div class="mb-1 flex flex-wrap items-baseline justify-between gap-x-2">
              <label class="sr-only" for="host-route-tunnel-path">Tunnel Path</label>
              <Help label="Tunnel Path" class="text-muted">Regular expression matching published paths. Empty publishes every path.</Help>
              <span class="text-xs text-muted">optional</span>
            </div>
            <input
              id="host-route-tunnel-path"
              class="input w-full"
              placeholder="every path"
              autocomplete="off"
              bind:value={tunnelPath}
            />
          </div>
        {/if}
        {#if requireSignin}
          <div>
            <div class="mb-1 flex flex-wrap items-baseline justify-between gap-x-2">
              <label class="sr-only" for="host-route-signin-bypass">Bypass Paths</label>
              <Help label="Bypass Paths" class="text-muted">Regular expression of paths that skip sign-in, such as ^/api. Empty requires sign-in on every path.</Help>
              <span class="text-xs text-muted">optional</span>
            </div>
            <input
              id="host-route-signin-bypass"
              class="input w-full"
              placeholder="none"
              autocomplete="off"
              bind:value={signinBypass}
            />
          </div>
        {/if}
      </div>
    </Disclosure>
  </form>

  {#snippet notice()}
    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {:else if problem}
      <p class="text-right text-xs text-muted">{problem}</p>
    {/if}
  {/snippet}

  {#snippet actions()}
    <button
      type="submit"
      form="host-route-form"
      class="btn btn-primary"
      disabled={saving || Boolean(problem)}
      title={problem || undefined}
    >
      {saving ? "Saving…" : route ? "Save Proxy Rule" : "Add Proxy Rule"}
    </button>
  {/snippet}
</Modal>
