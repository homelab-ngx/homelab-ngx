/**
 * Steps shown as rows with a bar each: the stops of a shutdown, the steps
 * of an update. A row's bar says the state as the pill beside it does.
 */
import type { Tone } from "#lib/components/Pill.svelte";

/** How a step's own bar looks: empty, running, full, or full in a warning or failure colour. */
export type Bar = "empty" | "run" | "full" | "warn" | "bad" | "unknown";

/** The unit a stopping stack waits for, and the seconds until systemd kills it (0: now). */
export interface Wait {
  unit: string;
  /** The unit's description, when it differs from the unit's name. */
  description?: string;
  killIn: number;
}

/** One row of the step list: a stack, a mount, or a step of the install. */
export interface Row {
  key: string;
  name: string;
  tone: Tone;
  word: string;
  bar: Bar;
  /** What it waits for, and when systemd kills it. */
  wait?: Wait;
  /** The version the row is about (the one the host comes back on). */
  version?: string;
  detail?: string;
  /** A stack slow enough to stop that the operator may force stop it: its name. */
  force?: string;
  /** A row under the one before: a stack or pool of its group. */
  indent?: boolean;
}
