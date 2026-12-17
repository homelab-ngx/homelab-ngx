<script lang="ts">
  import { untrack } from "svelte";
  import { api, call, describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import {
    DNS_FIELDS,
    DNS_LABEL,
    domainPayload,
    type DNSProvider,
    type DomainSet,
    type HostSettings,
  } from "#lib/host.ts";

  interface Props {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    domain: HostSettings["domain"];
    editIndex: number | null;
    onSaved: (s: HostSettings) => void;
  }
  let { open, onOpenChange, domain, editIndex, onSaved }: Props = $props();

  const id = $props.id();
  const existing = untrack(() => (editIndex !== null ? domain.domains[editIndex] : undefined));

  let name = $state(existing?.name ?? "");
  let dnsProvider = $state<DNSProvider>(existing?.dns_provider ?? "");
  let acmeEmail = $state(existing?.acme_email ?? "");
  let region = $state(existing?.region ?? "");
  let creds = $state<Record<string, string>>({});
  let saving = $state(false);
  let error = $state("");

  const normalizedName = $derived(name.trim().toLowerCase().replace(/\.$/, ""));
  const fields = $derived(DNS_FIELDS[dnsProvider] ?? []);
  const sameExisting = $derived(!!existing && normalizedName === existing.name && dnsProvider === existing.dns_provider);
  const needCreds = $derived(fields.length > 0 && (!sameExisting || !existing?.dns_credentials_set));
  const typed = $derived(fields.some((f) => creds[f.key]?.trim()));

  const problem = $derived.by(() => {
    if (!normalizedName) return "Enter a domain name such as home.example.com.";
    if (!normalizedName.includes(".")) return "Enter a domain name such as home.example.com.";
    const dup = domain.domains.some((d, idx) => idx !== editIndex && d.name.toLowerCase() === normalizedName);
    if (dup) return "That domain is already listed.";
    if (needCreds && fields.some((f) => !creds[f.key]?.trim())) {
      return `Enter the ${DNS_LABEL[dnsProvider]} credentials.`;
    }
    return "";
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (problem || saving) return;
    saving = true;
    error = "";

    const entry: DomainSet = {
      name: normalizedName,
      dns_provider: dnsProvider,
      ...(dnsProvider && acmeEmail.trim() ? { acme_email: acmeEmail.trim() } : {}),
      ...(dnsProvider === "route53" && region.trim() ? { region: region.trim() } : {}),
      ...(fields.length > 0 && (typed || needCreds) ? { dns_credentials: creds } : {}),
    };
    const nextDomains = domainPayload(domain.domains);
    if (editIndex === null) nextDomains.push(entry);
    else nextDomains[editIndex] = entry;

    try {
      const saved = await call<HostSettings>(
        api.PUT("/host-settings/domain", {
          body: {
            dashboard_label: domain.dashboard_label,
            domains: nextDomains,
          },
        }),
      );
      onSaved(saved);
      onOpenChange(false);
    } catch (err) {
      error = describe(err);
    } finally {
      saving = false;
    }
  }
</script>

<Modal {open} {onOpenChange} title={editIndex === null ? "Add Domain" : "Edit Domain"}>
  <form id="domain-form" onsubmit={submit} class="space-y-4">
    <div class="grid gap-1">
      <label for="{id}-name" class="text-muted">Domain</label>
      <input
        id="{id}-name"
        class="input w-full"
        autocomplete="off"
        placeholder="home.example.com"
        bind:value={name}
      />
    </div>

    <div class="grid gap-1">
      <div class="text-muted">
        <Help label="DNS Provider">
          Where the domain's DNS is hosted. Caddy proves the domain there for a wildcard certificate (DNS-01). With none, Caddy uses its local authority.
        </Help>
      </div>
      <select id="{id}-dns" aria-label="DNS Provider" class="input w-full" bind:value={dnsProvider}>
        {#each Object.entries(DNS_LABEL) as [v, l] (v)}<option value={v}>{l}</option>{/each}
      </select>
    </div>

    {#each fields as f (f.key)}
      <div class="grid gap-1">
        <label for="{id}-{f.key}" class="text-muted">{f.label}</label>
        <input
          id="{id}-{f.key}"
          class="input w-full"
          type="password"
          autocomplete="new-password"
          placeholder={needCreds ? "" : "Stored; type to replace"}
          bind:value={creds[f.key]}
        />
      </div>
    {/each}

    {#if dnsProvider === "route53"}
      <div class="grid gap-1">
        <div class="flex items-baseline justify-between gap-2">
          <label for="{id}-region" class="text-muted">Region</label>
          <span class="text-xs text-muted">(optional)</span>
        </div>
        <input
          id="{id}-region"
          class="input w-full"
          autocomplete="off"
          placeholder="eu-north-1"
          bind:value={region}
        />
      </div>
    {/if}

    {#if dnsProvider}
      <div class="grid gap-1">
        <div class="flex items-baseline justify-between gap-2">
          <label for="{id}-email" class="text-muted">Contact Email</label>
          <span class="text-xs text-muted">(optional)</span>
        </div>
        <input
          id="{id}-email"
          class="input w-full"
          type="email"
          autocomplete="off"
          bind:value={acmeEmail}
        />
      </div>
    {/if}

    {#if error}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
    {/if}
    {#if problem}
      <p class="text-muted">{problem}</p>
    {/if}
  </form>

  {#snippet actions()}
    <button
      type="submit"
      form="domain-form"
      class="btn btn-primary"
      disabled={Boolean(problem) || saving}
      title={problem}
    >
      {saving ? "Saving…" : editIndex === null ? "Add" : "Save"}
    </button>
  {/snippet}
</Modal>
