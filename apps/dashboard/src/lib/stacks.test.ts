import { describe, expect, it } from "vitest";
import type { Schema, ServiceInfo, Stack } from "./api/client.ts";
import { hostUnitName, isActionableIdleReason, isStoppedStack, setupUnfinished, stackIcon, stackMark, stackSlug, storageBlocked, unitIcon, unitWord, nixpkgsLabel, nixpkgsOnly, packageChannelLabel, runningNixpkgs, runningRev, stackTitle, stackTitles, stackUptime, unitUptime, operationSteps, updateBanner, updateChipKind, updateReasons, validStackName } from "./stacks.ts";

const unit = (name: string, active_state: string): ServiceInfo =>
  ({ name, stack: "media", active_state, sub_state: "", type: "Native", description: "", unit_name: name, started_at: null }) as ServiceInfo;

const stack = (over: Partial<Stack> = {}): Stack =>
  ({
    name: "media",
    source: "github:example/stack-media",
    running: true,
    want_running: true,
    generation: 3,
    generations: [],
    fetched: { rev: "b", url: "", at: "", manifest: { version: "1.0", name: "media", health: { units: [] } } },
    ...over,
  }) as Stack;

describe("operationSteps", () => {
  const op = (over: object) => ({ kind: "update", phase: "", started_at: "", steps: ["fetch", "build", "switch", "health"], ...over }) as Schema<"StackOperation">;
  it("follows the step the daemon names, whatever its phase says", () => {
    expect(operationSteps(op({ step: "fetch" })).current).toBe(0);
    expect(operationSteps(op({ step: "switch", phase: "reworded" }))).toEqual({ steps: ["Fetch", "Build", "Switch", "Health Check"], current: 2 });
  });
  it("shows the steps the daemon lists and no others", () => {
    expect(operationSteps(op({ steps: ["fetch", "build"], step: "build" })).steps).toEqual(["Fetch", "Build"]);
    expect(operationSteps(op({ steps: undefined })).steps).toEqual([]);
  });
  it("is done once it has ended well, and stays on the step that failed", () => {
    expect(operationSteps(op({ step: "health", finished_at: "x" })).current).toBe(4);
    expect(operationSteps(op({ step: "build", finished_at: "x", error: "boom" })).current).toBe(1);
  });
});

describe("stack titles", () => {
  it("shows the label, else the name", () => {
    expect(stackTitle(stack())).toBe("media");
    expect(stackTitle(stack({ label: "Movies & TV" }))).toBe("Movies & TV");
  });

  it("shows the slug only when the label differs case-insensitively", () => {
    expect(stackSlug(stack({ name: "photos", label: "Photos" }))).toBe("");
    expect(stackSlug(stack({ name: "media", label: "" }))).toBe("");
    expect(stackSlug(stack({ name: "media", label: "Movies & TV" }))).toBe("media");
  });

  it("looks a title up by name, and keeps a name it does not know", () => {
    const title = stackTitles([stack({ label: "Movies & TV" }), stack({ name: "email", label: "" })]);
    expect(title("media")).toBe("Movies & TV");
    expect(title("email")).toBe("email");
    expect(title("gone")).toBe("gone");
    expect(stackTitles(undefined)("media")).toBe("media");
  });

  it("checks a name the way the daemon does", () => {
    expect(validStackName("photos")).toBe(true);
    expect(validStackName("tv-2")).toBe(true);
    expect(validStackName("plex-jellyfin")).toBe(true);
    for (const bad of ["", "Photos", "2tv", "a-name-of-thirty-three-characters", "pho tos"]) expect(validStackName(bad)).toBe(false);
  });
});

describe("nixpkgs", () => {
  it("words a channel or commit", () => {
    expect(nixpkgsLabel("nixos-unstable")).toBe("Unstable");
    expect(nixpkgsLabel("nixos-26.11")).toBe("26.11");
    expect(nixpkgsLabel("d5cc6833999746cffdfe0598f7bc801a57b887a9")).toBe("Commit d5cc683");
  });

  it("finds the running generation's commit", () => {
    const s = stack({ generation: 2, generations: [{ id: 2, rev: "a", built_at: "", failed: false, nixpkgs_rev: "x" }] } as Partial<Stack>);
    expect(runningNixpkgs(s)).toBe("x");
    expect(runningNixpkgs(stack({ generation: 0 }))).toBeUndefined();
  });
});

describe("nixpkgsOnly", () => {
  const gen = { id: 2, rev: "a", built_at: "", failed: false, nixpkgs_rev: "x" };
  const approved = { rev: "a", url: "", at: "", manifest: {} } as Stack["approved"];
  it("is true when only nixpkgs moved", () => {
    expect(nixpkgsOnly(stack({ generation: 2, generations: [gen], approved, nixpkgs_rev: "y" } as Partial<Stack>))).toBe(true);
    expect(nixpkgsOnly(stack({ generation: 2, generations: [gen], approved, nixpkgs_rev: "x" } as Partial<Stack>))).toBe(false);
    expect(nixpkgsOnly(stack({ generation: 2, generations: [{ ...gen, rev: "b" }], approved, nixpkgs_rev: "y" } as Partial<Stack>))).toBe(false);
  });
});

describe("updateReasons, updateChipKind, and updateBanner", () => {
  const manifest = { version: "1.0", name: "media", nixpkgs: "nixos-unstable", health: { units: [] } };
  const gen = { id: 2, rev: "aaaaaaa111", built_at: "", failed: false, nixpkgs_rev: "1111111aaa" };
  const revOf = (rev: string): Stack["fetched"] => ({ rev, url: "", at: "", manifest });
  const approved = revOf("bbbbbbb222");
  const fetched = revOf("bbbbbbb222");

  it("reads update_reasons, derives fallback when omitted, and clears when up to date", () => {
    expect(updateReasons(stack({ generation: 0, update_state: "commits_available", update_reasons: ["definition"] }))).toEqual([]);
    expect(updateReasons(stack({ generation: 2, update_state: "up_to_date", update_reasons: ["definition"] }))).toEqual([]);
    expect(updateReasons(stack({ generation: 2, update_state: "commits_available", update_reasons: ["owners"] }))).toEqual(["owners"]);
    expect(
      updateReasons(stack({ generation: 2, generations: [gen], approved, nixpkgs_rev: "2222222bbb", update_state: "commits_available" })),
    ).toEqual(["definition", "packages"]);
  });

  it("formats chip labels per reason", () => {
    expect(updateChipKind(stack({ generation: 2, update_state: "up_to_date" }))).toBeNull();
    expect(updateChipKind(stack({ generation: 2, update_state: "needs_approval", update_reasons: ["definition", "packages"] }))).toBe("needs_approval");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["definition"] }))).toBe("definition");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["packages"] }))).toBe("packages");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["definition", "packages"] }))).toBe("definition_packages");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["owners"] }))).toBe("owners");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available" }))).toBe("ready");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["app"] }))).toBe("app");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["definition", "app"] }))).toBe("definition_app");
    expect(updateChipKind(stack({ generation: 2, update_state: "commits_available", update_reasons: ["dependencies"] }))).toBe("dependencies");
  });

  it("names the app versions an update brings, and a dependency-only one", () => {
    const base = {
      generation: 2,
      generations: [gen],
      approved: revOf("aaaaaaa111"),
      fetched: revOf("aaaaaaa111"),
      nixpkgs: "nixos-26.11",
      nixpkgs_rev: "2222222bbb",
      update_state: "commits_available" as const,
    };
    expect(updateBanner(stack({ ...base, update_reasons: ["app"], app_updates: [{ package: "mealie", from: "3.31", to: "3.32" }] }))).toEqual({
      kind: "app",
      action: "update",
      definition: undefined,
      apps: [{ name: "mealie", from: "3.31", to: "3.32" }],
      packages: { channel: "NixOS 26.11", from: "1111111aaa", to: "2222222bbb", dependenciesOnly: false },
      ownersChanged: false,
    });
    expect(updateBanner(stack({ ...base, update_reasons: ["dependencies"] }))).toEqual({
      kind: "dependencies",
      action: "update",
      definition: undefined,
      apps: [],
      packages: { channel: "NixOS 26.11", from: "1111111aaa", to: "2222222bbb", dependenciesOnly: true },
      ownersChanged: false,
    });
  });

  it("formats NixOS channel labels and falls back for commits", () => {
    expect(packageChannelLabel(stack({ nixpkgs: "nixos-26.11", approved }))).toBe("NixOS 26.11");
    expect(packageChannelLabel(stack({ approved }))).toBe("NixOS Unstable");
    expect(packageChannelLabel(stack({ nixpkgs: "0".repeat(40), approved }))).toBe("NixOS");
  });

  it("builds banners using the running generation and distinguishing combined causes", () => {
    const defOnly = stack({
      generation: 2,
      generations: [gen],
      approved,
      fetched,
      commits: [{ rev: "bbbbbbb222", at: "", subject: "bump" }, { rev: "ccccccc333", at: "", subject: "fix" }],
      update_state: "commits_available",
      update_reasons: ["definition"],
    });
    expect(runningRev(defOnly)).toBe("aaaaaaa111");
    expect(updateBanner(defOnly)).toEqual({
      kind: "definition",
      action: "update",
      definition: { from: "aaaaaaa111", to: "bbbbbbb222", commits: 2, access: "unchanged" },
      apps: [],
      packages: undefined,
      ownersChanged: false,
    });

    const pkgOnly = stack({
      generation: 2,
      generations: [gen],
      approved: revOf("aaaaaaa111"),
      fetched: revOf("aaaaaaa111"),
      nixpkgs: "nixos-26.11",
      nixpkgs_rev: "2222222bbb",
      update_state: "commits_available",
      update_reasons: ["packages"],
    });
    expect(updateBanner(pkgOnly)).toEqual({
      kind: "packages",
      action: "update",
      definition: undefined,
      apps: [],
      packages: { channel: "NixOS 26.11", from: "1111111aaa", to: "2222222bbb", dependenciesOnly: false },
      ownersChanged: false,
    });

    const both = stack({
      generation: 2,
      generations: [gen],
      approved,
      fetched,
      nixpkgs_rev: "2222222bbb",
      commits: [{ rev: "bbbbbbb222", at: "", subject: "bump" }],
      update_state: "commits_available",
      update_reasons: ["definition", "packages"],
    });
    expect(updateBanner(both)).toEqual({
      kind: "definition_packages",
      action: "update",
      definition: { from: "aaaaaaa111", to: "bbbbbbb222", commits: 1, access: "unchanged" },
      apps: [],
      packages: { channel: "NixOS Unstable", from: "1111111aaa", to: "2222222bbb", dependenciesOnly: false },
      ownersChanged: false,
    });

    const approvalAndPkg = stack({
      generation: 2,
      generations: [gen],
      approved: revOf("aaaaaaa111"),
      fetched: revOf("ddddddd444"),
      nixpkgs_rev: "2222222bbb",
      commits: [{ rev: "ddddddd444", at: "", subject: "new route" }],
      new_grants: [{ key: "route:app.example.com", kind: "route", subject: "app.example.com", fields: [{ name: "port", value: "8080" }] }],
      update_state: "needs_approval",
      update_reasons: ["definition", "packages"],
    });
    expect(updateBanner(approvalAndPkg)).toEqual({
      kind: "definition_packages",
      action: "review",
      definition: { from: "aaaaaaa111", to: "ddddddd444", commits: 1, access: "new_access" },
      apps: [],
      packages: { channel: "NixOS Unstable", from: "1111111aaa", to: "2222222bbb", dependenciesOnly: false },
      ownersChanged: false,
    });

    const ownersOnly = stack({
      generation: 2,
      generations: [gen],
      approved: revOf("aaaaaaa111"),
      fetched: revOf("aaaaaaa111"),
      update_state: "commits_available",
      update_reasons: ["owners"],
    });
    expect(updateBanner(ownersOnly)).toEqual({
      kind: "owners",
      action: "rebuild",
      definition: undefined,
      apps: [],
      packages: undefined,
      ownersChanged: true,
    });
  });
});

describe("icons", () => {
  const withIcons = (icon?: string) => {
    const m = { version: "1.0", name: "players", routes: [], egress: [], gpu: false, health: { units: [] }, icon, services: [{ unit: "plex.service", icon: "plex" }, { unit: "players-watch.service", icon: "icons/w.png" }] };
    return stack({ name: "players", fetched: { rev: "b", url: "", at: "", manifest: m }, approved: { rev: "a", url: "", at: "", manifest: m } } as unknown as Partial<Stack>);
  };
  const svc = (unit_name: string) => ({ ...unit(unit_name.replace(/\.service$/, ""), "active"), unit_name }) as ServiceInfo;

  it("names a manifest's unit as the host does", () => {
    expect(hostUnitName("players", "plex.service")).toBe("players-plex.service");
    expect(hostUnitName("players", "players-watch.service")).toBe("players-watch.service");
  });

  it("points at the daemon's icon for a stack and its services, and at nothing without one", () => {
    expect(stackIcon(withIcons("plex"))).toBe("/api/stacks/players/icon?rev=a");
    expect(stackIcon(withIcons())).toBeUndefined();
    expect(unitIcon(withIcons(), svc("players-plex.service"))).toBe("/api/stacks/players/icon?unit=plex.service&rev=a");
    expect(unitIcon(withIcons(), svc("players-watch.service"))).toBe("/api/stacks/players/icon?unit=players-watch.service&rev=a");
    expect(unitIcon(withIcons(), svc("players-jellyfin.service"))).toBeUndefined();
    const v14 = stack({
      name: "torrent",
      approved: {
        rev: "a",
        url: "",
        at: "",
        manifest: {
          version: "1.0",
          name: "torrent",
          routes: [],
          egress: [],
          gpu: false,
          health: { units: ["vpn.service", "deluged.service", "delugeweb.service"] },
          services: [
            { unit: "vpn.service", label: "VPN", required: true },
            { unit: "deluged.service", icon: "deluge", label: "Deluge", units: ["delugeweb.service"] },
          ],
        },
      },
    } as unknown as Partial<Stack>);
    expect(unitIcon(v14, svc("torrent-vpn.service"))).toBeUndefined();
    expect(unitIcon(v14, svc("torrent-delugeweb.service"))).toBe("/api/stacks/torrent/icon?unit=deluged.service&rev=a");
  });

  it("says a disabled service is disabled and a condition-skipped one is skipped", () => {
    expect(unitWord({ ...unit("media-plex", "inactive"), masked: true } as ServiceInfo)).toBe("disabled");
    expect(unitWord({ ...unit("media-plex", "inactive"), skipped: true } as ServiceInfo)).toBe("skipped");
    expect(unitWord({ ...unit("media-plex", "inactive"), masked: true, skipped: true } as ServiceInfo)).toBe("disabled");
    expect(unitWord(unit("media-plex", "failed"))).toBe("failed");
  });
});

describe("isActionableIdleReason", () => {
  it("flags host LAN and variable gaps as actionable and leaves tailnet/VPN/stopped calm", () => {
    expect(isActionableIdleReason("no_lan")).toBe(true);
    expect(isActionableIdleReason("variable_unset")).toBe(true);
    expect(isActionableIdleReason("variable_invalid")).toBe(true);
    expect(isActionableIdleReason("no_tailnet")).toBe(false);
    expect(isActionableIdleReason("vpn_off")).toBe(false);
    expect(isActionableIdleReason("stack_stopped")).toBe(false);
    expect(isActionableIdleReason("stack_frozen")).toBe(false);
    expect(isActionableIdleReason(undefined)).toBe(false);
  });
});

describe("setupUnfinished and stackMark", () => {
  const health = { state: "not-installed" as const, active: 0, total: 0, failed: [] };
  const rev = { rev: "r1", url: "u", at: "2026-12-08T21:44:45Z", manifest: { name: "x" } } as unknown as NonNullable<Stack["approved"]>;

  it("marks a stack added and never approved", () => {
    const s = stack({ approved: undefined, generation: 0, health });
    expect(setupUnfinished(s)).toBe(true);
    expect(stackMark(s)).toEqual({ tone: "warn", label: "setup not finished" });
  });

  it("an approved stack not built yet is not installed", () => {
    const s = stack({ approved: rev, generation: 0, health });
    expect(setupUnfinished(s)).toBe(false);
    expect(stackMark(s)).toEqual({ tone: "idle", label: "not installed" });
  });

  it("a built stack shows its health", () => {
    const s = stack({ approved: rev, generation: 2, health: { ...health, state: "running" } });
    expect(stackMark(s)).toEqual({ tone: "ok", label: "running" });
  });

  it("marks waiting, read-only, and missing app-data stacks and keeps them out of hidden stopped stacks", () => {
    const waiting = stack({ approved: rev, generation: 1, running: false, health: { ...health, state: "waiting" }, app_data: { state: "waiting", array: "Cache" } });
    const ro = stack({ approved: rev, generation: 1, running: false, health: { ...health, state: "stopped" }, app_data: { state: "read_only", array: "Cache" } });
    const missing = stack({ approved: rev, generation: 1, running: false, health: { ...health, state: "stopped" }, app_data: { state: "missing" } });
    expect(stackMark(waiting)).toEqual({ tone: "warn", label: "waiting" });
    expect(stackMark(ro)).toEqual({ tone: "bad", label: "read-only" });
    expect(stackMark(missing)).toEqual({ tone: "bad", label: "state missing" });
    expect(storageBlocked(waiting)).toBe(true);
    expect(storageBlocked(ro)).toBe(true);
    expect(isStoppedStack(waiting)).toBe(false);
    expect(isStoppedStack(ro)).toBe(false);
    expect(isStoppedStack(missing)).toBe(false);
  });
});

describe("serviceVersion, stackNixpkgsFollowing, stackDiskBytes, isStoppedStack", () => {
  it("resolves a service version from app_versions unit, generation packages, or name fallback", async () => {
    const { serviceVersion } = await import("./stacks.ts");
    const s = stack({
      name: "arr",
      generation: 3,
      generations: [
        { id: 3, rev: "r3", built_at: "", failed: false, app_versions: { "config.services.radarr.package": "5.14.0" } },
      ],
      approved: {
        rev: "r3",
        url: "",
        at: "",
        manifest: {
          version: "1.0",
          name: "arr",
          health: { units: [] },
          services: [
            { unit: "sonarr.service", package: "config.services.sonarr.package" },
            { unit: "radarr.service", package: "config.services.radarr.package" },
          ],
        },
      },
      app_versions: [
        { name: "sonarr", version: "4.0.14", unit: "sonarr.service" },
        { name: "prowlarr", version: "1.28.0" },
      ],
    } as unknown as Partial<Stack>);

    expect(serviceVersion(s, { ...unit("arr-sonarr", "active"), unit_name: "arr-sonarr.service" } as ServiceInfo)).toBe("4.0.14");
    expect(serviceVersion(s, { ...unit("arr-radarr", "active"), unit_name: "arr-radarr.service" } as ServiceInfo)).toBe("5.14.0");
    expect(serviceVersion(s, { ...unit("arr-podman-prowlarr", "active"), unit_name: "arr-podman-prowlarr.service" } as ServiceInfo)).toBe("1.28.0");
    expect(serviceVersion(s, { ...unit("arr-bazarr", "active"), unit_name: "arr-bazarr.service" } as ServiceInfo)).toBe("");
  });

  it("formats stack nixpkgs following channel or commit", async () => {
    const { stackNixpkgsFollowing } = await import("./stacks.ts");
    expect(stackNixpkgsFollowing(stack({ nixpkgs: "nixos-26.11" }))).toBe("NixOS 26.11");
    expect(stackNixpkgsFollowing(stack({ nixpkgs: "nixos-unstable" }))).toBe("NixOS Unstable");
    expect(stackNixpkgsFollowing(stack({ nixpkgs: "0123456789abcdef0123456789abcdef01234567" }))).toBe("Commit 0123456");
    expect(stackNixpkgsFollowing(stack({ nixpkgs: "", approved: undefined, fetched: { rev: "r", url: "", at: "", manifest: { name: "x" }, grants: [] } as unknown as Stack["fetched"] }))).toBe("");
  });

  it("sums disk bytes across services and detects stopped stacks", async () => {
    const { stackDiskBytes, isStoppedStack } = await import("./stacks.ts");
    expect(stackDiskBytes([unit("a", "active")])).toBeUndefined();
    expect(
      stackDiskBytes([
        { ...unit("a", "active"), disk_bytes: 1000 },
        { ...unit("b", "active"), disk_bytes: 2500 },
      ] as ServiceInfo[]),
    ).toBe(3500);

    const rev = { rev: "r1", url: "u", at: "", manifest: { name: "x" }, grants: [] } as unknown as NonNullable<Stack["approved"]>;
    expect(isStoppedStack(stack({ approved: rev, generation: 1, health: { state: "stopped", active: 0, total: 1, failed: [] } }))).toBe(true);
    expect(isStoppedStack(stack({ approved: rev, generation: 1, health: { state: "running", active: 1, total: 1, failed: [] } }))).toBe(false);
    expect(isStoppedStack(stack({ approved: undefined, generation: 0, health: { state: "stopped", active: 0, total: 0, failed: [] } }))).toBe(false);
  });
});

describe("stackUptime", () => {
  const now = Date.parse("2026-12-09T12:00:00Z");
  it("counts from the container's start while it runs", () => {
    expect(stackUptime({ running: true, frozen: false, started_at: "2026-12-05T09:00:00Z" }, now)).toBe("4 d 3 h");
    expect(stackUptime({ running: true, frozen: false, started_at: "2026-12-09T11:48:00Z" }, now)).toBe("12 min");
    expect(stackUptime({ running: true, frozen: false, started_at: "2026-12-09T11:59:30Z" }, now)).toBe("under 1 min");
  });
  it("is empty when stopped, frozen or without a start", () => {
    expect(stackUptime({ running: false, frozen: false, started_at: "2026-12-05T09:00:00Z" }, now)).toBe("");
    expect(stackUptime({ running: true, frozen: true, started_at: "2026-12-05T09:00:00Z" }, now)).toBe("");
    expect(stackUptime({ running: true, frozen: false }, now)).toBe("");
  });
  it("counts a service only while it is active", () => {
    expect(unitUptime({ active_state: "active", started_at: "2026-12-09T09:45:00Z" }, now)).toBe("2 h 15 min");
    expect(unitUptime({ active_state: "failed", started_at: "2026-12-09T09:45:00Z" }, now)).toBe("");
  });
});
