/** Pure logic for host-owned reverse proxy routes. */
import type { Schema, Stack } from "./api/client.ts";
import { inZone, isDashboardTarget, isSigninLabel, type HostSettings } from "./host.ts";
import { stackTitle } from "./stacks.ts";

export type HostRoute = Schema<"HostRoute">;
export type HostRouteAdd = Schema<"HostRouteAdd">;
export type HostRouteUpdate = Schema<"HostRouteUpdate">;
export type HostRouteSuggestion = HostRoute["suggestion"];

const LABEL_RE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const MAX_BODY_RE = /^[1-9][0-9]{0,5}(KB|MB|GB)$/;

export interface StackRouteChoice {
  name: string;
  title: string;
  ports: number[];
}

/** Unique sorted TCP ports opened by a stack's approved route grants. */
export function stackRoutePorts(stack: Pick<Stack, "approved">): number[] {
  const ports = new Set<number>();
  for (const g of stack.approved?.grants ?? []) {
    if (g.kind !== "route") continue;
    const raw = g.fields.find((f) => f.name === "port")?.value;
    const port = Number(raw);
    if (Number.isInteger(port) && port >= 1 && port <= 65535) ports.add(port);
  }
  return [...ports].sort((a, b) => a - b);
}

/** Installed stacks that expose at least one approved route grant port. */
export function routeStackChoices(stacks: readonly Stack[] | undefined): StackRouteChoice[] {
  const out: StackRouteChoice[] = [];
  for (const s of stacks ?? []) {
    const ports = stackRoutePorts(s);
    if (ports.length === 0) continue;
    out.push({ name: s.name, title: stackTitle(s), ports });
  }
  return out.sort((a, b) => a.title.localeCompare(b.title) || a.name.localeCompare(b.name));
}

/** Full https:// URLs of every host route targeting stackName. */
export function hostRouteLinks(routes: readonly HostRoute[] | undefined, stackName: string): string[] {
  return (routes ?? [])
    .filter((r) => r.stack === stackName)
    .map((r) => `https://${r.host}`);
}

/** Whether a route on domain can be published through the Cloudflare tunnel. */
export function canPublishOnDomain(
  domain: string,
  tunnel: Pick<HostSettings["tunnel"], "credentials_set" | "zone"> | undefined,
): boolean {
  if (!tunnel?.credentials_set) return false;
  if (!tunnel.zone) return true;
  return inZone(domain, tunnel.zone);
}

/** Whether changing or removing a host route requires restarting its stack so apps read the new HOMELAB_URL_* value. */
export function routeChangeNeedsRestart(
  prev: Pick<HostRoute, "label" | "domain" | "stack" | "suggestion">,
  next: Pick<HostRoute, "label" | "domain"> | null,
  stack: Pick<Stack, "running"> | undefined,
): boolean {
  if (!stack?.running) return false;
  if (prev.suggestion !== "suggested") return false;
  if (next === null) return true;
  return prev.label !== next.label || prev.domain !== next.domain;
}

/** Reason why Require sign-in cannot be toggled on for a route, or "". */
export function signinToggleBlocked(
  r: Pick<HostRoute, "id" | "publish" | "require_signin">,
  signin: Pick<HostSettings["signin"], "enabled" | "provider_route_id"> | undefined,
): string {
  if (r.require_signin) return "";
  if (r.publish) return "Turn Publish off first.";
  if (signin?.provider_route_id === r.id) return "This proxy rule is the sign-in provider.";
  if (!signin?.enabled) return "Set up a sign-in provider in Settings first.";
  return "";
}

/** Reason why Publish cannot be toggled on for a route, or "". */
export function publishToggleBlocked(
  r: Pick<HostRoute, "domain" | "publish" | "require_signin">,
  tunnel: Pick<HostSettings["tunnel"], "credentials_set" | "zone"> | undefined,
): string {
  if (r.publish) return "";
  if (r.require_signin) return "Turn Require sign-in off first.";
  if (!tunnel?.credentials_set) return "Connect the Cloudflare tunnel first.";
  if (tunnel.zone && !inZone(r.domain, tunnel.zone)) return `Domain is not in ${tunnel.zone}.`;
  return "";
}

export interface RouteFormDraft {
  label: string;
  domain: string;
  stack: string;
  port: number;
  maxBody: string;
  publish?: boolean;
  tunnelPath?: string;
  tunnel?: Pick<HostSettings["tunnel"], "credentials_set" | "zone"> | undefined;
  requireSignin?: boolean;
  signinBypass?: string;
  signin?: Pick<HostSettings["signin"], "enabled" | "provider_route_id" | "gate_label"> | undefined;
  editId: number | null;
  existing: readonly HostRoute[];
  domains: { domains?: readonly { name: string }[]; dashboard_label: string };
}

/** Validation message for the host route form, or "". */
export function routeFormProblem(d: RouteFormDraft): string {
  const label = (d.label ?? "").trim().toLowerCase();
  const domain = (d.domain ?? "").trim().toLowerCase().replace(/\.$/, "");
  const maxBody = (d.maxBody ?? "").trim();
  const tunnelPath = (d.tunnelPath ?? "").trim();
  const signinBypass = (d.signinBypass ?? "").trim();
  if (!label) return "Enter a label.";
  if (!LABEL_RE.test(label)) return "Use lower-case letters, digits and hyphens.";
  if (!domain) return "Choose a domain.";
  const host = `${label}.${domain}`;
  if (isDashboardTarget(host, d.domains)) return "This name is reserved for the dashboard.";
  if (isSigninLabel(label, d.signin)) return "This label is reserved for sign-in.";
  if (!d.stack) return "Choose a stack.";
  if (!Number.isInteger(d.port) || d.port < 1 || d.port > 65535) return "Choose a port.";
  if (maxBody && !MAX_BODY_RE.test(maxBody)) return "Use a size such as 500MB or 50GB.";
  if (d.publish && d.requireSignin) return "A proxy rule cannot both publish and require sign-in.";
  if (d.publish) {
    if (!d.tunnel?.credentials_set) return "Connect the Cloudflare tunnel first.";
    if (d.tunnel.zone && !inZone(domain, d.tunnel.zone)) return `Domain is not in ${d.tunnel.zone}.`;
    if (tunnelPath) {
      if (/["\n]/.test(tunnelPath)) return "Enter a valid regular expression.";
      try {
        new RegExp(tunnelPath);
      } catch {
        return "Enter a valid regular expression.";
      }
    }
  }
  if (d.requireSignin) {
    if (d.editId !== null && d.signin?.provider_route_id === d.editId) {
      return "This proxy rule is the sign-in provider.";
    }
    if (!d.signin?.enabled) return "Set up a sign-in provider in Settings first.";
    if (signinBypass) {
      if (/["`\r\n\0]/.test(signinBypass)) return "Enter a valid regular expression.";
      try {
        new RegExp(signinBypass);
      } catch {
        return "Enter a valid regular expression.";
      }
    }
  }
  const dup = d.existing.some((r) => r.id !== d.editId && r.label.toLowerCase() === label && r.domain.toLowerCase() === domain);
  if (dup) return "A proxy rule with this name already exists.";
  return "";
}
