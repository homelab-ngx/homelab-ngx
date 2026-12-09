/**
 * The host's clock format (System Settings › General) and time zone, for
 * every time the dashboard shows. The shell sets them from the host's
 * settings; until then times are 24-hour in the browser's zone.
 */
import type { Schema } from "./api/client.ts";

export type Clock = Schema<"Time">["clock"];

export const clock = $state<{ format: Clock; zone?: string }>({ format: "24h" });

/** The host's IANA zone ("" is UTC), or undefined (the browser's) where this browser does not know it. */
export function hostZone(zone: string | undefined): string | undefined {
  if (zone === undefined) return undefined;
  const z = zone || "UTC";
  try {
    new Intl.DateTimeFormat(undefined, { timeZone: z });
    return z;
  } catch {
    return undefined;
  }
}
