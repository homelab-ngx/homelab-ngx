/**
 * Display helpers for the Add stack wizard, ServicesTable, StackGrants and
 * ReviewDialog. The daemon owns every service-dependency and grant rule;
 * these helpers only format what the daemon returned.
 */
import type { Schema } from "./api/client.ts";
import { shortName } from "./stacks.ts";

export type StackGrant = Schema<"StackGrant">;
export type StackManifest = Schema<"StackManifest">;
export type StackManifestService = Schema<"StackManifestService">;
export type StackRevision = Schema<"StackRevision">;
export type StackEnabledCheck = Schema<"StackEnabledCheck">;
export type StackServiceVerdict = Schema<"StackServiceVerdict">;
export type StackGrantVerdict = Schema<"StackGrantVerdict">;

/** Drops a trailing .service suffix while keeping .timer, .path, .socket intact. */
export const stripServiceSuffix = (unit: string) => unit.replace(/\.service$/, "");

/** Formats a list of names in plain English: "a", "a and b", "a, b and c". */
export function joinNames(names: readonly string[]): string {
  if (names.length === 0) return "";
  if (names.length === 1) return names[0]!;
  if (names.length === 2) return `${names[0]} and ${names[1]}`;
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

/** What the operator sees a service called: its manifest label, else its unit name without .service. */
export function serviceDisplayName(svc: Pick<StackServiceVerdict, "unit" | "label">, stackName?: string): string {
  if (svc.label) return svc.label;
  return stackName ? shortName(stackName, svc.unit) : stripServiceSuffix(svc.unit);
}

/** Every unit belonging to a service (main unit first, then grouped/helper units). */
export function serviceAllUnits(svc: Pick<StackServiceVerdict, "unit" | "units">): string[] {
  const out = [svc.unit];
  for (const u of svc.units ?? []) if (!out.includes(u)) out.push(u);
  return out;
}

/** Muted second line under a service name: its units, plus what it needs. */
export function serviceUnitsLine(
  svc: Pick<StackServiceVerdict, "unit" | "units" | "needs">,
  byUnit: ReadonlyMap<string, Pick<StackServiceVerdict, "unit" | "label">>,
  stackName?: string,
): string {
  const parts = serviceAllUnits(svc).map((u) => (stackName ? shortName(stackName, u) : stripServiceSuffix(u)));
  if (svc.needs?.length) {
    const needed = svc.needs.map((n) => serviceDisplayName(byUnit.get(n) ?? { unit: n }, stackName));
    parts.push(`needs ${needed.join(", ")}`);
  }
  return parts.join(" · ");
}

export interface ServiceCascade {
  target: string;
  action: "enabled" | "disabled";
  affected: string[];
}

/** Structured cascade details after a service toggle affected other services; null when none cascaded. */
export function serviceToggleCascade(
  services: readonly Pick<StackServiceVerdict, "unit" | "label">[],
  targetUnit: string,
  checked: boolean,
  cascaded: readonly string[],
  stackName?: string,
): ServiceCascade | null {
  if (cascaded.length === 0) return null;
  const byUnit = new Map(services.map((s) => [s.unit, s]));
  const nameOf = (u: string) => serviceDisplayName(byUnit.get(u) ?? { unit: u }, stackName);
  return {
    target: nameOf(targetUnit),
    action: checked ? "enabled" : "disabled",
    affected: cascaded.map(nameOf),
  };
}

// ---- grants ----

/** Every grant of a stack revision, as returned by the daemon. */
export function revisionGrants(rev: StackRevision | undefined): StackGrant[] {
  return rev?.grants ?? [];
}

/** Deduplicated grant kinds among declined grants whose absence may keep the stack from starting. */
export function mayFailKinds(declined: readonly Pick<StackGrant, "kind" | "may_fail">[]): StackGrant["kind"][] {
  const kinds: StackGrant["kind"][] = [];
  for (const g of declined) {
    if (!g.may_fail) continue;
    if (!kinds.includes(g.kind)) kinds.push(g.kind);
  }
  return kinds;
}
