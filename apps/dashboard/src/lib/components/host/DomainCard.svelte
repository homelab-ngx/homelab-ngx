<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import {
    changed,
    dashboardHost,
    DNS_LABEL,
    domainPayload,
    type Domain,
    type HostSettings,
  } from "#lib/host.ts";
  import DomainForm from "./DomainForm.svelte";

  interface Props {
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { settings, readOnly, onSaved }: Props = $props();

  const id = $props.id();
  const domain = $derived(settings.domain);
  const domains = $derived(domain.domains);

  let formOpen = $state(false);
  let editIndex = $state<number | null>(null);
  let removeIndex = $state<number | null>(null);
  let removing = $state(false);
  let promoting = $state<string | null>(null);
  let error = $state("");

  const removeTarget = $derived(removeIndex !== null ? domains[removeIndex] : undefined);
  const nextPrimaryAfterRemove = $derived(removeIndex === 0 && domains.length > 1 ? domains[1] : undefined);

  const storedLabel = () => settings.domain.dashboard_label;
  let dashboardLabel = $state(untrack(storedLabel));
  let savingLabel = $state(false);
  let labelError = $state("");
  const primaryName = $derived(domains[0]?.name ?? "");
  const labelDirty = $derived(changed(dashboardLabel, storedLabel()));
  const previewDashboard = $derived(dashboardHost({ domains, dashboard_label: dashboardLabel }));

  function openAdd() {
    editIndex = null;
    formOpen = true;
  }

  function openEdit(i: number) {
    editIndex = i;
    formOpen = true;
  }

  async function makePrimary(i: number) {
    if (i <= 0 || promoting !== null) return;
    const picked = domains[i];
    if (!picked) return;
    promoting = picked.name;
    error = "";
    const reordered = [picked, ...domains.filter((_, idx) => idx !== i)];
    try {
      const saved = await call<HostSettings>(
        api.PUT("/host-settings/domain", {
          body: {
            dashboard_label: domain.dashboard_label,
            domains: domainPayload(reordered),
          },
        }),
      );
      onSaved(saved);
    } catch (err) {
      error = describe(err);
    } finally {
      promoting = null;
    }
  }

  async function confirmRemove() {
    if (removeIndex === null || removing) return;
    removing = true;
    error = "";
    const remaining = domains.filter((_, idx) => idx !== removeIndex);
    try {
      const saved = await call<HostSettings>(
        api.PUT("/host-settings/domain", {
          body: {
            dashboard_label: domain.dashboard_label,
            domains: domainPayload(remaining),
          },
        }),
      );
      onSaved(saved);
      removeIndex = null;
    } catch (err) {
      error = describe(err);
    } finally {
      removing = false;
    }
  }

  async function applyDashboardLabel(e: SubmitEvent) {
    e.preventDefault();
    if (!labelDirty || savingLabel) return;
    savingLabel = true;
    labelError = "";
    try {
      onSaved(
        await call<HostSettings>(
          api.PUT("/host-settings/domain", {
            body: {
              dashboard_label: dashboardLabel,
              domains: domainPayload(domains),
            },
          }),
        ),
      );
    } catch (err) {
      labelError = describe(err);
    } finally {
      savingLabel = false;
    }
  }

  function rowItems(d: Domain, i: number): MenuItem[] {
    if (readOnly) return [];
    const items: MenuItem[] = [{ label: "Edit Domain", onSelect: () => openEdit(i) }];
    if (i > 0) {
      items.push({
        label: promoting === d.name ? "Updating…" : "Make Primary",
        disabled: promoting !== null,
        onSelect: () => void makePrimary(i),
      });
    }
    items.push({ label: "Remove Domain", danger: true, onSelect: () => (removeIndex = i) });
    return items;
  }

  function certPill(d: Domain): { tone: "ok" | "warn" | "idle"; word: string } {
    if (!d.dns_provider) return { tone: "idle", word: "Local" };
    if (d.dns_credentials_set) return { tone: "ok", word: "Set" };
    return { tone: "warn", word: "Missing" };
  }
</script>

<section>
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div class="min-w-0">
      <h2 class="text-base font-semibold tracking-tight md:text-lg">Domains</h2>
      <p class="mt-1 text-xs text-muted">Wildcard domains and certificates served by Caddy.</p>
    </div>
    {#if !readOnly}
      <button type="button" class="btn btn-primary btn-sm" onclick={openAdd}>Add Domain</button>
    {/if}
  </div>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}

  {#if domains.length === 0}
    <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No domains have been added.</p>
  {:else}
    <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
      <table class="w-full border-collapse text-left">
        <thead>
          <tr class="border-b border-line bg-sunken">
            <th class="label px-3 py-2">Domain</th>
            <th class="label px-3 py-2">
              <Help label="Role">
                The primary domain serves the dashboard, the HTTP redirect, and stack routes. Other domains wait for routes.
              </Help>
            </th>
            <th class="label px-3 py-2 max-sm:hidden">DNS Provider</th>
            <th class="label px-3 py-2 max-sm:hidden">Credentials</th>
            {#if !readOnly}<th class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>{/if}
          </tr>
        </thead>
        <tbody>
          {#each domains as d, i (d.name)}
            {@const cert = certPill(d)}
            <tr class="border-t border-line first:border-t-0">
              <td class="px-3 py-2.5">
                <div class="font-medium">{d.name}</div>
                <dl class="mt-0.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs sm:hidden">
                  <dt class="text-muted">DNS Provider</dt>
                  <dd>{d.dns_provider ? DNS_LABEL[d.dns_provider] : "Local"}</dd>
                  <dt class="text-muted">Credentials</dt>
                  <dd><Pill tone={cert.tone}>{cert.word}</Pill></dd>
                </dl>
              </td>
              <td class="px-3 py-2.5">
                {#if i === 0}
                  <span class="font-medium text-accent">Primary</span>
                {:else}
                  <span class="text-muted">Secondary</span>
                {/if}
              </td>
              <td class="px-3 py-2.5 max-sm:hidden">
                {#if d.dns_provider}
                  {DNS_LABEL[d.dns_provider]}
                {:else}
                  <span class="text-muted">Local</span>
                {/if}
              </td>
              <td class="px-3 py-2.5 max-sm:hidden">
                <Pill tone={cert.tone}>{cert.word}</Pill>
              </td>
              {#if !readOnly}
                <td class="px-3 py-2.5 text-right">
                  <RowMenu name={d.name} items={rowItems(d, i)} />
                </td>
              {/if}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}

  {#if domains.length > 0 || dashboardLabel}
    <div class="mt-4 rounded-lg border border-line bg-surface px-4 py-3">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="min-w-0">
          <div class="font-medium">
            <Help label="Dashboard Address">The dashboard is served at this address under the primary domain.</Help>
          </div>
          {#if previewDashboard}
            <p class="mt-0.5 truncate text-xs text-muted">https://{previewDashboard}</p>
          {:else if readOnly && dashboardLabel}
            <p class="mt-0.5 truncate text-xs text-muted">{dashboardLabel}</p>
          {/if}
        </div>
        {#if !readOnly}
          <form onsubmit={applyDashboardLabel} class="flex flex-wrap items-center gap-2">
            <div class="flex items-center gap-1">
              <input
                id="{id}-label"
                aria-label="Dashboard Name"
                class="input w-40"
                autocomplete="off"
                placeholder="homelab"
                disabled={savingLabel}
                bind:value={dashboardLabel}
              />
              {#if primaryName}
                <span class="truncate text-xs text-muted">.{primaryName}</span>
              {/if}
            </div>
            {#if labelDirty}
              <button type="submit" class="btn btn-primary btn-sm" disabled={savingLabel}>
                {savingLabel ? "Saving…" : "Save"}
              </button>
            {/if}
          </form>
        {/if}
      </div>
      {#if labelError}
        <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{labelError}</p>
      {/if}
    </div>
  {/if}
</section>

{#if formOpen}
  <DomainForm
    open={formOpen}
    onOpenChange={(o) => (formOpen = o)}
    {domain}
    {editIndex}
    {onSaved}
  />
{/if}

<Modal
  open={removeIndex !== null}
  onOpenChange={(o) => !o && (removeIndex = null)}
  title={removeTarget ? `Remove Domain "${removeTarget.name}"` : "Remove Domain"}
>
  {#if removeTarget}
    {#if nextPrimaryAfterRemove}
      <p>You are about to remove the primary domain "{removeTarget.name}".</p>
      <p class="mt-2 text-muted">
        The dashboard moves to {dashboardHost({ domains: [nextPrimaryAfterRemove], dashboard_label: domain.dashboard_label })}.
      </p>
    {:else if domains.length === 1}
      <p>You are about to remove the domain "{removeTarget.name}".</p>
      <p class="mt-2 text-muted">The dashboard answers on plain HTTP until a domain is added.</p>
    {:else}
      <p>You are about to remove the domain "{removeTarget.name}".</p>
      <p class="mt-2 text-muted">Its certificate configuration and stored credentials are deleted.</p>
    {/if}
  {/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={removing} onclick={confirmRemove}>
      {removing ? "Removing…" : "Remove"}
    </button>
  {/snippet}
</Modal>
