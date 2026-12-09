/**
 * How the Stacks overview draws its stacks: minimal (card with service icon
 * strip), detailed (card with a row per service), or grid (hierarchical table),
 * plus whether stopped stacks are hidden. Remembered on this device.
 */
export type StacksView = "minimal" | "detailed" | "grid";

const VIEW_KEY = "homelab-stacks-view";
const HIDE_STOPPED_KEY = "homelab-stacks-hide-stopped";

function storedView(): StacksView {
  try {
    const v = localStorage.getItem(VIEW_KEY);
    if (v === "detailed" || v === "grid") return v;
    return "minimal";
  } catch {
    return "minimal";
  }
}

function storedHideStopped(): boolean {
  try {
    return localStorage.getItem(HIDE_STOPPED_KEY) === "1";
  } catch {
    return false;
  }
}

export const stacksView = $state({
  view: storedView(),
  hideStopped: storedHideStopped(),
});

export function setStacksView(v: StacksView) {
  stacksView.view = v;
  try {
    localStorage.setItem(VIEW_KEY, v);
  } catch {
    // Private mode: the choice still holds for this visit.
  }
}

export function setHideStopped(hide: boolean) {
  stacksView.hideStopped = hide;
  try {
    localStorage.setItem(HIDE_STOPPED_KEY, hide ? "1" : "0");
  } catch {
    // Private mode: the choice still holds for this visit.
  }
}
