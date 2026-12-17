<script lang="ts">
  import { ChevronRight } from "@lucide/svelte";
  import type { Finding, SecurityAudit } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import UsageFacts from "#lib/components/ask/UsageFacts.svelte";
  import { stamp } from "#lib/format.ts";
  import { findingsById, POSTURE, RESULT, SEVERITY } from "#lib/security.ts";
  import FindingDialog from "./FindingDialog.svelte";

  interface Props {
    audit: SecurityAudit;
  }
  let { audit }: Props = $props();

  const byId = $derived(findingsById(audit));
  const first = $derived(audit.first.map((id) => byId.get(id)).filter((f): f is Finding => !!f));
  const areas = $derived(audit.chunks.filter((c) => c.area !== "summary"));
  let open = $state<Finding | null>(null);

  const sentenceCase = (s: string) => (s ? s[0]!.toUpperCase() + s.slice(1) : s);
</script>

{#snippet row(f: Finding)}
  <li>
    <button
      type="button"
      class="flex w-full cursor-pointer items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-sunken focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
      onclick={() => (open = f)}
    >
      <span class="grid min-w-0 flex-1 grid-cols-[5.5rem_minmax(0,1fr)] items-baseline gap-x-3 gap-y-1 max-sm:grid-cols-1">
        <Pill tone={SEVERITY[f.severity]}>{sentenceCase(f.severity)}</Pill>
        <span class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <span class="font-medium text-fg">{f.title}</span>
          {#if !f.verified}<Pill tone="warn">Unverified</Pill>{/if}
        </span>
      </span>
      <ChevronRight class="size-4 shrink-0 text-muted" aria-hidden="true" />
    </button>
  </li>
{/snippet}

{#if audit.result !== "running"}
  <section class="border-t border-line pt-6" aria-labelledby="report-h">
    <div class="flex flex-wrap items-center gap-2">
      <h2 id="report-h" class="text-base font-semibold tracking-tight md:text-lg">Report</h2>
      {#if audit.posture}<Pill tone={POSTURE[audit.posture]}>{sentenceCase(audit.posture)}</Pill>
      {:else}<Pill tone={RESULT[audit.result].tone}>{sentenceCase(RESULT[audit.result].label)}</Pill>{/if}
    </div>
    <dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
      <dt class="text-muted">Started</dt>
      <dd>{stamp(audit.started_at)}</dd>
      {#if audit.model}
        <dt class="text-muted">Model</dt>
        <dd class="break-words">{audit.model}</dd>
      {/if}
      <UsageFacts usage={audit.usage} />
    </dl>
    {#if audit.summary}<p class="mt-3">{audit.summary}</p>{/if}
    {#if audit.error}<p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{audit.error}</p>{/if}
    {#if first.length}
      <h3 class="mt-4 font-semibold">Fix First</h3>
      <ol class="mt-2 divide-y divide-line overflow-hidden rounded-lg border border-line bg-surface">
        {#each first as f (f.id)}{@render row(f)}{/each}
      </ol>
    {/if}
  </section>
{/if}

{#each areas as c (c.area)}
  <section class="border-t border-line pt-6" aria-labelledby="area-{c.area}">
    <div class="flex flex-wrap items-center gap-2">
      <h2 id="area-{c.area}" class="text-base font-semibold tracking-tight md:text-lg">{c.title}</h2>
      {#if c.state === "failed"}<Pill tone="bad">Failed</Pill>
      {:else if c.state === "running"}<Pill tone="running">Running</Pill>
      {:else if c.state !== "done"}<Pill tone="info">{sentenceCase(c.state)}</Pill>
      {:else if c.findings.length === 0}<Pill tone="ok">Clear</Pill>{/if}
    </div>
    {#if c.state === "failed"}
      <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 break-words text-bad">{c.error}</p>
    {/if}
    {#if c.findings.length}
      <ul class="mt-3 divide-y divide-line overflow-hidden rounded-lg border border-line bg-surface">
        {#each c.findings as f (f.id)}{@render row(f)}{/each}
      </ul>
    {/if}
    {#if c.strengths.length}
      <Disclosure label="Done Well" class="mt-3">
        <ul class="list-disc pl-5">
          {#each c.strengths as s, i (i)}<li>{s}</li>{/each}
        </ul>
      </Disclosure>
    {/if}
    {#if c.raw}
      <Disclosure label="Answer" class="mt-3">
        <pre class="max-h-80 overflow-auto rounded-md bg-sunken p-3 font-mono text-xs whitespace-pre-wrap">{c.raw}</pre>
      </Disclosure>
    {/if}
    <Disclosure label="Material Sent" class="mt-3">
      <pre class="max-h-96 overflow-auto rounded-md bg-sunken p-3 font-mono text-xs whitespace-pre-wrap">{c.material}</pre>
    </Disclosure>
  </section>
{/each}

{#if open}<FindingDialog finding={open} onClose={() => (open = null)} />{/if}
