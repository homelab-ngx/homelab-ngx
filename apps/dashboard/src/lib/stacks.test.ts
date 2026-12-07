import { describe, expect, it } from "vitest";
import type { Schema, ServiceInfo, Stack } from "./api/client.ts";
import { describeSource, draftOf, hostUnitName, stackIcon, unitIcon, unitWord, folderSource, gitSource, grants, nixpkgsLabel, nixpkgsOnly, packageChannelLabel, removedGrants, runningNixpkgs, runningRev, sourceHref, stackTitle, stackTitles, operationSteps, updateBanner, updateChipLabel, updateReasons, validStackName } from "./stacks.ts";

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
    fetched: { rev: "b", url: "", at: "", manifest: { version: "1", name: "media", routes: [], storage: [], egress: [], gpu: false, health: { units: [] } } },
    ...over,
  }) as Stack;

describe("gitSource", () => {
  it("turns GitHub URLs into github: sources", () => {
    expect(gitSource("https://github.com/example/stack-email", "")).toBe("github:example/stack-email");
    expect(gitSource("https://github.com/example/stack-email.git/", "dev")).toBe("github:example/stack-email/dev");
    expect(gitSource("git@github.com:example/stack-email.git", "")).toBe("github:example/stack-email");
  });
  it("keeps other hosts as git+ sources with the branch as ref", () => {
    expect(gitSource("https://git.example/a/b.git", "main")).toBe("git+https://git.example/a/b.git?ref=main");
    expect(gitSource("git@git.example:a/b.git", "")).toBe("git+ssh://git@git.example/a/b.git");
  });
  it("refuses what is not a git URL", () => {
    expect(gitSource("homelab-email", "")).toBeNull();
    expect(gitSource("http://insecure/a/b", "")).toBeNull();
  });
});

describe("folderSource and describeSource", () => {
  it("round-trips a local checkout", () => {
    const s = folderSource("/home/alice/repos/homelab-media/")!;
    expect(s).toBe("git+file:///home/alice/repos/homelab-media");
    expect(describeSource(s)).toEqual({ repo: "/home/alice/repos/homelab-media", branch: "checked-out branch", local: true });
    expect(folderSource("repos/x")).toBeNull();
  });
  it("names the repo and branch of a github source", () => {
    expect(describeSource("github:example/stack-media/dev")).toEqual({ repo: "github.com/example/stack-media", branch: "dev", local: false });
  });
});

describe("grants", () => {
  it("words address variables and the LAN like the daemon", () => {
    const m = { version: "8", name: "nvr", routes: [], egress: [{ to: "$CAMERAS", port: 554, proto: "tcp" }], ports: [{ port: 8555, proto: "udp", from: ["lan", "$HA"], to: 8555 }], gpu: false, containers: false, health: { units: [] } };
    expect(grants(m as never).map((g) => g.detail)).toEqual([
      "CAMERAS port 554/tcp",
      "host port 8555/udp from LAN, HA to stack port 8555",
    ]);
  });
  it("words a discovery port", () => {
    const m = { version: "11", name: "sync", routes: [], discovery: [{ port: 21027 }], gpu: false, containers: false, health: { units: [] } };
    expect(grants(m as never)).toEqual([{ kind: "discovery", detail: "UDP broadcasts on port 21027 between the LAN and the stack" }]);
  });

  it("words an announce entry", () => {
    const m = {
      version: "14",
      name: "samba",
      routes: [],
      announce: [{ type: "_smb._tcp", port: 445 }, { name: "Samba", type: "_device-info._tcp", txt: ["model=RackMac"] }],
      gpu: false,
      containers: false,
      health: { units: [] },
    };
    expect(grants(m as never)).toEqual([
      { kind: "announce", detail: "the stack's name as _smb._tcp on host port 445 on the LAN" },
      { kind: "announce", detail: '"Samba" as _device-info._tcp (model=RackMac) on the LAN' },
    ]);
  });

  it("words an announce name that is a variable", () => {
    const m = { version: "15", name: "samba", routes: [], announce: [{ name: "$SMB_NAME", type: "_smb._tcp", port: 445 }], gpu: false, containers: false, health: { units: [] } };
    expect(grants(m as never).map((g) => g.detail)).toEqual(["the value of SMB_NAME (the host's name when empty) as _smb._tcp on host port 445 on the LAN"]);
  });

  it("words a discovery protocol", () => {
    const m = { version: "12", name: "media", routes: [], discovery: [{ protocol: "ssdp" }], gpu: false, containers: false, health: { units: [] } };
    expect(grants(m as never)).toEqual([{ kind: "discovery", detail: "SSDP (DLNA, UPnP) searches and announcements between the LAN and the stack" }]);
  });
  it("words every grant and finds the ones an update drops", () => {
    const m = { version: "2", name: "media", routes: [{ host: "music.example.com", port: 4533 }], storage: [{ host_path: "/pool/music", mount: "/music", read_only: false }], egress: [{ to: "192.168.1.102/32", port: 1883, proto: "tcp" }], gpu: true, containers: true, health: { units: [] } };
    expect(grants(m as never).map((g) => g.kind)).toEqual(["route", "storage", "gpu", "outbound", "containers"]);
    const s = stack({ approved: { rev: "a", url: "", at: "", manifest: m as never } });
    expect(removedGrants(s).map((g) => g.kind)).toEqual(["route", "storage", "gpu", "outbound", "containers"]);
  });
  it("words path variables like the daemon and does not drop storage that became one", () => {
    const v4 = { version: "4", name: "media", routes: [], storage: [{ host_path: "/pool/media", mount: "/media", read_only: false }], egress: [], gpu: false, containers: false, health: { units: [] } };
    const v5 = {
      ...v4,
      version: "5",
      storage: [],
      variables: [
        { name: "MEDIA_DIR", kind: "path", description: "", required: true, default: "/pool/media", mount: "/media", read_only: false },
        { name: "IN", kind: "path", description: "", required: false, mount: "/in", read_only: true },
        { name: "TZ", kind: "env", description: "", required: false },
      ],
    };
    expect(grants(v5 as never).map((g) => g.detail)).toEqual([
      "MEDIA_DIR: /pool/media (default) at /media, read-write",
      "IN at /in, read-only",
    ]);
    const s = stack({ approved: { rev: "a", url: "", at: "", manifest: v4 as never }, fetched: { rev: "b", url: "", at: "", manifest: v5 as never } });
    expect(removedGrants(s)).toEqual([]);
  });
});

describe("operationSteps", () => {
  const op = (over: object) => ({ kind: "update", phase: "", started_at: "", steps: ["fetch", "build", "switch", "health"], ...over }) as Schema<"StackOperation">;
  it("follows the step the daemon names, whatever its phase says", () => {
    expect(operationSteps(op({ step: "fetch" })).current).toBe(0);
    expect(operationSteps(op({ step: "switch", phase: "reworded" }))).toEqual({ steps: ["Fetch", "Build", "Switch", "Health check"], current: 2 });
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

describe("updateReasons, updateChipLabel, and updateBanner", () => {
  const manifest = { version: "8", name: "media", nixpkgs: "nixos-unstable", containers: false, ports: [], routes: [], storage: [], egress: [], gpu: false, health: { units: [] } };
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
    expect(updateChipLabel(stack({ generation: 2, update_state: "up_to_date" }))).toBeNull();
    expect(updateChipLabel(stack({ generation: 2, update_state: "needs_approval", update_reasons: ["definition", "packages"] }))).toBe("needs approval");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["definition"] }))).toBe("definition update");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["packages"] }))).toBe("package update");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["definition", "packages"] }))).toBe("definition + packages");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["owners"] }))).toBe("rebuild needed");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available" }))).toBe("update ready");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["app"] }))).toBe("app update");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["definition", "app"] }))).toBe("definition + app");
    expect(updateChipLabel(stack({ generation: 2, update_state: "commits_available", update_reasons: ["dependencies"] }))).toBe("dependencies");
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
      heading: "App update",
      details: ["mealie 3.31 → 3.32", "NixOS 26.11 · 1111111 → 2222222"],
      action: "update",
    });
    expect(updateBanner(stack({ ...base, update_reasons: ["dependencies"] }))).toEqual({
      heading: "Dependency update",
      details: ["NixOS 26.11 · 1111111 → 2222222", "No named app changes version"],
      action: "update",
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
      heading: "Stack definition update",
      details: ["aaaaaaa → bbbbbbb · 2 commits · no new access"],
      action: "update",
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
      heading: "Package update",
      details: ["NixOS 26.11 · 1111111 → 2222222"],
      action: "update",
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
      heading: "Stack definition + package update",
      details: ["definition aaaaaaa → bbbbbbb · 1 commit · no new access", "NixOS Unstable · 1111111 → 2222222"],
      action: "update",
    });

    const approvalAndPkg = stack({
      generation: 2,
      generations: [gen],
      approved: revOf("aaaaaaa111"),
      fetched: revOf("ddddddd444"),
      nixpkgs_rev: "2222222bbb",
      commits: [{ rev: "ddddddd444", at: "", subject: "new route" }],
      new_grants: [{ key: "route:app.example.com", kind: "route", detail: "app.example.com" }],
      update_state: "needs_approval",
      update_reasons: ["definition", "packages"],
    });
    expect(updateBanner(approvalAndPkg)).toEqual({
      heading: "Stack definition + package update",
      details: ["definition aaaaaaa → ddddddd · 1 commit · asks for new access", "NixOS Unstable · 1111111 → 2222222"],
      action: "review",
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
      heading: "Rebuild needed",
      details: ["Folder owners changed"],
      action: "rebuild",
    });
  });
});

describe("draftOf", () => {
  it("names the draft of a source the daemon keeps", () => {
    expect(draftOf("git+file:///var/lib/homelab-daemon/drafts/site")).toBe("site");
    expect(draftOf("git+file:///var/lib/homelab-daemon/drafts/site?ref=HEAD")).toBe("site");
    expect(draftOf("git+file:///home/me/repos/site")).toBeNull();
    expect(draftOf("github:o/drafts")).toBeNull();
  });
});

describe("sourceHref", () => {
  it("links GitHub's repo and branch pages, an https remote as is, and nothing else", () => {
    expect(sourceHref("github:example/stack-media/dev")).toEqual({ repo: "https://github.com/example/stack-media", branch: "https://github.com/example/stack-media/tree/dev" });
    expect(sourceHref("github:example/stack-media")).toEqual({ repo: "https://github.com/example/stack-media", branch: null });
    expect(sourceHref("git+https://git.example.com/me/stack.git?ref=main")).toEqual({ repo: "https://git.example.com/me/stack.git", branch: null });
    expect(sourceHref("https://git.example.com/me/stack")).toEqual({ repo: "https://git.example.com/me/stack", branch: null });
    expect(sourceHref("git+ssh://git@git.example.com/me/stack?ref=main")).toEqual({ repo: null, branch: null });
    expect(sourceHref("git+file:///srv/stacks/paperless")).toEqual({ repo: null, branch: null });
  });
});

describe("icons", () => {
  const withIcons = (icon?: string) => {
    const m = { version: "9", name: "players", routes: [], storage: [], egress: [], gpu: false, health: { units: [] }, icon, services: [{ unit: "plex.service", icon: "plex" }, { unit: "players-watch.service", icon: "icons/w.png" }] };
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
          version: "14",
          name: "torrent",
          routes: [],
          storage: [],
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
