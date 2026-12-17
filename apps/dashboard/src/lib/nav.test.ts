import { describe, expect, it } from "vitest";
import { activeSettingsGroup, current, narrow, NAV, wide } from "./nav.ts";

describe("current", () => {
  it("matches top-level items and sidebar settings sub-links", () => {
    expect(current("/")).toBe("/");
    expect(current("/stacks")).toBe("/stacks");
    expect(current("/stacks/immich")).toBe("/stacks");
    expect(current("/stacks/immich/logs")).toBe("/stacks");
    expect(current("/storage/browse")).toBe("/storage");
    expect(current("/settings/proxy-rules")).toBe("/settings/proxy-rules");
    expect(current("/settings/logs")).toBe("/settings/logs");
    expect(current("/settings/notifications")).toBe("/settings/notifications");
    expect(current("/settings/system")).toBe("/settings/system");
    expect(current("/jobs")).toBe("");
  });

  it("maps Storage Settings and Backup Settings back to Storage and Backups", () => {
    expect(NAV.map((n) => n.href)).not.toContain("/notifications");
    expect(NAV.map((n) => n.href)).not.toContain("/routes");
    expect(current("/settings/storage")).toBe("/storage");
    expect(current("/settings/backups")).toBe("/backups");
  });
});

describe("activeSettingsGroup", () => {
  it("identifies Network and System routes for auto-expansion", () => {
    expect(activeSettingsGroup("/settings/domain")).toBe("network");
    expect(activeSettingsGroup("/settings/updates")).toBe("system");
    expect(activeSettingsGroup("/stacks")).toBeNull();
    expect(activeSettingsGroup("/settings/storage")).toBeNull();
  });
});

describe("wide", () => {
  it("is a draft's editor and a stack's source code, nothing else", () => {
    expect(wide("/stacks/drafts/mine")).toBe(true);
    expect(wide("/stacks/immich/source")).toBe(true);
    expect(wide("/storage/edit")).toBe(true);
    expect(wide("/storage/browse")).toBe(false);
    expect(wide("/stacks/immich")).toBe(false);
    expect(wide("/stacks/immich/logs")).toBe(false);
    expect(wide("/stacks")).toBe(false);
  });
});

describe("narrow", () => {
  it("matches settings form and card pages except full-width proxy rules and logs", () => {
    expect(narrow("/settings/domain")).toBe(true);
    expect(narrow("/settings/system")).toBe(true);
    expect(narrow("/settings/updates")).toBe(true);
    expect(narrow("/settings/storage")).toBe(true);
    expect(narrow("/settings/backups")).toBe(true);
    expect(narrow("/settings/notifications")).toBe(true);
    expect(narrow("/settings/security")).toBe(true);
    expect(narrow("/settings/account")).toBe(true);
    expect(narrow("/settings/ssh")).toBe(true);
    expect(narrow("/settings/tunnel")).toBe(true);
    expect(narrow("/settings/assistant")).toBe(true);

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
