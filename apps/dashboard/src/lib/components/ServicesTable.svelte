<script lang="ts">
  import { untrack } from "svelte";
  import { Tooltip as BitsTooltip } from "bits-ui";
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { api, call, describe, type ServiceInfo, type Stack } from "#lib/api/client.ts";
  import { fetchAssistant, keys, markStale } from "#lib/api/queries.ts";
  import { CheckSession, stackCalls } from "#lib/check-session.svelte.ts";
  import { bytes, cpu } from "#lib/format.ts";
  import {
    joinNames,
    serviceAllUnits,
    serviceDisplayName,
    stripServiceSuffix,
    type StackServiceVerdict,
  } from "#lib/stack-wizard.ts";
  import { hostUnitName, logId, serviceIcon, serviceVersion, shortName, unitIcon, unitTone, unitWord } from "#lib/stacks.ts";
  import AskDialog from "./ask/AskDialog.svelte";
  import Modal from "./Modal.svelte";
  import Pill from "./Pill.svelte";
  import RowMenu from "./RowMenu.svelte";
  import StackIcon from "./StackIcon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    stack: Stack;
    /** The stack's own services (servicesOf). */
    services: ServiceInfo[];
  }
  let { stack, services }: Props = $props();

  const client = useQueryClient();
  const session = new CheckSession(stackCalls(), client);
  let actionError = $state("");
  /** The failed service the assistant is asked about. */
  let askOf = $state<{ title: string; unit: string } | null>(null);
  const assistant = createQuery(() => ({ queryKey: keys.assistant, queryFn: fetchAssistant }));
  const assistantOn = $derived(!!assistant.data && assistant.data.provider !== "none");

  /** What the session checks against: re-opened when the stack's stored choice changes, or it starts, stops or freezes (systemd's edges count only while it runs). */
  const enabledKey = $derived(
    [
      stack.name,
      stack.generation,
      stack.running,
      stack.frozen,
      (stack.disabled_services ?? []).join(","),
      (stack.declined_grants ?? []).join(","),
    ].join("|"),
  );
  $effect(() => {
    void enabledKey;
    untrack(() => void session.open({ name: stack.name }));
  });

  function indexVerdicts(list: readonly StackServiceVerdict[]): Map<string, StackServiceVerdict> {
    const map = new Map<string, StackServiceVerdict>();
    for (const v of list) {
      for (const u of serviceAllUnits(v)) {
        map.set(u, v);
        map.set(stripServiceSuffix(u), v);
        const h = hostUnitName(stack.name, u);
        map.set(h, v);
        map.set(stripServiceSuffix(h), v);
      }
    }
    return map;
  }

  const verdictByUnit = $derived(indexVerdicts(session.services));
  const pending = $derived(session.pending);
  const modalVerdictByUnit = $derived(pending ? indexVerdicts(pending.answer.services) : verdictByUnit);

  const verdictFor = (u: string) => verdictByUnit.get(u) ?? verdictByUnit.get(stripServiceSuffix(u));

  const nameOfUnit = (u: string) => {
    const svc = modalVerdictByUnit.get(u) ?? modalVerdictByUnit.get(stripServiceSuffix(u));
    return svc ? serviceDisplayName(svc, stack.name) : shortName(stack.name, u);
  };

  const hostLabelOf = (u: string) => stripServiceSuffix(hostUnitName(stack.name, u));

  const iconOfMain = (u: string) => {
    const svc = modalVerdictByUnit.get(u) ?? modalVerdictByUnit.get(stripServiceSuffix(u));
    return svc ? serviceIcon(stack, svc) : undefined;
  };

  /** The service toggle waiting for confirmation, as the modals show it. */
  const confirming = $derived.by(() => {
    const service = pending?.toggle.service;
    if (!pending || !service) return null;
    const { toggle, answer } = pending;
    const target =
      answer.services.find((v) => v.unit === answer.toggle_target) ?? modalVerdictByUnit.get(service) ?? verdictFor(service);
    const units = target ? serviceAllUnits(target) : [];
    return {
      on: toggle.on,
      title: target ? serviceDisplayName(target, stack.name) : shortName(stack.name, service),
      mainUnit: answer.toggle_target ?? target?.unit ?? service,
      groupUnits: units.length > 1 ? units.map((x) => shortName(stack.name, x)) : [],
      switched: answer.switched,
    };
  });
  const disabling = $derived(confirming && !confirming.on ? confirming : null);
  const enabling = $derived(confirming?.on ? confirming : null);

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

  const mutating = $derived(session.busy);

  function askDisable(u: ServiceInfo) {
    actionError = "";
    void session.toggle({ service: u.unit_name, on: false }, { confirm: true });
  }

  function askEnable(u: ServiceInfo) {
    actionError = "";
    void session.toggle({ service: u.unit_name, on: true });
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
              ? [{ label: "Ask Assistant", onSelect: () => (askOf = { title: shortName(stack.name, u.name), unit: logId(u.name) }) }]
              : []),
          ];
    const v = verdictFor(u.unit_name) ?? verdictFor(u.name);
    const locked = v?.locked ?? false;
    const lockReason = v?.lock_reason;
    return [
      ...items,
      { label: "View Logs", onSelect: () => void goto(`/stacks/${stack.name}/logs?unit=${encodeURIComponent(logId(u.name))}`) },
      {
        label: "Disable Service",
        danger: true,
        disabled: mutating || locked,
        title:
          lockReason === "required"
            ? "The stack requires this service."
            : lockReason === "last_service"
              ? "A stack runs at least one service."
              : undefined,
        onSelect: () => askDisable(u),
      },
    ];
  }
</script>

{#if actionError || (session.error && !pending)}
  <p role="alert" class="mx-4 mt-3 mb-1 rounded-md bg-bad-soft px-3 py-2 text-bad">{actionError || session.error}</p>
{/if}

<!-- One stack's services. Rows stay one per unit; Disable on any unit of a group
     acts on the whole group. Disk is what the service's user owns in the stack. -->
<BitsTooltip.Provider delayDuration={250}>
<div class="relative overflow-x-auto">
  <table class="w-full border-collapse text-left tabular-nums">
    <thead>
      <tr class="border-b border-line bg-sunken">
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
        {@const label = shortName(stack.name, u.name)}
        {@const ver = serviceVersion(stack, u)}
        <tr class="border-b border-line last:border-0 {tone === 'bad' ? 'bg-bad-soft' : ''}">
          <td class="py-2 pr-3 pl-4">
            <div class="flex min-w-0 items-center gap-2.5">
              <Tooltip disabled={!ver} class="inline-flex min-w-0 items-center gap-2.5">
                <StackIcon src={unitIcon(stack, u)} name={label} size="sm" dim={tone === "idle"} />
                <div class="min-w-0">
                  <div class="truncate">{label}</div>
                  {#if u.usage?.cpu_percent !== undefined || u.usage?.memory_bytes !== undefined}
                    <div class="flex flex-wrap gap-x-3 text-xs whitespace-nowrap tabular-nums sm:hidden">
                      {#if u.usage?.cpu_percent !== undefined}<span><span class="text-muted">CPU</span> {cpu(u.usage.cpu_percent)}</span>{/if}
                      {#if u.usage?.memory_bytes !== undefined}<span><span class="text-muted">Memory</span> {bytes(u.usage.memory_bytes)}</span>{/if}
                    </div>
                  {/if}
                </div>
                {#snippet content()}
                  <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 tabular-nums">
                    <dt class="text-muted">Version</dt>
                    <dd>{ver}</dd>
                  </dl>
                {/snippet}
              </Tooltip>
            </div>
          </td>
          <td class="px-3 py-2"><Pill {tone}>{unitWord(u)}</Pill></td>
          <td class="px-3 py-2 text-right max-sm:hidden">{cpu(u.usage?.cpu_percent)}</td>
          <td class="px-3 py-2 text-right max-sm:hidden">{bytes(u.usage?.memory_bytes)}</td>
          <td class="px-3 py-2 text-right max-sm:hidden">{bytes(u.disk_bytes)}</td>
          <td class="px-3 py-2 text-right">
            <RowMenu name={label} items={unitItems(u)} />
          </td>
        </tr>
      {:else}
        <tr><td colspan="6" class="px-4 py-2 text-muted">No services.</td></tr>
      {/each}
    </tbody>
  </table>
</div>
</BitsTooltip.Provider>

<Modal
  open={disabling !== null}
  onOpenChange={(o) => {
    if (!o) session.cancel();
  }}
  title={`Disable Service "${disabling?.title ?? ""}"`}
  description={disabling && disabling.switched.length === 0 && disabling.groupUnits.length <= 1 ? "Stops now and stays stopped after restarts and updates." : undefined}
>
  {#if disabling}
    {#if disabling.switched.length > 0}
      {@const affected = [disabling.mainUnit, ...disabling.switched]}
      <p>{depDisableText(disabling.switched)}</p>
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
      <p class="text-muted">A route or health check it serves stops answering until the service is enabled again.</p>
    {/if}
  {/if}
  {#if session.error}<p role="alert" class="mt-2 text-bad">{session.error}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-danger" disabled={mutating} onclick={() => void session.confirm()}>
      Disable
    </button>
  {/snippet}
</Modal>

<Modal
  open={enabling !== null}
  onOpenChange={(o) => {
    if (!o) session.cancel();
  }}
  title={`Enable Service "${enabling?.title ?? ""}"`}
>
  {#if enabling}
    <p>{enableNeedsText(enabling.title, enabling.switched)}</p>
  {/if}
  {#if session.error}<p role="alert" class="mt-2 text-bad">{session.error}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn-primary" disabled={mutating} onclick={() => void session.confirm()}>
      Enable
    </button>
  {/snippet}
</Modal>

{#if askOf}
  {@const a = askOf}
  <AskDialog title={a.title} subject={{ kind: "service", ref: a.unit }} onClose={() => (askOf = null)} />
{/if}
