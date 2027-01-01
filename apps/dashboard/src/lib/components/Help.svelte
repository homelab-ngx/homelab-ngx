<script lang="ts">
  import { CircleQuestionMark } from "@lucide/svelte";
  import { onDestroy, type Snippet } from "svelte";
  import { help } from "#lib/help.svelte.ts";

  interface Props {
    label: string;
    title?: string;
    class?: string;
    /** A separate help target beside a label that already performs an action. */
    icon?: boolean;
    /**
     * Draws the trigger in place of the underlined label, which becomes its
     * spoken name. It holds facts, not help, so it opens on hover and keyboard
     * focus whether or not the Help switch is on. Hover waits a moment, so a
     * pointer on its way to something else does not open it.
     */
    trigger?: Snippet;
    children: Snippet;
  }
  let { label, title, class: cls = "", icon = false, trigger: face, children }: Props = $props();

  const id = $props.id();
  const open = $derived(help.active === id);
  const automatic = $derived(help.enabled || face !== undefined);
  let trigger: HTMLButtonElement;
  let timer: ReturnType<typeof setTimeout>;

  function close() {
    clearTimeout(timer);
    if (help.active === id) help.active = null;
  }

  onDestroy(close);

  function enter(e: PointerEvent) {
    clearTimeout(timer);
    if (open || !automatic || e.pointerType === "touch") return;
    if (face) timer = setTimeout(() => (help.active = id), 250);
    else help.active = id;
  }

  function leave(e: PointerEvent) {
    clearTimeout(timer);
    // Allow crossing the gap between the label and its explanation.
    if (open && e.pointerType !== "touch" && !trigger.matches(":focus-visible")) {
      timer = setTimeout(close, 150);
    }
  }

  // The top layer escapes scrolling tables and transformed dialogs without
  // removing the accessible description from the dialog's DOM subtree.
  function bubble(node: HTMLElement) {
    node.showPopover?.();
    function place() {
      const box = trigger.getBoundingClientRect();
      const gap = 8;
      const above = box.top - gap;
      const below = window.innerHeight - box.bottom - gap;
      const fitsAbove = node.scrollHeight + (node.offsetHeight - node.clientHeight) <= above - gap;
      const top = fitsAbove || above > below;
      node.style.maxHeight = Math.max(0, (top ? above : below) - gap) + "px";
      const center = box.left + (box.width - node.offsetWidth) / 2;
      node.style.left = Math.max(gap, Math.min(center, window.innerWidth - node.offsetWidth - gap)) + "px";
      node.style.top = (top ? above - node.offsetHeight : box.bottom + gap) + "px";
    }
    function outside(e: Event) {
      if (!e.composedPath().includes(trigger) && !e.composedPath().includes(node)) close();
    }
    function escape(e: KeyboardEvent) {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      close();
    }
    place();
    const events = new AbortController();
    const options = { capture: true, signal: events.signal };
    window.addEventListener("keydown", escape, options);
    window.addEventListener("pointerdown", outside, options);
    window.addEventListener("scroll", place, options);
    window.addEventListener("resize", place, options);
    return () => {
      events.abort();
      clearTimeout(timer);
    };
  }
</script>

<button
  bind:this={trigger}
  type="button"
  data-help={id}
  title={open ? undefined : title}
  aria-label={face ? label : undefined}
  class="cursor-help rounded-sm text-left focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent [letter-spacing:inherit] [text-transform:inherit] {icon
    ? 'inline-flex size-6 shrink-0 items-center justify-center text-muted hover:text-fg'
    : face
      ? 'inline-flex min-h-[24px] items-center'
      : 'underline decoration-muted/45 decoration-dotted underline-offset-4 hover:decoration-muted focus-visible:decoration-muted'} {cls}"
  aria-describedby={open ? id : undefined}
  onpointerenter={enter}
  onpointerleave={leave}
  onfocus={() => {
    if (automatic && trigger.matches(":focus-visible")) help.active = id;
  }}
  onblur={close}
  onclick={() => {
    clearTimeout(timer);
    // Hover or focus has usually opened a custom trigger by the time it is clicked.
    help.active = open && !face ? null : id;
  }}
>
  {#if icon}
    <CircleQuestionMark class="size-4" aria-hidden="true" />
    <span class="sr-only">Help for {label}</span>
  {:else if face}
    {@render face()}
  {:else}
    {label}
  {/if}
</button>
{#if open}
  <span
    {id}
    role="tooltip"
    popover="manual"
    {@attach bubble}
    onpointerenter={enter}
    onpointerleave={leave}
    class="fixed inset-auto z-50 m-0 w-max max-w-[min(24rem,calc(100vw-1rem))] overflow-auto rounded-md border border-line bg-surface px-3 py-2 text-left text-sm leading-relaxed font-normal tracking-normal whitespace-normal text-fg normal-case shadow-lg [overflow-wrap:anywhere]"
  >
    {#if title === label}<span class="block font-medium">{title}</span>{/if}
    {@render children()}
  </span>
{/if}
