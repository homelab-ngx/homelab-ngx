import { describe, expect, it } from "vitest";
import {
  joinNames,
  mayFailKinds,
  serviceDisplayName,
  serviceToggleCascade,
  serviceUnitParts,
  type StackServiceVerdict,
} from "./stack-wizard.ts";

const torrentVerdicts: StackServiceVerdict[] = [
  { unit: "vpn.service", label: "VPN", on: true, locked: true, lock_reason: "required" },
  { unit: "qbittorrent.service", label: "qBittorrent", on: true, locked: false },
  { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"], on: true, locked: false },
  { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"], on: true, locked: false },
];

describe("stack-wizard display helpers", () => {
  it("formats service display names, unit sublines, and cascade details", () => {
    const byUnit = new Map(torrentVerdicts.map((s) => [s.unit, s]));
    expect(serviceDisplayName(torrentVerdicts[3]!)).toBe("Deluge");
    expect(serviceDisplayName({ unit: "plex.service" })).toBe("plex");
    expect(serviceUnitParts(torrentVerdicts[2]!, byUnit)).toEqual({ units: ["qui"], needs: ["qBittorrent"] });
    expect(serviceUnitParts(torrentVerdicts[3]!, byUnit)).toEqual({ units: ["deluged", "delugeweb"], needs: [] });
    expect(serviceToggleCascade(torrentVerdicts, "qbittorrent.service", false, ["qui.service"])).toEqual({
      target: "qBittorrent",
      action: "disabled",
      affected: ["qui"],
    });
    expect(serviceToggleCascade(torrentVerdicts, "qui.service", true, ["qbittorrent.service"])).toEqual({
      target: "qui",
      action: "enabled",
      affected: ["qBittorrent"],
    });
    expect(serviceToggleCascade(torrentVerdicts, "qui.service", true, [])).toBeNull();
  });

  it("joins names cleanly", () => {
    expect(joinNames(["a"])).toBe("a");
    expect(joinNames(["a", "b"])).toBe("a and b");
    expect(joinNames(["a", "b", "c"])).toBe("a, b and c");
  });

  it("deduplicates may_fail kinds", () => {
    const gs = [
      { kind: "route" as const },
      { kind: "storage" as const, may_fail: true },
      { kind: "gpu" as const, may_fail: true },
    ];
    expect(mayFailKinds([gs[0]!, gs[1]!, gs[2]!, gs[1]!])).toEqual(["storage", "gpu"]);
  });
});
