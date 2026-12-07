/**
 * Maps a stack's daemon-computed network view (`Stack.network`) into nodes,
 * directional edges, and SVG layout geometry for the Access page chart.
 */
import type { Schema } from "./api/client.ts";
import { idleReasonLabel, stackTitle, type StackIdleReasonCode } from "./stacks.ts";

export type StackNetwork = Schema<"StackNetwork">;
export type StackNetworkNode = Schema<"StackNetworkNode">;
export type StackNetworkPath = Schema<"StackNetworkPath">;
export type StackNetworkKind = StackNetworkNode["kind"];

export type EdgeState = "open" | "idle" | "blocked";
export type NodeTone = "linked" | "open" | "idle" | "blocked";

export interface ChartPath {
  direction: "out" | "in";
  label: string;
  lines: string[];
  added: boolean;
  idle: boolean;
  idleReasonCode?: StackIdleReasonCode;
  idleVariable?: string;
  idleReason: string;
  source: StackNetworkPath["source"];
}

export interface ChartEdge {
  direction: "out" | "in";
  state: EdgeState;
  summary: string;
  added: boolean;
}

export interface ChartNode {
  id: string;
  kind: StackNetworkKind;
  label: string;
  subtitle: string;
  href: string;
  tone: NodeTone;
  active: boolean;
  stack?: string;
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
const HEADER_HEIGHT = 28;
const LINE_HEIGHT = 17;
const IDLE_REASON_HEIGHT = 15;
const NODE_PAD_Y = 10;
const MAX_LINE_CHARS = 58;

/** Wraps text on word or separator boundaries so SVG lines never overflow a node box. */
export function wrapText(text: string, maxChars = MAX_LINE_CHARS): string[] {
  const clean = text.trim();
  if (!clean) return [];
  if (clean.length <= maxChars) return [clean];
  const words = clean.split(/\s+/);
  const lines: string[] = [];
  let current = "";
  for (const word of words) {
    if (!current) {
      current = word;
    } else if (current.length + 1 + word.length <= maxChars) {
      current += " " + word;
    } else {
      lines.push(current);
      current = word;
    }
  }
  if (current) lines.push(current);
  return lines;
}

function edgeState(paths: StackNetworkPath[]): EdgeState {
  if (paths.length === 0) return "blocked";
  if (paths.every((p) => p.idle)) return "idle";
  return "open";
}

function formatPort(p: StackNetworkPath): string {
  if (p.protocol === "all") return "all ports";
  if (p.protocol === "https" && p.hostname) return p.hostname;
  if (p.port) {
    return p.port_end && p.port_end > p.port ? `${p.port}-${p.port_end}/${p.protocol}` : `${p.port}/${p.protocol}`;
  }
  return p.protocol;
}

function summarizeEdge(kind: StackNetworkKind, direction: "out" | "in", paths: StackNetworkPath[], state: EdgeState): string {
  if (state === "blocked") return "blocked";
  if (state === "idle") return "idle";
  const open = paths.filter((p) => !p.idle);
  if (kind === "internet" && direction === "out") return "IPv4";
  if (kind === "stack") return "all ports";
  if (kind === "reverse_proxy" && direction === "in") {
    if (open.length === 1 && open[0]!.hostname) return open[0]!.hostname;
    return `${open.length} routes`;
  }
  const unique = [...new Set(open.map(formatPort))];
  if (unique.length <= 2) return unique.join(", ");
  return `${unique.slice(0, 2).join(", ")} +${unique.length - 2}`;
}

function formatPathLabel(kind: StackNetworkKind, direction: "out" | "in", p: StackNetworkPath): string {
  if (p.protocol === "all") {
    return kind === "internet" && direction === "out" ? "IPv4" : "all ports";
  }
  if (p.protocol === "https" && p.hostname) {
    return p.target_port ? `${p.hostname} → :${p.target_port}` : p.hostname;
  }
  const portSpec = formatPort(p);
  if (kind === "reverse_proxy" && direction === "out" && p.source === "builtin") {
    return `${portSpec} · Caddy`;
  }
  if (p.scopes?.length) {
    return `${portSpec} · API: ${p.scopes.join(", ")}`;
  }
  if (direction === "in" && p.target_port) {
    const base = `${portSpec} → :${p.target_port}`;
    return p.addresses?.length ? `${base} · ${p.addresses.join(", ")}` : base;
  }
  if (p.target) {
    return `${p.target} · ${portSpec}`;
  }
  if (p.addresses?.length && kind !== "host") {
    return `${p.addresses.join(", ")} · ${portSpec}`;
  }
  return portSpec;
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

function nodeDisplayLabel(node: StackNetworkNode): string {
  if (node.kind === "other_stacks") return `${node.label}: blocked`;
  return node.label;
}

function nodeSubtitle(node: StackNetworkNode): string {
  const parts: string[] = [];
  if (node.kind === "stack" && node.stack && node.stack !== node.label) {
    parts.push(node.stack);
  }
  if (node.addresses?.length) {
    parts.push(node.addresses.join(", "));
  }
  return parts.join(" · ");
}

/** Builds the complete chart view model and desktop SVG layout from a stack's network view. */
export function buildAccessChart(stack: Pick<Schema<"Stack">, "name" | "label" | "network">): ChartModel {
  const title = stackTitle(stack);
  const net = stack.network;
  const rawNodes = net?.nodes ?? [];

  let cursorY = TOP_PAD;
  const nodes: ChartNode[] = rawNodes.map((node) => {
    const outState = edgeState(node.outbound);
    const inState = edgeState(node.inbound);
    const outbound: ChartEdge = {
      direction: "out",
      state: outState,
      summary: summarizeEdge(node.kind, "out", node.outbound, outState),
      added: node.outbound.some((p) => p.source === "added"),
    };
    const inbound: ChartEdge = {
      direction: "in",
      state: inState,
      summary: summarizeEdge(node.kind, "in", node.inbound, inState),
      added: node.inbound.some((p) => p.source === "added"),
    };

    const toPath = (direction: "out" | "in", p: StackNetworkPath): ChartPath => {
      const label = formatPathLabel(node.kind, direction, p);
      return {
        direction,
        label,
        lines: wrapText(label, p.source === "added" ? MAX_LINE_CHARS - 12 : MAX_LINE_CHARS),
        added: p.source === "added",
        idle: Boolean(p.idle),
        idleReasonCode: p.idle_reason_code,
        idleVariable: p.idle_variable,
        idleReason: idleReasonLabel(p.idle_reason_code, p.idle_variable),
        source: p.source,
      };
    };

    const paths: ChartPath[] = [
      ...node.outbound.map((p) => toPath("out", p)),
      ...node.inbound.map((p) => toPath("in", p)),
    ];

    const bodyHeight =
      paths.length === 0
        ? node.kind === "other_stacks"
          ? 0
          : LINE_HEIGHT
        : paths.reduce((acc, p) => acc + p.lines.length * LINE_HEIGHT + (p.idle && p.idleReason ? IDLE_REASON_HEIGHT : 0) + 3, 0);

    const height = Math.max(52, NODE_PAD_Y * 2 + HEADER_HEIGHT + bodyHeight);
    const y = cursorY;
    const midY = y + height / 2;
    cursorY += height + NODE_GAP;

    const label = nodeDisplayLabel(node);
    return {
      id: node.id,
      kind: node.kind,
      label,
      subtitle: nodeSubtitle(node),
      href: nodeHref(node),
      tone: nodeTone(node.kind, outState, inState),
      active: node.active,
      stack: node.stack,
      outbound,
      inbound,
      paths,
      y,
      height,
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
