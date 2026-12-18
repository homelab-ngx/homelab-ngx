/** F1 enables automatic help. A click or tap always opens one explanation. */
const KEY = "homelab-help";

function stored(): boolean {
  try {
    return localStorage.getItem(KEY) === "1";
  } catch {
    return false;
  }
}

export const help = $state({ enabled: stored(), active: null as string | null });

export function toggleHelp() {
  help.enabled = !help.enabled;
  const focused = document.activeElement;
  help.active = help.enabled && focused instanceof HTMLElement ? focused.dataset.help ?? null : null;
  try {
    localStorage.setItem(KEY, help.enabled ? "1" : "0");
  } catch {
    // Private mode: the switch still works for this visit.
  }
}
