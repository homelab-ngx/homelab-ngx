/** The memory profile: the pure logic behind System Settings › Memory profile. */
import { api, call, type Schema } from "./api/client.ts";
import type { Tone } from "./components/Pill.svelte";
import { keys } from "#lib/api/sync.ts";

export type MemoryProfileStatus = Schema<"MemoryProfileStatus">;
export type MemoryProfile = MemoryProfileStatus["profile"];
export type MemoryTunable = Schema<"MemoryTunable">;

export const memoryProfileKey = keys.memoryProfile;
export const fetchMemoryProfile = () =>
  call<MemoryProfileStatus>(api.GET("/system/memory-profile"));

export const MEMORY_PROFILES: { value: MemoryProfile; label: string }[] = [
  { value: "off", label: "Minimal" },
  { value: "balanced", label: "Balanced" },
  { value: "generous", label: "Generous" },
];

/** A tunable's name for a row. */
export const MEMORY_TUNABLES: Record<MemoryTunable["name"], string> = {
  zram: "Compressed Swap",
  zswap: "Zswap",
  swappiness: "Swappiness",
  page_cluster: "Swap Readahead",
  vfs_cache_pressure: "Inode Cache",
  dirty_bytes: "Dirty Limits",
  stacks_low: "Stack Protection",
  backup_limit: "Backup Limit",
  nix_limit: "Build Limit",
  eval_limit: "Eval Limit",
  core_min: "Core Reserve",
  oomd: "OOM Killer",
  journal_sync: "Journal Sync",
  btree_seeks: "Btree Cache",
  preload: "Preload",
  build_scratch: "Build Scratch",
  stack_scratch: "Stack Scratch",
};

/** A tunable's state as a mark and word. */
export function memoryTunableState(t: MemoryTunable): { tone: Tone; word: string } {
  switch (t.state) {
    case "set":
      return { tone: "ok", word: "set" };
    case "boot":
      return { tone: "idle", word: "default" };
    case "skipped":
      return { tone: "idle", word: "skipped" };
    case "backed_off":
      return { tone: "warn", word: "backed off" };
    case "refused":
      return { tone: "bad", word: "refused" };
  }
  return { tone: "idle", word: "none" };
}

/** What the profile did, as one mark and word. */
export function memoryApplied(st: MemoryProfileStatus): { tone: Tone; word: string } {
  if (st.read_only) return { tone: "idle", word: "read only" };
  if (st.tunables.length === 0) return { tone: "running", word: "applying" };
  if (st.tunables.some((t) => t.state === "refused")) return { tone: "warn", word: "partial" };
  if (st.pressure === "backed_off") return { tone: "warn", word: "backed off" };
  return { tone: "ok", word: "applied" };
}

/** How many times smaller zram keeps what it stores; null with nothing stored. */
export function zramRatio(z: MemoryProfileStatus["zram"]): number | null {
  if (!z.active || z.compressed <= 0 || z.stored <= 0) return null;
  return z.stored / z.compressed;
}

/** Whether the stacks' memory is protected now: on, held back under pressure, or off. */
export function cacheProtection(st: MemoryProfileStatus): "on" | "backed_off" | "off" {
  const low = st.tunables.find((t) => t.name === "stacks_low");
  if (!low || low.state !== "set") return "off";
  return st.pressure === "backed_off" ? "backed_off" : "on";
}
