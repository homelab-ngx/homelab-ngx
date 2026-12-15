import { describe, expect, it } from "vitest";
import {
  appendFrames,
  assignStackHues,
  byScope,
  CORE_HUE,
  emptyFrames,
  mood,
  powerStat,
  summaryRange,
  OTHER_HUE,
  PARTS,
  STACK_HUES,
  stackTableRows,
  topStacks,
  uptime,
  type Frames,
  type Series,
} from "./metrics.ts";

const series = (v: (number | null)[], over: Partial<Series> = {}): Series => ({
  cpu: v,
  memory: v,
  pressure_cpu: v,
  pressure_memory: v,
  pressure_io: v,
  disk_read: v,
  disk_write: v,
  net_rx: v,
  net_tx: v,
  ...over,
});

const frames = (at: number[], stacks: Record<string, (number | null)[]> = {}): Frames => ({
  at,
  step: 2,
  host: series(at.map(() => 1)),
  services: series(at.map(() => 1)),
  sessions: series(at.map(() => 3)),
  kernel: series(at.map(() => 4)),
  stacks: Object.fromEntries(Object.entries(stacks).map(([k, v]) => [k, series(v)])),
  temp_cpu: at.map(() => 40),
  temp_disk: at.map(() => 30),
  power_cpu: at.map(() => 5),
  power_wall: at.map(() => 15),
  swap: at.map(() => 0),
  zram: at.map(() => 0),
});

describe("appendFrames", () => {
  it("pads a stack that appears or goes away with nulls", () => {
    const out = appendFrames(frames([0, 2], { a: [5, 6] }), frames([4], { b: [7] }));
    expect(out.at).toEqual([0, 2, 4]);
    expect(out.stacks.a?.cpu).toEqual([5, 6, null]);
    expect(out.stacks.b?.cpu).toEqual([null, null, 7]);
  });

  it("keeps only the window and drops a stack with nothing left in it", () => {
    const out = appendFrames(frames([0, 2], { a: [5, 6] }), frames([10], {}), 8);
    expect(out.at).toEqual([2, 10]);
    expect(out.host.cpu).toEqual([1, 1]);
    expect(out.stacks.a?.cpu).toEqual([6, null]);
    const later = appendFrames(out, frames([20]), 8);
    expect(later.stacks.a).toBeUndefined();
  });

  it("starts from nothing", () => {
    expect(appendFrames(emptyFrames(), frames([4])).at).toEqual([4]);
  });
});

describe("byScope and stackTableRows", () => {
  it("picks top 6 running/sampled stacks independently per metric and folds the rest into All other stacks", () => {
    const f: Frames = {
      ...frames([0, 2]),
      stacks: {
        a: series([1, 1], { memory: [900, 900] }),
        b: series([2, 2], { memory: [800, 800] }),
        c: series([3, 3], { memory: [700, 700] }),
        d: series([4, 4], { memory: [600, 600] }),
        e: series([5, 5], { memory: [500, 500] }),
        f: series([6, 6], { memory: [400, 400] }),
        g: series([7, 7], { memory: [300, 300] }),
        h: series([8, 8], { memory: [200, 200] }),
        stopped: series([null, null], { memory: [null, null] }),
      },
    };
    const cpuHues = assignStackHues(topStacks(f, "cpu"));
    const memHues = assignStackHues(topStacks(f, "memory"), cpuHues);

    const cpuLines = byScope(f, "cpu", cpuHues);
    expect(cpuLines.map((l) => l.label)).toEqual([
      "h",
      "g",
      "f",
      "e",
      "d",
      "c",
      "All other stacks",
      "System Services",
      "System Sessions",
      "System Kernel",
    ]);
    expect(cpuLines[6]?.hue).toBe(OTHER_HUE);
    expect(cpuLines[6]?.values).toEqual([3, 3]); // a (1) + b (2), stopped ignored
    expect(cpuLines.at(-3)?.hue).toBe(CORE_HUE);

    const memLines = byScope(f, "memory", memHues);
    expect(memLines.map((l) => l.label)).toEqual([
      "a",
      "b",
      "c",
      "d",
      "e",
      "f",
      "All other stacks",
      "System Services",
      "System Sessions",
      "System Kernel",
    ]);
    expect(memLines[6]?.values).toEqual([500, 500]); // g (300) + h (200)
    // Shared stacks keep the same colour across CPU and Memory charts.
    for (const shared of ["c", "d", "e", "f"]) {
      expect(memHues.get(shared)).toBe(cpuHues.get(shared));
    }
  });

  it("carries each line's series, so a stack named like a part is still itself", () => {
    const f = frames([0], { "Core services": [9] });
    const lines = byScope(f, "cpu");
    expect(lines[0]?.series?.cpu).toEqual([9]);
    expect(lines[1]?.series?.cpu).toEqual([1]);
  });

  it("labels a stack with its title, and keeps its link and hue", () => {
    const f = frames([0], { media: [1] });
    const hues = assignStackHues(["media"]);
    const line = byScope(f, "cpu", hues, (n) => (n === "media" ? "Movies & TV" : n))[0];
    expect(line?.label).toBe("Movies & TV");
    expect(line?.href).toBe("/stacks/media");
    expect(line?.hue).toBe(hues.get("media"));
  });

  it("gives every part its own hue, none of them a stack's", () => {
    const hues = PARTS.map((p) => p.hue);
    expect(new Set(hues).size).toBe(hues.length);
    for (const h of hues) expect(STACK_HUES).not.toContain(h);
    expect(hues).not.toContain(OTHER_HUE);
  });

  it("lists every running stack in stackTableRows without collapsing past 6", () => {
    const names = ["a", "b", "c", "d", "e", "f", "g", "h"];
    const f = frames([0], Object.fromEntries(names.map((n, i) => [n, [i + 1]])));
    const installed = [
      ...names.map((name) => ({ name, running: true })),
      { name: "stopped", running: false },
    ];
    const hues = assignStackHues(topStacks(f, "cpu"));
    const rows = stackTableRows(f, hues, installed);
    expect(rows.map((r) => r.name)).toEqual(names);
    expect(rows.every((r) => r.href === `/stacks/${r.name}`)).toBe(true);
  });
});

describe("mood", () => {
  const at = Array.from({ length: 30 }, (_, i) => i * 2);
  const withPressure = (cpu: number, mem: number, io: number, use = 5): Frames => ({
    ...frames(at),
    host: series(at.map(() => use), {
      pressure_cpu: at.map(() => cpu),
      pressure_memory: at.map(() => mem),
      pressure_io: at.map(() => io),
    }),
  });
  it("is idle or light load while nothing waits", () => {
    expect(mood(withPressure(0, 0, 0))).toEqual({ mood: "idle", share: 5 });
    expect(mood(withPressure(0, 0, 0, 40))).toEqual({ mood: "light", share: 40 });
    expect(mood(emptyFrames())).toBeUndefined();
  });
  it("names what work waits for", () => {
    expect(mood(withPressure(12, 0, 0))).toEqual({ mood: "medium", waits: "cpu", share: 12 });
    expect(mood(withPressure(0, 0, 12))).toEqual({ mood: "medium", waits: "disks", share: 12 });
    expect(mood(withPressure(0, 15, 0))).toEqual({ mood: "heavy", waits: "memory", share: 15 });
    // Disks are further over their line (3x) than CPU (1.2x).
    expect(mood(withPressure(12, 0, 30))).toEqual({ mood: "heavy", waits: "disks", share: 30 });
  });
  it("counts 80% CPU use as medium load", () => {
    expect(mood(withPressure(0, 0, 0, 90))).toEqual({ mood: "medium", share: 90 });
  });
});

describe("uptime", () => {
  it("counts uptime in its largest unit", () => {
    expect(uptime(0, 6.5 * 86400 * 1000)).toBe("6 d");
    expect(uptime(0, 3 * 3600 * 1000 + 5)).toBe("3 h");
    expect(uptime(0, 12 * 60 * 1000)).toBe("12 min");
  });
});

describe("the span figures", () => {
  const stat = (avg: number | null, minutes = 10) => ({ avg, p99: avg, minutes });
  const summary = (wall: number | null, cpu: number | null) => ({
    range: "24h" as const,
    minutes: 10,
    net_rx: 1,
    net_tx: 1,
    temp_cpu: stat(40),
    temp_disk: stat(35),
    power_cpu: stat(cpu, cpu === null ? 0 : 10),
    power_wall: stat(wall, wall === null ? 0 : 10),
  });
  it("reads Live as the last 24 hours", () => {
    expect(summaryRange("live")).toBe("24h");
    expect(summaryRange("7d")).toBe("7d");
  });
  it("shows the meter's power, else the CPU package's", () => {
    expect(powerStat(summary(30, 8))?.source).toBe("wall");
    expect(powerStat(summary(null, 8))).toEqual({ source: "cpu", stat: stat(8) });
    expect(powerStat(summary(null, null))).toBeUndefined();
    expect(powerStat(undefined)).toBeUndefined();
  });
});
