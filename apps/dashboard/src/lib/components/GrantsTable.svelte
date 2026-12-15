<script lang="ts" module>
  import type { Schema } from "#lib/api/client.ts";

  export type GrantKind = Schema<"StackGrant">["kind"];
  export type GrantFieldName = Schema<"StackGrantField">["name"];

  export const GRANT_KIND_LABEL: Record<GrantKind, string> = {
    route: "route",
    storage: "storage",
    gpu: "GPU",
    egress: "outbound",
    port: "port",
    discovery: "discovery",
    announce: "announce",
    containers: "containers",
    api: "API",
  };

  /** Why an idle grant or link opens nothing now, as a short value under an "Idle" state. */
  export function idleReasonText(code?: Schema<"StackIdleGrant">["reason_code"], variable?: string): string {
    switch (code) {
      case "no_lan":
        return "LAN subnet not set";
      case "vpn_off":
        return "VPN off";
      case "no_tailnet":
        return "Tailscale not set up";
      case "variable_unset":
        return variable ? `Variable ${variable} not set` : "Variable not set";
      case "variable_invalid":
        return variable ? `Variable ${variable} not valid` : "Variable not valid";
      case "stack_stopped":
        return "Stack stopped";
      case "stack_frozen":
        return "Stack frozen";
      default:
        return "";
    }
  }

  export interface GrantFieldRow {
    name: GrantFieldName;
    value: string;
    /** Present (even if empty) when this field changed from old to value. */
    old?: string;
  }

  export interface GrantRow {
    key: string;
    kind: GrantKind;
    subject: string;
    fields: readonly GrantFieldRow[];
    reason?: string;
    mayFail?: boolean;
    requiresRestart?: boolean;
    /** Present in review mode: added, changed or removed. */
    change?: "added" | "changed" | "removed";
    /** False hides the checkbox in select mode (e.g. removed or unchanged-permission rows). */
    selectable?: boolean;
    /** True when declined or unchecked. */
    declined?: boolean;
    /** True when approved but currently opening nothing. */
    idle?: boolean;
    /** Short reason the grant is currently idle (e.g. "no tailnet"). */
    idleReason?: string;
  }
</script>

<script lang="ts">
  import Help from "./Help.svelte";
  import Pill, { type Tone } from "./Pill.svelte";

  interface Props {
    rows: readonly GrantRow[];
    /** "select" shows checkboxes (review dialog, wizard); "manage" shows Applies and Approve/Decline buttons. */
    mode: "select" | "manage";
    disabled?: boolean;
    onToggle?: (row: GrantRow, approved: boolean) => void;
  }
  let { rows, mode, disabled = false, onToggle }: Props = $props();

  const SUBJECT_HEADERS: Record<GrantKind, string> = {
    route: "Host",
    storage: "Path",
    gpu: "Device",
    egress: "Target",
    port: "Port",
    discovery: "Protocol",
    announce: "Service",
    containers: "Runtime",
    api: "Scope",
  };

  const FIELD_LABELS: Record<GrantFieldName, string> = {
    name: "Name",
    port: "Port",
    txt: "TXT",
    mount: "Mount",
    mode: "Mode",
    default: "Default",
    from: "From",
    stack_port: "Stack Port",
    max_body: "Body Limit",
    group: "Group",
    syscalls: "System Calls",
  };

  const HAS_FIELD_HELP = new Set<GrantFieldName>(["name", "txt", "mount", "default", "from", "group", "syscalls"]);

  function fieldLabel(name: GrantFieldName): string {
    return FIELD_LABELS[name];
  }

  function displayValue(kind: GrantKind, name: GrantFieldName, value: string): string {
    if (value === "") {
      if (kind === "announce" && name === "name") return "stack name";
      return "–";
    }
    return value;
  }

  function isMutedValue(kind: GrantKind, name: GrantFieldName, value: string): boolean {
    return value === "" || (kind === "announce" && name === "name" && value === "");
  }

  function rowState(row: GrantRow): { tone: Tone; word: string } {
    if (row.change === "removed") return { tone: "bad", word: "Removed" };
    if (row.declined) {
      if (mode === "select" && row.mayFail) return { tone: "warn", word: "May fail" };
      return { tone: row.mayFail ? "warn" : "idle", word: "Declined" };
    }
    if (row.idle) return { tone: "idle", word: "Idle" };
    return { tone: "ok", word: mode === "manage" ? "Active" : "Approved" };
  }

  const fieldCols = $derived.by(() => {
    const out: GrantFieldName[] = [];
    for (const r of rows) {
      for (const f of r.fields) {
        if (!out.includes(f.name)) out.push(f.name);
      }
    }
    return out;
  });

  const dedicated = $derived(fieldCols.length <= 4);

  const subjectHeader = $derived.by(() => {
    const kinds = new Set<GrantKind>(rows.map((r) => r.kind));
    if (kinds.size === 1) {
      const only = [...kinds][0]!;
      return SUBJECT_HEADERS[only];
    }
    return "Target";
  });

  const compactHelpCols = $derived(fieldCols.filter((name) => HAS_FIELD_HELP.has(name)));
</script>

{#snippet helpFor(col: GrantFieldName)}
  {#if col === "name"}
    Instance name announced on the LAN. A variable uses the host name when empty; blank uses the stack name.
  {:else if col === "txt"}
    DNS-SD text records announced with the service on the LAN.
  {:else if col === "mount"}
    Path where the host directory is bound inside the stack.
  {:else if col === "default"}
    Host path used when no value is set.
  {:else if col === "from"}
    Clients allowed to reach this port. A variable uses the addresses set for it.
  {:else if col === "group"}
    IPv4 multicast address and port relayed between the LAN and the stack.
  {:else if col === "syscalls"}
    Extra kernel system calls granted for nested containers.
  {/if}
{/snippet}

{#snippet fieldValue(row: GrantRow, f: GrantFieldRow)}
  {#if f.old !== undefined}
    <span class="inline-flex flex-wrap items-baseline gap-x-1">
      <span class="text-muted">{displayValue(row.kind, f.name, f.old)}</span>
      <span class="text-muted" aria-hidden="true">→</span>
      <span class={isMutedValue(row.kind, f.name, f.value) ? "text-muted" : ""}>{displayValue(row.kind, f.name, f.value)}</span>
    </span>
  {:else}
    <span class={isMutedValue(row.kind, f.name, f.value) ? "text-muted" : ""}>{displayValue(row.kind, f.name, f.value)}</span>
  {/if}
{/snippet}

<div class="relative overflow-x-auto">
  <table class="w-full border-collapse text-left max-sm:block">
    <thead class="max-sm:hidden">
      <tr class="border-y border-line bg-sunken">
        {#if mode === "select"}
          <th scope="col" class="w-9 px-3 py-2"><span class="sr-only">Approve</span></th>
        {/if}
        <th scope="col" class="label px-3 py-2 align-top whitespace-nowrap">Kind</th>
        <th scope="col" class="label px-3 py-2 align-top whitespace-nowrap">{subjectHeader}</th>
        {#if dedicated}
          {#each fieldCols as col (col)}
            <th scope="col" class="label px-3 py-2 align-top">
              {#if HAS_FIELD_HELP.has(col)}
                <Help label={fieldLabel(col)} class="whitespace-nowrap">{@render helpFor(col)}</Help>
              {:else}
                <span class="whitespace-nowrap">{fieldLabel(col)}</span>
              {/if}
            </th>
          {/each}
        {:else}
          <th scope="col" class="label px-3 py-2 align-top">
            {#if compactHelpCols.length > 0}
              <Help label="Fields" class="whitespace-nowrap">
                {#each compactHelpCols as col, i (col)}
                  {#if i > 0}<br />{/if}<strong class="font-medium text-fg">{fieldLabel(col)}:</strong> {@render helpFor(col)}
                {/each}
              </Help>
            {:else}
              <span class="whitespace-nowrap">Fields</span>
            {/if}
          </th>
        {/if}
        {#if mode === "manage"}
          <th scope="col" class="label px-3 py-2 align-top whitespace-nowrap">Applies</th>
        {/if}
        <th scope="col" class="label px-3 py-2 align-top whitespace-nowrap">State</th>
        {#if mode === "manage"}
          <th scope="col" class="px-3 py-2"><span class="sr-only">Action</span></th>
        {/if}
      </tr>
    </thead>
    <tbody class="max-sm:block max-sm:divide-y max-sm:divide-line max-sm:border-y max-sm:border-line">
      {#each rows as row (`${row.change ?? ""}:${row.key}`)}
        {@const st = rowState(row)}
        {@const hasCheckbox = mode === "select" && row.selectable !== false && row.change !== "removed"}
        {@const removed = row.change === "removed"}
        {@const fieldsByName = dedicated ? new Map(row.fields.map((f) => [f.name, f])) : null}
        <tr
          class="border-b border-line last:border-0 max-sm:grid max-sm:grid-cols-[auto_minmax(0,1fr)_auto] max-sm:items-start max-sm:gap-x-2.5 max-sm:gap-y-1 max-sm:border-0 max-sm:py-3 {removed
            ? 'text-muted'
            : ''}"
        >
          {#if mode === "select"}
            <td
              class="w-9 px-3 py-2.5 align-middle {hasCheckbox
                ? 'max-sm:col-start-1 max-sm:row-span-2 max-sm:row-start-1 max-sm:w-auto max-sm:p-0 max-sm:pt-0.5'
                : 'max-sm:hidden'}"
            >
              {#if hasCheckbox}
                <input
                  type="checkbox"
                  class="block size-4 accent-accent"
                  checked={!row.declined}
                  {disabled}
                  aria-label="Approve {GRANT_KIND_LABEL[row.kind]} {row.subject}"
                  onchange={(e) => onToggle?.(row, e.currentTarget.checked)}
                />
              {/if}
            </td>
          {/if}

          <td
            class="label px-3 py-2.5 align-middle whitespace-nowrap {hasCheckbox
              ? 'max-sm:col-start-2 max-sm:row-start-1 max-sm:p-0'
              : 'max-sm:col-span-2 max-sm:col-start-1 max-sm:row-start-1 max-sm:p-0'}"
          >
            {GRANT_KIND_LABEL[row.kind]}
          </td>

          <td
            class="min-w-0 px-3 py-2.5 align-middle {hasCheckbox
              ? 'max-sm:col-start-2 max-sm:row-start-2 max-sm:p-0'
              : 'max-sm:col-span-2 max-sm:col-start-1 max-sm:row-start-2 max-sm:p-0'}"
          >
            {#if row.reason}
              <Help label={row.subject} title={row.subject} class="block max-w-full truncate sm:max-w-xs">{row.reason}</Help>
            {:else}
              <span class="block max-w-full truncate sm:max-w-xs" title={row.subject}>{row.subject}</span>
            {/if}
          </td>

          {#if dedicated}
            {#each fieldCols as col (col)}
              {@const f = fieldsByName?.get(col)}
              {#if f}
                <td
                  class="px-3 py-2.5 align-middle max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-baseline max-sm:gap-x-3 max-sm:p-0 max-sm:pt-0.5"
                >
                  <span class="label whitespace-nowrap sm:hidden">{fieldLabel(col)}</span>
                  <span class="min-w-0">{@render fieldValue(row, f)}</span>
                </td>
              {:else}
                <td class="px-3 py-2.5 align-middle text-muted max-sm:hidden">–</td>
              {/if}
            {/each}
          {:else if row.fields.length > 0}
            <td class="px-3 py-2.5 align-middle max-sm:col-span-full max-sm:p-0 max-sm:pt-1">
              <dl class="flex flex-wrap gap-x-4 gap-y-1 max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-baseline max-sm:gap-x-3 max-sm:gap-y-1">
                {#each row.fields as f (f.name)}
                  <div class="contents sm:flex sm:items-baseline sm:gap-1.5">
                    <dt class="label whitespace-nowrap">{fieldLabel(f.name)}</dt>
                    <dd class="min-w-0">{@render fieldValue(row, f)}</dd>
                  </div>
                {/each}
              </dl>
            </td>
          {:else}
            <td class="px-3 py-2.5 align-middle text-muted max-sm:hidden">–</td>
          {/if}

          {#if mode === "manage"}
            <td
              class="px-3 py-2.5 align-middle whitespace-nowrap text-muted max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-baseline max-sm:gap-x-3 max-sm:p-0 max-sm:pt-0.5"
            >
              <span class="label whitespace-nowrap sm:hidden">Applies</span>
              <span>{row.requiresRestart ? "After restart" : "Now"}</span>
            </td>
          {/if}

          <td
            class="px-3 py-2.5 align-middle {mode === 'select'
              ? 'whitespace-nowrap max-sm:col-start-3 max-sm:row-start-1 max-sm:justify-self-end max-sm:p-0'
              : 'max-sm:col-span-full max-sm:grid max-sm:grid-cols-[6.5rem_minmax(0,1fr)] max-sm:items-center max-sm:gap-x-3 max-sm:p-0 max-sm:pt-0.5'}"
          >
            {#if mode === "manage"}
              <span class="label whitespace-nowrap sm:hidden">State</span>
            {/if}
            <span class="inline-flex flex-wrap items-baseline gap-x-1.5">
              <Pill tone={st.tone}>{st.word}</Pill>
              {#if row.idle && !row.declined && row.idleReason}
                <span class="text-xs text-muted">{row.idleReason}</span>
              {/if}
            </span>
          </td>

          {#if mode === "manage"}
            <td class="px-3 py-2.5 text-right align-middle whitespace-nowrap max-sm:col-start-3 max-sm:row-span-2 max-sm:row-start-1 max-sm:justify-self-end max-sm:p-0">
              <button type="button" class="btn btn-sm" {disabled} onclick={() => onToggle?.(row, Boolean(row.declined))}>
                {row.declined ? "Approve" : "Decline"}
              </button>
            </td>
          {/if}
        </tr>
      {/each}
    </tbody>
  </table>
</div>
