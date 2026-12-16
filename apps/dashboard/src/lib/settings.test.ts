import { describe, expect, it } from "vitest";
import {
  groupAttentionTone,
  movedTile,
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
    expect(tileLabel(byKey("account"), { state: "bad" })).toBe("Account, failed");
    expect(tileLabel(byKey("wireguard"), { state: "off" })).toBe("WireGuard VPN, off");
  });

  it("is the name alone with no badge", () => {
    expect(tileLabel(byKey("logs"), undefined)).toBe("Logs");
    expect(tileLabel(byKey("account"), {})).toBe("Account");
  });

  it("describes General badges for apply errors, clock sync warnings, and scheduled power", () => {
    const general = byKey("system");
    expect(tileLabel(general, { state: "bad" })).toBe("General, not applied");
    expect(tileLabel(general, { state: "info" })).toBe("General, scheduled");
    expect(tileLabel(general, tileStatus(general, { tiles: { clock: { state: "warn" } } }))).toBe("General, not synced");
  });
});

describe("tileStatus and notableState", () => {
  it("folds extraKeys by worst state while keeping primary count", () => {
    const general = byKey("system");
    expect(tileStatus(general, undefined)).toBeUndefined();
    expect(tileStatus(general, { tiles: { system: { state: "info" }, clock: { state: "warn" } } })).toEqual({ state: "warn" });
    expect(tileStatus(general, { tiles: { system: { state: "bad" }, clock: { state: "warn" } } })).toEqual({ state: "bad" });
    expect(tileStatus(byKey("firewall"), { tiles: { firewall: { count: 3 } } })).toEqual({ count: 3 });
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

describe("movedTile", () => {
  it("takes an old anchor to its own page or General section", () => {
    expect(movedTile("#tailscale")).toBe("/settings/tailscale");
    expect(movedTile("#host")).toBe("/settings/system#host");
    expect(movedTile("#clock")).toBe("/settings/system#clock");
    expect(movedTile("#console")).toBe("/settings/system#console");
  });

  it("takes anything else to General", () => {
    expect(movedTile("")).toBe("/settings/system");
    expect(movedTile("#nope")).toBe("/settings/system");
  });
});

describe("SECTIONS", () => {
  it("groups Settings into Network and System with expected sidebar items", () => {
    expect(SECTIONS.map((s) => s.title)).toEqual(["Network", "System"]);
    const networkKeys = SECTIONS[0]!.tiles.map((t) => t.key);
    expect(networkKeys).toEqual(["domain", "proxy-rules", "lan", "tailscale", "wireguard", "tunnel", "signin", "firewall", "ssh"]);
    const systemKeys = SECTIONS[1]!.tiles.map((t) => t.key);
    expect(systemKeys).toEqual(["system", "updates", "logs", "notifications", "security", "mail", "assistant", "account"]);
    expect(byKey("system").name).toBe("General");
    const tiles = SECTIONS.flatMap((s) => s.tiles);
    expect(new Set(tiles.map((t) => t.key)).size).toBe(tiles.length);
    for (const t of tiles) expect(t.href).toBe(`/settings/${t.key}`);
  });
});

describe("groupAttentionTone and settingsGroupFor", () => {
  it("aggregates bad > warn > updates info per group", () => {
    const [network, system] = SECTIONS as [typeof SECTIONS[number], typeof SECTIONS[number]];
    expect(groupAttentionTone(network, undefined)).toBeNull();
    expect(groupAttentionTone(network, { tiles: { domain: { state: "ok" }, tailscale: { state: "info" } } })).toBeNull();
    expect(groupAttentionTone(network, { tiles: { tailscale: { state: "warn" } } })).toBe("warn");
    expect(groupAttentionTone(network, { tiles: { tailscale: { state: "warn" }, tunnel: { state: "bad" } } })).toBe("bad");

    expect(groupAttentionTone(system, { tiles: { system: { state: "info" } } })).toBeNull();
    expect(groupAttentionTone(system, { tiles: { updates: { state: "info" } } })).toBe("info");
    expect(groupAttentionTone(system, { tiles: { updates: { state: "info" }, clock: { state: "warn" } } })).toBe("warn");
    expect(groupAttentionTone(system, { tiles: { updates: { state: "bad" }, clock: { state: "warn" } } })).toBe("bad");
  });

  it("maps paths to Network or System group and section label", () => {
    expect(settingsGroupFor("/settings/domain")).toBe("network");
    expect(settingsGroupFor("/settings/proxy-rules")).toBe("network");
    expect(settingsGroupFor("/settings/system")).toBe("system");
    expect(settingsGroupFor("/settings/updates")).toBe("system");
    expect(settingsGroupFor("/settings/storage")).toBeNull();
    expect(settingsGroupFor("/stacks")).toBeNull();

    expect(settingsSectionLabel("/settings/tailscale")).toBe("Network");
    expect(settingsSectionLabel("/settings/logs")).toBe("System");
    expect(settingsSectionLabel("/settings/storage")).toBe("System");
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
