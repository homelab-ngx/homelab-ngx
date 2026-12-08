<script lang="ts">
  import type { AnswerUsage } from "#lib/api/client.ts";
  import { dollars } from "#lib/assistant.ts";

  interface Props {
    /** An answer's usage; nothing is shown without tokens. */
    usage: AnswerUsage | undefined;
  }
  let { usage }: Props = $props();
  const counted = $derived(!!usage && (usage.input_tokens > 0 || usage.output_tokens > 0));
</script>

<!-- An answer's usage as labelled lines: the dt/dd pairs go inside the caller's dl. -->
{#if usage && counted}
  <dt class="text-muted">Tokens</dt>
  <dd class="tabular-nums">{usage.input_tokens} in · {usage.output_tokens} out</dd>
  {#if usage.cost}
    <dt class="text-muted">Cost</dt>
    <dd class="tabular-nums">{dollars(usage.cost)}</dd>
  {/if}
  {#if usage.allowance}
    <dt class="text-muted">Plan Allowance Used</dt>
    <dd class="tabular-nums">{dollars(usage.allowance)}</dd>
  {/if}
{/if}
