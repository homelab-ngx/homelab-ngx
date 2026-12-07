import { describe, expect, it } from "vitest";
import {
  joinNames,
  mayFailKinds,
  revisionGrants,
  serviceDisplayName,
  serviceToggleCascade,
  serviceUnitsLine,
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
    expect(serviceUnitsLine(torrentVerdicts[2]!, byUnit)).toBe("qui · needs qBittorrent");
    expect(serviceUnitsLine(torrentVerdicts[3]!, byUnit)).toBe("deluged · delugeweb");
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

  it("returns daemon revision grants and deduplicates may_fail kinds", () => {
    const gs = revisionGrants({
      at: "",
      rev: "abc",
      url: "",
      grants: [
        { key: "route:qui.home.example", kind: "route", subject: "qui.home.example", fields: [{ name: "port", value: "7476" }] },
        {
          key: "storage:MEDIA_DIR",
          kind: "storage",
          subject: "MEDIA_DIR",
          fields: [
            { name: "mount", value: "/pool/media" },
            { name: "mode", value: "read-write" },
          ],
          may_fail: true,
          requires_restart: true,
        },
        { key: "gpu", kind: "gpu", subject: "/dev/dri", fields: [], may_fail: true, requires_restart: true },
      ],
      manifest: {
        name: "torrent",
        version: "1.0",
        containers: false,
        gpu: true,
        egress: [],
        ports: [],
        routes: [{ host: "qui.home.example", port: 7476 }],
        variables: [{ name: "MEDIA_DIR", kind: "path", description: "", required: true, mount: "/pool/media", read_only: false }],
        health: { units: ["vpn.service"] },
      },
    });
    expect(gs.map((g) => g.key)).toEqual(["route:qui.home.example", "storage:MEDIA_DIR", "gpu"]);
    expect(mayFailKinds([gs[0]!, gs[1]!, gs[2]!, gs[1]!])).toEqual(["storage", "gpu"]);
  });
});
