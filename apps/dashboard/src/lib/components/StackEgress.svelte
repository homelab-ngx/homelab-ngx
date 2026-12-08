<script lang="ts">
  import { useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, type Schema, type Stack } from "#lib/api/client.ts";
  import { keys, markStale } from "#lib/api/queries.ts";
  import { idleReasonText } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";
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
  let destKind = $state<DestKind>("lan");
  let customTo = $state("");
  let portInput = $state("");
  let proto = $state<"tcp" | "udp">("tcp");
  let pending = $state(false);
  let error = $state("");
  let note = $state("");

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
    if (lo < 1 || lo > 65535) return "The port must be between 1 and 65535.";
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

  async function save(next: Schema<"StackEgressIn">[], message: string) {
    pending = true;
    error = "";
    note = "";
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
    } catch (e) {
      error = describe(e);
    } finally {
      pending = false;
    }
  }

  function addEntry(e: SubmitEvent) {
    e.preventDefault();
    if (!canAdd || unreadable || pending) return;
    const parsed = parsePortInput(portInput);
    if (typeof parsed === "string") {
      error = parsed;
      note = "";
      return;
    }
    const entry: Schema<"StackEgressIn"> = {
      to: effectiveTo,
      port: parsed.port,
      ...(parsed.port_end ? { port_end: parsed.port_end } : {}),
      proto,
    };
    portInput = "";
    if (destKind === "custom") customTo = "";
    void save([...toInputs(entries), entry], `Allowed ${destLabel(entry.to)} ${formatPort(entry)}.`);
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

<section id="outbound" class="card" aria-labelledby="{id}-h">
  <h2 id="{id}-h" class="font-semibold">
    <Help label="Outbound Access">
      Extra outbound destinations opened here on top of approved grants: a host network, the host, or an IPv4 address or CIDR, with one port or a range. Changes reload the firewall now.
    </Help>
  </h2>

  {#if entries.length > 0}
    <table class="mt-2 w-full border-collapse text-left max-sm:block">
      <thead class="max-sm:hidden">
        <tr class="border-y border-line bg-sunken">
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
          <tr class="border-b border-line last:border-0 max-sm:grid max-sm:grid-cols-[minmax(0,1fr)_auto] max-sm:items-center max-sm:gap-x-3 max-sm:gap-y-1 max-sm:border-0 max-sm:py-2">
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
                <Pill tone={e.idle ? "idle" : "ok"}>{e.idle ? "idle" : "allowed"}</Pill>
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
                Remove Grant
              </button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {:else}
    <p class="py-2 text-muted">No outbound destinations have been added.</p>
  {/if}

  <form class="flex flex-wrap items-center gap-2 border-t border-line pt-3" onsubmit={addEntry}>
    <select
      class="input w-auto"
      aria-label="Destination"
      disabled={pending || unreadable}
      bind:value={destKind}
    >
      <option value="lan">LAN</option>
      <option value="vpn">VPN</option>
      <option value="tailnet">Tailnet</option>
      <option value="host">Host</option>
      <option value="custom">Custom</option>
    </select>
    {#if destKind === "custom"}
      <input
        type="text"
        class="input w-auto min-w-0 flex-1 basis-44"
        aria-label="Custom address or CIDR"
        placeholder="192.168.1.20 or 10.0.0.0/24"
        disabled={pending || unreadable}
        bind:value={customTo}
      />
    {/if}
    <input
      type="text"
      class="input w-44"
      aria-label="Port or range"
      placeholder="8080 or 8000-8100"
      disabled={pending || unreadable}
      bind:value={portInput}
    />
    <select
      class="input w-24"
      aria-label="Protocol"
      disabled={pending || unreadable}
      bind:value={proto}
    >
      <option value="tcp">TCP</option>
      <option value="udp">UDP</option>
    </select>
    <button type="submit" class="btn" disabled={pending || unreadable || !canAdd}>
      {pending ? "Saving…" : "Allow"}
    </button>
  </form>

  {#if error}
    <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if note}
    <p role="status" class="mt-2 text-muted">{note}</p>
  {/if}
</section>
