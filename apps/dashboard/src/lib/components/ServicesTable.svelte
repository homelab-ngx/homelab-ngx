<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { api, call, describe, ProblemError, type ServiceInfo, type Stack } from "#lib/api/client.ts";
  import { fetchAssistant, keys, markStale } from "#lib/api/queries.ts";
  import { bytes, cpu } from "#lib/format.ts";
  import {
    dependentsOf,
    isRequiredService,
    joinNames,
    needsOf,
    resolvedServices,
    serviceAllUnits,
    serviceDisplayName,
    serviceForUnit,
    stripServiceSuffix,
    wouldDisableAll,
  } from "#lib/stack-wizard.ts";
  import { hostUnitName, logId, serviceIcon, shortName, unitIcon, unitTone, unitWord } from "#lib/stacks.ts";
  import AskDialog from "./ask/AskDialog.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";
  import RowMenu from "./RowMenu.svelte";
  import StackIcon from "./StackIcon.svelte";

  interface Props {
    stack: Stack;
    /** The stack's own services (servicesOf). */
    services: ServiceInfo[];
  }
  let { stack, services }: Props = $props();

  interface DisableTarget {
    title: string;
    unit: string;
    mainUnit: string | null;
    groupUnits: string[];
    deps: string[];
  }
  interface EnableTarget {
    title: string;
    unit: string;
    needs: string[];
  }

  const client = useQueryClient();
  let actionError = $state("");
  /** The service the operator is asked to confirm disabling. */
  let disabling = $state<DisableTarget | null>(null);
  /** The disabled service whose dependencies will also be enabled on confirm. */
  let enabling = $state<EnableTarget | null>(null);
  let maskError = $state("");
  /** The failed service the assistant is asked about. */
  let askOf = $state<{ title: string; unit: string } | null>(null);
  const assistant = createQuery(() => ({ queryKey: keys.assistant, queryFn: fetchAssistant }));
  const assistantOn = $derived(!!assistant.data && assistant.data.provider !== "none");

  const svcList = $derived(resolvedServices(stack.approved ?? stack.fetched));
  const svcByUnit = $derived(new Map(svcList.map((s) => [s.unit, s])));
  const disabledSet = $derived.by(() => {
    const set = new Set(stack.disabled_services ?? []);
    if (set.size > 0) return set;
    for (const u of services) {
      if (!u.masked) continue;
      const svc = serviceForUnit(svcList, stack.name, u.unit_name);
      if (svc) set.add(svc.unit);
    }
    return set;
  });

  const nameOfUnit = (u: string) => {
    const svc = svcByUnit.get(u) ?? serviceForUnit(svcList, stack.name, u);
    return svc ? serviceDisplayName(svc, stack.name) : shortName(stack.name, u);
  };

  const hostLabelOf = (u: string) => stripServiceSuffix(hostUnitName(stack.name, u));

  const iconOfMain = (u: string) => {
    const svc = svcByUnit.get(u) ?? serviceForUnit(svcList, stack.name, u);
    return svc ? serviceIcon(stack, svc) : undefined;
  };

  function depDisableText(deps: string[]): string {
    const names = joinNames(deps.map(nameOfUnit));
    return deps.length === 1
      ? `${names} needs it and is disabled too. Both stop now and stay stopped until enabled.`
      : `${names} need it and are disabled too. All stop now and stay stopped until enabled.`;
  }

  function groupDisableText(units: string[]): string {
    const names = joinNames(units);
    const word = units.length === 2 ? "Both" : "All";
    return `Disables ${names}. ${word} stop now and stay stopped until enabled.`;
  }

  function enableNeedsText(title: string, needs: string[]): string {
    const names = joinNames(needs.map(nameOfUnit));
    return needs.length === 1
      ? `${title} needs ${names}, which is enabled too.`
      : `${title} needs ${names}, which are enabled too.`;
  }

  const action = createMutation(() => ({
    mutationFn: ({ unit, verb }: { unit: string; verb: "start" | "stop" | "restart" }) => {
      const params = { params: { path: { unit } } };
      if (verb === "start") return call(api.POST("/services/{unit}/start", params));
      if (verb === "stop") return call(api.POST("/services/{unit}/stop", params));
      return call(api.POST("/services/{unit}/restart", params));
    },
    onMutate: () => (actionError = ""),
    onError: (e) => (actionError = describe(e)),
    onSettled: () => markStale(client),
  }));

  function absorbNeededBy(e: unknown): boolean {
    if (!(e instanceof ProblemError) || e.status !== 409 || e.code !== "needed_by" || !disabling) return false;
    const raw = e.extra.needed_by;
    if (!Array.isArray(raw)) return false;
    const needed = raw.filter((x): x is string => typeof x === "string" && x.length > 0);
    if (needed.length === 0) return false;
    const main = typeof e.extra.service === "string" && e.extra.service ? e.extra.service : disabling.mainUnit;
    disabling = { ...disabling, mainUnit: main, deps: [...new Set([...disabling.deps, ...needed])] };
    maskError = "";
    return true;
  }

  const mask = createMutation(() => ({
    mutationFn: ({ unit, on }: { unit: string; on: boolean }) => {
      const params = { params: { path: { unit } } };
      return on ? call(api.PUT("/services/{unit}/mask", params)) : call(api.DELETE("/services/{unit}/mask", params));
    },
    onMutate: () => ((actionError = ""), (maskError = "")),
    onSuccess: () => {
      disabling = null;
      enabling = null;
    },
    onError: (e, v) => {
      if (v.on && absorbNeededBy(e)) return;
      if (v.on || enabling) maskError = describe(e);
      else actionError = describe(e);
    },
    onSettled: () => markStale(client),
  }));

  const setServices = createMutation(() => ({
    mutationFn: (disabled: string[]) =>
      call<Stack>(api.PUT("/stacks/{name}/services", { params: { path: { name: stack.name } }, body: { disabled } })),
    onMutate: () => ((actionError = ""), (maskError = "")),
    onSuccess: (s) => {
      client.setQueryData(keys.stack(stack.name), s);
      disabling = null;
      enabling = null;
    },
    onError: (e) => {
      if (absorbNeededBy(e)) return;
      maskError = describe(e);
    },
    onSettled: () => markStale(client),
  }));

  const mutating = $derived(mask.isPending || setServices.isPending);

  function askDisable(u: ServiceInfo) {
    maskError = "";
    const svc = serviceForUnit(svcList, stack.name, u.unit_name);
    const title = svc ? serviceDisplayName(svc, stack.name) : shortName(stack.name, u.name);
    const groupUnits = svc && serviceAllUnits(svc).length > 1 ? serviceAllUnits(svc).map((x) => shortName(stack.name, x)) : [];
    const deps = svc ? dependentsOf(svcList, [svc.unit]).filter((d) => !disabledSet.has(d)) : [];
    disabling = { title, unit: u.name, mainUnit: svc?.unit ?? null, groupUnits, deps };
  }

  function confirmDisable() {
    if (!disabling) return;
    if (disabling.deps.length > 0) {
      const main = disabling.mainUnit ?? shortName(stack.name, disabling.unit);
      setServices.mutate([...new Set([...disabledSet, main, ...disabling.deps])]);
      return;
    }
    mask.mutate({ unit: disabling.unit, on: true });
  }

  function askEnable(u: ServiceInfo) {
    maskError = "";
    const svc = serviceForUnit(svcList, stack.name, u.unit_name);
    const disabledNeeds = svc ? needsOf(svcList, [svc.unit]).filter((n) => disabledSet.has(n)) : [];
    if (disabledNeeds.length > 0) {
      const title = svc ? serviceDisplayName(svc, stack.name) : shortName(stack.name, u.name);
      enabling = { title, unit: u.name, needs: disabledNeeds };
      return;
    }
    mask.mutate({ unit: u.name, on: false });
  }

  /** A service's menu: a disabled one can only be enabled again. */
  function unitItems(u: ServiceInfo) {
    if (u.masked) return [{ label: "Enable", disabled: mutating, onSelect: () => askEnable(u) }];
    const items =
      u.active_state === "active"
        ? [
            { label: "Restart", disabled: action.isPending, onSelect: () => action.mutate({ unit: u.name, verb: "restart" as const }) },
            { label: "Stop", disabled: action.isPending, onSelect: () => action.mutate({ unit: u.name, verb: "stop" as const }) },
          ]
        : [
            { label: "Start", disabled: action.isPending || !stack.running, onSelect: () => action.mutate({ unit: u.name, verb: "start" as const }) },
            ...(assistantOn && u.active_state === "failed"
              ? [{ label: "Ask…", onSelect: () => (askOf = { title: shortName(stack.name, u.name), unit: logId(u.name) }) }]
              : []),
          ];
    const svc = serviceForUnit(svcList, stack.name, u.unit_name);
    const required = svc ? isRequiredService(svcList, svc.unit) : false;
    // The last enabled service is not disabled: that is stopping the stack.
    const last = svc ? wouldDisableAll(svcList, disabledSet, svc.unit) : services.filter((x) => !x.masked).length <= 1;
    return [
      ...items,
      { label: "Logs", onSelect: () => void goto(`/stacks/${stack.name}/logs?unit=${encodeURIComponent(logId(u.name))}`) },
      {
        label: "Disable…",
        danger: true,
        disabled: required || last,
        title: required ? "Required by this stack" : last ? "A stack runs at least one service" : undefined,
        onSelect: () => askDisable(u),
      },
    ];
  }
</script>

{#if actionError}
  <p role="alert" class="mb-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError}</p>
{/if}

<!-- One stack's services. Rows stay one per unit; Disable on any unit of a group
     acts on the whole group. Disk is what the service's user owns in the stack. -->
<div class="relative overflow-x-auto">
  <table class="w-full border-collapse text-left tabular-nums">
    <thead>
      <tr class="border-y border-line bg-sunken">
        <th scope="col" class="label px-4 py-2">Service</th>
        <th scope="col" class="label px-3 py-2">State</th>
        <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">CPU</th>
        <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">Memory</th>
        <th scope="col" class="label px-3 py-2 text-right max-sm:hidden">Disk</th>
        <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each services as u (u.name)}
        {@const tone = unitTone(u)}
        <tr class="border-b border-line last:border-0 {tone === 'bad' ? 'bg-bad-soft' : ''}">
          <td class="py-1.5 pr-3 pl-4">
            <span class="flex min-w-0 items-center gap-2.5">
              <StackIcon src={unitIcon(stack, u)} name={shortName(stack.name, u.name)} size="sm" dim={tone === "idle"} />
              <span class="truncate">{shortName(stack.name, u.name)}</span>
            </span>
          </td>
          <td class="px-3 py-1.5"><Pill {tone}>{unitWord(u)}</Pill></td>
          <td class="px-3 py-1.5 text-right max-sm:hidden">{cpu(u.usage?.cpu_percent)}</td>
          <td class="px-3 py-1.5 text-right max-sm:hidden">{bytes(u.usage?.memory_bytes)}</td>
          <td class="px-3 py-1.5 text-right max-sm:hidden">{bytes(u.disk_bytes)}</td>
          <td class="px-3 py-1.5 text-right">
            <RowMenu name={shortName(stack.name, u.name)} items={unitItems(u)} />
          </td>
        </tr>
      {:else}
        <tr><td colspan="6" class="px-4 py-2 text-muted">No services listed</td></tr>
      {/each}
    </tbody>
  </table>
</div>

<Modal
  open={disabling !== null}
  onOpenChange={(o) => {
    if (!o) disabling = null;
  }}
  title="Disable {disabling?.title}?"
  description={disabling && disabling.deps.length === 0 && disabling.groupUnits.length <= 1 ? "Stops now and stays stopped after restarts and updates." : undefined}
>
  {#if disabling}
    {#if disabling.deps.length > 0}
      {@const affected = [disabling.mainUnit ?? disabling.unit, ...disabling.deps]}
      <p>{depDisableText(disabling.deps)}</p>
      <ul class="mt-2.5 divide-y divide-line">
        {#each affected as item (item)}
          <li class="flex items-center gap-2.5 py-2">
            <StackIcon src={iconOfMain(item)} name={nameOfUnit(item)} size="sm" />
            <span class="truncate">{hostLabelOf(item)}</span>
          </li>
        {/each}
      </ul>
    {:else if disabling.groupUnits.length > 1}
      <p>{groupDisableText(disabling.groupUnits)}</p>
    {:else}
      <p class="text-muted">A route or health check it serves stops answering. Enable brings it back.</p>
    {/if}
  {/if}
  {#if maskError}<p role="alert" class="mt-2 text-bad">{maskError}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={mutating} onclick={confirmDisable}>
      {#if disabling && disabling.deps.length === 1}
        Disable both
      {:else if disabling && disabling.deps.length > 1}
        Disable all {disabling.deps.length + 1}
      {:else}
        Disable
      {/if}
    </button>
  {/snippet}
</Modal>

<Modal
  open={enabling !== null}
  onOpenChange={(o) => {
    if (!o) enabling = null;
  }}
  title="Enable {enabling?.title}?"
>
  {#if enabling}
    <p>{enableNeedsText(enabling.title, enabling.needs)}</p>
  {/if}
  {#if maskError}<p role="alert" class="mt-2 text-bad">{maskError}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-primary" disabled={mutating} onclick={() => enabling && mask.mutate({ unit: enabling.unit, on: false })}>
      {enabling && enabling.needs.length === 1 ? "Enable both" : `Enable all ${(enabling?.needs.length ?? 0) + 1}`}
    </button>
  {/snippet}
</Modal>

{#if askOf}
  {@const a = askOf}
  <AskDialog title={a.title} subject={{ kind: "service", ref: a.unit }} onClose={() => (askOf = null)} />
{/if}
