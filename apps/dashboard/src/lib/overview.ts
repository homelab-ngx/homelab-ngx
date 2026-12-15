/** Overview page logic: surfacing what needs attention across the host and first-run setup. */
import type { Schema, ServiceInfo, Stack } from "./api/client.ts";
import { uncovered, type Backup, type Coverage, type Destination } from "./backups.ts";
import type { Tone } from "./components/Pill.svelte";
import type { HostSettings } from "./host.ts";
import { failingOf, openOf, type Snapshot } from "./notifications.ts";
import { logId } from "./stacks.ts";
import { diskState, flaggedDisks } from "./storage.ts";

export type AttentionId =
  | "failed-services"
  | "failed-host-services"
  | "core-update-failed"
  | "failing-channels"
  | "open-problems"
  | "degraded-disks"
  | "appdata-on-system"
  | "appdata-setup"
  | "stack-updates"
  | "core-update"
  | "uncovered-backups";

export interface AttentionItem {
  id: AttentionId;
  tone: Tone;
  count?: number;
  href?: string;
  action?: "notifications";
}

export interface AttentionInput {
  services?: ServiceInfo[];
  coreServices?: ServiceInfo[];
  notifications?: Snapshot;
  stacks?: Stack[];
  settingsStatus?: Schema<"SettingsStatus">;
  storage?: Schema<"StorageStatus">;
  coverage?: Coverage;
}

/** Items shown in Overview's Needs attention strip, ordered worst first. */
export function attentionItems(input: AttentionInput): AttentionItem[] {
  const items: AttentionItem[] = [];

  const failedStacks = (input.services ?? []).filter((u) => !u.masked && u.active_state === "failed");
  if (failedStacks.length > 0) {
    const stackNames = [...new Set(failedStacks.map((u) => u.stack).filter((s): s is string => !!s))];
    const href = stackNames.length === 1 ? `/stacks/${stackNames[0]}` : "/stacks";
    items.push({ id: "failed-services", tone: "bad", count: failedStacks.length, href });
  }

  const failedCore = (input.coreServices ?? []).filter((u) => !u.masked && u.active_state === "failed");
  if (failedCore.length > 0) {
    const href =
      failedCore.length === 1 ? `/settings/logs?unit=${encodeURIComponent(logId(failedCore[0]!.unit_name))}` : "/settings/logs";
    items.push({ id: "failed-host-services", tone: "bad", count: failedCore.length, href });
  }

  if (input.settingsStatus?.tiles?.updates?.state === "bad") {
    items.push({ id: "core-update-failed", tone: "bad", href: "/settings/updates" });
  }

  const failingChannels = failingOf(input.notifications);
  if (failingChannels.length > 0) {
    items.push({
      id: "failing-channels",
      tone: "bad",
      count: failingChannels.length,
      href: "/settings/notifications",
    });
  }

  const openProblems = openOf(input.notifications);
  if (openProblems.length > 0) {
    items.push({
      id: "open-problems",
      tone: "bad",
      count: openProblems.length,
      action: "notifications",
    });
  }

  const badPoolDisks = (input.storage?.pools ?? []).flatMap((p) => flaggedDisks(p.disks));
  const badSpareDisks = (input.storage?.unassigned ?? []).filter((d) => {
    const t = diskState(d).tone;
    return t === "bad" || t === "warn";
  });
  const totalDegraded = badPoolDisks.length + badSpareDisks.length;
  if (totalDegraded > 0) {
    const hasBad =
      badPoolDisks.some((d) => d.state === "failed" || diskState(d).tone === "bad") ||
      badSpareDisks.some((d) => diskState(d).tone === "bad");
    items.push({
      id: "degraded-disks",
      tone: hasBad ? "bad" : "warn",
      count: totalDegraded,
      href: "/storage",
    });
  }

  // The first start after an install that split the disk makes the Cache.
  if (input.storage?.app_data?.setup === "running") {
    items.push({ id: "appdata-setup", tone: "info", href: "/storage" });
  } else if (input.storage?.app_data && !input.storage.app_data.path) {
    items.push({
      id: "appdata-on-system",
      tone: "warn",
      href: "/storage",
    });
  }

  const stackUpdates = (input.stacks ?? []).filter((s) => s.generation > 0 && s.update_state !== "up_to_date");
  if (stackUpdates.length > 0) {
    const needsApproval = stackUpdates.some((s) => s.update_state === "needs_approval");
    const href = stackUpdates.length === 1 ? `/stacks/${stackUpdates[0]!.name}` : "/stacks";
    items.push({
      id: "stack-updates",
      tone: needsApproval ? "warn" : "info",
      count: stackUpdates.length,
      href,
    });
  }

  if (input.settingsStatus?.tiles?.updates?.state === "info") {
    items.push({ id: "core-update", tone: "info", href: "/settings/updates" });
  }

  const unbacked = uncovered(input.coverage);
  if (unbacked.length > 0) {
    items.push({
      id: "uncovered-backups",
      tone: "warn",
      count: unbacked.length,
      href: "/backups",
    });
  }

  const rank: Record<Tone, number> = { bad: 0, warn: 1, info: 2, ok: 3, idle: 4 };
  return items.sort((a, b) => rank[a.tone] - rank[b.tone]);
}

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
