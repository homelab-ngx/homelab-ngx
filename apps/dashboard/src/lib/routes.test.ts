import { describe, expect, it } from "vitest";
import type { Stack } from "./api/client.ts";
import {
  canPublishOnDomain,
  hostRouteLinks,
  publishToggleBlocked,
  routeChangeNeedsRestart,
  routeFormProblem,
  routeStackChoices,
  signinToggleBlocked,
  stackRoutePorts,
  type HostRoute,
} from "./routes.ts";

const mkStack = (name: string, label: string, ports: number[]): Stack =>
  ({
    name,
    label,
    approved: {
      grants: ports.map((p, i) => ({
        key: `route:r${i}.home.example`,
        kind: "route",
        subject: `r${i}.home.example`,
        fields: [{ name: "port", value: String(p) }],
      })),
    },
  }) as unknown as Stack;

const mkRoute = (over: Partial<HostRoute> = {}): HostRoute => ({
  id: 1,
  label: "photos",
  domain: "home.example.com",
  host: "photos.home.example.com",
  stack: "immich",
  port: 2283,
  suggestion: "suggested",
  serving: true,
  publish: false,
  public: false,
  require_signin: false,
  created_at: 1,
  updated_at: 1,
  ...over,
});

describe("routes helpers", () => {
  it("extracts sorted unique ports from approved route grants", () => {
    const s = mkStack("arr", "Arr", [8989, 7878, 8989]);
    expect(stackRoutePorts(s)).toEqual([7878, 8989]);
    expect(routeStackChoices([s, mkStack("worker", "Worker", [])])).toEqual([
      { name: "arr", title: "Arr", ports: [7878, 8989] },
    ]);
  });

  it("maps stack routes to https links", () => {
    const routes = [
      mkRoute({ id: 1, stack: "immich", host: "pics.extra.example.net" }),
      mkRoute({ id: 2, stack: "arr", host: "sonarr.home.example.com" }),
      mkRoute({ id: 3, stack: "immich", host: "photos.home.example.com" }),
    ];
    expect(hostRouteLinks(routes, "immich")).toEqual([
      "https://pics.extra.example.net",
      "https://photos.home.example.com",
    ]);
  });

  it("validates label, dashboard collision, duplicates and max body", () => {
    const domains = { domains: [{ name: "home.example.com" }, { name: "extra.example.net" }], dashboard_label: "homelab" };
    const existing = [mkRoute()];
    expect(routeFormProblem({ label: "", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "", editId: null, existing, domains })).toBe("Enter a label.");
    expect(routeFormProblem({ label: "bad.name", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "", editId: null, existing, domains })).toBe("Use lower-case letters, digits and hyphens.");
    expect(routeFormProblem({ label: "homelab", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "", editId: null, existing, domains })).toBe("This name is reserved for the dashboard.");
    expect(routeFormProblem({ label: "photos", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "", editId: null, existing, domains })).toBe("A proxy rule with this name already exists.");
    // Editing the same route id is not a duplicate.
    expect(routeFormProblem({ label: "photos", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "50GB", editId: 1, existing, domains })).toBe("");
    // Same label on second domain is allowed.
    expect(routeFormProblem({ label: "photos", domain: "extra.example.net", stack: "immich", port: 2283, maxBody: "", editId: null, existing, domains })).toBe("");
    // Invalid max body is refused.
    expect(routeFormProblem({ label: "gallery", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "50TB", editId: null, existing, domains })).toBe("Use a size such as 500MB or 50GB.");
  });

  it("checks publish eligibility by tunnel connection and zone and validates tunnel path regex", () => {
    const domains = { domains: [{ name: "home.example.com" }, { name: "extra.example.net" }], dashboard_label: "homelab" };
    const connected = { credentials_set: true, zone: "example.net" };
    expect(canPublishOnDomain("extra.example.net", connected)).toBe(true);
    expect(canPublishOnDomain("home.example.com", connected)).toBe(false);
    expect(canPublishOnDomain("extra.example.net", { credentials_set: false, zone: "example.net" })).toBe(false);
    expect(canPublishOnDomain("home.example.com", { credentials_set: true, zone: "" })).toBe(true);

    expect(
      routeFormProblem({
        label: "pub", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "",
        publish: true, tunnel: connected, editId: null, existing: [], domains,
      }),
    ).toBe("Domain is not in example.net.");
    expect(
      routeFormProblem({
        label: "pub", domain: "extra.example.net", stack: "immich", port: 2283, maxBody: "",
        publish: true, tunnelPath: "[bad", tunnel: connected, editId: null, existing: [], domains,
      }),
    ).toBe("Enter a valid regular expression.");
    expect(
      routeFormProblem({
        label: "pub", domain: "extra.example.net", stack: "immich", port: 2283, maxBody: "",
        publish: true, tunnelPath: "^/share", tunnel: connected, editId: null, existing: [], domains,
      }),
    ).toBe("");
  });

  it("flags restart needed only when a suggested route of a running stack changes address or is removed", () => {
    const suggested = mkRoute({ label: "photos", domain: "home.example.com", suggestion: "suggested" });
    const added = mkRoute({ label: "alt", domain: "home.example.com", suggestion: "none" });
    const vanished = mkRoute({ label: "old", domain: "home.example.com", suggestion: "removed" });

    expect(routeChangeNeedsRestart(suggested, { label: "pics", domain: "home.example.com" }, { running: true })).toBe(true);
    expect(routeChangeNeedsRestart(suggested, { label: "photos", domain: "extra.example.net" }, { running: true })).toBe(true);
    expect(routeChangeNeedsRestart(suggested, null, { running: true })).toBe(true);
    // Port or body-limit-only edit keeps the same address.
    expect(routeChangeNeedsRestart(suggested, { label: "photos", domain: "home.example.com" }, { running: true })).toBe(false);
    // Stopped stack, operator-added route, or vanished suggestion need no restart.
    expect(routeChangeNeedsRestart(suggested, { label: "pics", domain: "home.example.com" }, { running: false })).toBe(false);
    expect(routeChangeNeedsRestart(added, { label: "alt2", domain: "home.example.com" }, { running: true })).toBe(false);
    expect(routeChangeNeedsRestart(added, null, { running: true })).toBe(false);
    expect(routeChangeNeedsRestart(vanished, null, { running: true })).toBe(false);
  });

  it("enforces sign-in gate label, mutual exclusion, provider route, and bypass regex rules", () => {
    const domains = { domains: [{ name: "home.example.com" }, { name: "extra.example.net" }], dashboard_label: "homelab" };
    const signinOn = { enabled: true, provider_route_id: 5, gate_label: "signin" };
    const signinOff = { enabled: false, provider_route_id: 0, gate_label: "" };

    expect(
      routeFormProblem({
        label: "signin", domain: "extra.example.net", stack: "immich", port: 2283, maxBody: "",
        signin: signinOff, editId: null, existing: [], domains,
      }),
    ).toBe("This label is reserved for sign-in.");
    expect(
      routeFormProblem({
        label: "gate", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "",
        signin: { enabled: true, provider_route_id: 5, gate_label: "gate" }, editId: null, existing: [], domains,
      }),
    ).toBe("This label is reserved for sign-in.");
    expect(
      routeFormProblem({
        label: "app", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "",
        requireSignin: true, signin: signinOff, editId: null, existing: [], domains,
      }),
    ).toBe("Set up a sign-in provider in Settings first.");
    expect(
      routeFormProblem({
        label: "app", domain: "extra.example.net", stack: "immich", port: 2283, maxBody: "",
        publish: true, requireSignin: true, tunnel: { credentials_set: true, zone: "example.net" }, signin: signinOn, editId: null, existing: [], domains,
      }),
    ).toBe("A proxy rule cannot both publish and require sign-in.");
    expect(
      routeFormProblem({
        label: "auth", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "",
        requireSignin: true, signin: signinOn, editId: 5, existing: [], domains,
      }),
    ).toBe("This proxy rule is the sign-in provider.");
    expect(
      routeFormProblem({
        label: "app", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "",
        requireSignin: true, signinBypass: "[bad", signin: signinOn, editId: null, existing: [], domains,
      }),
    ).toBe("Enter a valid regular expression.");
    expect(
      routeFormProblem({
        label: "app", domain: "home.example.com", stack: "immich", port: 2283, maxBody: "",
        requireSignin: true, signinBypass: "^/api", signin: signinOn, editId: null, existing: [], domains,
      }),
    ).toBe("");

    expect(signinToggleBlocked(mkRoute({ id: 1 }), signinOff)).toBe("Set up a sign-in provider in Settings first.");
    expect(signinToggleBlocked(mkRoute({ id: 1, publish: true }), signinOn)).toBe("Turn Publish off first.");
    expect(signinToggleBlocked(mkRoute({ id: 5 }), signinOn)).toBe("This proxy rule is the sign-in provider.");
    expect(signinToggleBlocked(mkRoute({ id: 1 }), signinOn)).toBe("");
    expect(signinToggleBlocked(mkRoute({ id: 1, require_signin: true }), signinOff)).toBe("");
    expect(publishToggleBlocked(mkRoute({ domain: "extra.example.net", require_signin: true }), { credentials_set: true, zone: "example.net" })).toBe("Turn Require sign-in off first.");
  });
});
