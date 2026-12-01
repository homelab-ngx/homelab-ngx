import { describe, expect, it } from "vitest";
import { buildAccessChart, wrapText, type StackNetwork } from "./access-chart.ts";

const makeStack = (network: StackNetwork, name = "home", label = "Home") => ({
  name,
  label,
  network,
});

describe("buildAccessChart", () => {
  it("maps every kind of network node, direction, source mark and anchor", () => {
    const model = buildAccessChart(
      makeStack({
        address: "10.99.4.2",
        gateway: "10.99.4.1",
        other_stacks: 3,
        reachable_from: [{ stack: "downloads", address: "10.99.5.2", running: true, frozen: false }],
        nodes: [
          {
            kind: "internet",
            id: "internet",
            label: "Internet",
            active: true,
            outbound: [{ protocol: "all", detail: "IPv4 outbound", source: "builtin" }],
            inbound: [],
          },
          {
            kind: "reverse_proxy",
            id: "reverse_proxy",
            label: "Reverse proxy",
            active: true,
            outbound: [{ protocol: "tcp", port: 443, addresses: ["10.99.4.1"], detail: "443/tcp (Caddy)", source: "builtin" }],
            inbound: [
              { protocol: "https", port: 443, target_port: 8123, hostname: "home", detail: "home -> :8123", source: "manifest" },
            ],
          },
          {
            kind: "host",
            id: "host",
            label: "Host",
            active: true,
            addresses: ["10.99.4.1"],
            outbound: [{ protocol: "tcp", port: 7781, addresses: ["10.99.4.1"], detail: "7781/tcp (API: read)", source: "manifest" }],
            inbound: [],
          },
          {
            kind: "lan",
            id: "lan",
            label: "LAN",
            active: true,
            addresses: ["192.0.2.0/24"],
            outbound: [{ protocol: "tcp", port: 80, addresses: ["192.0.2.40/32"], detail: "192.0.2.40/32 80/tcp", source: "manifest" }],
            inbound: [{ protocol: "tcp", port: 1883, target_port: 1883, addresses: ["192.0.2.0/26"], detail: "1883/tcp -> :1883", source: "manifest" }],
          },
          {
            kind: "vpn",
            id: "vpn",
            label: "VPN",
            active: true,
            addresses: ["10.99.0.0/24"],
            outbound: [],
            inbound: [{ protocol: "tcp", port: 1883, target_port: 1883, addresses: ["10.99.0.0/24"], detail: "1883/tcp -> :1883", source: "manifest" }],
          },
          {
            kind: "stack",
            id: "stack:media",
            label: "Media",
            stack: "media",
            active: true,
            addresses: ["10.99.2.2"],
            outbound: [{ protocol: "all", addresses: ["10.99.2.2"], detail: "all ports", source: "added" }],
            inbound: [],
          },
          {
            kind: "stack",
            id: "stack:downloads",
            label: "Downloads",
            stack: "downloads",
            active: true,
            addresses: ["10.99.5.2"],
            outbound: [],
            inbound: [{ protocol: "all", addresses: ["10.99.5.2"], detail: "all ports", source: "added" }],
          },
          {
            kind: "other_stacks",
            id: "other_stacks",
            label: "3 other stacks",
            active: true,
            outbound: [],
            inbound: [],
          },
        ],
      }),
    );

    expect(model.stackLabel).toBe("Home");
    expect(model.stackAddress).toBe("10.99.4.2");
    expect(model.nodes).toHaveLength(8);

    const byId = new Map(model.nodes.map((n) => [n.id, n]));

    // Internet: open outbound, blocked inbound
    expect(byId.get("internet")!.outbound).toMatchObject({ state: "open", summary: "IPv4", added: false });
    expect(byId.get("internet")!.inbound).toMatchObject({ state: "blocked", summary: "blocked" });
    expect(byId.get("internet")!.href).toBe("#grants");

    // Reverse proxy: both open, route hostname shown
    expect(byId.get("reverse_proxy")!.outbound).toMatchObject({ state: "open", summary: "443/tcp" });
    expect(byId.get("reverse_proxy")!.inbound).toMatchObject({ state: "open", summary: "home" });
    expect(byId.get("reverse_proxy")!.paths.find((p) => p.direction === "in")!.label).toBe("home → :8123");

    // LAN: outbound egress + inbound port grant with resolved client addresses, links to #added-egress
    const lan = byId.get("lan")!;
    expect(lan.outbound.state).toBe("open");
    expect(lan.inbound.state).toBe("open");
    expect(lan.href).toBe("#added-egress");
    expect(lan.paths.find((p) => p.direction === "in")!.label).toBe("1883/tcp → :1883 · 192.0.2.0/26");
    expect(byId.get("host")!.href).toBe("#added-egress");

    // Outgoing linked stack: green linked tone, added mark, links to #links
    const media = byId.get("stack:media")!;
    expect(media.tone).toBe("linked");
    expect(media.outbound).toMatchObject({ state: "open", summary: "all ports", added: true });
    expect(media.inbound.state).toBe("blocked");
    expect(media.href).toBe("#links");
    expect(media.subtitle).toBe("media · 10.99.2.2");

    // Incoming-only linked stack: links to #reachable-from
    const downloads = byId.get("stack:downloads")!;
    expect(downloads.tone).toBe("linked");
    expect(downloads.outbound.state).toBe("blocked");
    expect(downloads.inbound).toMatchObject({ state: "open", summary: "all ports", added: true });
    expect(downloads.href).toBe("#reachable-from");

    // Other stacks: blocked tone, label includes ": blocked"
    const other = byId.get("other_stacks")!;
    expect(other.tone).toBe("blocked");
    expect(other.label).toBe("3 other stacks: blocked");
    expect(other.href).toBe("#links");

    // Summary text includes stack and node reachability for screen readers
    expect(model.summary).toContain("Home (10.99.4.2)");
    expect(model.summary).toContain("Media: outbound all ports (added here)");
    expect(model.summary).toContain("3 other stacks: blocked: blocked in both directions");
  });

  it("marks idle grants and idle links with their reasons", () => {
    const model = buildAccessChart(
      makeStack({
        address: "10.99.4.2",
        gateway: "10.99.4.1",
        other_stacks: 0,
        reachable_from: [],
        nodes: [
          {
            kind: "tailnet",
            id: "tailnet",
            label: "Tailnet",
            active: false,
            outbound: [
              {
                protocol: "tcp",
                port: 8443,
                detail: "$REMOTE port 8443/tcp",
                source: "manifest",
                idle: true,
                idle_reason: "REMOTE is tailnet, and Tailscale is off",
              },
            ],
            inbound: [],
          },
          {
            kind: "stack",
            id: "stack:media",
            label: "Media",
            stack: "media",
            active: false,
            addresses: ["10.99.2.2"],
            outbound: [
              {
                protocol: "all",
                addresses: ["10.99.2.2"],
                detail: "all ports",
                source: "added",
                idle: true,
                idle_reason: "media is stopped",
              },
            ],
            inbound: [],
          },
        ],
      }),
    );

    const tailnet = model.nodes[0]!;
    expect(tailnet.tone).toBe("idle");
    expect(tailnet.outbound).toMatchObject({ state: "idle", summary: "idle" });
    expect(tailnet.paths[0]).toMatchObject({
      idle: true,
      idleReason: "REMOTE is tailnet, and Tailscale is off",
    });

    const media = model.nodes[1]!;
    expect(media.tone).toBe("idle");
    expect(media.outbound).toMatchObject({ state: "idle", summary: "idle", added: true });
    expect(media.paths[0]).toMatchObject({ idle: true, idleReason: "media is stopped", added: true });
    expect(media.ariaLabel).toContain("idle: media is stopped");
  });

  it("handles a stack with no links and blocked defaults", () => {
    const model = buildAccessChart(
      makeStack(
        {
          address: "10.99.1.2",
          gateway: "10.99.1.1",
          other_stacks: 1,
          reachable_from: [],
          nodes: [
            {
              kind: "internet",
              id: "internet",
              label: "Internet",
              active: true,
              outbound: [{ protocol: "all", detail: "IPv4 outbound", source: "builtin" }],
              inbound: [],
            },
            {
              kind: "host",
              id: "host",
              label: "Host",
              active: true,
              addresses: ["10.99.1.1"],
              outbound: [],
              inbound: [],
            },
            {
              kind: "lan",
              id: "lan",
              label: "LAN",
              active: true,
              addresses: ["192.0.2.0/24"],
              outbound: [],
              inbound: [],
            },
            {
              kind: "other_stacks",
              id: "other_stacks",
              label: "1 other stack",
              active: true,
              outbound: [],
              inbound: [],
            },
          ],
        },
        "photos",
        "",
      ),
    );

    expect(model.stackLabel).toBe("photos");
    expect(model.nodes.find((n) => n.id === "host")!.tone).toBe("blocked");
    expect(model.nodes.find((n) => n.id === "lan")!.tone).toBe("blocked");
    expect(model.nodes.find((n) => n.id === "other_stacks")!.label).toBe("1 other stack: blocked");
    expect(model.height).toBeGreaterThan(model.stackBox.height);
  });

  it("wraps long path labels without dropping text", () => {
    const lines = wrapText("1883/tcp → :1883 · 192.0.2.0/26, 10.99.0.0/24, 198.51.100.0/24", 30);
    expect(lines.length).toBeGreaterThan(1);
    expect(lines.join(" ")).toBe("1883/tcp → :1883 · 192.0.2.0/26, 10.99.0.0/24, 198.51.100.0/24");
  });

  it("formats added egress port ranges and marks them added here", () => {
    const model = buildAccessChart(
      makeStack({
        address: "10.99.4.2",
        gateway: "10.99.4.1",
        other_stacks: 0,
        reachable_from: [],
        nodes: [
          {
            kind: "lan",
            id: "lan",
            label: "LAN",
            active: true,
            addresses: ["192.0.2.0/24"],
            outbound: [
              {
                protocol: "udp",
                port: 8000,
                port_end: 8100,
                addresses: ["192.0.2.50/32"],
                detail: "192.0.2.50 8000-8100/udp",
                source: "added",
              },
            ],
            inbound: [],
          },
        ],
      }),
    );

    const lan = model.nodes[0]!;
    expect(lan.href).toBe("#added-egress");
    expect(lan.outbound).toMatchObject({ state: "open", summary: "8000-8100/udp", added: true });
    expect(lan.paths[0]).toMatchObject({ added: true, label: "192.0.2.50 8000-8100/udp" });
    expect(lan.ariaLabel).toContain("(added here)");
  });
});
