import { afterEach, describe, expect, it } from "vitest";
import { clock } from "./clock.svelte.ts";
import { clockTime, dateTime, dayDate, dayKey, fullStamp, stamp, uptimeDuration, wallTime } from "./format.ts";

// 15:30 local time, whatever the zone the tests run in.
const at = new Date(2026, 10, 23, 15, 30);

describe("the clock format", () => {
  afterEach(() => {
    clock.format = "24h";
  });

  it("shows 24-hour times", () => {
    clock.format = "24h";
    expect(clockTime(at)).toContain("15");
    expect(stamp(at.toISOString())).toContain("15");
  });

  it("shows 12-hour times", () => {
    clock.format = "12h";
    expect(clockTime(at)).not.toContain("15");
    expect(dateTime(at, { hour: "numeric" })).not.toContain("15");
  });

  it("keeps seconds when asked", () => {
    clock.format = "24h";
    expect(clockTime(new Date(2026, 10, 23, 15, 30, 42), true)).toContain("42");
  });

  it("says nothing for a missing time", () => {
    expect(stamp(undefined)).toBe("–");
  });
});

describe("the host's time zone", () => {
  // 23:30 UTC on 8 Dec is 12:30 on 9 Dec in Auckland (UTC+13) and 18:30 on 8 Dec in New York.
  const late = "2026-12-08T23:30:15Z";
  afterEach(() => {
    clock.format = "24h";
    clock.zone = undefined;
  });

  it("puts times and days on the host's clock, not the browser's", () => {
    clock.zone = "Pacific/Auckland";
    expect(clockTime(late, true)).toMatch(/^12.30.15$/);
    expect(dayKey(late)).toBe("2026-12-09");
    expect(dayDate(late)).toContain("9");
    expect(fullStamp(late)).toBe("2026-12-09 12:30:15");
    clock.zone = "America/New_York";
    expect(dayKey(late)).toBe("2026-12-08");
    expect(fullStamp(late)).toBe("2026-12-08 18:30:15");
    expect(stamp(late)).toContain("18");
  });

  it("writes a full stamp in the host's clock format", () => {
    clock.zone = "America/New_York";
    clock.format = "12h";
    expect(fullStamp(late)).toBe("2026-12-08 06:30:15 PM");
    clock.zone = "UTC";
    expect(fullStamp("2026-12-09T00:05:00Z")).toBe("2026-12-09 12:05:00 AM");
    expect(fullStamp("2026-12-09T12:05:00Z")).toBe("2026-12-09 12:05:00 PM");
  });

  it("leaves a schedule's wall time as it is", () => {
    clock.zone = "Pacific/Auckland";
    expect(wallTime("03:15")).toMatch(/^03.15$/);
    clock.format = "12h";
    expect(wallTime("15:45")).toMatch(/3.45/);
  });
});

describe("uptimeDuration", () => {
  const now = Date.parse("2026-12-09T12:00:00Z");

  it("formats seconds, minutes, hours, and days cleanly", () => {
    expect(uptimeDuration("2026-12-09T11:59:18Z", now)).toBe("42 s");
    expect(uptimeDuration("2026-12-09T11:48:00Z", now)).toBe("12 min");
    expect(uptimeDuration("2026-12-09T09:45:00Z", now)).toBe("2 h 15 min");
    expect(uptimeDuration("2026-12-09T09:00:00Z", now)).toBe("3 h");
    expect(uptimeDuration("2026-12-05T09:00:00Z", now)).toBe("4 d 3 h");
    expect(uptimeDuration("2026-12-05T12:00:00Z", now)).toBe("4 d");
    expect(uptimeDuration(undefined, now)).toBe("");
  });
});
