<script lang="ts">
  interface Props {
    steps: readonly string[];
    /** Index of the step in progress; steps.length when all are done. */
    current: number;
    failed?: boolean;
  }
  let { steps, current, failed = false }: Props = $props();
</script>

<ol class="flex flex-wrap gap-1.5">
  {#each steps as step, i (step)}
    {@const done = i < current}
    {@const now = i === current}
    <li
      aria-current={now ? "step" : undefined}
      class="min-w-24 flex-1 border-t-2 pt-1.5 {done ? 'border-ok' : now ? (failed ? 'border-bad font-semibold' : 'border-accent font-semibold') : 'border-line text-muted'}"
    >
      {#if done}<span aria-hidden="true" class="text-ok">✓</span>{:else if now && failed}<span aria-hidden="true" class="text-bad">✕</span>{/if}
      <span>{step}</span>
      <span class="sr-only">{done ? "done" : now ? (failed ? "failed" : "in progress") : "waiting"}</span>
    </li>
  {/each}
</ol>
