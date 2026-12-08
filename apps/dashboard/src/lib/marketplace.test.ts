import { describe, expect, it } from "vitest";
import {
  githubRepoHref,
  marketplaceAddSource,
  marketplaceIcon,
  marketplaceServiceLabel,
  marketplaceSourceGitUrl,
  marketplaceSourceLabel,
  marketplaceStackState,
  shownServices,
  upstreamHost,
} from "./marketplace.ts";

describe("marketplace helpers", () => {
  it("builds icon paths from slugs", () => {
    expect(marketplaceIcon("sonarr")).toBe("/api/marketplaces-icon/sonarr");
    expect(marketplaceIcon(undefined)).toBeUndefined();
    expect(marketplaceIcon("")).toBeUndefined();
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

  it("extracts GitHub repository URLs only for GitHub sources", () => {
    expect(githubRepoHref("github:homelab-ngx/stack-arr")).toBe("https://github.com/homelab-ngx/stack-arr");
    expect(githubRepoHref("github:kim/stack-rtorrent/dev")).toBe("https://github.com/kim/stack-rtorrent");
    expect(githubRepoHref("git+https://github.com/kim/stack-rtorrent.git")).toBe("https://github.com/kim/stack-rtorrent");
    expect(githubRepoHref("git+https://codeberg.org/alex/stack-foo")).toBeNull();
  });

  it("extracts safe https upstream hosts without www.", () => {
    expect(upstreamHost("https://www.qbittorrent.org/download")).toBe("qbittorrent.org");
    expect(upstreamHost("https://sonarr.tv")).toBe("sonarr.tv");
    expect(upstreamHost("http://insecure.example")).toBeNull();
    expect(upstreamHost("https://user:pass@example.com")).toBeNull();
    expect(upstreamHost("javascript:alert(1)")).toBeNull();
    expect(upstreamHost(undefined)).toBeNull();
  });

  it("derives stack states and service labels", () => {
    expect(marketplaceServiceLabel({ unit: "sonarr.service", label: "Sonarr" })).toBe("Sonarr");
    expect(marketplaceServiceLabel({ unit: "sonarr.service" })).toBe("sonarr");

    expect(marketplaceStackState({ readable: true })).toBe("available");
    expect(marketplaceStackState({ readable: true, installed: { name: "immich", approved: false } })).toBe("added");
    expect(marketplaceStackState({ readable: true, installed: { name: "arr", approved: true } })).toBe("installed");
    expect(marketplaceStackState({ readable: false })).toBe("needs_update");
    expect(marketplaceStackState({ readable: false, installed: { name: "old", approved: true } })).toBe("needs_update");
  });

  it("picks matched sub-rows and falls back to all services when only stack matched", () => {
    const services = [
      { unit: "a.service", label: "A", matched: true },
      { unit: "b.service", label: "B", matched: false },
      { unit: "c.service", label: "C", matched: false },
    ];
    expect(shownServices({ services }, false)).toEqual({ shown: [], hiddenCount: 0 });
    expect(shownServices({ services }, true)).toEqual({ shown: [services[0]], hiddenCount: 2 });

    const unmatched = services.map((s) => ({ ...s, matched: false }));
    expect(shownServices({ services: unmatched }, true)).toEqual({ shown: unmatched, hiddenCount: 0 });
  });

  it("normalizes marketplace add inputs", () => {
    expect(marketplaceAddSource("https://github.com/kim/homelab-marketplace")).toBe("github:kim/homelab-marketplace");
    expect(marketplaceAddSource("github:kim/homelab-marketplace")).toBe("github:kim/homelab-marketplace");
    expect(marketplaceAddSource("git+https://codeberg.org/kim/market")).toBe("git+https://codeberg.org/kim/market");
    expect(marketplaceAddSource("not a url")).toBeNull();
  });
});
