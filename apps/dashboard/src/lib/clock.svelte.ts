/**
 * The host's clock format (System Settings › General), for every time the
 * dashboard shows. The shell sets it from the host's settings; "" (never
 * set) reads as 24-hour.
 */
import type { Schema } from "./api/client.ts";

export type Clock = Schema<"Time">["clock"];

export const clock = $state<{ format: Clock }>({ format: "" });
