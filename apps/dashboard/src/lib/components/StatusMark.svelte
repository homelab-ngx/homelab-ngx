<script lang="ts">
  import type { Tone } from "./Pill.svelte";

  interface Props {
    tone: Tone;
    class?: string;
  }
  let { tone, class: cls = "" }: Props = $props();

  const tones: Record<Tone, string> = {
    ok: "text-ok",
    warn: "text-warn",
    bad: "text-bad",
    info: "text-accent",
    running: "text-accent",
    idle: "text-muted",
  };
</script>

<!-- The shape says the state, so it reads without colour:
     circle ok, triangle warn, cross bad, diamond info, dual arcs running, ring idle. -->
<svg viewBox="0 0 10 10" class="size-2.5 shrink-0 {tones[tone]} {cls}" aria-hidden="true">
  {#if tone === "ok"}
    <circle cx="5" cy="5" r="4.5" fill="currentColor" />
  {:else if tone === "warn"}
    <path d="M5 0.5 9.8 9.5H0.2Z" fill="currentColor" />
  {:else if tone === "bad"}
    <path d="M1.5 1.5 8.5 8.5M8.5 1.5 1.5 8.5" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" />
  {:else if tone === "running"}
    <g class="motion-safe:animate-mark-spin" style="transform-origin: 5px 5px">
      <path d="M5 1.4 A3.6 3.6 0 0 1 8.5 4.2" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
      <path d="M5 8.6 A3.6 3.6 0 0 1 1.5 5.8" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
    </g>
  {:else if tone === "info"}
    <path d="M5 0.3 9.7 5 5 9.7 0.3 5Z" fill="currentColor" />
  {:else}
    <circle cx="5" cy="5" r="3.6" fill="none" stroke="currentColor" stroke-width="1.6" />
  {/if}
</svg>
