import {
  api,
  call,
  type Finding,
  type SecurityAudit,
  type SecurityAuditItem,
} from "#lib/api/client.ts";
import type { Tone } from "#lib/components/Pill.svelte";
import { keys } from "#lib/api/sync.ts";

export const securityKeys = keys.security;

export const fetchAudits = () =>
  call<SecurityAuditItem[]>(api.GET("/security/audits"));
export const fetchAudit = (id: number) =>
  call<SecurityAudit>(
    api.GET("/security/audits/{id}", { params: { path: { id } } }),
  );

export const SEVERITY: Record<Finding["severity"], Tone> = {
  critical: "bad",
  high: "bad",
  medium: "warn",
  low: "info",
  info: "idle",
};

export const POSTURE: Record<
  NonNullable<SecurityAuditItem["posture"]>,
  Tone
> = {
  good: "ok",
  fair: "info",
  weak: "warn",
  poor: "bad",
};

export const RESULT: Record<
  SecurityAuditItem["result"],
  { tone: Tone; label: string }
> = {
  running: { tone: "running", label: "running" },
  done: { tone: "ok", label: "done" },
  partial: { tone: "warn", label: "partial" },
  failed: { tone: "bad", label: "failed" },
};

export type CountedSeverity = "critical" | "high" | "medium" | "low";

/** The count of findings at each severity, most severe first, without the empty ones. */
export function severityCounts(c: SecurityAuditItem["counts"]): { severity: CountedSeverity; count: number }[] {
  return (["critical", "high", "medium", "low"] as const).filter((k) => c[k] > 0).map((k) => ({ severity: k, count: c[k] }));
}

/** What an audit cost: dollars charged, else the plan's allowance spent in dollars, else tokens; none when nothing was counted. */
export function auditCost(u: SecurityAuditItem["usage"]): { kind: "charged" | "allowance" | "tokens" | "none"; amount: number } {
  if (u.cost) return { kind: "charged", amount: u.cost };
  if (u.allowance) return { kind: "allowance", amount: u.allowance };
  const tokens = u.input_tokens + u.output_tokens;
  return tokens ? { kind: "tokens", amount: tokens } : { kind: "none", amount: 0 };
}

/** Every finding of an audit by id. */
export function findingsById(a: SecurityAudit): Map<string, Finding> {
  return new Map(a.chunks.flatMap((c) => c.findings).map((f) => [f.id, f]));
}
