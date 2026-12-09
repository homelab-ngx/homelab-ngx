/** Log export helpers shared across stack and host log views. */
import { segments } from "./ansi.ts";
import { dayKey, fullStamp } from "./format.ts";

export interface LogLine {
  time: string;
  priority: number;
  message: string;
}

/** Highest syslog priority each level keeps. */
export const LOG_LEVELS = [
  { id: "", label: "All levels", priority: undefined },
  { id: "error", label: "Errors", priority: 3 },
  { id: "warn", label: "Warnings and errors", priority: 4 },
  { id: "info", label: "Info and up", priority: 6 },
] as const;

export function levelWord(p: number): "ERROR" | "WARN" | "DEBUG" | "INFO" {
  if (p <= 3) return "ERROR";
  if (p === 4) return "WARN";
  if (p === 7) return "DEBUG";
  return "INFO";
}

/** Consecutive lines of one local day, in the order given. */
export function byDay<L extends LogLine>(lines: readonly L[]): { day: string; lines: L[] }[] {
  const out: { day: string; lines: L[] }[] = [];
  for (const l of lines) {
    const day = dayKey(l.time);
    if (out.at(-1)?.day === day) out.at(-1)!.lines.push(l);
    else out.push({ day, lines: [l] });
  }
  return out;
}

/** Formats log entries as plain text, one per row with its full timestamp, ANSI escapes stripped. */
export function formatLogLines(lines: readonly LogLine[]): string {
  return lines
    .map((l) => `${fullStamp(l.time)} ${levelWord(l.priority)} ${segments(l.message).map((s) => s.text).join("")}`)
    .join("\n");
}
