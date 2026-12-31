<script lang="ts">
  export interface SegmentOption {
    value: string;
    label: string;
  }

  interface Props {
    options: readonly SegmentOption[];
    value: string;
    onChange: (value: string) => void;
    /** Accessible name when no visible label points at the group. */
    label?: string;
    /** Id of the visible label that names the group. */
    labelledby?: string;
    disabled?: boolean;
    /** Extra classes on the segmented control. */
    class?: string;
  }

  let { options, value, onChange, label, labelledby, disabled = false, class: className = "" }: Props = $props();
</script>

<!-- Segmented control for choosing one of 2–4 mutually exclusive values on
     one line. Based on the Account theme picker: a radiogroup of buttons. -->
<span
  class="flex overflow-hidden rounded-md border border-line {className}"
  role="radiogroup"
  aria-label={label}
  aria-labelledby={labelledby}
>
  {#each options as option (option.value)}
    <button
      type="button"
      role="radio"
      aria-checked={value === option.value}
      {disabled}
      class="cursor-pointer px-2.5 py-1 font-medium transition-colors not-first:border-l not-first:border-line hover:bg-sunken focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent aria-checked:bg-accent-soft aria-checked:text-accent disabled:cursor-not-allowed disabled:opacity-50 disabled:hover:bg-transparent aria-checked:disabled:bg-accent-soft"
      onclick={() => onChange(option.value)}
    >
      {option.label}
    </button>
  {/each}
</span>
