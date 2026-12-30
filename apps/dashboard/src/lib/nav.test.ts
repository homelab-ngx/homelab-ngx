import { describe, expect, it } from "vitest";
import { activeSettingsGroup, current, narrow, NAV } from "./nav.ts";

describe("current", () => {
  it("matches top-level items and consolidated sidebar settings sub-links", () => {
    expect(current("/")).toBe("/");
    expect(current("/stacks")).toBe("/stacks");
    expect(current("/stacks/immich")).toBe("/stacks");
    expect(current("/stacks/immich/logs")).toBe("/stacks");
    expect(current("/storage/browse")).toBe("/storage");
    expect(current("/settings/proxy-rules")).toBe("/settings/proxy-rules");
    expect(current("/settings/domain")).toBe("/settings/domain");
    expect(current("/settings/vpn")).toBe("/settings/vpn");
    expect(current("/settings/lan")).toBe("/settings/lan");
    expect(current("/settings/system")).toBe("/settings/system");
    expect(current("/settings/performance")).toBe("/settings/performance");
    expect(current("/settings/updates")).toBe("/settings/updates");
    expect(current("/settings/logs")).toBe("/settings/logs");
    expect(current("/settings/notifications")).toBe("");
    expect(current("/settings/security")).toBe("/settings/security");
    expect(current("/jobs")).toBe("");
    expect(NAV.map((n) => n.href)).not.toContain("/notifications");
    expect(NAV.map((n) => n.href)).not.toContain("/routes");
  });
});

describe("activeSettingsGroup", () => {
  it("identifies Settings routes for auto-expansion", () => {
    expect(activeSettingsGroup("/settings/system")).toBe("settings");
    expect(activeSettingsGroup("/settings/domain")).toBe("settings");
    expect(activeSettingsGroup("/settings/vpn")).toBe("settings");
    expect(activeSettingsGroup("/settings/lan")).toBe("settings");
    expect(activeSettingsGroup("/settings/updates")).toBe("settings");
    expect(activeSettingsGroup("/settings/performance")).toBe("settings");
    expect(activeSettingsGroup("/settings/notifications")).toBeNull();
    expect(activeSettingsGroup("/stacks")).toBeNull();
  });
});

describe("narrow", () => {
  it("matches settings form and card pages except full-width proxy rules and logs", () => {
    expect(narrow("/settings/domain")).toBe(true);
    expect(narrow("/settings/vpn")).toBe(true);
    expect(narrow("/settings/lan")).toBe(true);
    expect(narrow("/settings/system")).toBe(true);
    expect(narrow("/settings/performance")).toBe(true);
    expect(narrow("/settings/updates")).toBe(true);
    expect(narrow("/settings/notifications")).toBe(true);
    expect(narrow("/settings/security")).toBe(true);

    expect(narrow("/settings/proxy-rules")).toBe(false);
    expect(narrow("/settings/proxy-rules/")).toBe(false);
    expect(narrow("/settings/logs")).toBe(false);
    expect(narrow("/settings/logs/")).toBe(false);

    expect(narrow("/")).toBe(false);
    expect(narrow("/stacks")).toBe(false);
    expect(narrow("/stacks/immich")).toBe(false);
    expect(narrow("/stacks/drafts/mine")).toBe(false);
    expect(narrow("/storage")).toBe(false);
    expect(narrow("/backups")).toBe(false);
    expect(narrow("/jobs")).toBe(false);
  });
});
