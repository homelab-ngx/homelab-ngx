<script lang="ts">
  interface Props {
    checked: boolean;
    /** The switch's spoken name; the visible label beside it says the same. */
    label: string;
    disabled?: boolean;
    /** Why it is disabled. */
    title?: string;
    onChange?: (on: boolean) => void;
  }
  let { checked, label, disabled = false, title, onChange }: Props = $props();
</script>

<!-- Toggle switch: h-5 w-9 track, accent-fill with white knob when on, sunken bordered track with muted knob when off. -->
<button
  type="button"
  role="switch"
  aria-checked={checked}
  aria-label={label}
  {disabled}
  {title}
  onclick={() => onChange?.(!checked)}
  class="inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border px-0.5 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50 {checked
    ? 'border-accent-fill bg-accent-fill enabled:hover:border-accent-fill-hover enabled:hover:bg-accent-fill-hover'
    : 'border-line bg-sunken enabled:hover:border-muted/60'}"
>
  <span
    aria-hidden="true"
    class="pointer-events-none size-3.5 rounded-full transition {checked ? 'translate-x-4 bg-accent-fg' : 'translate-x-0 bg-muted'}"
  ></span>
</button>
