import { describe, expect, it } from "vitest";
import { movedTile, SECTIONS, settingsAttentionTone, tileLabel, type Tile } from "./settings.ts";

const byKey = (k: string): Tile => SECTIONS.flatMap((s) => s.tiles).find((t) => t.key === k)!;

describe("tileLabel", () => {
  it("names the state and the count", () => {
    expect(tileLabel(byKey("wireguard"), { state: "ok", count: 2 })).toBe("WireGuard VPN, on, 2 devices");
    expect(tileLabel(byKey("ssh"), { count: 1 })).toBe("SSH, 1 key");
    expect(tileLabel(byKey("notifications"), { state: "bad", count: 1 })).toBe("Notifications, failing, 1 channel");
    expect(tileLabel(byKey("mail"), { state: "ok" })).toBe("Mail Relay, on");
    expect(tileLabel(byKey("mail"), { state: "bad" })).toBe("Mail Relay, not applied");
    expect(tileLabel(byKey("mail"), { state: "off" })).toBe("Mail Relay, off");
    expect(tileLabel(byKey("tailscale"), { state: "ok", count: 4 })).toBe("Tailscale, connected, 4 devices");
    expect(tileLabel(byKey("tailscale"), { state: "warn", count: 1 })).toBe("Tailscale, needs attention, 1 device");
    expect(tileLabel(byKey("tailscale"), { state: "bad" })).toBe("Tailscale, needs attention");
  });

  it("falls back to a plain word for a state the tile does not name", () => {
    expect(tileLabel(byKey("console"), { state: "bad" })).toBe("Console, failed");
    expect(tileLabel(byKey("wireguard"), { state: "off" })).toBe("WireGuard VPN, off");
  });

  it("is the name alone with no badge", () => {
    expect(tileLabel(byKey("logs"), undefined)).toBe("Logs");
    expect(tileLabel(byKey("clock"), {})).toBe("Clock");
  });

  it("describes System Settings badges for apply errors and scheduled power", () => {
    expect(tileLabel(byKey("system"), { state: "bad" })).toBe("System Settings, not applied");
    expect(tileLabel(byKey("system"), { state: "info" })).toBe("System Settings, scheduled");
  });
});

describe("movedTile", () => {
  it("takes an old anchor to its own page", () => {
    expect(movedTile("#tailscale")).toBe("/settings/tailscale");
    expect(movedTile("#host")).toBe("/settings/system#host");
  });

  it("takes anything else to the index", () => {
    expect(movedTile("")).toBe("/settings");
    expect(movedTile("#nope")).toBe("/settings");
  });
});

describe("SECTIONS", () => {
  it("groups Settings into This Host and Network with unique tile pages", () => {
    expect(SECTIONS.map((s) => s.title)).toEqual(["This Host", "Network"]);
    const hostKeys = SECTIONS[0]!.tiles.map((t) => t.key);
    expect(hostKeys).toContain("system");
    expect(hostKeys).toContain("mail");
    expect(hostKeys).toContain("security");
    expect(hostKeys).toContain("assistant");
    expect(hostKeys).toContain("account");
    expect(hostKeys).toContain("storage");
    const tiles = SECTIONS.flatMap((s) => s.tiles);
    expect(new Set(tiles.map((t) => t.key)).size).toBe(tiles.length);
    for (const t of tiles) expect(t.href).toBe(`/settings/${t.key}`);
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
