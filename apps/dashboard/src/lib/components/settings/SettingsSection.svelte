<script lang="ts">
  import type { Snippet } from "svelte";
  import Help from "#lib/components/Help.svelte";

  interface Props {
    /** The section's id, so a link can point at it. */
    anchor?: string;
    /** The section heading; the page's h1 already names a page with one section. */
    title?: string;
    /** One muted line under the heading: what the section is for. */
    description?: string;
    /** Optional explanation behind the heading's Help label. */
    help?: string;
    /** Section state beside the heading, e.g. a status pill. */
    status?: Snippet;
    /** Default action in the section header. Use a full-size .btn, never .btn-sm. */
    actions?: Snippet;
    /** Optional banner shown between the header and the content. */
    banner?: Snippet;
    /** Wrap the section in the shared .card surface (used by HostCard). */
    card?: boolean;
    /** Extra classes on the outer section. */
    class?: string;
    /** Classes on the content wrapper; defaults to the 16px gap below the header. */
    bodyClass?: string;
    children: Snippet;
  }

  let {
    anchor,
    title,
    description,
    help,
    status,
    actions,
    banner,
    card = false,
    class: className = "",
    bodyClass = "mt-4",
    children,
  }: Props = $props();

  const id = $props.id();
</script>

{#snippet headingText(text: string)}
  {#if help}<Help label={text}>{help}</Help>{:else}{text}{/if}
{/snippet}

<!-- One settings section: its heading, description, status and default action,
     then its content. Pages do not hand-write these heading or wrapper classes. -->
<section
  id={anchor}
  class="{card ? 'card ' : ''}scroll-mt-16 {className}"
  aria-labelledby={title ? `${id}-h` : undefined}
>
  {#if title || description || status || actions}
    <div class="flex flex-wrap items-start justify-between gap-x-3 {card ? 'gap-y-1' : 'gap-y-2'}">
      <div class="min-w-0">
        {#if title}
          <h2 id="{id}-h" class="text-base font-semibold tracking-tight md:text-lg">{@render headingText(title)}</h2>
        {/if}
        {#if description}
          <p class="mt-1 text-xs text-muted">{description}</p>
        {/if}
      </div>
      {#if status || actions}
        <div class="ms-auto flex shrink-0 flex-wrap items-center gap-2 {card ? 'pt-0.5' : ''}">
          {@render status?.()}
          {@render actions?.()}
        </div>
      {/if}
    </div>
  {/if}
  {#if banner}
    <div class="{card ? 'mt-3' : 'mt-4'} empty:hidden">{@render banner()}</div>
  {/if}
  {#if children}
    <div class={bodyClass}>{@render children()}</div>
  {/if}
</section>
