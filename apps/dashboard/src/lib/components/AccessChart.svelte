<script lang="ts">
  import type { Stack } from "#lib/api/client.ts";
  import { buildAccessChart, type ChartEdge, type ChartNode, type ChartPath } from "#lib/access-chart.ts";
  import { idleReasonText } from "./GrantsTable.svelte";
  import Help from "./Help.svelte";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const chart = $derived(buildAccessChart(stack));

  /** A direction's value on a node card: a count, Idle or Blocked. */
  function edgeValue(edge: ChartEdge): { main: string; extra: string } {
    if (edge.state === "blocked") return { main: "Blocked", extra: "" };
    if (edge.state === "idle") return { main: "Idle", extra: idleReasonText(edge.idleReasonCode, edge.idleVariable) };
    const open = edge.count - edge.idle;
    return { main: `${open} ${open === 1 ? "grant" : "grants"}`, extra: edge.idle ? `${edge.idle} idle` : "" };
  }
  const edgeText = (edge: ChartEdge) => {
    const v = edgeValue(edge);
    return v.extra ? `${v.main}, ${v.extra}` : v.main;
  };

  /** One path's values, each with its label, for the node's tooltip. */
  function pathFields(node: ChartNode, p: ChartPath): string {
    const fields: [string, string][] = [];
    if (p.hostname) fields.push(["Route", p.hostname]);
    if (p.port) fields.push(["Port", p.port]);
    else if (p.protocol === "all") fields.push(["Ports", node.kind === "internet" && p.direction === "out" ? "all, IPv4" : "all"]);
    if (p.targetPort) fields.push(["Stack Port", String(p.targetPort)]);
    if (p.target) fields.push(["Target", p.target]);
    if (p.scopes.length) fields.push(["API Scopes", p.scopes.join(", ")]);
    fields.push(["Source", p.source === "added" ? "added here" : p.source === "builtin" ? "default" : "grant"]);
    if (p.idle) fields.push(["Idle", idleReasonText(p.idleReasonCode, p.idleVariable) || "yes"]);
    return fields.map(([k, v]) => `${k} ${v}`).join(", ");
  }

  /** The node's tooltip: every path's values, one line each. */
  function nodeTitle(node: ChartNode): string {
    const lines = node.paths.map((p) => `${p.direction === "out" ? "Outbound" : "Inbound"}: ${pathFields(node, p)}`);
    return [node.label, ...lines].join("\n");
  }

  function nodeAria(node: ChartNode): string {
    return `${node.label}: Outbound ${edgeText(node.outbound)}; Inbound ${edgeText(node.inbound)}`;
  }

  const chartSummary = $derived(
    chart.nodes.length === 0 ? `${chart.stackLabel}: No network data.` : `${chart.stackLabel}: ${chart.nodes.map(nodeAria).join(". ")}.`,
  );

  /** Distribute curve anchors evenly along the stack box's right edge so curves fan cleanly. */
  function stackAnchorY(index: number, total: number, offset: number): number {
    const { y, height } = chart.stackBox;
    const pad = 12;
    const usable = height - pad * 2;
    const t = total <= 1 ? 0.5 : index / (total - 1);
    return Math.round(y + pad + t * usable + offset);
  }

  /** Smooth cubic bezier between stack right edge and node left edge. */
  function curvePath(x1: number, y1: number, x2: number, y2: number): string {
    const dx = (x2 - x1) * 0.48;
    return `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`;
  }

  function strokeFor(edge: ChartEdge): string {
    if (edge.state === "open") return "var(--ok)";
    if (edge.state === "idle") return "var(--muted)";
    return "var(--line)";
  }

  function nodeFill(node: ChartNode): string {
    if (node.tone === "linked") return "var(--ok-soft)";
    if (node.tone === "open") return "var(--surface)";
    return "var(--sunken)";
  }

  function nodeStroke(node: ChartNode): string {
    if (node.tone === "linked") return "var(--ok)";
    return "var(--line)";
  }

</script>

<section aria-labelledby="{id}-h">
  <div class="flex flex-wrap items-start justify-between gap-2">
    <h2 id="{id}-h" class="text-base md:text-lg font-semibold tracking-tight">
      <Help label="Network Map">
        What this stack can reach and what reaches it, from its loaded firewall rules. Solid green lines are allowed; dashed lines are blocked. Each card counts its grants; hover it for their values, or read them in the tables below.
      </Help>
    </h2>
    <div class="mt-1 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted" aria-hidden="true">
      <span class="inline-flex items-center gap-1.5">
        <svg viewBox="0 0 24 10" class="h-2.5 w-6 shrink-0">
          <line x1="0" y1="5" x2="18" y2="5" stroke="var(--ok)" stroke-width="2" />
          <path d="M16 1.5 L23 5 L16 8.5 Z" fill="var(--ok)" />
        </svg>
        Allowed
      </span>
      <span class="inline-flex items-center gap-1.5">
        <svg viewBox="0 0 24 10" class="h-2.5 w-6 shrink-0">
          <line x1="0" y1="5" x2="15" y2="5" stroke="var(--muted)" stroke-width="1.5" stroke-dasharray="3 3" />
          <path d="M17.5 2.5 L22.5 7.5 M22.5 2.5 L17.5 7.5" stroke="var(--muted)" stroke-width="1.5" stroke-linecap="round" />
        </svg>
        Blocked
      </span>
      <span class="inline-flex items-center gap-1.5">
        <svg viewBox="0 0 24 10" class="h-2.5 w-6 shrink-0 opacity-70">
          <line x1="0" y1="5" x2="15" y2="5" stroke="var(--muted)" stroke-width="1.5" stroke-dasharray="2 3" />
          <circle cx="19.5" cy="5" r="3" fill="none" stroke="var(--muted)" stroke-width="1.5" />
        </svg>
        Idle
      </span>
    </div>
  </div>

  <p class="sr-only">{chartSummary}</p>

  {#if chart.nodes.length === 0}
    <p class="mt-3 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No network data.</p>
  {:else}
    <div class="mt-3 rounded-lg border border-line bg-surface p-4">
      <!-- Desktop: horizontal hand-drawn SVG diagram (stack on left, network nodes column on right). -->
      <div class="hidden md:block">
      <svg
        viewBox="0 0 {chart.width} {chart.height}"
        class="block h-auto w-full select-none"
        role="group"
        aria-label="Network chart for {chart.stackLabel}"
      >
        <!-- Curves first, then labels and marks above all curves so crossing paths never cover a pill -->
        {#each chart.nodes as node, i (node.id)}
          {@const sx = chart.stackBox.x + chart.stackBox.width}
          {@const syOut = stackAnchorY(i, chart.nodes.length, -3)}
          {@const syIn = stackAnchorY(i, chart.nodes.length, 3)}
          {@const nx = chart.nodeX}

          <path
            d={curvePath(sx, syOut, nx - 12, node.outY)}
            fill="none"
            stroke={strokeFor(node.outbound)}
            stroke-width={node.outbound.state === "open" ? 2 : 1.25}
            stroke-dasharray={node.outbound.state === "open" ? undefined : node.outbound.state === "idle" ? "2 3" : "4 4"}
            opacity={node.outbound.state === "idle" ? 0.78 : 1}
          />
          <path
            d={curvePath(sx, syIn, nx - 12, node.inY)}
            fill="none"
            stroke={strokeFor(node.inbound)}
            stroke-width={node.inbound.state === "open" ? 2 : 1.25}
            stroke-dasharray={node.inbound.state === "open" ? undefined : node.inbound.state === "idle" ? "2 3" : "4 4"}
            opacity={node.inbound.state === "idle" ? 0.78 : 1}
          />
        {/each}

        <!-- Directional marks -->
        {#each chart.nodes as node (node.id)}
          {@const nx = chart.nodeX}
          {#if node.outbound.state === "open"}
            <path d="M {nx - 12} {node.outY - 4} L {nx - 3} {node.outY} L {nx - 12} {node.outY + 4} Z" fill="var(--ok)" />
          {:else if node.outbound.state === "idle"}
            <circle cx={nx - 8} cy={node.outY} r="3.5" fill="var(--surface)" stroke="var(--muted)" stroke-width="1.5" />
          {:else}
            <path
              d="M {nx - 12} {node.outY - 3.5} L {nx - 5} {node.outY + 3.5} M {nx - 5} {node.outY - 3.5} L {nx - 12} {node.outY + 3.5}"
              stroke="var(--muted)"
              stroke-width="1.4"
              stroke-linecap="round"
            />
          {/if}

          {#if node.inbound.state === "open"}
            <path d="M {nx - 4} {node.inY - 4} L {nx - 13} {node.inY} L {nx - 4} {node.inY + 4} Z" fill="var(--ok)" />
          {:else if node.inbound.state === "idle"}
            <circle cx={nx - 8} cy={node.inY} r="3.5" fill="var(--surface)" stroke="var(--muted)" stroke-width="1.5" />
          {:else}
            <path
              d="M {nx - 12} {node.inY - 3.5} L {nx - 5} {node.inY + 3.5} M {nx - 5} {node.inY - 3.5} L {nx - 12} {node.inY + 3.5}"
              stroke="var(--muted)"
              stroke-width="1.4"
              stroke-linecap="round"
            />
          {/if}
        {/each}

        <!-- Stack box on the left -->
        <g>
          <rect
            x={chart.stackBox.x}
            y={chart.stackBox.y}
            width={chart.stackBox.width}
            height={chart.stackBox.height}
            rx="8"
            fill="var(--surface)"
            stroke="var(--accent)"
            stroke-width="1.5"
          />
          <text
            x={chart.stackBox.x + 14}
            y={chart.stackBox.y + 26}
            font-size="14"
            font-weight="600"
            fill="var(--fg)"
            font-family="var(--font-sans)"
          >
            {chart.stackLabel}
          </text>
          {#if chart.stackName !== chart.stackLabel}
            <text
              x={chart.stackBox.x + 14}
              y={chart.stackBox.y + 44}
              font-size="12"
              fill="var(--muted)"
              font-family="var(--font-sans)"
            >
              {chart.stackName}
            </text>
          {/if}
          {#if chart.stackAddress}
            <text
              x={chart.stackBox.x + 14}
              y={chart.stackBox.y + (chart.stackName !== chart.stackLabel ? 62 : 48)}
              font-size="12"
              fill="var(--muted)"
              font-family="var(--font-sans)"
            >
              {chart.stackAddress}
            </text>
          {/if}
        </g>

        <!-- Network nodes column on the right: counts on the card, values in its tooltip. -->
        {#each chart.nodes as node (node.id)}
          <a href={node.href} aria-label={nodeAria(node)} class="access-node focus:outline-none">
            <title>{nodeTitle(node)}</title>
            <g>
              <rect
                x={chart.nodeX}
                y={node.y}
                width={chart.nodeWidth}
                height={node.height}
                rx="8"
                fill={nodeFill(node)}
                stroke={nodeStroke(node)}
                stroke-width="1"
                class="access-node-rect transition-colors"
              />
              <text
                x={chart.nodeX + 14}
                y={node.y + 23}
                font-size="13"
                font-weight="600"
                fill={node.tone === "linked" ? "var(--ok)" : node.tone === "blocked" || node.tone === "idle" ? "var(--muted)" : "var(--fg)"}
                font-family="var(--font-sans)"
              >
                {node.label}
              </text>
              {#if node.stack || node.addresses.length}
                <text
                  x={chart.nodeX + chart.nodeWidth - 14}
                  y={node.y + 23}
                  text-anchor="end"
                  font-size="11"
                  fill="var(--muted)"
                  font-family="var(--font-sans)"
                >
                  {#if node.stack}{node.stack}{/if}{#if node.stack && node.addresses.length}{" · "}{/if}{node.addresses.join(", ")}
                </text>
              {/if}
              {#each [node.outbound, node.inbound] as edge, ei (edge.direction)}
                {@const v = edgeValue(edge)}
                {@const ly = node.y + 46 + ei * 19}
                <text x={chart.nodeX + 14} y={ly} font-size="11" fill="var(--muted)" font-family="var(--font-sans)">
                  {edge.direction === "out" ? "Outbound" : "Inbound"}
                </text>
                <text x={chart.nodeX + 74} y={ly} font-size="12" font-family="var(--font-sans)">
                  <tspan fill={edge.state === "open" ? "var(--fg)" : "var(--muted)"}>{v.main}</tspan>{#if v.extra}<tspan fill="var(--muted)">{` · ${v.extra}`}</tspan>{/if}
                </text>
              {/each}
            </g>
          </a>
        {/each}
      </svg>
    </div>

      <!-- Phone: stacked vertically, stack on top, no horizontal scroll. -->
      <div class="md:hidden">
      <div class="rounded-lg border border-accent bg-surface px-3 py-2.5">
        <div class="font-semibold">{chart.stackLabel}</div>
        {#if chart.stackName !== chart.stackLabel || chart.stackAddress}
          <div class="text-xs text-muted">
            {#if chart.stackName !== chart.stackLabel}{chart.stackName}{/if}{#if chart.stackName !== chart.stackLabel && chart.stackAddress}{" · "}{/if}{chart.stackAddress}
          </div>
        {/if}
      </div>

      <ul class="mt-2 space-y-2 border-l-2 border-line pl-3">
        {#each chart.nodes as node (node.id)}
          <li>
            <a
              href={node.href}
              aria-label={nodeAria(node)}
              title={nodeTitle(node)}
              class="block rounded-lg border px-3 py-2 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {node.tone === 'linked'
                ? 'border-ok bg-ok-soft'
                : node.tone === 'open'
                  ? 'border-line bg-surface hover:bg-sunken'
                  : 'border-line bg-sunken hover:border-muted'} {node.tone === 'idle' ? 'opacity-75' : ''}"
            >
              <div class="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5">
                <span class="font-semibold {node.tone === 'linked' ? 'text-ok' : node.tone === 'blocked' ? 'text-muted' : 'text-fg'}">{node.label}</span>
                {#if node.stack || node.addresses.length}
                  <span class="text-xs break-words text-muted">
                    {#if node.stack}{node.stack}{/if}{#if node.stack && node.addresses.length}{" · "}{/if}{node.addresses.join(", ")}
                  </span>
                {/if}
              </div>

              <dl class="mt-1.5 grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-2 gap-y-1 text-xs" aria-hidden="true">
                {#each [node.outbound, node.inbound] as edge (edge.direction)}
                  {@const v = edgeValue(edge)}
                  <dt class="flex items-center gap-1.5 text-muted">
                  <svg viewBox="0 0 18 10" class="h-2.5 w-4 shrink-0 {edge.direction === 'in' ? '-scale-x-100' : ''}">
                    {#if edge.state === "open"}
                      <line x1="0" y1="5" x2="12" y2="5" stroke="var(--ok)" stroke-width="2" />
                      <path d="M10 1.5 L17 5 L10 8.5 Z" fill="var(--ok)" />
                    {:else if edge.state === "idle"}
                      <line x1="0" y1="5" x2="9" y2="5" stroke="var(--muted)" stroke-width="1.5" stroke-dasharray="2 2" />
                      <circle cx="13.5" cy="5" r="3" fill="none" stroke="var(--muted)" stroke-width="1.5" />
                    {:else}
                      <line x1="0" y1="5" x2="9" y2="5" stroke="var(--muted)" stroke-width="1.25" stroke-dasharray="3 2" />
                      <path d="M11 2.5 L16 7.5 M16 2.5 L11 7.5" stroke="var(--muted)" stroke-width="1.4" stroke-linecap="round" />
                    {/if}
                  </svg>
                  {edge.direction === "out" ? "Outbound" : "Inbound"}
                  </dt>
                  <dd class={edge.state === "open" ? "text-ok" : "text-muted"}>
                    {v.main}{#if v.extra}<span class="text-muted">{` · ${v.extra}`}</span>{/if}
                  </dd>
                {/each}
              </dl>
            </a>
          </li>
        {/each}
      </ul>
      </div>
    </div>
  {/if}
</section>

<style>
  .access-node:hover .access-node-rect {
    stroke: var(--accent);
  }
  .access-node:focus-visible .access-node-rect {
    stroke: var(--accent);
    stroke-width: 2;
  }
</style>
