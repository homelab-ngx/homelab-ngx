<script lang="ts">
  import type { Stack } from "#lib/api/client.ts";
  import { buildAccessChart, type ChartEdge, type ChartNode, type ChartPath } from "#lib/access-chart.ts";
  import Help from "./Help.svelte";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const chart = $derived(buildAccessChart(stack));
  const stackSubtitle = $derived(
    [chart.stackName !== chart.stackLabel ? chart.stackName : "", chart.stackAddress].filter(Boolean).join(" · "),
  );

  function nodeAria(node: ChartNode): string {
    if (node.outbound.state === "blocked" && node.inbound.state === "blocked") {
      return `${node.label}: blocked`;
    }
    const fmt = (list: ChartPath[]) =>
      list.map((p) => [p.label, p.added ? "added here" : "", p.idle && p.idleReason ? `idle: ${p.idleReason}` : ""].filter(Boolean).join(", ")).join("; ");
    const outPaths = node.paths.filter((p) => p.direction === "out");
    const inPaths = node.paths.filter((p) => p.direction === "in");
    const outPart = outPaths.length > 0 ? `out ${fmt(outPaths)}` : "out blocked";
    const inPart = inPaths.length > 0 ? `in ${fmt(inPaths)}` : "in blocked";
    return `${node.label}: ${outPart}; ${inPart}`;
  }

  const chartSummary = $derived(
    chart.nodes.length === 0
      ? `${chart.stackLabel}: no network data.`
      : `${chart.stackLabel}${chart.stackAddress ? ` (${chart.stackAddress})` : ""}: ${chart.nodes.map(nodeAria).join(". ")}.`,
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

  /** Computes the vertical y-offset of each path row inside a desktop SVG node card. */
  function pathOffsets(paths: ChartPath[]): number[] {
    const out: number[] = [];
    let y = 38;
    for (const p of paths) {
      out.push(y);
      y += p.lines.length * 17 + (p.idle && p.idleReason ? 15 : 0) + 3;
    }
    return out;
  }
</script>

<section class="card" aria-labelledby="{id}-h">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h2 id="{id}-h" class="font-semibold">
      <Help label="Network">
        What this stack can reach and what reaches it, from its loaded firewall rules. Solid green lines are open; dashed lines are blocked. Select a network to jump to its settings.
      </Help>
    </h2>
    <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted" aria-hidden="true">
      <span class="inline-flex items-center gap-1.5">
        <svg viewBox="0 0 24 10" class="h-2.5 w-6 shrink-0">
          <line x1="0" y1="5" x2="18" y2="5" stroke="var(--ok)" stroke-width="2" />
          <path d="M16 1.5 L23 5 L16 8.5 Z" fill="var(--ok)" />
        </svg>
        Open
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
      <span class="inline-flex items-center gap-1.5">
        <span class="rounded-full bg-accent-soft px-1.5 py-0.5 text-xs text-accent">added here</span>
      </span>
    </div>
  </div>

  <p class="sr-only">{chartSummary}</p>

  {#if chart.nodes.length === 0}
    <p class="mt-3 text-muted">No network data.</p>
  {:else}
    <!-- Desktop: horizontal hand-drawn SVG diagram (stack on left, network nodes column on right). -->
    <div class="mt-3 hidden md:block">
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

        <!-- Directional marks and edge summary pills -->
        {#each chart.nodes as node (node.id)}
          {@const nx = chart.nodeX}
          {@const labelW = Math.min(132, Math.max(44, node.outbound.summary.length * 6.5 + 14))}
          {@const inLabelW = Math.min(132, Math.max(44, node.inbound.summary.length * 6.5 + 14))}

          {#if node.outbound.state === "open"}
            <path d="M {nx - 12} {node.outY - 4} L {nx - 3} {node.outY} L {nx - 12} {node.outY + 4} Z" fill="var(--ok)" />
            <rect x={nx - 18 - labelW} y={node.outY - 8} width={labelW} height="16" rx="4" fill="var(--surface)" stroke="var(--ok)" stroke-opacity="0.35" stroke-width="1" />
            <text
              x={nx - 18 - labelW / 2}
              y={node.outY + 4}
              text-anchor="middle"
              font-size="11"
              font-weight="500"
              fill="var(--ok)"
              font-family="var(--font-sans)"
            >
              {node.outbound.summary}
            </text>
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
            <rect x={nx - 18 - inLabelW} y={node.inY - 8} width={inLabelW} height="16" rx="4" fill="var(--surface)" stroke="var(--ok)" stroke-opacity="0.35" stroke-width="1" />
            <text
              x={nx - 18 - inLabelW / 2}
              y={node.inY + 4}
              text-anchor="middle"
              font-size="11"
              font-weight="500"
              fill="var(--ok)"
              font-family="var(--font-sans)"
            >
              {node.inbound.summary}
            </text>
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

        <!-- Network nodes column on the right -->
        {#each chart.nodes as node (node.id)}
          {@const offsets = pathOffsets(node.paths)}
          <a
            href={node.href}
            aria-label={nodeAria(node)}
            class="access-node focus:outline-none"
          >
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
              <!-- Node header -->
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
              {#if node.subtitle}
                <text
                  x={chart.nodeX + chart.nodeWidth - 14}
                  y={node.y + 23}
                  text-anchor="end"
                  font-size="11"
                  fill="var(--muted)"
                  font-family="var(--font-sans)"
                >
                  {node.subtitle}
                </text>
              {/if}

              <!-- Path rows -->
              {#if node.paths.length === 0 && node.kind !== "other_stacks"}
                <text
                  x={chart.nodeX + 14}
                  y={node.y + 44}
                  font-size="12"
                  fill="var(--muted)"
                  font-family="var(--font-sans)"
                >
                  Blocked
                </text>
              {:else}
                {#each node.paths as path, pi (pi)}
                  {@const py = node.y + (offsets[pi] ?? 38)}
                  <g opacity={path.idle ? 0.85 : 1}>
                    <text
                      x={chart.nodeX + 14}
                      y={py + 12}
                      font-size="12"
                      font-weight="600"
                      fill={path.idle ? "var(--muted)" : "var(--ok)"}
                      font-family="var(--font-sans)"
                    >
                      {path.direction === "out" ? "→" : "←"}
                    </text>
                    {#each path.lines as line, li (li)}
                      <text
                        x={chart.nodeX + 30}
                        y={py + 12 + li * 17}
                        font-size="12"
                        fill={path.idle ? "var(--muted)" : "var(--fg)"}
                        font-family="var(--font-sans)"
                      >
                        {line}
                      </text>
                    {/each}
                    {#if path.added}
                      <rect
                        x={chart.nodeX + chart.nodeWidth - 82}
                        y={py}
                        width="68"
                        height="16"
                        rx="8"
                        fill="var(--accent-soft)"
                      />
                      <text
                        x={chart.nodeX + chart.nodeWidth - 48}
                        y={py + 11.5}
                        text-anchor="middle"
                        font-size="10"
                        font-weight="500"
                        fill="var(--accent)"
                        font-family="var(--font-sans)"
                      >
                        added here
                      </text>
                    {/if}
                    {#if path.idle && path.idleReason}
                      <text
                        x={chart.nodeX + 30}
                        y={py + 12 + path.lines.length * 17 - 2}
                        font-size="11"
                        fill="var(--muted)"
                        font-family="var(--font-sans)"
                      >
                        Idle: {path.idleReason}
                      </text>
                    {/if}
                  </g>
                {/each}
              {/if}
            </g>
          </a>
        {/each}
      </svg>
    </div>

    <!-- Phone: stacked vertically, stack on top, no horizontal scroll. -->
    <div class="mt-3 md:hidden">
      <div class="rounded-lg border border-accent bg-surface px-3 py-2.5">
        <div class="font-semibold">{chart.stackLabel}</div>
        {#if stackSubtitle}<div class="text-xs text-muted">{stackSubtitle}</div>{/if}
      </div>

      <ul class="mt-2 space-y-2 border-l-2 border-line pl-3">
        {#each chart.nodes as node (node.id)}
          <li>
            <a
              href={node.href}
              aria-label={nodeAria(node)}
              class="block rounded-lg border px-3 py-2 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent {node.tone === 'linked'
                ? 'border-ok bg-ok-soft'
                : node.tone === 'open'
                  ? 'border-line bg-surface hover:bg-sunken'
                  : 'border-line bg-sunken hover:border-muted'} {node.tone === 'idle' ? 'opacity-75' : ''}"
            >
              <div class="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5">
                <span class="font-semibold {node.tone === 'linked' ? 'text-ok' : node.tone === 'blocked' ? 'text-muted' : 'text-fg'}">{node.label}</span>
                {#if node.subtitle}
                  <span class="text-xs break-words text-muted">{node.subtitle}</span>
                {/if}
              </div>

              <!-- Direction summary bar: always shows both directions with shape + stroke -->
              <div class="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs" aria-hidden="true">
                <span class="inline-flex items-center gap-1 {node.outbound.state === 'open' ? 'text-ok' : 'text-muted'}">
                  <svg viewBox="0 0 18 10" class="h-2.5 w-4 shrink-0">
                    {#if node.outbound.state === "open"}
                      <line x1="0" y1="5" x2="12" y2="5" stroke="var(--ok)" stroke-width="2" />
                      <path d="M10 1.5 L17 5 L10 8.5 Z" fill="var(--ok)" />
                    {:else if node.outbound.state === "idle"}
                      <line x1="0" y1="5" x2="9" y2="5" stroke="var(--muted)" stroke-width="1.5" stroke-dasharray="2 2" />
                      <circle cx="13.5" cy="5" r="3" fill="none" stroke="var(--muted)" stroke-width="1.5" />
                    {:else}
                      <line x1="0" y1="5" x2="9" y2="5" stroke="var(--muted)" stroke-width="1.25" stroke-dasharray="3 2" />
                      <path d="M11 2.5 L16 7.5 M16 2.5 L11 7.5" stroke="var(--muted)" stroke-width="1.4" stroke-linecap="round" />
                    {/if}
                  </svg>
                  Out: {node.outbound.summary}
                </span>
                <span class="inline-flex items-center gap-1 {node.inbound.state === 'open' ? 'text-ok' : 'text-muted'}">
                  <svg viewBox="0 0 18 10" class="h-2.5 w-4 shrink-0">
                    {#if node.inbound.state === "open"}
                      <line x1="6" y1="5" x2="18" y2="5" stroke="var(--ok)" stroke-width="2" />
                      <path d="M8 1.5 L1 5 L8 8.5 Z" fill="var(--ok)" />
                    {:else if node.inbound.state === "idle"}
                      <line x1="9" y1="5" x2="18" y2="5" stroke="var(--muted)" stroke-width="1.5" stroke-dasharray="2 2" />
                      <circle cx="4.5" cy="5" r="3" fill="none" stroke="var(--muted)" stroke-width="1.5" />
                    {:else}
                      <line x1="9" y1="5" x2="18" y2="5" stroke="var(--muted)" stroke-width="1.25" stroke-dasharray="3 2" />
                      <path d="M2 2.5 L7 7.5 M7 2.5 L2 7.5" stroke="var(--muted)" stroke-width="1.4" stroke-linecap="round" />
                    {/if}
                  </svg>
                  In: {node.inbound.summary}
                </span>
              </div>

              {#if node.paths.length > 0}
                <ul class="mt-1.5 space-y-1 border-t border-line/70 pt-1.5 text-xs">
                  {#each node.paths as path, pi (pi)}
                    <li class={path.idle ? "opacity-70" : ""}>
                      <div class="flex flex-wrap items-center gap-1.5">
                        <span class="font-semibold {path.idle ? 'text-muted' : 'text-ok'}">{path.direction === "out" ? "→" : "←"}</span>
                        <span class="break-words {path.idle ? 'text-muted' : 'text-fg'}">{path.label}</span>
                        {#if path.added}
                          <span class="rounded-full bg-accent-soft px-1.5 py-0.5 text-xs text-accent">added here</span>
                        {/if}
                      </div>
                      {#if path.idle && path.idleReason}
                        <div class="pl-4 text-muted">Idle: {path.idleReason}</div>
                      {/if}
                    </li>
                  {/each}
                </ul>
              {/if}
            </a>
          </li>
        {/each}
      </ul>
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
