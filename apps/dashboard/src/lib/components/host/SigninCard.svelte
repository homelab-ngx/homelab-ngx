<script lang="ts">
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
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

  <div class="divide-y divide-line rounded-lg border border-line bg-surface">
    <SettingsRow
      label="Provider Proxy Rule"
      help="Proxy rule serving your OIDC provider stack. Its https:// address is used as the issuer."
      for="{id}-provider"
    >
      {#snippet control()}
        <select id="{id}-provider" aria-label="Provider Proxy Rule" class="input w-72 max-w-full" bind:value={draft.providerRouteId}>
          <option value="0">None (Off)</option>
          {#each eligibleRoutes as r (r.id)}
            <option value={String(r.id)}>{r.host}</option>
          {/each}
        </select>
      {/snippet}
    </SettingsRow>

    {#if providerId > 0}
      {#if issuerPreview}
        <SettingsRow label="Issuer">
          {#snippet control()}
            <span class="block max-w-72 truncate" title={issuerPreview}>{issuerPreview}</span>
          {/snippet}
        </SettingsRow>
      {/if}
      <SettingsRow label="Client ID" for="{id}-client-id">
        {#snippet control()}
          <input id="{id}-client-id" class="input w-72 max-w-full" autocomplete="off" bind:value={draft.clientId} />
        {/snippet}
      </SettingsRow>
      <SettingsRow label="Client Secret" for="{id}-client-secret">
        {#snippet control()}
          <input
            id="{id}-client-secret"
            class="input w-72 max-w-full"
            type="password"
            autocomplete="new-password"
            placeholder={settings.signin.client_secret_set ? "Stored; type to replace" : ""}
            bind:value={draft.clientSecret}
          />
        {/snippet}
      </SettingsRow>
    {/if}

    <SettingsRow
      label="Gate Label"
      help="Reserved DNS label in every domain for the sign-in gate, such as signin.example.com."
      for="{id}-gate-label"
      description="(optional)"
    >
      {#snippet detail()}
        {#if gatePreview}
          <p class="truncate text-xs text-muted">{gatePreview}</p>
        {/if}
      {/snippet}
      {#snippet control()}
        <div class="flex flex-wrap items-center gap-1.5">
          <input
            id="{id}-gate-label"
            aria-label="Gate Label"
            class="input w-40 max-w-full"
            autocomplete="off"
            placeholder="signin"
            bind:value={draft.gateLabel}
          />
          {#if primaryName}
            <span class="truncate text-xs text-muted">.{primaryName}</span>
          {/if}
        </div>
      {/snippet}
    </SettingsRow>
  </div>
</HostCard>
