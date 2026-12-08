import { describe, expect, it } from "vitest";
import {
  githubRepoHref,
  marketplaceAddSource,
  marketplaceAppKey,
  marketplaceAppState,
  marketplaceIcon,
  marketplaceSourceGitUrl,
  marketplaceSourceLabel,
  preselectedDisabled,
  repoHref,
  upstreamHost,
} from "./marketplace.ts";

describe("marketplace helpers", () => {
  it("builds icon paths and stable row keys", () => {
    expect(marketplaceIcon("sonarr")).toBe("/api/marketplaces-icon/sonarr");
    expect(marketplaceIcon(undefined)).toBeUndefined();
    expect(marketplaceIcon("")).toBeUndefined();
    expect(marketplaceAppKey({ source: "github:homelab-ngx/stack-arr", unit: "sonarr.service" })).toBe(
      "github:homelab-ngx/stack-arr\0sonarr.service",
    );
  });

  it("formats source labels and converts back to git URLs", () => {
    expect(marketplaceSourceLabel("github:homelab-ngx/stack-arr")).toBe("homelab-ngx/stack-arr");
    expect(marketplaceSourceLabel("github:kim/stack-rtorrent/main")).toBe("kim/stack-rtorrent");
    expect(marketplaceSourceLabel("git+https://codeberg.org/alex/stack-foo.git?ref=v2")).toBe("codeberg.org/alex/stack-foo");

    expect(marketplaceSourceGitUrl("github:homelab-ngx/stack-arr")).toEqual({
      url: "https://github.com/homelab-ngx/stack-arr",
      branch: "",
    });
    expect(marketplaceSourceGitUrl("github:kim/stack-rtorrent/release/1")).toEqual({
      url: "https://github.com/kim/stack-rtorrent",
      branch: "release/1",
    });
    expect(marketplaceSourceGitUrl("git+https://codeberg.org/alex/stack-foo?ref=dev")).toEqual({
      url: "https://codeberg.org/alex/stack-foo",
      branch: "dev",
    });
  });

  it("extracts safe repository web URLs", () => {
    expect(githubRepoHref("github:homelab-ngx/stack-arr")).toBe("https://github.com/homelab-ngx/stack-arr");
    expect(githubRepoHref("github:kim/stack-rtorrent/dev")).toBe("https://github.com/kim/stack-rtorrent");
    expect(githubRepoHref("git+https://github.com/kim/stack-rtorrent.git")).toBe("https://github.com/kim/stack-rtorrent");
    expect(githubRepoHref("git+https://codeberg.org/alex/stack-foo")).toBeNull();

    expect(repoHref("github:homelab-ngx/stack-arr")).toBe("https://github.com/homelab-ngx/stack-arr");
    expect(repoHref("git+https://codeberg.org/alex/stack-foo.git?ref=main")).toBe("https://codeberg.org/alex/stack-foo");
    expect(repoHref("git+ssh://git@github.com/alex/stack-foo.git")).toBeNull();
    expect(repoHref("git+https://user:pass@codeberg.org/alex/stack-foo.git")).toBeNull();
  });

  it("extracts safe https upstream hosts without www.", () => {
    expect(upstreamHost("https://www.qbittorrent.org/download")).toBe("qbittorrent.org");
    expect(upstreamHost("https://sonarr.tv")).toBe("sonarr.tv");
    expect(upstreamHost("http://insecure.example")).toBeNull();
    expect(upstreamHost("https://user:pass@example.com")).toBeNull();
    expect(upstreamHost("javascript:alert(1)")).toBeNull();
    expect(upstreamHost(undefined)).toBeNull();
  });

  it("derives app states from stack readability and installation", () => {
    expect(marketplaceAppState({ readable: true })).toBe("available");
    expect(marketplaceAppState({ readable: true, installed: { name: "immich", approved: false } })).toBe("added");
    expect(marketplaceAppState({ readable: true, installed: { name: "arr", approved: true } })).toBe("installed");
    expect(marketplaceAppState({ readable: false })).toBe("needs_update");
    expect(marketplaceAppState({ readable: false, installed: { name: "old", approved: true } })).toBe("needs_update");
  });

  it("preselects the picked app in multi-service stacks while keeping required, needed and support services on", () => {
    // One-service stack: nothing to pre-disable.
    expect(
      preselectedDisabled(
        [{ unit: "actual.service" }],
        [{ unit: "actual.service", description: "Finance." }],
        "actual.service",
      ),
    ).toEqual([]);

    // Stack with multiple apps + a support service (no description): keeps picked app and support service on.
    const arrServices = [
      { unit: "sonarr.service" },
      { unit: "radarr.service" },
      { unit: "bazarr.service" },
      { unit: "postgresql.service" },
    ];
    const arrManifest = [
      { unit: "sonarr.service", description: "TV PVR." },
      { unit: "radarr.service", description: "Movie manager." },
      { unit: "bazarr.service", description: "Subtitles." },
      { unit: "postgresql.service" },
    ];
    expect(preselectedDisabled(arrServices, arrManifest, "sonarr.service")).toEqual(["radarr.service", "bazarr.service"]);

    // Stack with required service and `needs` dependency (torrent: vpn required, qui needs qbittorrent).
    const torrentServices = [
      { unit: "vpn.service", lock_reason: "required" as const },
      { unit: "qbittorrent.service" },
      { unit: "qui.service", needs: ["qbittorrent.service"] },
      { unit: "transmission.service" },
      { unit: "deluged.service" },
    ];
    const torrentManifest = torrentServices.map((s) => ({ unit: s.unit, description: "App." }));
    expect(preselectedDisabled(torrentServices, torrentManifest, "qbittorrent.service")).toEqual([
      "qui.service",
      "transmission.service",
      "deluged.service",
    ]);
    expect(preselectedDisabled(torrentServices, torrentManifest, "qui.service")).toEqual([
      "transmission.service",
      "deluged.service",
    ]);

    // Single app + support service (heimdall + nginx): nothing to disable.
    expect(
      preselectedDisabled(
        [{ unit: "phpfpm-heimdall.service" }, { unit: "nginx.service" }],
        [{ unit: "phpfpm-heimdall.service", description: "Dashboard." }, { unit: "nginx.service" }],
        "phpfpm-heimdall.service",
      ),
    ).toEqual([]);

    // Unknown unit (changed in repo since index): leaves all on.
    expect(preselectedDisabled(arrServices, arrManifest, "missing.service")).toEqual([]);
  });

  it("normalizes marketplace add inputs", () => {
    expect(marketplaceAddSource("https://github.com/kim/homelab-marketplace")).toBe("github:kim/homelab-marketplace");
    expect(marketplaceAddSource("github:kim/homelab-marketplace")).toBe("github:kim/homelab-marketplace");
    expect(marketplaceAddSource("git+https://codeberg.org/kim/market")).toBe("git+https://codeberg.org/kim/market");
    expect(marketplaceAddSource("not a url")).toBeNull();
  });
});
