<script lang="ts">
  import { Plus } from "@lucide/svelte";
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Modal from "#lib/components/Modal.svelte";
  import RowMenu, { type MenuItem } from "#lib/components/RowMenu.svelte";
  import { changed, joinList, splitList, type HostSettings, type Opening } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";

  interface Props {
    anchor?: string;
    class?: string;
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
  }
  let { anchor, class: className = "", settings, readOnly, onSaved }: Props = $props();
  const id = $props.id();

  type DraftOpening = { port: number; proto: "tcp" | "udp"; from: string[]; note?: string };
  const stored = (): DraftOpening[] =>
    settings.firewall.openings.map((o) => ({
      port: o.port,
      proto: o.proto,
      from: [...(o.from ?? [])],
      ...(o.note ? { note: o.note } : {}),
    }));

  let openings = $state<DraftOpening[]>(untrack(stored));
  const body = (): Opening[] =>
    openings.map((o) => ({
      port: o.port,
      proto: o.proto,
      from: o.from,
      ...(o.note ? { note: o.note } : {}),
    }));

  let modalOpen = $state(false);
  let editIndex = $state<number | null>(null);
  let portInput = $state("");
  let protoInput = $state<"tcp" | "udp">("tcp");
  let fromInput = $state("");
  let noteInput = $state("");
  let portTouched = $state(false);
  let submitted = $state(false);

  const parsedPort = $derived.by(() => {
    const s = portInput.trim();
    if (!/^\d+$/.test(s)) return Number.NaN;
    const n = Number(s);
    return Number.isInteger(n) && n >= 1 && n <= 65535 ? n : Number.NaN;
  });

  const portProblem = $derived.by(() => {
    if (!portInput.trim()) return "Enter a port from 1 to 65535.";
    return Number.isNaN(parsedPort) ? "Enter a port from 1 to 65535." : "";
  });

  const showPortProblem = $derived(Boolean(portProblem && (portTouched || submitted)));

  function openAdd() {
    editIndex = null;
    portInput = "";
    protoInput = "tcp";
    fromInput = "";
    noteInput = "";
    portTouched = false;
    submitted = false;
    modalOpen = true;
  }

  function openEdit(index: number) {
    const o = openings[index];
    if (!o) return;
    editIndex = index;
    portInput = String(o.port);
    protoInput = o.proto;
    fromInput = joinList(o.from);
    noteInput = o.note ?? "";
    portTouched = false;
    submitted = false;
    modalOpen = true;
  }

  function saveOpening(e: SubmitEvent) {
    e.preventDefault();
    submitted = true;
    if (Number.isNaN(parsedPort)) return;
    const trimmedNote = noteInput.trim();
    const next: DraftOpening = {
      port: parsedPort,
      proto: protoInput,
      from: splitList(fromInput),
      ...(trimmedNote ? { note: trimmedNote } : {}),
    };
    if (editIndex === null) openings.push(next);
    else openings[editIndex] = next;
    modalOpen = false;
  }

  function rowItems(index: number): MenuItem[] {
    return [
      { label: "Edit Opening", onSelect: () => openEdit(index) },
      { label: "Remove Opening", danger: true, separatorBefore: true, onSelect: () => openings.splice(index, 1) },
    ];
  }
</script>

<HostCard
  flat
  {anchor}
  class={className}
  title="Firewall"
  subtitle="Inbound ports open to the host, besides the built-in ones."
  {readOnly}
  dirty={changed(openings, stored())}
  apply={async () => onSaved(await call(api.PUT("/host-settings/firewall", { body: { openings: body() } })))}
  reset={() => (openings = stored())}
>
  {#snippet headerActions()}
    {#if !readOnly}
      <button type="button" class="btn" onclick={openAdd}>
        <Plus class="size-4 shrink-0" aria-hidden="true" />
        <span>Add Opening</span>
      </button>
    {/if}
  {/snippet}

  {#if openings.length === 0}
    <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">No extra firewall openings.</p>
  {:else}
    <div class="overflow-x-auto rounded-lg border border-line bg-surface">
      <table class="w-full border-collapse text-left">
        <thead>
          <tr class="border-b border-line bg-sunken">
            <th scope="col" class="label px-3 py-2">Port</th>
            <th scope="col" class="label px-3 py-2">Protocol</th>
            <th scope="col" class="label px-3 py-2 max-sm:hidden">From</th>
            <th scope="col" class="label px-3 py-2 max-sm:hidden">Note</th>
            {#if !readOnly}<th scope="col" class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>{/if}
          </tr>
        </thead>
        <tbody class="divide-y divide-line">
          {#each openings as o, i (`${o.port}-${o.proto}-${i}`)}
            <tr>
              <td class="px-3 py-2.5 align-top">
                <span class="font-medium tabular-nums">{o.port}</span>
                <dl class="mt-0.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs sm:hidden">
                  <dt class="text-muted">From</dt>
                  <dd class="tabular-nums">{o.from.length > 0 ? o.from.join(", ") : "Anyone"}</dd>
                  {#if o.note}
                    <dt class="text-muted">Note</dt>
                    <dd>{o.note}</dd>
                  {/if}
                </dl>
              </td>
              <td class="px-3 py-2.5 align-top">{o.proto.toUpperCase()}</td>
              <td class="px-3 py-2.5 align-top max-sm:hidden">
                {#if o.from.length > 0}
                  <span class="tabular-nums">{o.from.join(", ")}</span>
                {:else}
                  <span class="text-muted">Anyone</span>
                {/if}
              </td>
              <td class="px-3 py-2.5 align-top max-sm:hidden">
                {#if o.note}
                  {o.note}
                {:else}
                  <span class="text-muted">–</span>
                {/if}
              </td>
              {#if !readOnly}
                <td class="px-3 py-2.5 text-right align-top">
                  <RowMenu name="{o.port}/{o.proto.toUpperCase()}" items={rowItems(i)} />
                </td>
              {/if}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</HostCard>

<Modal
  open={modalOpen}
  onOpenChange={(o) => (modalOpen = o)}
  title={editIndex === null ? "Add Opening" : "Edit Opening"}
>
  <form id="{id}-opening" class="grid gap-4" novalidate onsubmit={saveOpening}>
    <div class="grid gap-3 sm:grid-cols-2">
      <div class="grid gap-1">
        <label for="{id}-port" class="text-muted">Port</label>
        <input
          id="{id}-port"
          class="input tabular-nums"
          type="text"
          inputmode="numeric"
          autocomplete="off"
          placeholder="8080"
          aria-invalid={showPortProblem || undefined}
          value={portInput}
          oninput={(e) => {
            portTouched = true;
            portInput = e.currentTarget.value;
          }}
          onchange={() => (portTouched = true)}
        />
      </div>
      <div class="grid gap-1">
        <label for="{id}-proto" class="text-muted">Protocol</label>
        <select id="{id}-proto" class="input" bind:value={protoInput}>
          <option value="tcp">TCP</option>
          <option value="udp">UDP</option>
        </select>
      </div>
    </div>

    <div class="grid gap-1">
      <div class="flex items-baseline justify-between gap-2">
        <label for="{id}-from" class="text-muted">From</label>
        <span class="text-xs text-muted">optional</span>
      </div>
      <input id="{id}-from" class="input" autocomplete="off" placeholder="192.168.1.0/24" bind:value={fromInput} />
    </div>

    <div class="grid gap-1">
      <div class="flex items-baseline justify-between gap-2">
        <label for="{id}-note" class="text-muted">Note</label>
        <span class="text-xs text-muted">optional</span>
      </div>
      <input id="{id}-note" class="input" autocomplete="off" placeholder="Media server" bind:value={noteInput} />
    </div>
  </form>

  {#snippet notice()}
    {#if showPortProblem}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{portProblem}</p>
    {/if}
  {/snippet}

  {#snippet actions()}
    <button type="submit" form="{id}-opening" class="btn btn-primary">
      {editIndex === null ? "Add Opening" : "Save"}
    </button>
  {/snippet}
</Modal>
