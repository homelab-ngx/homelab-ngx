/** The power profile: the pure logic behind System Settings › Power profile. */
import { api, call, type Schema } from "./api/client.ts";
import type { Tone } from "./components/Pill.svelte";
import { keys } from "#lib/api/sync.ts";

export type PowerProfileStatus = Schema<"PowerProfileStatus">;
export type PowerProfile = PowerProfileStatus["profile"];
export type PowerBlocker = Schema<"PowerBlocker">;
export type PowerTunable = Schema<"PowerTunable">;
export type PowerWiredCard = Schema<"PowerWiredCard">;

export const powerProfileKey = keys.powerProfile;
export const fetchPowerProfile = () =>
  call<PowerProfileStatus>(api.GET("/system/power-profile"));

export const PROFILES: { value: PowerProfile; label: string }[] = [
  { value: "power-saver", label: "Power saver" },
  { value: "balanced", label: "Balanced" },
  { value: "performance", label: "Performance" },
];

export const profileLabel = (p: PowerProfile) =>
  PROFILES.find((x) => x.value === p)?.label ?? p;

/** Watts to one decimal below 10 W, whole above. */
export function watts(w: number | null | undefined): string {
  if (w === null || w === undefined || !Number.isFinite(w)) return "";
  return `${w < 10 ? w.toFixed(1) : Math.round(w)} W`;
}

/** A share of time as a percentage; a sliver shows as "<1%" rather than 0. */
export function share(v: number): string {
  if (v > 0 && v < 0.005) return "<1%";
  return `${Math.round(v * 100)}%`;
}

/** What the profile did, as one mark and word. */
export function appliedState(st: PowerProfileStatus): {
  tone: Tone;
  word: string;
} {
  if (st.read_only) return { tone: "idle", word: "read only" };
  if (st.tunables.length === 0) return { tone: "running", word: "applying" };
  if (st.tunables.some((t) => t.state === "refused" || t.state === "partial"))
    return { tone: "warn", word: "partial" };
  return { tone: "ok", word: "applied" };
}

/** A tunable's name for a row. */
export const TUNABLES: Record<PowerTunable["name"], string> = {
  governor: "CPU Governor",
  epp: "Energy Preference",
  aspm_policy: "PCIe ASPM Policy",
  aspm_links: "PCIe Link Sleep",
  aspm_wired: "Wired Card Sleep",
  pci_runtime_pm: "PCI runtime PM",
  usb_autosuspend: "USB Autosuspend",
  sata_alpm: "SATA Link Power",
  nmi_watchdog: "NMI Watchdog",
  dirty_writeback: "Disk Write-Back",
};

export interface TunableRow {
  tone: Tone;
  word: string;
  value: string;
  refused: number;
  files: number;
  detail: string;
  unsupported: boolean;
}

/** A tunable's state as structured fields for the table row. */
export function tunableRow(t: PowerTunable): TunableRow {
  // Switches are written as 1 and 0.
  const value =
    t.name === "aspm_links" ||
    t.name === "aspm_wired" ||
    t.name === "nmi_watchdog"
      ? ({ "1": "on", "0": "off" }[t.value] ?? t.value)
      : t.value;
  const base = {
    value,
    refused: t.refused,
    files: t.files,
    detail: t.detail,
    unsupported: false,
  };
  switch (t.state) {
    case "set":
      return { tone: "ok", word: "set", ...base };
    case "boot":
      return { tone: "idle", word: "default", ...base };
    case "partial":
      return { tone: "warn", word: "partial", ...base };
    case "refused":
      return { tone: "bad", word: "refused", ...base };
  }
  return { tone: "idle", word: "none", ...base, unsupported: true };
}

/** A blocker's display name: device name, driver, or hardware id. */
export const blockerName = (b: PowerBlocker): string =>
  b.name || b.driver || b.id;

/** The wired cards grouped by driver, for one switch each; drivers in order. */
export function wiredDrivers(
  cards: PowerWiredCard[],
): { driver: string; cards: string }[] {
  const by = new Map<string, string[]>();
  for (const c of cards) {
    if (!c.driver) continue;
    const missed = c.rx_missed ? `, ${c.rx_missed} missed` : "";
    by.set(c.driver, [
      ...(by.get(c.driver) ?? []),
      `${c.iface || c.device}${missed}`,
    ]);
  }
  return [...by]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([driver, l]) => ({ driver, cards: l.join(", ") }));
}

/** Whether two driver lists hold the same names. */
export const sameDrivers = (a: string[], b: string[]) =>
  [...a].sort().join() === [...b].sort().join();
