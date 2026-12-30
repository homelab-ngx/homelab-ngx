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
    expect(tileLabel(byKey("tailscale"), { state: "ok", count: 4 })).toBe("VPN, connected, 4 devices");
    expect(tileLabel(byKey("tailscale"), { state: "warn", count: 1 })).toBe("VPN, needs attention, 1 device");
    expect(tileLabel(byKey("tailscale"), { state: "bad" })).toBe("VPN, needs attention");
    expect(tileLabel(byKey("domain"), { state: "off" })).toBe("Domains, not set");
    expect(tileLabel(byKey("lan"), { state: "bad" })).toBe("LAN, not applied");
  });

  it("falls back to a plain word for a state the tile does not name", () => {
    expect(tileLabel(byKey("performance"), { state: "bad" })).toBe("Performance, failed");
    expect(tileLabel(byKey("tailscale"), { state: "off" })).toBe("VPN, off");
  });

  it("is the name alone with no badge", () => {
    expect(tileLabel(byKey("logs"), undefined)).toBe("Logs");
    expect(tileLabel(byKey("performance"), {})).toBe("Performance");
  });

  it("describes General badges for attention, clock sync warnings, and scheduled power", () => {
    const general = byKey("system");
    expect(tileLabel(general, { state: "bad" })).toBe("General, needs attention");
    expect(tileLabel(general, { state: "info" })).toBe("General, scheduled");
    expect(tileLabel(general, tileStatus(general, { tiles: { clock: { state: "warn" } } }))).toBe("General, not synced");
    expect(tileLabel(general, tileStatus(general, { tiles: { notifications: { state: "bad", count: 1 } } }))).toBe("General, needs attention");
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

    expect(tileStatus(general, { tiles: { notifications: { state: "off", count: 0 }, mail: { state: "ok" } } })).toEqual({ state: "ok" });
    expect(tileStatus(general, { tiles: { notifications: { state: "ok", count: 2 }, mail: { state: "bad" } } })).toEqual({ state: "bad" });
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
  it("groups every Settings page into one sidebar section", () => {
    expect(SECTIONS.map((s) => [s.id, s.title])).toEqual([["settings", "Settings"]]);
    expect(SECTIONS[0]!.tiles.map((t) => [t.key, t.href, t.name, t.area])).toEqual([
      ["system", "/settings/system", "General", "general"],
      ["proxy-rules", "/settings/proxy-rules", "Proxy Rules", "network"],
      ["domain", "/settings/domain", "Domains", "network"],
      ["tailscale", "/settings/vpn", "VPN", "network"],
      ["lan", "/settings/lan", "LAN", "network"],
      ["performance", "/settings/performance", "Performance", "system"],
      ["updates", "/settings/updates", "Updates", "system"],
      ["logs", "/settings/logs", "Logs", "system"],
      ["security", "/settings/security", "Security", "system"],
    ]);
    const tiles = SECTIONS.flatMap((s) => s.tiles);
    expect(tiles).toHaveLength(9);
    expect(tiles.map((t) => t.key)).not.toContain("notifications");
    expect(tiles.map((t) => t.href)).not.toContain("/settings/notifications");
    expect(new Set(tiles.map((t) => t.key)).size).toBe(tiles.length);
    expect(new Set(tiles.map((t) => t.href)).size).toBe(tiles.length);
  });
});

describe("groupAttentionTone and settingsGroupFor", () => {
  it("aggregates bad > warn > updates info across the Settings group including extraKeys", () => {
    const [settings] = SECTIONS as [typeof SECTIONS[number]];
    expect(groupAttentionTone(settings, undefined)).toBeNull();
    expect(groupAttentionTone(settings, { tiles: { domain: { state: "ok" }, tailscale: { state: "info" } } })).toBeNull();
    expect(groupAttentionTone(settings, { tiles: { tailscale: { state: "warn" } } })).toBe("warn");
    expect(groupAttentionTone(settings, { tiles: { tailscale: { state: "warn" }, tunnel: { state: "bad" } } })).toBe("bad");
    expect(groupAttentionTone(settings, { tiles: { system: { state: "info" } } })).toBeNull();
    expect(groupAttentionTone(settings, { tiles: { updates: { state: "info" } } })).toBe("info");
    expect(groupAttentionTone(settings, { tiles: { updates: { state: "info" }, clock: { state: "warn" } } })).toBe("warn");
    expect(groupAttentionTone(settings, { tiles: { updates: { state: "bad" }, mail: { state: "warn" } } })).toBe("bad");
  });

  it("maps every Settings path to the single group and Settings section label", () => {
    expect(settingsGroupFor("/settings/proxy-rules")).toBe("settings");
    expect(settingsGroupFor("/settings/domain")).toBe("settings");
    expect(settingsGroupFor("/settings/vpn")).toBe("settings");
    expect(settingsGroupFor("/settings/lan")).toBe("settings");
    expect(settingsGroupFor("/settings/system")).toBe("settings");
    expect(settingsGroupFor("/settings/performance")).toBe("settings");
    expect(settingsGroupFor("/settings/updates")).toBe("settings");
    expect(settingsGroupFor("/settings/logs")).toBe("settings");
    expect(settingsGroupFor("/settings/security")).toBe("settings");
    expect(settingsGroupFor("/settings/notifications")).toBeNull();
    expect(settingsGroupFor("/stacks")).toBeNull();

    expect(settingsSectionLabel("/settings/vpn")).toBe("Settings");
    expect(settingsSectionLabel("/settings/lan")).toBe("Settings");
    expect(settingsSectionLabel("/settings/performance")).toBe("Settings");
    expect(settingsSectionLabel("/settings/logs")).toBe("Settings");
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
