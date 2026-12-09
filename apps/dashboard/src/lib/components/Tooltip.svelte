<script lang="ts">
  import { Tooltip } from "bits-ui";
  import type { Snippet } from "svelte";

  interface Props {
    /** Disable the tooltip and render children as-is. */
    disabled?: boolean;
    /** Set true when rendered inside an interactive element such as a link so no nested tab stop is added. */
    inLink?: boolean;
    /** Optional class on the trigger wrapper span. */
    class?: string;
    side?: "top" | "bottom" | "left" | "right";
    children: Snippet;
    content: Snippet;
  }
  let { disabled = false, inLink = false, class: className = "inline-flex", side = "top", children, content }: Props = $props();

  function triggerAttrs(props: Record<string, unknown>): Record<string, unknown> {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(props)) {
      if (k === "type") continue;
      if (inLink && k === "tabindex") continue;
      out[k] = v;
    }
    return out;
  }
</script>

{#if disabled}
  {@render children()}
{:else}
  <Tooltip.Root>
    <Tooltip.Trigger>
      {#snippet child({ props })}
        <span {...triggerAttrs(props)} class={className}>{@render children()}</span>
      {/snippet}
    </Tooltip.Trigger>
    <Tooltip.Portal>
      <Tooltip.Content
        {side}
        sideOffset={6}
        class="z-50 max-w-64 rounded-md border border-line bg-surface px-2.5 py-1.5 text-xs text-fg shadow-lg"
      >
        {@render content()}
      </Tooltip.Content>
    </Tooltip.Portal>
  </Tooltip.Root>
{/if}
