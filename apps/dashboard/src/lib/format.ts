/** Short display forms shared by the pages. */
import { clock } from "./clock.svelte.ts";

export function shortRev(rev: string | undefined): string {
  return rev ? rev.slice(0, 7) : "–";
}

export function bytes(n: number | undefined): string {
  if (n === undefined) return "–";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let v = n;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i++;
  }
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
}

/** Percent of one core, top-style. */
export function cpu(pct: number | undefined): string {
  if (pct === undefined) return "–";
  return pct < 1 && pct > 0 ? "<1%" : `${Math.round(pct)}%`;
}

const rtf = new Intl.RelativeTimeFormat("en", { numeric: "auto" });

export function ago(iso: string | undefined | null, now = Date.now()): string {
  if (!iso) return "–";
  const s = Math.round((new Date(iso).getTime() - now) / 1000);
  const abs = Math.abs(s);
  if (abs < 60) return rtf.format(s, "second");
  if (abs < 3600) return rtf.format(Math.round(s / 60), "minute");
  if (abs < 86400) return rtf.format(Math.round(s / 3600), "hour");
  return rtf.format(Math.round(s / 86400), "day");
}

/** The host's clock format and zone as Intl options: 24-hour unless the host asks for 12-hour, whatever the browser's language. */
function host(): Intl.DateTimeFormatOptions {
  return { hourCycle: clock.format === "12h" ? "h12" : "h23", timeZone: clock.zone };
}

/** A date and time in the host's zone and clock format: 3 Mar, 14:05. */
export function dateTime(at: Date | string | number, opts: Intl.DateTimeFormatOptions = { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }): string {
  return new Date(at).toLocaleString(undefined, { ...opts, ...host() });
}

/** A time of day in the host's zone and clock format: 14:05. */
export function clockTime(at: Date | string | number, seconds = false): string {
  return new Date(at).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", second: seconds ? "2-digit" : undefined, ...host() });
}

/** A whole day in the host's zone, as a group's heading: Wed, 9 Dec 2026. */
export function dayDate(at: Date | string | number): string {
  return new Date(at).toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short", year: "numeric", timeZone: clock.zone });
}

const two = (n: number) => String(n).padStart(2, "0");

const partFormats = new Map<string, Intl.DateTimeFormat>();

/** The calendar fields of a moment on the host's wall clock (month 1–12, hour 0–23). */
export function hostParts(at: Date | string | number): { year: number; month: number; day: number; hour: number; minute: number; second: number } {
  const key = clock.zone ?? "";
  let f = partFormats.get(key);
  if (!f) {
    f = new Intl.DateTimeFormat("en-US", { timeZone: clock.zone, year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric", hourCycle: "h23" });
    partFormats.set(key, f);
  }
  const p: Record<string, number> = {};
  for (const { type, value } of f.formatToParts(new Date(at))) p[type] = Number(value);
  return { year: p.year!, month: p.month!, day: p.day!, hour: p.hour! % 24, minute: p.minute!, second: p.second! };
}

/** The host's day as a sortable key: 2026-12-09. */
export function dayKey(at: Date | string | number): string {
  const p = hostParts(at);
  return `${p.year}-${two(p.month)}-${two(p.day)}`;
}

/** A full timestamp on the host's clock for a file or the clipboard: 2026-12-09 14:05:09, or 2026-12-09 02:05:09 PM on a 12-hour host. */
export function fullStamp(at: Date | string | number): string {
  const p = hostParts(at);
  const day = `${p.year}-${two(p.month)}-${two(p.day)}`;
  if (clock.format === "12h") return `${day} ${two(p.hour % 12 || 12)}:${two(p.minute)}:${two(p.second)} ${p.hour < 12 ? "AM" : "PM"}`;
  return `${day} ${two(p.hour)}:${two(p.minute)}:${two(p.second)}`;
}

/** A wall-clock "HH:MM" (a schedule's, already in the host's time) in the host's clock format. */
export function wallTime(hhmm: string): string {
  const [h, m] = hhmm.split(":").map(Number);
  return new Date(Date.UTC(2000, 0, 1, h || 0, m || 0)).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hourCycle: clock.format === "12h" ? "h12" : "h23", timeZone: "UTC" });
}

export function stamp(iso: string | undefined | null): string {
  if (!iso) return "–";
  return dateTime(iso);
}

export function duration(from: string, to?: string | null, now = Date.now()): string {
  const s = Math.max(0, Math.round(((to ? new Date(to).getTime() : now) - new Date(from).getTime()) / 1000));
  // A finished thing that took no whole second still took some time.
  if (s === 0 && to) return "under 1 s";
  if (s < 60) return `${s} s`;
  return s % 60 === 0 ? `${s / 60} min` : `${Math.floor(s / 60)} min ${s % 60} s`;
}

/** How long something has been running since an ISO timestamp: 4 d 3 h, 2 h 15 min, 12 min, 42 s. */
export function uptimeDuration(since: string | undefined | null, now = Date.now()): string {
  if (!since) return "";
  const at = Date.parse(since);
  if (Number.isNaN(at)) return "";
  const s = Math.max(0, Math.floor((now - at) / 1000));
  if (s < 60) return `${s} s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  if (h < 24) return remM > 0 ? `${h} h ${remM} min` : `${h} h`;
  const d = Math.floor(h / 24);
  const remH = h % 24;
  return remH > 0 ? `${d} d ${remH} h` : `${d} d`;
}
