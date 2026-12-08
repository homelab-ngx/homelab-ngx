/**
 * Maps a stack's daemon-computed network view (`Stack.network`) into nodes,
 * directional edges, and SVG layout geometry for the Access page chart.
 */
import type { Schema } from "./api/client.ts";
import { stackTitle, type StackIdleReasonCode } from "./stacks.ts";

export type StackNetwork = Schema<"StackNetwork">;
export type StackNetworkNode = Schema<"StackNetworkNode">;
export type StackNetworkPath = Schema<"StackNetworkPath">;
export type StackNetworkKind = StackNetworkNode["kind"];

export type EdgeState = "open" | "idle" | "blocked";
export type NodeTone = "linked" | "open" | "idle" | "blocked";

/** One path through the firewall, as fields: the component labels them. */
export interface ChartPath {
  direction: "out" | "in";
  protocol: StackNetworkPath["protocol"];
  /** "443/tcp" or "8000-8100/udp"; "" when every port is open, or for a route (its hostname says it). */
  port: string;
  hostname?: string;
  /** The port inside the stack a host port or route forwards to. */
  targetPort?: number;
  /** Destination (out) or client (in) addresses. */
  addresses: string[];
  /** An unresolved destination: a network word or a variable name. */
  target?: string;
  scopes: string[];
  added: boolean;
  idle: boolean;
  idleReasonCode?: StackIdleReasonCode;
  idleVariable?: string;
  source: StackNetworkPath["source"];
}

/** One direction between the stack and a node, as counts. */
export interface ChartEdge {
  direction: "out" | "in";
  state: EdgeState;
  /** Paths in this direction. */
  count: number;
  /** Of them, paths that open nothing now. */
  idle: number;
  /** The first idle path's reason, for a direction that is all idle. */
  idleReasonCode?: StackIdleReasonCode;
  idleVariable?: string;
  added: boolean;
}

export interface ChartNode {
  id: string;
  kind: StackNetworkKind;
  label: string;
  /** A linked stack's installed name, when it differs from its label. */
  stack?: string;
  addresses: string[];
  href: string;
  tone: NodeTone;
  active: boolean;
  outbound: ChartEdge;
  inbound: ChartEdge;
  paths: ChartPath[];
  /** Desktop SVG layout box. */
  y: number;
  height: number;
  outY: number;
  inY: number;
}

export interface ChartModel {
  stackLabel: string;
  stackName: string;
  stackAddress: string;
  nodes: ChartNode[];
  /** Desktop SVG dimensions and stack box coordinates. */
  width: number;
  height: number;
  stackBox: { x: number; y: number; width: number; height: number };
  nodeX: number;
  nodeWidth: number;
}

const SVG_WIDTH = 920;
const STACK_X = 12;
const STACK_WIDTH = 176;
const STACK_HEIGHT = 76;
const NODE_X = 396;
const NODE_WIDTH = 512;
const TOP_PAD = 12;
const BOTTOM_PAD = 12;
const NODE_GAP = 12;
/** A node card: its name, then one line each for Out and In. */
const NODE_HEIGHT = 80;

function edgeState(paths: StackNetworkPath[]): EdgeState {
  if (paths.length === 0) return "blocked";
  if (paths.every((p) => p.idle)) return "idle";
  return "open";
}

function formatPort(p: StackNetworkPath): string {
  if (p.protocol === "all" || p.protocol === "https" || !p.port) return "";
  return p.port_end && p.port_end > p.port ? `${p.port}-${p.port_end}/${p.protocol}` : `${p.port}/${p.protocol}`;
}

function toEdge(direction: "out" | "in", paths: StackNetworkPath[]): ChartEdge {
  const idle = paths.filter((p) => p.idle);
  return {
    direction,
    state: edgeState(paths),
    count: paths.length,
    idle: idle.length,
    idleReasonCode: idle[0]?.idle_reason_code,
    idleVariable: idle[0]?.idle_variable,
    added: paths.some((p) => p.source === "added"),
  };
}

function nodeHref(node: StackNetworkNode): string {
  if (node.kind === "other_stacks" || node.kind === "stack") return "#links";
  if (node.kind === "host" || node.kind === "lan" || node.kind === "vpn" || node.kind === "tailnet" || node.kind === "custom") {
    return "#outbound";
  }
  return "#grants";
}

function nodeTone(kind: StackNetworkKind, out: EdgeState, inn: EdgeState): NodeTone {
  if (kind === "other_stacks") return "blocked";
  if (kind === "stack") return out === "open" || inn === "open" ? "linked" : "idle";
  if (out === "open" || inn === "open") return "open";
  if (out === "idle" || inn === "idle") return "idle";
  return "blocked";
}

/** Builds the complete chart view model and desktop SVG layout from a stack's network view. */
export function buildAccessChart(stack: Pick<Schema<"Stack">, "name" | "label" | "network">): ChartModel {
  const title = stackTitle(stack);
  const net = stack.network;
  const rawNodes = net?.nodes ?? [];

  let cursorY = TOP_PAD;
  const nodes: ChartNode[] = rawNodes.map((node) => {
    const outbound = toEdge("out", node.outbound);
    const inbound = toEdge("in", node.inbound);
    const toPath = (direction: "out" | "in", p: StackNetworkPath): ChartPath => ({
      direction,
      protocol: p.protocol,
      port: formatPort(p),
      hostname: p.hostname,
      targetPort: p.target_port,
      addresses: p.addresses ?? [],
      target: p.target,
      scopes: p.scopes ?? [],
      added: p.source === "added",
      idle: Boolean(p.idle),
      idleReasonCode: p.idle_reason_code,
      idleVariable: p.idle_variable,
      source: p.source,
    });
    const paths: ChartPath[] = [...node.outbound.map((p) => toPath("out", p)), ...node.inbound.map((p) => toPath("in", p))];

    const y = cursorY;
    const midY = y + NODE_HEIGHT / 2;
    cursorY += NODE_HEIGHT + NODE_GAP;

    return {
      id: node.id,
      kind: node.kind,
      label: node.label,
      stack: node.kind === "stack" && node.stack && node.stack !== node.label ? node.stack : undefined,
      addresses: node.addresses ?? [],
      href: nodeHref(node),
      tone: nodeTone(node.kind, outbound.state, inbound.state),
      active: node.active,
      outbound,
      inbound,
      paths,
      y,
      height: NODE_HEIGHT,
      outY: midY - 11,
      inY: midY + 11,
    };
  });

  const totalHeight = Math.max(STACK_HEIGHT + TOP_PAD + BOTTOM_PAD, cursorY - (nodes.length > 0 ? NODE_GAP : 0) + BOTTOM_PAD);
  const stackBoxY = Math.round((totalHeight - STACK_HEIGHT) / 2);

  return {
    stackLabel: title,
    stackName: stack.name,
    stackAddress: net?.address ?? "",
    nodes,
    width: SVG_WIDTH,
    height: totalHeight,
    stackBox: { x: STACK_X, y: stackBoxY, width: STACK_WIDTH, height: STACK_HEIGHT },
    nodeX: NODE_X,
    nodeWidth: NODE_WIDTH,
  };
}
