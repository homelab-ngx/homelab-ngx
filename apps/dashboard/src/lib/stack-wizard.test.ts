import { describe, expect, it } from "vitest";
import type { Stack } from "./api/client.ts";
import {
  dependentsOf,
  grantMayFail,
  grantRequiresRestart,
  isRequiredService,
  joinNames,
  mayFailKinds,
  needsOf,
  resolvedServices,
  revisionGrants,
  serviceDisplayName,
  serviceForUnit,
  serviceToggleCascade,
  serviceUnitsLine,
  toggleServiceChoice,
  variablesReadyWithDeclined,
  wouldDisableAll,
  type StackManifestService,
} from "./stack-wizard.ts";

const torrentServices: StackManifestService[] = [
  { unit: "vpn.service", label: "VPN", required: true },
  { unit: "qbittorrent.service", label: "qBittorrent" },
  { unit: "qui.service", label: "qui", needs: ["qbittorrent.service"] },
  { unit: "transmission.service", label: "Transmission" },
  { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"] },
];

describe("stack-wizard service helpers", () => {
  it("resolves v14 grouped services from manifest when rev.services is absent", () => {
    const svcs = resolvedServices({
      at: "",
      rev: "abc",
      url: "",
      manifest: {
        name: "torrent",
        version: "14",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        storage: [],
        health: { units: ["vpn.service", "qbittorrent.service", "qui.service", "deluged.service", "delugeweb.service"] },
        services: [
          { unit: "vpn.service", label: "VPN", required: true },
          { unit: "deluged.service", label: "Deluge", units: ["delugeweb.service"] },
        ],
      },
    });
    expect(svcs.map((s) => s.unit)).toEqual(["vpn.service", "qbittorrent.service", "qui.service", "deluged.service"]);
    expect(svcs[3]?.units).toEqual(["delugeweb.service"]);
  });

  it("ignores grouping and required on pre-v14 manifests", () => {
    const svcs = resolvedServices({
      at: "",
      rev: "abc",
      url: "",
      manifest: {
        name: "old",
        version: "13",
        containers: false,
        gpu: false,
        egress: [],
        ports: [],
        routes: [],
        storage: [],
        health: { units: ["a.service", "b.service"] },
        services: [{ unit: "a.service", label: "A", units: ["b.service"], required: true }],
      },
    });
    expect(svcs.map((s) => s.unit)).toEqual(["a.service", "b.service"]);
    expect(svcs[0]?.required).toBeUndefined();
    expect(svcs[0]?.units).toBeUndefined();
  });

  it("formats service display names, unit sublines, and unit lookup", () => {
    const byUnit = new Map(torrentServices.map((s) => [s.unit, s]));
    expect(serviceDisplayName(torrentServices[4]!)).toBe("Deluge");
    expect(serviceDisplayName({ unit: "plex.service" })).toBe("plex");
    expect(serviceUnitsLine(torrentServices[2]!, byUnit)).toBe("qui · needs qBittorrent");
    expect(serviceUnitsLine(torrentServices[4]!, byUnit)).toBe("deluged · delugeweb");
    expect(serviceForUnit(torrentServices, "torrent", "torrent-delugeweb.service")?.unit).toBe("deluged.service");
    expect(serviceForUnit(torrentServices, "torrent", "delugeweb")?.unit).toBe("deluged.service");
  });

  it("computes transitive dependents, needs, and effective required status", () => {
    const chain: StackManifestService[] = [
      { unit: "a.service", label: "A" },
      { unit: "b.service", label: "B", needs: ["a.service"] },
      { unit: "c.service", label: "C", needs: ["b.service"], required: true },
    ];
    expect(dependentsOf(chain, ["a.service"])).toEqual(["b.service", "c.service"]);
    expect(needsOf(chain, ["c.service"])).toEqual(["a.service", "b.service"]);
    expect(isRequiredService(chain, "a.service")).toBe(true);
    expect(isRequiredService(torrentServices, "vpn.service")).toBe(true);
    expect(isRequiredService(torrentServices, "qbittorrent.service")).toBe(false);
  });

  it("keeps needs consistent when toggling services and protects required and last service", () => {
    // Unchecking qBittorrent also unchecks qui.
    const step1 = toggleServiceChoice(torrentServices, new Set(), "qbittorrent.service", false);
    expect([...step1.disabled]).toEqual(["qbittorrent.service", "qui.service"]);
    expect(step1.cascaded).toEqual(["qui.service"]);
    expect(serviceToggleCascade(torrentServices, "qbittorrent.service", false, step1.cascaded)).toEqual({
      target: "qBittorrent",
      action: "disabled",
      affected: ["qui"],
    });

    // Checking qui re-checks qBittorrent.
    const step2 = toggleServiceChoice(torrentServices, step1.disabled, "qui.service", true);
    expect([...step2.disabled]).toEqual([]);
    expect(step2.cascaded).toEqual(["qbittorrent.service"]);
    expect(serviceToggleCascade(torrentServices, "qui.service", true, step2.cascaded)).toEqual({
      target: "qui",
      action: "enabled",
      affected: ["qBittorrent"],
    });

    // Required VPN cannot be unchecked.
    const req = toggleServiceChoice(torrentServices, new Set(), "vpn.service", false);
    expect([...req.disabled]).toEqual([]);

    // Last remaining service in a stack without required services cannot be unchecked.
    const two: StackManifestService[] = [
      { unit: "plex.service", label: "Plex" },
      { unit: "jellyfin.service", label: "Jellyfin" },
    ];
    const oneOff = toggleServiceChoice(two, new Set(), "plex.service", false);
    expect(wouldDisableAll(two, oneOff.disabled, "jellyfin.service")).toBe(true);
    const blocked = toggleServiceChoice(two, oneOff.disabled, "jellyfin.service", false);
    expect([...blocked.disabled]).toEqual(["plex.service"]);
  });

  it("joins names cleanly", () => {
    expect(joinNames(["a"])).toBe("a");
    expect(joinNames(["a", "b"])).toBe("a and b");
    expect(joinNames(["a", "b", "c"])).toBe("a, b and c");
  });
});

describe("stack-wizard grant helpers", () => {
  it("returns daemon revision grants and derives may_fail, requires_restart and hints", () => {
    const gs = revisionGrants({
      at: "",
      rev: "abc",
      url: "",
      grants: [
        { key: "route:qui.home.example", kind: "route", subject: "qui.home.example", fields: [{ name: "port", value: "7476" }] },
        { key: "storage:MEDIA_DIR", kind: "storage", subject: "MEDIA_DIR", fields: [{ name: "mount", value: "/pool/media" }, { name: "mode", value: "read-write" }], may_fail: true, requires_restart: true },
        { key: "gpu", kind: "gpu", subject: "/dev/dri", fields: [], may_fail: true, requires_restart: true },
        { key: "egress:lan:80/tcp", kind: "egress", subject: "lan", fields: [{ name: "port", value: "80/tcp" }] },
        { key: "port:51413/tcp", kind: "port", subject: "51413/tcp", fields: [{ name: "from", value: "lan" }, { name: "stack_port", value: "51413" }] },
        { key: "containers", kind: "containers", subject: "podman", fields: [{ name: "syscalls", value: "bpf, add_key, keyctl" }], may_fail: true, requires_restart: true },
        { key: "api:read", kind: "api", subject: "read", fields: [], requires_restart: true },
      ],
      manifest: {
        name: "torrent",
        version: "14",
        containers: true,
        gpu: true,
        api: ["read"],
        egress: [{ to: "lan", port: 80, proto: "tcp" }],
        ports: [{ port: 51413, to: 51413, proto: "tcp", from: ["lan"] }],
        routes: [{ host: "qui.home.example", port: 7476 }],
        storage: [],
        variables: [{ name: "MEDIA_DIR", kind: "path", description: "", required: true, mount: "/pool/media", read_only: false }],
        health: { units: ["vpn.service"] },
      },
    });
    expect(gs.map((g) => [g.key, grantMayFail(g), grantRequiresRestart(g)])).toEqual([
      ["route:qui.home.example", false, false],
      ["storage:MEDIA_DIR", true, true],
      ["gpu", true, true],
      ["egress:lan:80/tcp", false, false],
      ["port:51413/tcp", false, false],
      ["containers", true, true],
      ["api:read", false, true],
    ]);
    expect(mayFailKinds([gs[1]!, gs[2]!])).toEqual(["storage", "gpu"]);
    expect(mayFailKinds([gs[1]!, gs[1]!])).toEqual(["storage"]);
  });

  it("treats a required path variable as satisfied when its storage grant is declined", () => {
    const s = {
      variables_ready: false,
      declined_grants: [],
      variables: [
        { name: "MEDIA_DIR", kind: "path", required: true, source: "unset", declared: true, secret: false, in_env: false, set: false, description: "" },
        { name: "VPN_KEY", kind: "secret", required: true, source: "stored", declared: true, secret: true, in_env: false, set: true, description: "" },
      ],
    } as unknown as Stack;
    expect(variablesReadyWithDeclined(s, new Set())).toBe(false);
    expect(variablesReadyWithDeclined(s, new Set(["storage:MEDIA_DIR"]))).toBe(true);
  });
});
