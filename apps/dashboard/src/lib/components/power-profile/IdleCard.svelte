<script lang="ts">
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import ProgressBar from "#lib/components/ProgressBar.svelte";
  import { blockerName, profileLabel, share, watts, type PowerBlocker, type PowerProfileStatus } from "#lib/power-profile.ts";

  const BLOCKER_REASON: Record<PowerBlocker["kind"], string> = {
    aspm: "ASPM L1 off",
    runtime_pm: "Runtime PM on",
    usb_autosuspend: "Autosuspend off",
    aspm_wired: "Wired sleep off",
  };

  interface Props {
    current: PowerProfileStatus;
    /** The power meter's reading in W; null without one. */
    wall?: number | null;
  }
  let { current, wall = null }: Props = $props();
  const id = $props.id();
  const idle = $derived(current.idle);
  // "Active" first: the share of time no CPU idled, then each idle state.
  const cpu = $derived([{ name: "Active", latency_us: 0, share: idle.active }, ...idle.cpu_states]);
</script>

{#snippet bars(rows: { name: string; latency_us: number; share: number }[], what: string)}
  <ul class="grid gap-1.5">
    {#each rows as r (r.name)}
      <li class="grid grid-cols-[7.5rem_minmax(0,1fr)_3.25rem] items-center gap-3">
        <span class="whitespace-nowrap">{r.name}{#if r.latency_us}<span class="ml-1.5 text-xs text-muted tabular-nums">{r.latency_us} µs</span>{/if}</span>
        <ProgressBar value={r.share} label="{what} {r.name}" />
        <span class="text-right tabular-nums">{share(r.share)}</span>
      </li>
    {/each}
  </ul>
{/snippet}

<section id="idle" class="scroll-mt-16" aria-labelledby="{id}-h">
  <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-1">
    <div class="min-w-0">
      <h2 id="{id}-h" class="text-base font-semibold tracking-tight md:text-lg">
        <Help label="Idle">
          Where the CPU spent the last minute. A deeper state saves more and takes longer to wake. The package reaches a deep state only when every core
          and device sleeps.
        </Help>
      </h2>
      <p class="mt-1 text-xs text-muted">The last {Math.round(idle.window_seconds)} s</p>
    </div>
    {#if wall !== null || idle.watts !== null}
      <div class="pt-0.5 text-right">
        <p class="text-xl font-semibold tabular-nums">{watts(wall ?? idle.watts)}</p>
        <p class="text-xs text-muted">{wall === null ? "CPU Package" : "At the Wall"}</p>
        {#if wall !== null && idle.watts !== null}
          <p class="text-xs"><span class="text-muted">CPU Package</span> <span class="tabular-nums">{watts(idle.watts)}</span></p>
        {/if}
      </div>
    {/if}
  </div>

  <div class="mt-4 grid gap-4">
    <div class="divide-y divide-line rounded-lg border border-line bg-surface p-4">
      <div class="grid gap-2 {idle.package_states.length ? 'pb-4' : ''}">
        <h3 class="label">CPU</h3>
        {@render bars(cpu, "CPU")}
      </div>
      {#if idle.package_states.length}
        <div class="grid gap-2 pt-4">
          <div class="flex flex-wrap items-baseline gap-x-3">
            <h3 class="label">Package</h3>
            {#if idle.deepest}<p class="text-xs"><span class="text-muted">Deepest State</span> {idle.deepest}</p>{/if}
          </div>
          {@render bars(idle.package_states.map((p) => ({ ...p, latency_us: 0 })), "Package")}
        </div>
      {/if}
    </div>
    <h3 class="label">
      <Help label="Awake">Devices that keep the package out of deeper states, and the profile that lets them sleep.</Help>
    </h3>
    {#if current.blockers.length}
      <div class="hidden overflow-x-auto rounded-lg border border-line bg-surface sm:block">
        <table class="w-full border-collapse text-left">
          <thead>
            <tr class="border-b border-line bg-sunken">
              <th scope="col" class="label px-3 py-1.5">Device</th>
              <th scope="col" class="label px-3 py-1.5 max-md:hidden">Address</th>
              <th scope="col" class="label px-3 py-1.5 max-md:hidden">Hardware ID</th>
              <th scope="col" class="label px-3 py-1.5">Reason</th>
              <th scope="col" class="label px-3 py-1.5">Fix</th>
              <th scope="col" class="label px-3 py-1.5 text-right">State</th>
            </tr>
          </thead>
          <tbody>
            {#each current.blockers as b (b.kind + b.device)}
              {@const fix = b.kind === "aspm_wired" ? `Wired Cards: ${b.driver}` : profileLabel(b.fix)}
              <tr class="border-b border-line align-baseline last:border-0">
                <td class="px-3 py-2">{blockerName(b)}</td>
                <td class="px-3 py-2 text-muted tabular-nums max-md:hidden">{b.device}</td>
                <td class="px-3 py-2 text-muted tabular-nums max-md:hidden">{b.id || "–"}</td>
                <td class="px-3 py-2 text-muted">{BLOCKER_REASON[b.kind]}</td>
                <td class="px-3 py-2 text-muted">{fix}</td>
                <td class="px-3 py-2 text-right"><Pill tone="warn">Awake</Pill></td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      <ul class="grid gap-2 sm:hidden">
        {#each current.blockers as b (b.kind + b.device)}
          {@const fix = b.kind === "aspm_wired" ? `Wired Cards: ${b.driver}` : profileLabel(b.fix)}
          <li class="rounded-md border border-line bg-surface px-3 py-2">
            <div class="flex items-baseline justify-between gap-2">
              <span class="min-w-0 truncate font-medium" title={blockerName(b)}>{blockerName(b)}</span>
              <Pill tone="warn">Awake</Pill>
            </div>
            <dl class="mt-1.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
              <dt class="label">Address</dt>
              <dd class="min-w-0 truncate text-muted" title={b.device}>{b.device}</dd>
              {#if b.id}
                <dt class="label">Hardware ID</dt>
                <dd class="min-w-0 truncate text-muted">{b.id}</dd>
              {/if}
              <dt class="label">Reason</dt>
              <dd class="text-muted">{BLOCKER_REASON[b.kind]}</dd>
              <dt class="label">Fix</dt>
              <dd class="text-muted">{fix}</dd>
            </dl>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="rounded-lg border border-line bg-surface px-4 py-3 text-muted">Every device can sleep.</p>
    {/if}
  </div>
</section>
