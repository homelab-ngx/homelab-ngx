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
    /** The control, right-aligned in the row. */
    control?: Snippet;
    /** The control passed as the row's children. */
    children?: Snippet;
  }

  let { label, description, help, for: htmlFor, control, children }: Props = $props();
</script>

<!-- One setting inside a bordered divide-y list: label, optional description,
     and a right-aligned control. -->
<div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-4">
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
  </div>
  {#if control || children}
    <div class="shrink-0">
      {#if control}{@render control()}{:else if children}{@render children()}{/if}
    </div>
  {/if}
</div>
