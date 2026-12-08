import { describe, expect, it } from "vitest";
import { marketplaceAppKey, marketplaceIcon, preselectedDisabled, upstreamHost } from "./marketplace.ts";

describe("marketplace helpers", () => {
  it("builds icon paths and stable row keys", () => {
    expect(marketplaceIcon("sonarr")).toBe("/api/marketplaces-icon/sonarr");
    expect(marketplaceIcon(undefined)).toBeUndefined();
    expect(marketplaceIcon("")).toBeUndefined();
    expect(marketplaceAppKey({ source: "github:homelab-ngx/stack-arr", unit: "sonarr.service" })).toBe(
      "github:homelab-ngx/stack-arr\0sonarr.service",
    );
  });

  it("extracts safe https upstream hosts without www.", () => {
    expect(upstreamHost("https://www.qbittorrent.org/download")).toBe("qbittorrent.org");
    expect(upstreamHost("https://sonarr.tv")).toBe("sonarr.tv");
    expect(upstreamHost("http://insecure.example")).toBeNull();
    expect(upstreamHost("https://user:pass@example.com")).toBeNull();
    expect(upstreamHost("javascript:alert(1)")).toBeNull();
    expect(upstreamHost(undefined)).toBeNull();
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
});
