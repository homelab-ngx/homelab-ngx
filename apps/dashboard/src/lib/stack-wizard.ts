/**
 * Pure helpers for the Add stack wizard, service dependency rules, and grant
 * approval/decline state. Used by the wizard, ServicesTable, StackGrants and
 * ReviewDialog.
 */
import type { Schema, Stack } from "./api/client.ts";
import { addressWords, hostUnitName, manifestSupports, shortName } from "./stacks.ts";
import { missingVariables } from "./variables.ts";

export type StackGrant = Schema<"StackGrant">;
export type StackManifest = Schema<"StackManifest">;
export type StackManifestService = Schema<"StackManifestService">;
export type StackRevision = Schema<"StackRevision">;

/** Drops a trailing .service suffix while keeping .timer, .path, .socket intact. */
export const stripServiceSuffix = (unit: string) => unit.replace(/\.service$/, "");

/** Formats a list of names in plain English: "a", "a and b", "a, b and c". */
export function joinNames(names: readonly string[]): string {
  if (names.length === 0) return "";
  if (names.length === 1) return names[0]!;
  if (names.length === 2) return `${names[0]} and ${names[1]}`;
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

/**
 * Resolved services of a stack revision in health.units order. Prefers the
 * daemon's pre-resolved list and falls back to manifest resolution for tests
 * or older fixtures.
 */
export function resolvedServices(rev: StackRevision | undefined): StackManifestService[] {
  if (!rev) return [];
  if (rev.services && rev.services.length > 0) return rev.services;
  const m = rev.manifest;
  if (!m) return [];
  const v14 = manifestSupports(m.version, 14);
  const byUnit = new Map<string, StackManifestService>();
  const grouped = new Set<string>();
  for (const s of m.services ?? []) {
    byUnit.set(s.unit, s);
    if (v14) for (const u of s.units ?? []) grouped.add(u);
  }
  const out: StackManifestService[] = [];
  for (const u of m.health?.units ?? []) {
    if (grouped.has(u)) continue;
    const s = byUnit.get(u);
    if (s) {
      out.push(
        v14
          ? { unit: s.unit, icon: s.icon, package: s.package, label: s.label, units: s.units, needs: s.needs, required: s.required }
          : { unit: s.unit, icon: s.icon, package: s.package },
      );
    } else {
      out.push({ unit: u });
    }
  }
  return out;
}

/** What the operator sees a service called: its manifest label, else its unit name without .service. */
export function serviceDisplayName(svc: Pick<StackManifestService, "unit" | "label">, stackName?: string): string {
  if (svc.label) return svc.label;
  return stackName ? shortName(stackName, svc.unit) : stripServiceSuffix(svc.unit);
}

/** Every unit belonging to a service (main unit first, then grouped/helper units). */
export function serviceAllUnits(svc: Pick<StackManifestService, "unit" | "units">): string[] {
  const out = [svc.unit];
  for (const u of svc.units ?? []) if (!out.includes(u)) out.push(u);
  return out;
}

/** Muted second line under a service name: its units, plus what it needs. */
export function serviceUnitsLine(
  svc: StackManifestService,
  byUnit: ReadonlyMap<string, StackManifestService>,
  stackName?: string,
): string {
  const parts = serviceAllUnits(svc).map((u) => (stackName ? shortName(stackName, u) : stripServiceSuffix(u)));
  if (svc.needs?.length) {
    const needed = svc.needs.map((n) => serviceDisplayName(byUnit.get(n) ?? { unit: n }, stackName));
    parts.push(`needs ${needed.join(", ")}`);
  }
  return parts.join(" · ");
}

/** Finds the resolved service owning a unit (accepts raw unit, short name or host unit name). */
export function serviceForUnit(
  services: readonly StackManifestService[],
  stackName: string,
  unit: string,
): StackManifestService | undefined {
  const norm = (u: string) => stripServiceSuffix(u);
  const target = norm(unit);
  const hostTarget = norm(hostUnitName(stackName, unit));
  return services.find((svc) =>
    serviceAllUnits(svc).some((u) => {
      const n = norm(u);
      const h = norm(hostUnitName(stackName, u));
      return u === unit || n === target || h === hostTarget || h === target;
    }),
  );
}

/** Every service (by main unit, excluding mains) that directly or transitively needs any service in mains. */
export function dependentsOf(services: readonly StackManifestService[], mains: readonly string[]): string[] {
  const neededBy = new Map<string, string[]>();
  for (const s of services) {
    for (const need of s.needs ?? []) {
      const list = neededBy.get(need) ?? [];
      if (!list.includes(s.unit)) list.push(s.unit);
      neededBy.set(need, list);
    }
  }
  const seen = new Set(mains);
  const queue = [...seen];
  const found = new Set<string>();
  while (queue.length > 0) {
    const cur = queue.shift()!;
    for (const dep of neededBy.get(cur) ?? []) {
      if (!seen.has(dep)) {
        seen.add(dep);
        found.add(dep);
        queue.push(dep);
      }
    }
  }
  return services.filter((s) => found.has(s.unit)).map((s) => s.unit);
}

/** Every service (by main unit, excluding mains) that any service in mains directly or transitively needs. */
export function needsOf(services: readonly StackManifestService[], mains: readonly string[]): string[] {
  const byUnit = new Map(services.map((s) => [s.unit, s]));
  const seen = new Set(mains);
  const queue = [...seen];
  const found = new Set<string>();
  while (queue.length > 0) {
    const cur = queue.shift()!;
    for (const need of byUnit.get(cur)?.needs ?? []) {
      if (byUnit.has(need) && !seen.has(need)) {
        seen.add(need);
        found.add(need);
        queue.push(need);
      }
    }
  }
  return services.filter((s) => found.has(s.unit)).map((s) => s.unit);
}

/** True when a service is marked required, or is needed by one that is. */
export function isRequiredService(services: readonly StackManifestService[], unit: string): boolean {
  const byUnit = new Map(services.map((s) => [s.unit, s]));
  if (byUnit.get(unit)?.required) return true;
  return dependentsOf(services, [unit]).some((dep) => byUnit.get(dep)?.required);
}

/** True when disabling unit (along with its dependents) would leave no service enabled. */
export function wouldDisableAll(
  services: readonly StackManifestService[],
  disabled: ReadonlySet<string>,
  unit: string,
): boolean {
  if (services.length === 0) return false;
  const next = new Set(disabled);
  next.add(unit);
  for (const dep of dependentsOf(services, [unit])) next.add(dep);
  return next.size >= services.length;
}

/**
 * Applies a checkbox toggle to a disabled-services set, keeping `needs`
 * consistent, locking required services and keeping at least one service on.
 */
export function toggleServiceChoice(
  services: readonly StackManifestService[],
  disabled: ReadonlySet<string>,
  unit: string,
  checked: boolean,
): { disabled: Set<string>; cascaded: string[] } {
  const next = new Set(disabled);
  if (!checked) {
    if (isRequiredService(services, unit) || wouldDisableAll(services, disabled, unit)) {
      return { disabled: next, cascaded: [] };
    }
    const deps = dependentsOf(services, [unit]).filter((d) => !next.has(d));
    next.add(unit);
    for (const d of deps) next.add(d);
    return { disabled: next, cascaded: deps };
  }
  const needs = needsOf(services, [unit]).filter((n) => next.has(n));
  next.delete(unit);
  for (const n of needs) next.delete(n);
  return { disabled: next, cascaded: needs };
}

/** The section hint after a service toggle cascaded to other services. */
export function serviceToggleHint(
  services: readonly StackManifestService[],
  targetUnit: string,
  checked: boolean,
  cascaded: readonly string[],
  stackName?: string,
): string {
  if (cascaded.length === 0) return "";
  const byUnit = new Map(services.map((s) => [s.unit, s]));
  const nameOf = (u: string) => serviceDisplayName(byUnit.get(u) ?? { unit: u }, stackName);
  const target = nameOf(targetUnit);
  const names = joinNames(cascaded.map(nameOf));
  const plural = cascaded.length > 1;
  if (!checked) {
    return `${names} ${plural ? "are off too: they need" : "is off too: it needs"} ${target}.`;
  }
  return `${names} ${plural ? "are on too:" : "is on too:"} ${target} needs ${plural ? "them" : "it"}.`;
}

// ---- grants ----

const discoveryProtocols: Record<string, string> = {
  ssdp: "SSDP (DLNA, UPnP) searches and announcements",
  wsd: "WS-Discovery (Windows network) searches and announcements",
  gdm: "Plex GDM searches",
};

const modeWord = (readOnly: boolean | undefined) => (readOnly ? "read-only" : "read-write");

/** True when declining this grant may keep the stack from starting. */
export function grantMayFail(g: Pick<StackGrant, "kind" | "may_fail">): boolean {
  return g.may_fail ?? (g.kind === "storage" || g.kind === "gpu" || g.kind === "containers");
}

/** True when changing this grant after install applies at the next restart rather than live. */
export function grantRequiresRestart(g: Pick<StackGrant, "kind" | "requires_restart">): boolean {
  return g.requires_restart ?? (g.kind === "storage" || g.kind === "gpu" || g.kind === "containers" || g.kind === "api");
}

/**
 * Every grant of a stack revision with its stable key, may_fail and
 * requires_restart flags. Uses the daemon's list when present and derives the
 * same keys from the manifest otherwise (for tests and the demo host).
 */
export function revisionGrants(rev: StackRevision | undefined): StackGrant[] {
  if (!rev) return [];
  if (rev.grants && rev.grants.length > 0) return rev.grants;
  const m = rev.manifest;
  if (!m) return [];
  const out: StackGrant[] = [];
  for (const r of m.routes ?? []) {
    out.push({ key: `route:${r.host}`, kind: "route", detail: r.host, ...(r.reason ? { reason: r.reason } : {}) });
  }
  for (const s of m.storage ?? []) {
    out.push({
      key: `storage:${s.host_path}`,
      kind: "storage",
      detail: `${s.host_path} at ${s.mount}, ${modeWord(s.read_only)}`,
      may_fail: true,
      requires_restart: true,
    });
  }
  for (const v of m.variables ?? []) {
    if (v.kind !== "path") continue;
    const detail =
      v.default !== undefined
        ? `${v.name}: ${v.default} (default) at ${v.mount}, ${modeWord(v.read_only)}`
        : `${v.name} at ${v.mount}, ${modeWord(v.read_only)}`;
    out.push({ key: `storage:${v.name}`, kind: "storage", detail, may_fail: true, requires_restart: true });
  }
  if (m.gpu) {
    out.push({ key: "gpu", kind: "gpu", detail: "/dev/dri", may_fail: true, requires_restart: true });
  }
  for (const e of m.egress ?? []) {
    const proto = e.proto || "tcp";
    out.push({
      key: `egress:${e.to}:${e.port}/${proto}`,
      kind: "egress",
      detail: `${addressWords(e.to)} port ${e.port}/${proto}`,
      ...(e.reason ? { reason: e.reason } : {}),
    });
  }
  for (const p of m.ports ?? []) {
    const proto = p.proto || "tcp";
    out.push({
      key: `port:${p.port}/${proto}`,
      kind: "port",
      detail: `host port ${p.port}/${proto} from ${(p.from ?? []).map(addressWords).join(", ")} to stack port ${p.to ?? p.port}`,
      ...(p.reason ? { reason: p.reason } : {}),
    });
  }
  for (const d of m.discovery ?? []) {
    const key = d.protocol ? `discovery:${d.protocol}` : `discovery:${d.port}`;
    const p = d.protocol ? discoveryProtocols[d.protocol] : undefined;
    out.push({
      key,
      kind: "discovery",
      detail: p ? `${p} between the LAN and the stack` : `UDP broadcasts on port ${d.port} between the LAN and the stack`,
      ...(d.reason ? { reason: d.reason } : {}),
    });
  }
  for (const a of m.announce ?? []) {
    const key = a.name ? `announce:${a.type}:${a.name}` : `announce:${a.type}`;
    const name = a.name?.startsWith("$")
      ? `the value of ${a.name.slice(1)} (the host's name when empty)`
      : a.name
        ? JSON.stringify(a.name)
        : "the stack's name";
    let detail = `${name} as ${a.type}`;
    if (a.port) detail += ` on host port ${a.port}`;
    if (a.txt?.length) detail += ` (${a.txt.join(", ")})`;
    out.push({ key, kind: "announce", detail: `${detail} on the LAN`, ...(a.reason ? { reason: a.reason } : {}) });
  }
  if (m.containers) {
    out.push({
      key: "containers",
      kind: "containers",
      detail: "podman (system calls bpf, add_key, keyctl)",
      may_fail: true,
      requires_restart: true,
    });
  }
  for (const scope of m.api ?? []) {
    out.push({ key: `api:${scope}`, kind: "api", detail: scope, requires_restart: true });
  }
  return out;
}

const mayFailWord: Record<string, string> = { storage: "storage", gpu: "the GPU", containers: "containers" };

/** Section hint when one or more storage, GPU or containers grants are declined. */
export function mayFailHint(declined: readonly StackGrant[], withRollback = true): string {
  const kinds: string[] = [];
  for (const g of declined) {
    if (!grantMayFail(g)) continue;
    const w = mayFailWord[g.kind] ?? g.kind;
    if (!kinds.includes(w)) kinds.push(w);
  }
  if (kinds.length === 0) return "";
  const base = `Without ${joinNames(kinds)}, the stack may not start.`;
  return withRollback ? `${base} A failed start rolls back.` : base;
}

/**
 * Whether a stack's variables are ready once `declinedKeys` are applied: a
 * required path variable whose storage grant is declined needs no value.
 */
export function variablesReadyWithDeclined(s: Stack, declinedKeys: ReadonlySet<string>): boolean {
  if (s.variables_key_mismatch || s.variables_error) return false;
  if (s.variables_ready) return true;
  if (declinedKeys.size === 0) return false;
  const missing = missingVariables(s, declinedKeys);
  if (missing.length > 0) return false;
  return (s.variables ?? []).some(
    (v) => v.kind === "path" && v.required && v.source === "unset" && declinedKeys.has(`storage:${v.name}`),
  );
}
