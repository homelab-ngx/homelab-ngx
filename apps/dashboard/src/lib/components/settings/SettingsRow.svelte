<script lang="ts">
  import type { Snippet } from "svelte";
  import Help from "#lib/components/Help.svelte";

  interface Props {
    /** The setting's name. */
    label: string;
    /** Optional one-line explanation under the label. */
    description?: string;
    /** Optional explanation behind the label's Help trigger. */
    help?: string;
    /** Set when the label names a form control; renders a label with this for. */
    for?: string;
    /** Optional facts or secondary lines under the description. */
    detail?: Snippet;
    /** The control, right-aligned in the row. */
    control?: Snippet;
    /** The control passed as the row's children. */
    children?: Snippet;
    /** Extra classes on the row. */
    class?: string;
  }

  let { label, description, help, for: htmlFor, detail, control, children, class: className = "" }: Props = $props();
</script>

<!-- One setting inside a bordered divide-y list: label, optional description,
     and a right-aligned control. -->
<div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-4 {className}">
  <div class="min-w-0">
    {#if help}
      <div class="font-medium"><Help label={label}>{help}</Help></div>
    {:else if htmlFor}
      <label for={htmlFor} class="font-medium">{label}</label>
    {:else}
      <p class="font-medium">{label}</p>
    {/if}
    {#if description}
      <p class="mt-0.5 text-xs text-muted">{description}</p>
    {/if}
    {#if detail}<div class="mt-1">{@render detail()}</div>{/if}
  </div>
  {#if control || children}
    <div class="ms-auto flex shrink-0 flex-wrap items-center justify-end gap-2">
      {#if control}{@render control()}{:else if children}{@render children()}{/if}
    </div>
  {/if}
</div>
