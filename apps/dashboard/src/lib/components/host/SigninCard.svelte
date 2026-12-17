<script lang="ts">
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import { changed, primaryDomain, signinPill, type HostSettings, type SigninStatus } from "#lib/host.ts";
  import type { HostRoute } from "#lib/routes.ts";
  import HostCard from "./HostCard.svelte";

  interface Props {
    settings: HostSettings;
    routes: readonly HostRoute[];
    status?: SigninStatus;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { settings, routes, status, readOnly, onSaved }: Props = $props();
  const id = $props.id();

  const LABEL_RE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

  const stored = () => ({
    providerRouteId: String(settings.signin.provider_route_id || 0),
    clientId: settings.signin.client_id ?? "",
    clientSecret: "",
    gateLabel: settings.signin.gate_label ?? "",
  });
  let draft = $state(untrack(stored));

  const providerId = $derived(Number(draft.providerRouteId) || 0);
  const eligibleRoutes = $derived(
    routes
      .filter((r) => !r.require_signin || r.id === settings.signin.provider_route_id)
      .toSorted((a, b) => a.host.localeCompare(b.host)),
  );
  const selectedRoute = $derived(routes.find((r) => r.id === providerId));
  const issuerPreview = $derived(
    selectedRoute
      ? `https://${selectedRoute.host}`
      : providerId > 0 && providerId === settings.signin.provider_route_id
        ? (settings.signin.issuer_url ?? "")
        : "",
  );
  const signinRouteCount = $derived(routes.filter((r) => r.require_signin).length);
  const gatePill = $derived(signinPill(status, settings.signin.enabled));
  const primaryName = $derived(primaryDomain(settings.domain)?.name ?? "");
  const effectiveGateLabel = $derived(draft.gateLabel.trim().toLowerCase() || "signin");
  const gatePreview = $derived(primaryName ? `https://${effectiveGateLabel}.${primaryName}` : "");

  const problem = $derived.by(() => {
    const label = draft.gateLabel.trim().toLowerCase();
    if (label && !LABEL_RE.test(label)) return "Use lower-case letters, digits and hyphens.";
    const effective = label || "signin";
    const dash = (settings.domain.dashboard_label || "homelab").trim().toLowerCase();
    if (effective === dash) return "This label is reserved for the dashboard.";
    if (routes.some((r) => r.label.toLowerCase() === effective)) {
      return "A route already uses this label.";
    }
    if (providerId === 0) {
      if (signinRouteCount > 0) return "Turn Require sign-in off on all routes first.";
      return "";
    }
    if (!draft.clientId.trim()) return "Enter the Client ID.";
    if (!settings.signin.client_secret_set && !draft.clientSecret.trim()) {
      return "Enter the Client Secret.";
    }
    return "";
  });

  async function apply() {
    const label = draft.gateLabel.trim().toLowerCase();
    const body =
      providerId === 0
        ? { provider_route_id: 0, gate_label: label }
        : {
            provider_route_id: providerId,
            client_id: draft.clientId.trim(),
            ...(draft.clientSecret.trim() !== "" ? { client_secret: draft.clientSecret.trim() } : {}),
            gate_label: label,
          };
    onSaved(await call<HostSettings>(api.PUT("/host-settings/signin", { body })));
  }
</script>

<HostCard
  flat
  title="Sign-in"
  subtitle="Protects selected proxy rules behind an OIDC provider stack."
  {readOnly}
  dirty={changed(draft, stored())}
  {problem}
  {apply}
  reset={() => (draft = stored())}
>
  {#snippet status()}
    <Pill tone={gatePill.tone}>{gatePill.word}</Pill>
  {/snippet}

  <div class="grid gap-4">
    <div class="grid max-w-md gap-1">
      <div class="text-muted">
        <Help label="Provider Proxy Rule">Proxy rule serving your OIDC provider stack. Its https:// address is used as the issuer.</Help>
      </div>
      <select aria-label="Provider Proxy Rule" class="input" bind:value={draft.providerRouteId}>
        <option value="0">None (Off)</option>
        {#each eligibleRoutes as r (r.id)}
          <option value={String(r.id)}>{r.host}</option>
        {/each}
      </select>
    </div>

    {#if providerId > 0}
      {#if issuerPreview}
        <div class="grid gap-0.5">
          <span class="label">Issuer</span>
          <span class="truncate">{issuerPreview}</span>
        </div>
      {/if}
      <div class="grid max-w-2xl gap-3 sm:grid-cols-2">
        <div class="grid gap-1">
          <label for="{id}-client-id" class="text-muted">Client ID</label>
          <input
            id="{id}-client-id"
            class="input"
            autocomplete="off"
            bind:value={draft.clientId}
          />
        </div>
        <div class="grid gap-1">
          <label for="{id}-client-secret" class="text-muted">Client Secret</label>
          <input
            id="{id}-client-secret"
            class="input"
            type="password"
            autocomplete="new-password"
            placeholder={settings.signin.client_secret_set ? "Stored; type to replace" : ""}
            bind:value={draft.clientSecret}
          />
        </div>
      </div>
    {/if}

    <div class="grid gap-1">
      <div class="flex max-w-xs items-baseline justify-between gap-2">
        <div class="text-muted">
          <Help label="Gate Label">Reserved DNS label in every domain for the sign-in gate, such as signin.example.com.</Help>
        </div>
        <span class="text-xs text-muted">(optional)</span>
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        <input
          aria-label="Gate Label"
          class="input max-w-xs"
          autocomplete="off"
          placeholder="signin"
          bind:value={draft.gateLabel}
        />
        {#if primaryName}
          <span class="truncate text-xs text-muted">.{primaryName}</span>
        {/if}
      </div>
      {#if gatePreview}
        <p class="truncate text-xs text-muted">{gatePreview}</p>
      {/if}
    </div>
  </div>
</HostCard>
