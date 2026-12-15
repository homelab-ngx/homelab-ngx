<script lang="ts">
  import { ExternalLink } from "@lucide/svelte";
  import { api, call, describe, type Stack } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import { routePill, type HostSettings, type Route, type RouteStatus, type TunnelStatus } from "#lib/host.ts";
  import type { HostRoute } from "#lib/routes.ts";
  import TunnelRouteForm from "./TunnelRouteForm.svelte";

  interface Props {
    tunnel: HostSettings["tunnel"];
    domain: HostSettings["domain"];
    status: TunnelStatus | undefined;
    stacks: Stack[] | undefined;
    hostRoutes?: readonly HostRoute[] | undefined;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
    onRecheck: (hostname: string) => Promise<void>;
  }
  let { tunnel, domain, status, stacks, hostRoutes, readOnly, onSaved, onRecheck }: Props = $props();

  let formOpen = $state(false);
  let editIndex = $state<number | null>(null);
  let removeIndex = $state<number | null>(null);
  let removing = $state(false);
  let markingIndex = $state<number | null>(null);
  let checkingHost = $state("");
  let error = $state("");

  const tunnelOn = $derived(tunnel.enabled && tunnel.credentials_set);
  const statusMap = $derived(
    new Map<string, RouteStatus>((status?.routes ?? []).map((r) => [`${r.hostname.toLowerCase()}\0${r.path ?? ""}`, r])),
  );
  const removeTarget = $derived(removeIndex !== null ? tunnel.routes[removeIndex] : undefined);
  const openCount = $derived(
    tunnelOn ? tunnel.routes.filter((r) => routePill(statusFor(r), tunnelOn).word === "open").length : 0,
  );

  function statusFor(r: Route): RouteStatus | undefined {
    return statusMap.get(`${r.hostname.toLowerCase()}\0${r.path ?? ""}`);
  }

  function routePayload(routes: readonly Route[]) {
    return routes.map((r) => ({
      hostname: r.hostname,
      target: r.target,
      ...(r.path ? { path: r.path } : {}),
      ...(r.public ? { public: true } : {}),
    }));
  }

  function openAdd() {
    editIndex = null;
    formOpen = true;
  }

  function openEdit(i: number) {
    editIndex = i;
    formOpen = true;
  }

  async function recheck(hostname: string) {
    checkingHost = hostname;
    error = "";
    try {
      await onRecheck(hostname);
    } catch (e) {
      error = describe(e);
    } finally {
      checkingHost = "";
    }
  }

  async function setPublic(i: number, isPublic: boolean) {
    if (markingIndex !== null) return;
    markingIndex = i;
    error = "";
    const routes = routePayload(tunnel.routes.map((r, idx) => (idx === i ? { ...r, public: isPublic } : r)));
    try {
      const saved = await call<HostSettings>(api.PUT("/host-settings/tunnel", { body: { enabled: tunnel.enabled, routes } }));
      onSaved(saved);
    } catch (e) {
      error = describe(e);
    } finally {
      markingIndex = null;
    }
  }

  async function confirmRemove() {
    if (removeIndex === null || removing) return;
    removing = true;
    error = "";
    const routes = routePayload(tunnel.routes.filter((_, idx) => idx !== removeIndex));
    try {
      const saved = await call<HostSettings>(api.PUT("/host-settings/tunnel", { body: { enabled: tunnel.enabled, routes } }));
      onSaved(saved);
      removeIndex = null;
    } catch (e) {
      error = describe(e);
    } finally {
      removing = false;
    }
  }

  function rowItems(r: Route, i: number): MenuItem[] {
    const items: MenuItem[] = [];
    if (!readOnly) items.push({ label: "Edit Route", onSelect: () => openEdit(i) });
    if (!readOnly && r.public) {
      items.push({
        label: "Unmark Public",
        disabled: markingIndex !== null,
        onSelect: () => void setPublic(i, false),
      });
    }
    items.push({
      label: checkingHost === r.hostname ? "Checking…" : "Check Again",
      disabled: !tunnelOn || checkingHost === r.hostname,
      title: tunnelOn ? undefined : "Turn the tunnel on first.",
      onSelect: () => void recheck(r.hostname),
    });
    if (!readOnly) items.push({ label: "Remove Route…", danger: true, onSelect: () => (removeIndex = i) });
    return items;
  }
</script>

<section>
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h2 class="label">Routes</h2>
    {#if !readOnly}
      <button type="button" class="btn btn-sm" onclick={openAdd}>Add Route</button>
    {/if}
  </div>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if openCount > 0}
    <p role="status" class="mt-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      {openCount} {openCount === 1 ? "route answers" : "routes answer"} without Cloudflare Access. Add Access at Cloudflare, or mark {openCount === 1 ? "it" : "them"} public.
    </p>
  {/if}

  {#if tunnel.routes.length === 0}
    <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No tunnel routes.</p>
  {:else}
    <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
      <table class="w-full border-collapse text-left">
        <thead>
          <tr class="border-b border-line bg-sunken">
            <th class="label px-3 py-2">Public Name</th>
            <th class="label px-3 py-2 max-sm:hidden">Serves</th>
            <th class="label px-3 py-2 max-sm:hidden">Path</th>
            <th class="label px-3 py-2">
              <Help label="State">
                Protected: behind Cloudflare Access. Public: marked open to anyone. Open: reachable without Cloudflare Access. No target:
                the target matches no stack route.
              </Help>
            </th>
            <th class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#each tunnel.routes as r, i (`${r.hostname}\0${r.path ?? ""}`)}
            {@const rs = statusFor(r)}
            {@const pill = routePill(rs, tunnelOn)}
            <tr class="border-t border-line first:border-t-0">
              <td class="px-3 py-2.5">
                <a class="link inline-flex items-center gap-1" href="https://{r.hostname}" target="_blank" rel="noopener noreferrer">
                  {r.hostname}<ExternalLink class="size-3 shrink-0" aria-hidden="true" />
                </a>
                <dl class="mt-0.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs sm:hidden">
                  <dt class="text-muted">Serves</dt>
                  <dd class="truncate">{r.target}</dd>
                  {#if r.path}
                    <dt class="text-muted">Path</dt>
                    <dd class="truncate">{r.path}</dd>
                  {/if}
                </dl>
                {#if rs?.dns === "failed" && rs.dns_error}
                  <div class="mt-0.5 text-xs text-bad">{rs.dns_error}</div>
                {/if}
              </td>
              <td class="px-3 py-2.5 max-sm:hidden">{r.target}</td>
              <td class="px-3 py-2.5 max-sm:hidden">{#if r.path}{r.path}{:else}<span class="text-muted">all</span>{/if}</td>
              <td class="px-3 py-2.5">
                <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <Pill tone={pill.tone}>{pill.word}</Pill>
                  {#if pill.word === "open" && !readOnly}
                    <button
                      type="button"
                      class="btn btn-sm"
                      disabled={markingIndex !== null}
                      onclick={() => void setPublic(i, true)}
                    >
                      {markingIndex === i ? "Saving…" : "Mark Public"}
                    </button>
                  {/if}
                </div>
              </td>
              <td class="px-3 py-2.5 text-right">
                <RowMenu name={r.hostname} items={rowItems(r, i)} />
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</section>

{#if formOpen}
  <TunnelRouteForm
    open={formOpen}
    onOpenChange={(o) => (formOpen = o)}
    {tunnel}
    {domain}
    {stacks}
    {hostRoutes}
    {editIndex}
    {onSaved}
  />
{/if}

<Modal
  open={removeIndex !== null}
  onOpenChange={(o) => !o && (removeIndex = null)}
  title={removeTarget ? `Remove Route "${removeTarget.hostname}"` : "Remove Route"}
>
  {#if removeTarget}
    <p>You are about to remove the route. The tunnel stops serving {removeTarget.hostname}.</p>
    <p class="mt-2 text-muted">The DNS CNAME record stays at Cloudflare until removed there.</p>
  {/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={removing} onclick={confirmRemove}>
      {removing ? "Removing…" : "Remove"}
    </button>
  {/snippet}
</Modal>
