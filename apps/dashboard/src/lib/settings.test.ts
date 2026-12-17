import { describe, expect, it } from "vitest";
import {
  groupAttentionTone,
  notableState,
  SECTIONS,
  settingsAttentionTone,
  settingsGroupFor,
  settingsSectionLabel,
  tileLabel,
  tileStatus,
  type Tile,
} from "./settings.ts";

const byKey = (k: string): Tile => SECTIONS.flatMap((s) => s.tiles).find((t) => t.key === k)!;

describe("tileLabel", () => {
  it("names the state and the count", () => {
    expect(tileLabel(byKey("notifications"), { state: "bad", count: 1 })).toBe("Notifications & Mail, failing, 1 channel");
    expect(tileLabel(byKey("notifications"), { state: "ok", count: 2 })).toBe("Notifications & Mail, on, 2 channels");
    expect(tileLabel(byKey("tailscale"), { state: "ok", count: 4 })).toBe("VPN & Tailscale, connected, 4 devices");
    expect(tileLabel(byKey("tailscale"), { state: "warn", count: 1 })).toBe("VPN & Tailscale, needs attention, 1 device");
    expect(tileLabel(byKey("tailscale"), { state: "bad" })).toBe("VPN & Tailscale, needs attention");
    expect(tileLabel(byKey("domain"), { state: "off" })).toBe("Domains & Web, not set");
    expect(tileLabel(byKey("lan"), { state: "bad" })).toBe("LAN & Firewall, not applied");
  });

  it("falls back to a plain word for a state the tile does not name", () => {
    expect(tileLabel(byKey("performance"), { state: "bad" })).toBe("Power & Memory, failed");
    expect(tileLabel(byKey("tailscale"), { state: "off" })).toBe("VPN & Tailscale, off");
  });

  it("is the name alone with no badge", () => {
    expect(tileLabel(byKey("logs"), undefined)).toBe("Logs");
    expect(tileLabel(byKey("performance"), {})).toBe("Power & Memory");
  });

  it("describes General badges for apply errors, clock sync warnings, and scheduled power", () => {
    const general = byKey("system");
    expect(tileLabel(general, { state: "bad" })).toBe("General, not applied");
    expect(tileLabel(general, { state: "info" })).toBe("General, scheduled");
    expect(tileLabel(general, tileStatus(general, { tiles: { clock: { state: "warn" } } }))).toBe("General, not synced");
  });
});

describe("tileStatus and notableState", () => {
  it("folds extraKeys by worst state across every consolidated page while keeping primary count", () => {
    const domain = byKey("domain");
    expect(tileStatus(domain, { tiles: { domain: { state: "off" }, tunnel: { state: "ok" } } })).toEqual({ state: "ok" });
    expect(tileStatus(domain, { tiles: { domain: { state: "ok" }, tunnel: { state: "warn" }, signin: { state: "off" } } })).toEqual({ state: "warn" });
    expect(tileStatus(domain, { tiles: { domain: { state: "ok" }, tunnel: { state: "ok" }, signin: { state: "bad" } } })).toEqual({ state: "bad" });

    const vpn = byKey("tailscale");
    expect(tileStatus(vpn, { tiles: { tailscale: { state: "off", count: 3 }, wireguard: { state: "ok", count: 2 } } })).toEqual({ state: "ok", count: 3 });
    expect(tileStatus(vpn, { tiles: { tailscale: { state: "ok", count: 1 }, wireguard: { state: "bad" } } })).toEqual({ state: "bad", count: 1 });

    const lan = byKey("lan");
    expect(tileStatus(lan, { tiles: { lan: { state: "off" }, firewall: { count: 3 }, ssh: { state: "ok" } } })).toEqual({ state: "ok" });
    expect(tileStatus(lan, { tiles: { lan: { state: "off" }, firewall: { state: "bad" }, ssh: { state: "ok" } } })).toEqual({ state: "bad" });
    expect(tileStatus(lan, { tiles: { lan: { state: "off" }, ssh: { state: "bad" } } })).toEqual({ state: "bad" });

    const general = byKey("system");
    expect(tileStatus(general, undefined)).toBeUndefined();
    expect(tileStatus(general, { tiles: { assistant: { state: "ok" } } })).toEqual({ state: "ok" });
    expect(tileStatus(general, { tiles: { system: { state: "info" }, clock: { state: "warn" }, console: { state: "ok" }, account: { state: "off" } } })).toEqual({ state: "warn" });
    expect(tileStatus(general, { tiles: { system: { state: "bad" }, clock: { state: "warn" } } })).toEqual({ state: "bad" });

    const notes = byKey("notifications");
    expect(tileStatus(notes, { tiles: { notifications: { state: "off", count: 0 }, mail: { state: "ok" } } })).toEqual({ state: "ok", count: 0 });
    expect(tileStatus(notes, { tiles: { notifications: { state: "ok", count: 2 }, mail: { state: "bad" } } })).toEqual({ state: "bad", count: 2 });
  });

  it("treats off and missing states as not notable", () => {
    expect(notableState(undefined)).toBeNull();
    expect(notableState({})).toBeNull();
    expect(notableState({ state: "off" })).toBeNull();
    expect(notableState({ state: "ok" })).toBe("ok");
    expect(notableState({ state: "warn" })).toBe("warn");
    expect(notableState({ state: "bad" })).toBe("bad");
    expect(notableState({ state: "info" })).toBe("info");
  });
});

describe("SECTIONS", () => {
  it("groups Settings into 4 Network and 6 System pages", () => {
    expect(SECTIONS.map((s) => s.title)).toEqual(["Network", "System"]);
    expect(SECTIONS[0]!.tiles.map((t) => [t.key, t.href, t.name])).toEqual([
      ["proxy-rules", "/settings/proxy-rules", "Proxy Rules"],
      ["domain", "/settings/domain", "Domains & Web"],
      ["tailscale", "/settings/vpn", "VPN & Tailscale"],
      ["lan", "/settings/lan", "LAN & Firewall"],
    ]);
    expect(SECTIONS[1]!.tiles.map((t) => [t.key, t.href, t.name])).toEqual([
      ["system", "/settings/system", "General"],
      ["performance", "/settings/performance", "Power & Memory"],
      ["updates", "/settings/updates", "Updates"],
      ["logs", "/settings/logs", "Logs"],
      ["notifications", "/settings/notifications", "Notifications & Mail"],
      ["security", "/settings/security", "Security Audit"],
    ]);
    const tiles = SECTIONS.flatMap((s) => s.tiles);
    expect(tiles).toHaveLength(10);
    expect(new Set(tiles.map((t) => t.key)).size).toBe(tiles.length);
    expect(new Set(tiles.map((t) => t.href)).size).toBe(tiles.length);
  });
});

describe("groupAttentionTone and settingsGroupFor", () => {
  it("aggregates bad > warn > updates info per group including extraKeys", () => {
    const [network, system] = SECTIONS as [typeof SECTIONS[number], typeof SECTIONS[number]];
    expect(groupAttentionTone(network, undefined)).toBeNull();
    expect(groupAttentionTone(network, { tiles: { domain: { state: "ok" }, tailscale: { state: "info" } } })).toBeNull();
    expect(groupAttentionTone(network, { tiles: { tailscale: { state: "warn" } } })).toBe("warn");
    expect(groupAttentionTone(network, { tiles: { tailscale: { state: "warn" }, tunnel: { state: "bad" } } })).toBe("bad");
    expect(groupAttentionTone(network, { tiles: { signin: { state: "bad" } } })).toBe("bad");

    expect(groupAttentionTone(system, { tiles: { system: { state: "info" } } })).toBeNull();
    expect(groupAttentionTone(system, { tiles: { updates: { state: "info" } } })).toBe("info");
    expect(groupAttentionTone(system, { tiles: { updates: { state: "info" }, clock: { state: "warn" } } })).toBe("warn");
    expect(groupAttentionTone(system, { tiles: { updates: { state: "bad" }, mail: { state: "warn" } } })).toBe("bad");
  });

  it("maps consolidated paths to Network or System group and section label", () => {
    expect(settingsGroupFor("/settings/proxy-rules")).toBe("network");
    expect(settingsGroupFor("/settings/domain")).toBe("network");
    expect(settingsGroupFor("/settings/vpn")).toBe("network");
    expect(settingsGroupFor("/settings/lan")).toBe("network");
    expect(settingsGroupFor("/settings/system")).toBe("system");
    expect(settingsGroupFor("/settings/performance")).toBe("system");
    expect(settingsGroupFor("/settings/updates")).toBe("system");
    expect(settingsGroupFor("/settings/logs")).toBe("system");
    expect(settingsGroupFor("/settings/notifications")).toBe("system");
    expect(settingsGroupFor("/settings/security")).toBe("system");
    expect(settingsGroupFor("/stacks")).toBeNull();

    expect(settingsSectionLabel("/settings/vpn")).toBe("Network");
    expect(settingsSectionLabel("/settings/lan")).toBe("Network");
    expect(settingsSectionLabel("/settings/performance")).toBe("System");
    expect(settingsSectionLabel("/settings/logs")).toBe("System");
  });
});

describe("settingsAttentionTone", () => {
  it("flags bad, warn, and waiting updates with bad > warn > info priority", () => {
    expect(settingsAttentionTone(undefined)).toBeNull();
    expect(settingsAttentionTone({ tiles: { domain: { state: "ok" }, tunnel: { state: "off" } } })).toBeNull();
    expect(settingsAttentionTone({ tiles: { power: { state: "info" }, tailscale: { state: "info" } } })).toBeNull();
    expect(settingsAttentionTone({ tiles: { updates: { state: "info" } } })).toBe("info");
    expect(settingsAttentionTone({ tiles: { updates: { state: "info" }, clock: { state: "warn" } } })).toBe("warn");
    expect(settingsAttentionTone({ tiles: { updates: { state: "bad" }, clock: { state: "warn" } } })).toBe("bad");
    expect(settingsAttentionTone({ tiles: { notifications: { state: "bad", count: 1 } } })).toBe("bad");
  });
});
