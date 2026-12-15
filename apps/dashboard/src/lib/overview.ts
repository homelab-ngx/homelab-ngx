/** Overview page logic: first-run setup and restore prompt. */
import type { Schema, Stack } from "./api/client.ts";
import type { Backup, Destination } from "./backups.ts";
import type { HostSettings } from "./host.ts";

export type SetupStepId = "storage" | "remote" | "stack" | "backup";

export interface SetupStep {
  id: SetupStepId;
  href: string;
  done: boolean;
}

export interface SetupInput {
  storage?: Schema<"StorageStatus">;
  host?: HostSettings;
  stacks?: Stack[];
  backups?: Backup[];
}

/** First-run setup steps for an unconfigured host; empty until all inputs load or once every step is done. */
export function setupChecklist(input: SetupInput): SetupStep[] {
  if (!input.storage || !input.host || !input.stacks || !input.backups) return [];
  const steps: SetupStep[] = [
    { id: "storage", href: "/storage", done: input.storage.pools.length > 0 },
    {
      id: "remote",
      href: "/settings/domain",
      done: Boolean(input.host.domain?.domains?.length || input.host.wireguard?.enabled || input.host.tunnel?.enabled || input.host.tailscale?.enabled),
    },
    { id: "stack", href: "/stacks/add", done: input.stacks.length > 0 },
    { id: "backup", href: "/backups", done: input.backups.length > 0 },
  ];
  return steps.every((s) => s.done) ? [] : steps;
}

/** Where the overview's "Restore from a Backup" link goes: Add Destination with Existing Backup chosen. */
export const RESTORE_HREF = "/backups?add=existing";

/** A server with no stacks and no destinations offers to restore from a backup; false until both load. */
export function offersRestore(input: { stacks?: Stack[]; destinations?: Destination[] }): boolean {
  return input.stacks !== undefined && input.destinations !== undefined && input.stacks.length === 0 && input.destinations.length === 0;
}
