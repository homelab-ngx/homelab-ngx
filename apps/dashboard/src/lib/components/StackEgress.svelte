<script lang="ts">
  import { Plus } from "@lucide/svelte";
  import { useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { idleReasonText } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();

  const entries = $derived(stack.added_egress ?? []);
  const unreadable = $derived(Boolean(stack.variables_error));

  type DestKind = "lan" | "vpn" | "tailnet" | "host" | "custom";
  let adding = $state(false);
  let destKind = $state<DestKind>("lan");
  let customTo = $state("");
  let portInput = $state("");
  let proto = $state<"tcp" | "udp">("tcp");
  let pending = $state(false);
  let error = $state("");
  let modalError = $state("");
  let note = $state("");

  function openAdd() {
    destKind = "lan";
    customTo = "";
    portInput = "";
    proto = "tcp";
    modalError = "";
    adding = true;
  }

  const effectiveTo = $derived(destKind === "custom" ? customTo.trim() : destKind);
  const canAdd = $derived(Boolean(effectiveTo && portInput.trim()));

  function destLabel(to: string): string {
    switch (to) {
      case "lan":
        return "LAN";
      case "vpn":
        return "VPN";
      case "tailnet":
        return "Tailnet";
      case "host":
        return "Host";
      default:
        return to;
    }
  }

  function formatPort(e: { port: number; port_end?: number; proto: string }): string {
    return e.port_end && e.port_end > e.port ? `${e.port}-${e.port_end}/${e.proto}` : `${e.port}/${e.proto}`;
  }

  function parsePortInput(raw: string): { port: number; port_end?: number } | string {
    const s = raw.trim();
    const m = /^(\d+)(?:-(\d+))?$/.exec(s);
    if (!m) return "Enter a port, such as 8080, or a range, such as 8000-8100.";
    const lo = Number(m[1]);
    const hi = m[2] ? Number(m[2]) : 0;
    if (lo < 1 || lo > 65535) return "Enter a port from 1 to 65535.";
    if (hi !== 0) {
      if (hi < 1 || hi > 65535) return "The range must end between 1 and 65535.";
      if (hi < lo) return "The range must not end before it starts.";
      if (hi > lo) return { port: lo, port_end: hi };
    }
    return { port: lo };
  }

  function toInputs(list: Schema<"StackEgress">[]): Schema<"StackEgressIn">[] {
    return list.map((e) => ({
      to: e.to,
      port: e.port,
      ...(e.port_end && e.port_end > e.port ? { port_end: e.port_end } : {}),
      proto: e.proto,
    }));
  }

  async function save(next: Schema<"StackEgressIn">[], message: string, fromModal = false) {
    pending = true;
    note = "";
    if (fromModal) modalError = "";
    else error = "";
    try {
      const updated = await call<Stack>(
        api.PUT("/stacks/{name}/egress", {
          params: { path: { name: stack.name } },
          body: { egress: next },
        }),
      );
      client.setQueryData(keys.stack(stack.name), updated);
      note = message;
      void markStale(client, "stacks");
      if (fromModal) {
        portInput = "";
        customTo = "";
        adding = false;
      }
    } catch (e) {
      if (fromModal) modalError = describe(e);
      else error = describe(e);
    } finally {
      pending = false;
    }
  }

  function addEntry(e: SubmitEvent) {
    e.preventDefault();
    if (!canAdd || unreadable || pending) return;
    const parsed = parsePortInput(portInput);
    if (typeof parsed === "string") {
      modalError = parsed;
      note = "";
      return;
    }
    const entry: Schema<"StackEgressIn"> = {
      to: effectiveTo,
      port: parsed.port,
      ...(parsed.port_end ? { port_end: parsed.port_end } : {}),
      proto,
    };
    void save([...toInputs(entries), entry], `Allowed ${destLabel(entry.to)} ${formatPort(entry)}.`, true);
  }

  function removeEntry(target: Schema<"StackEgress">) {
    if (unreadable || pending) return;
    const next = toInputs(
      entries.filter(
        (e) =>
          !(
            e.to === target.to &&
            e.port === target.port &&
            (e.port_end ?? 0) === (target.port_end ?? 0) &&
            e.proto === target.proto
          ),
      ),
    );
    void save(next, `Removed ${destLabel(target.to)} ${formatPort(target)}.`);
  }
</script>

<section id="outbound" class="border-t border-line pt-6 scroll-mt-16" aria-labelledby="{id}-h">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 id="{id}-h" class="text-base md:text-lg font-semibold tracking-tight">
        <Help label="Outbound Access">
          Extra outbound destinations opened here on top of approved grants: a host network, the host, or an IPv4 address or CIDR, with one port or a range. Changes reload the firewall now.
        </Help>
      </h2>
      <p class="mt-0.5 text-muted">Extra outbound rules opened on top of grants.</p>
    </div>
    <button
      type="button"
      class="btn btn-sm shrink-0"
      disabled={pending || unreadable}
      title={unreadable ? "Variables cannot be read." : undefined}
      onclick={openAdd}
    >
      <Plus class="size-3.5 shrink-0" aria-hidden="true" />
      <span>Add Rule</span>
    </button>
  </div>

  {#if entries.length > 0}
    <div class="mt-3 overflow-hidden rounded-lg border border-line bg-surface">
      <div class="overflow-x-auto">
        <table class="w-full border-collapse text-left max-sm:block">
          <thead class="max-sm:hidden">
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-2">Destination</th>
              <th scope="col" class="label px-3 py-2">Port</th>
              <th scope="col" class="label px-3 py-2">Addresses</th>
              <th scope="col" class="label px-3 py-2">State</th>
              <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody class="max-sm:block max-sm:divide-y max-sm:divide-line">
            {#each entries as e (`${e.to}|${e.port}|${e.port_end ?? 0}|${e.proto}`)}
              {@const portSpec = formatPort(e)}
              {@const label = destLabel(e.to)}
              {@const addrs =
                e.addresses?.length && !(e.addresses.length === 1 && (e.addresses[0] === e.to || e.addresses[0] === `${e.to}/32`))
                  ? e.addresses.join(", ")
                  : ""}
              {@const idleText = e.idle ? idleReasonText(e.idle_reason_code) : ""}
              <tr class="border-b border-line last:border-0 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:items-center max-sm:gap-x-3 max-sm:gap-y-1 max-sm:border-0 max-sm:px-3 max-sm:py-2.5">
                <td class="min-w-0 px-3 py-2 align-middle font-medium max-sm:p-0">{label}</td>
                <td class="px-3 py-2 align-middle whitespace-nowrap max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0">
                  <span class="label sm:hidden">Port</span>
                  <span>{portSpec}</span>
                </td>
                <td class="px-3 py-2 align-middle max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:gap-x-3 max-sm:p-0">
                  <span class="label sm:hidden">Addresses</span>
                  <span class="break-words {addrs ? '' : 'text-muted'}">{addrs || "–"}</span>
                </td>
                <td class="px-3 py-2 align-middle max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-center max-sm:gap-x-3 max-sm:p-0">
                  <span class="label sm:hidden">State</span>
                  <span class="inline-flex flex-wrap items-baseline gap-x-1.5">
                    <Pill tone={e.idle ? "idle" : "ok"}>{e.idle ? "Idle" : "Active"}</Pill>
                    {#if idleText}<span class="text-xs text-muted">{idleText}</span>{/if}
                  </span>
                </td>
                <td class="px-3 py-2 text-right align-middle max-sm:col-start-2 max-sm:row-start-1 max-sm:p-0">
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={pending || unreadable}
                    aria-label="Remove {label} {portSpec}"
                    onclick={() => removeEntry(e)}
                  >
                    Remove Rule
                  </button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {:else}
    <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No extra outbound rules.</p>
  {/if}

  {#if error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if note}
    <p role="status" class="mt-3 text-muted">{note}</p>
  {/if}
</section>

<Modal
  open={adding}
  onOpenChange={(o) => {
    if (!o && pending) return;
    adding = o;
    if (!o) modalError = "";
  }}
  title="Add Outbound Rule"
>
  <form id="{id}-form" class="grid gap-4" onsubmit={addEntry}>
    <div class="grid gap-1">
      <label for="{id}-dest" class="text-muted">Destination</label>
      <select
        id="{id}-dest"
        class="input"
        disabled={pending || unreadable}
        bind:value={destKind}
      >
        <option value="lan">LAN</option>
        <option value="vpn">VPN</option>
        <option value="tailnet">Tailnet</option>
        <option value="host">Host</option>
        <option value="custom">Custom</option>
      </select>
    </div>

    {#if destKind === "custom"}
      <div class="grid gap-1">
        <label for="{id}-custom" class="text-muted">Address or CIDR</label>
        <input
          id="{id}-custom"
          type="text"
          class="input"
          placeholder="192.168.1.20 or 10.0.0.0/24"
          autocomplete="off"
          disabled={pending || unreadable}
          bind:value={customTo}
        />
      </div>
    {/if}

    <div class="grid gap-3 sm:grid-cols-[minmax(0,1fr)_7rem]">
      <div class="grid gap-1">
        <label for="{id}-port" class="text-muted">Port or Range</label>
        <input
          id="{id}-port"
          type="text"
          class="input"
          placeholder="8080 or 8000-8100"
          autocomplete="off"
          disabled={pending || unreadable}
          bind:value={portInput}
        />
      </div>
      <div class="grid gap-1">
        <label for="{id}-proto" class="text-muted">Protocol</label>
        <select
          id="{id}-proto"
          class="input"
          disabled={pending || unreadable}
          bind:value={proto}
        >
          <option value="tcp">TCP</option>
          <option value="udp">UDP</option>
        </select>
      </div>
    </div>

    {#if modalError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{modalError}</p>
    {/if}
  </form>

  {#snippet actions()}
    <button
      type="submit"
      form="{id}-form"
      class="btn btn-primary"
      disabled={pending || unreadable || !canAdd}
      title={!canAdd ? "Enter a destination and port first." : undefined}
    >
      {pending ? "Saving…" : "Allow"}
    </button>
  {/snippet}
</Modal>
