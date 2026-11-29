import type { Attachment } from "svelte/attachments";

/** Boxes the operator scrolled up in: they stay where they are while output grows. */
const away = new WeakSet<HTMLElement>();
/** How close to the end still counts as at the end, in pixels. */
const NEAR = 24;

/**
 * Keeps a scrolling box of output at its newest line: `{@attach followEnd(text)}`.
 * It follows as the text grows and when a fold around it opens, until the
 * operator scrolls up; scrolling back to the end follows again.
 */
export function followEnd(_content: unknown): Attachment<HTMLElement> {
  return (node) => {
    const toEnd = () => {
      if (!away.has(node)) node.scrollTop = node.scrollHeight;
    };
    const onScroll = () => {
      if (node.scrollHeight - node.scrollTop - node.clientHeight < NEAR) away.delete(node);
      else away.add(node);
    };
    toEnd();
    // A closed fold has no height to scroll: go to the end as it opens.
    const fold = node.closest("details");
    node.addEventListener("scroll", onScroll, { passive: true });
    fold?.addEventListener("toggle", toEnd);
    return () => {
      node.removeEventListener("scroll", onScroll);
      fold?.removeEventListener("toggle", toEnd);
    };
  };
}
