import { describe, expect, it } from "vitest";
import { marketplaceAppKey, marketplaceIcon, upstreamHost } from "./marketplace.ts";

describe("marketplace helpers", () => {
  it("builds icon paths and stable row keys", () => {
    expect(marketplaceIcon("sonarr")).toBe("/api/marketplaces-icon/sonarr");
    expect(marketplaceIcon(undefined)).toBeUndefined();
    expect(marketplaceIcon("")).toBeUndefined();
    expect(marketplaceIcon("url.3f9a2c")).toBe("/api/marketplaces-icon/url.3f9a2c");
    expect(marketplaceAppKey({ source: "github:kim/stack-notes", unit: "" })).toBe("github:kim/stack-notes\0");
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
});
