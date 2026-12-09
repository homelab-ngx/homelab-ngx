import { afterEach, describe, expect, it } from "vitest";
import { clock } from "./clock.svelte.ts";
import { byDay, formatLogLines, levelWord } from "./logs";

afterEach(() => {
  clock.format = "24h";
  clock.zone = undefined;
});

describe("formatLogLines", () => {
  it("strips ANSI escapes and formats timestamp, level, and message", () => {
    const out = formatLogLines([
      { time: "2026-01-01T12:00:00Z", priority: 3, message: "\x1b[31mboom\x1b[0m happened" },
      { time: "2026-01-01T12:00:01Z", priority: 4, message: "\x1b[1;33mcareful\x1b[0m" },
      { time: "2026-01-01T12:00:02Z", priority: 6, message: "started" },
    ]);
    const rows = out.split("\n");
    expect(rows).toHaveLength(3);
    expect(rows[0]).toContain(" ERROR boom happened");
    expect(rows[1]).toContain(" WARN careful");
    expect(rows[2]).toContain(" INFO started");
    expect(out).not.toContain("\x1b");
  });

  it("gives each row its full date and time, to the second", () => {
    const at = new Date(2026, 11, 9, 15, 4, 5);
    expect(formatLogLines([{ time: at.toISOString(), priority: 6, message: "started" }])).toBe("2026-12-09 15:04:05 INFO started");
  });

  it("follows the host's zone and clock format", () => {
    clock.zone = "Asia/Tokyo";
    clock.format = "12h";
    expect(formatLogLines([{ time: "2026-12-09T06:04:05Z", priority: 4, message: "careful" }])).toBe("2026-12-09 03:04:05 PM WARN careful");
  });
});

describe("byDay", () => {
  it("groups consecutive lines by their local day", () => {
    const line = (d: Date) => ({ time: d.toISOString(), priority: 6, message: "" });
    const days = byDay([line(new Date(2026, 11, 8, 23, 59)), line(new Date(2026, 11, 9, 0, 0)), line(new Date(2026, 11, 9, 10, 9))]);
    expect(days.map((d) => [d.day, d.lines.length])).toEqual([["2026-12-08", 1], ["2026-12-09", 2]]);
  });

  it("splits days at the host's midnight", () => {
    clock.zone = "Asia/Tokyo";
    const line = (iso: string) => ({ time: iso, priority: 6, message: "" });
    const days = byDay([line("2026-12-08T14:59:00Z"), line("2026-12-08T15:00:00Z")]);
    expect(days.map((d) => d.day)).toEqual(["2026-12-08", "2026-12-09"]);
  });

  it("maps syslog priorities to level words", () => {
    expect(levelWord(2)).toBe("ERROR");
    expect(levelWord(4)).toBe("WARN");
    expect(levelWord(7)).toBe("DEBUG");
    expect(levelWord(5)).toBe("INFO");
  });
});
