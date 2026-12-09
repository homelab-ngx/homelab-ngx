<script lang="ts">
  import type { Stack } from "#lib/api/client.ts";
  import { dateTime, uptimeDuration } from "#lib/format.ts";
  import { stackIcon, stackNixpkgsFollowing, stackTitle } from "#lib/stacks.ts";
  import StackIcon from "./StackIcon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    stack: Stack;
    size: "xs" | "sm" | "md" | "lg";
    /** True when placed inside a link (card header). */
    inLink?: boolean;
    /** Optional clock timestamp (ms) for uptime formatting. */
    now?: number;
  }
  let { stack, size, inLink = false, now }: Props = $props();

  const title = $derived(stackTitle(stack));
  const uptimeText = $derived.by(() => {
    if (stack.frozen) return "Frozen";
    if (!stack.running) return "Stopped";
    return stack.started_at ? uptimeDuration(stack.started_at, now) : "";
  });
  /** When the container started, in the host's zone and clock format. */
  const startedText = $derived(stack.running && !stack.frozen && stack.started_at ? dateTime(stack.started_at) : "");
  const nixpkgsText = $derived(stackNixpkgsFollowing(stack));
  const hasContent = $derived(Boolean(uptimeText || nixpkgsText));
</script>

<Tooltip disabled={!hasContent} {inLink} class="inline-flex shrink-0">
  <StackIcon src={stackIcon(stack)} name={title} {size} />
  {#snippet content()}
    <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 tabular-nums">
      {#if uptimeText}
        <dt class="text-muted">Uptime</dt>
        <dd>{uptimeText}</dd>
      {/if}
      {#if startedText}
        <dt class="text-muted">Started</dt>
        <dd>{startedText}</dd>
      {/if}
      {#if nixpkgsText}
        <dt class="text-muted">Nixpkgs</dt>
        <dd>{nixpkgsText}</dd>
      {/if}
    </dl>
  {/snippet}
</Tooltip>
