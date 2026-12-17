<script lang="ts">
  import type { Snippet } from "svelte";
  import { describe } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";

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

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!dirty || problem) return;
    pending = true;
    error = "";
    try {
      await apply();
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<!-- One section of the host's settings: its fields and one Apply. -->
{#if flat}
  <section id={anchor} class="scroll-mt-16" aria-labelledby={title ? `${id}-h` : undefined}>
    <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-2">
      <div class="min-w-0">
        {#if title}<h2 id="{id}-h" class="text-base font-semibold tracking-tight md:text-lg">{#if help}<Help label={title}>{help}</Help>{:else}{title}{/if}</h2>{/if}
        <p class="mt-1 text-xs text-muted">{subtitle}</p>
      </div>
      {#if status || headerActions}
        <div class="flex shrink-0 flex-wrap items-center gap-2">
          {@render status?.()}
          {@render headerActions?.()}
        </div>
      {/if}
    </div>
    {#if banner}<div class="mt-4 empty:hidden">{@render banner()}</div>{/if}
    <form class="mt-4 grid gap-4" onsubmit={submit}>
      <fieldset class="grid gap-4" disabled={readOnly}>
        {@render children()}
      </fieldset>
      {#if error}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
      {:else if dirty && problem}
        <p class="text-muted">{problem}</p>
      {/if}
      {#if !readOnly}
        <div class="flex justify-end gap-2">
          <button type="button" class="btn" disabled={!dirty || pending} onclick={reset}>Reset</button>
          <button type="submit" class="btn btn-primary" disabled={!dirty || !!problem || pending} title={problem}>{pending ? "Applying…" : "Apply"}</button>
        </div>
      {/if}
    </form>
  </section>
{:else}
  <section id={anchor} class="card scroll-mt-16" aria-labelledby={title ? `${id}-h` : undefined}>
    <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-1">
      <div class="min-w-0">
        {#if title}<h3 id="{id}-h" class="mb-0.5 font-semibold">{#if help}<Help label={title}>{help}</Help>{:else}{title}{/if}</h3>{/if}
        <p class="text-xs text-muted">{subtitle}</p>
      </div>
      {#if status || headerActions}
        <div class="flex shrink-0 flex-wrap items-center gap-2 pt-0.5">
          {@render status?.()}
          {@render headerActions?.()}
        </div>
      {/if}
    </div>
    {#if banner}<div class="mt-3 empty:hidden">{@render banner()}</div>{/if}
    <form class="mt-3 grid gap-3" onsubmit={submit}>
      <fieldset class="grid gap-3" disabled={readOnly}>
        {@render children()}
      </fieldset>
      {#if error}
        <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
      {:else if dirty && problem}
        <p class="text-muted">{problem}</p>
      {/if}
      {#if !readOnly}
        <div class="flex justify-end gap-2">
          <button type="button" class="btn" disabled={!dirty || pending} onclick={reset}>Reset</button>
          <button type="submit" class="btn btn-primary" disabled={!dirty || !!problem || pending} title={problem}>{pending ? "Applying…" : "Apply"}</button>
        </div>
      {/if}
    </form>
  </section>
{/if}
