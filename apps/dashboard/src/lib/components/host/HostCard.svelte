<script lang="ts">
  import type { Snippet } from "svelte";
  import { describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";

  interface Props {
    /** The section's id, so a link can point at it. */
    anchor?: string;
    /** Left out when the card is alone on its page, whose heading names it. */
    title?: string;
    /** What the section is for, in a few words: the one hint it shows. */
    subtitle: string;
    /** The title's help. */
    help?: string;
    /** Render without the outer card box for flat Settings sections. */
    flat?: boolean;
    /** The section's state, as a status mark and word beside the title. */
    status?: Snippet;
    /** Optional controls rendered beside status in the section header. */
    headerActions?: Snippet;
    /** Optional banner shown between the header and form fields. */
    banner?: Snippet;
    /** Values from the NixOS configuration: shown, not changed. */
    readOnly: boolean;
    /** Something differs from what is stored. */
    dirty: boolean;
    /** Why the card cannot be applied yet, or "". */
    problem?: string;
    apply: () => Promise<unknown>;
    reset: () => void;
    children: Snippet;
  }
  let {
    anchor,
    title,
    subtitle,
    help,
    flat = false,
    status,
    headerActions,
    banner,
    readOnly,
    dirty,
    problem = "",
    apply,
    reset,
    children,
  }: Props = $props();

  const id = $props.id();
  let pending = $state(false);
  let error = $state("");
  let saved = $state(false);
  let savedTimer: ReturnType<typeof setTimeout> | undefined;

  const showActions = $derived(!readOnly && (dirty || pending || Boolean(error) || Boolean(problem)));
  const showSaved = $derived(!readOnly && saved && !showActions);

  function clearSavedTimer() {
    if (savedTimer !== undefined) {
      clearTimeout(savedTimer);
      savedTimer = undefined;
    }
  }

  function clearSaved() {
    clearSavedTimer();
    saved = false;
  }

  function onReset() {
    error = "";
    clearSaved();
    reset();
  }

  $effect(() => () => clearSavedTimer());

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!dirty || problem) return;
    pending = true;
    error = "";
    clearSaved();
    try {
      await apply();
      saved = true;
      savedTimer = setTimeout(() => {
        saved = false;
        savedTimer = undefined;
      }, 2500);
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

{#snippet headingText(text: string)}
  {#if help}<Help label={text}>{help}</Help>{:else}{text}{/if}
{/snippet}

<!-- One section of the host's settings: its fields and one Apply. -->
<section id={anchor} class="{flat ? '' : 'card '}scroll-mt-16" aria-labelledby={title ? `${id}-h` : undefined}>
  <div class="flex flex-wrap items-start justify-between gap-x-3 {flat ? 'gap-y-2' : 'gap-y-1'}">
    <div class="min-w-0">
      {#if title}
        {#if flat}
          <h2 id="{id}-h" class="text-base font-semibold tracking-tight md:text-lg">{@render headingText(title)}</h2>
        {:else}
          <h3 id="{id}-h" class="mb-0.5 font-semibold">{@render headingText(title)}</h3>
        {/if}
      {/if}
      <p class="{flat ? 'mt-1 ' : ''}text-xs text-muted">{subtitle}</p>
    </div>
    {#if status || headerActions}
      <div class="flex shrink-0 flex-wrap items-center gap-2 {flat ? '' : 'pt-0.5'}">
        {@render status?.()}
        {@render headerActions?.()}
      </div>
    {/if}
  </div>
  {#if banner}<div class="{flat ? 'mt-4' : 'mt-3'} empty:hidden">{@render banner()}</div>{/if}
  <form class={flat ? "mt-4 grid gap-4" : "mt-3 grid gap-3"} onsubmit={submit} oninput={clearSaved} onchange={clearSaved}>
    <fieldset class={flat ? "grid gap-4" : "grid gap-3"} disabled={readOnly}>
      {@render children()}
    </fieldset>
    {#if showActions}
      <div class="grid gap-2 pt-1">
        {#if error}
          <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
        {:else if problem}
          <p class="text-muted">{problem}</p>
        {/if}
        <div class="flex flex-wrap items-center justify-start gap-2">
          <button type="submit" class="btn btn-primary" disabled={!dirty || !!problem || pending} title={problem}>{pending ? "Applying…" : "Apply"}</button>
          <button type="button" class="btn" disabled={!dirty || pending} onclick={onReset}>Reset</button>
        </div>
      </div>
    {:else if showSaved}
      <p role="status" class="inline-flex items-center gap-1.5 text-xs text-muted">
        <StatusMark tone="ok" />Saved
      </p>
    {/if}
  </form>
</section>
