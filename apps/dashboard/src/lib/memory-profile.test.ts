import { describe, expect, it } from "vitest";
import { memoryProfile, newHost } from "../demo/host.ts";
import { cacheProtection, memoryApplied, memoryTunableState, zramRatio, type MemoryProfileStatus } from "./memory-profile.ts";

function status(profile: "off" | "balanced" | "generous" = "balanced", over: Partial<MemoryProfileStatus> = {}): MemoryProfileStatus {
  const h = newHost(() => 0);
  h.memory = { profile };
  return { ...memoryProfile(h), ...over };
}

describe("memory profile", () => {
  it("says what the profile did", () => {
    expect(memoryApplied(status())).toEqual({ tone: "ok", word: "applied" });
    expect(memoryApplied(status("balanced", { read_only: true }))).toEqual({ tone: "idle", word: "read only" });
    expect(memoryApplied(status("balanced", { tunables: [] }))).toEqual({ tone: "running", word: "applying" });
    expect(memoryApplied(status("balanced", { pressure: "backed_off" }))).toEqual({ tone: "warn", word: "backed off" });
    const refused = status("balanced", { tunables: [{ name: "zram", value: "8G", state: "refused", detail: "busy" }] });
    expect(memoryApplied(refused)).toEqual({ tone: "warn", word: "partial" });
  });

  it("reads the compression and the protection", () => {
    expect(zramRatio(status().zram)).toBeCloseTo(2.1 / 0.72);
    expect(zramRatio(status("off").zram)).toBeNull();
    expect(cacheProtection(status())).toBe("on");
    expect(cacheProtection(status("balanced", { pressure: "backed_off" }))).toBe("backed_off");
    expect(cacheProtection(status("off"))).toBe("off");
  });

  it("names each state", () => {
    expect(memoryTunableState({ name: "preload", value: "", state: "backed_off", detail: "" })).toEqual({ tone: "warn", word: "backed off" });
    expect(memoryTunableState({ name: "dirty_bytes", value: "", state: "skipped", detail: "16 GiB of RAM or less" }).word).toBe("skipped");
    expect(memoryTunableState({ name: "zram", value: "", state: "boot", detail: "" }).word).toBe("default");
  });
});
