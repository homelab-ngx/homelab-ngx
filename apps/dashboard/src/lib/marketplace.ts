/**
 * Display and source helpers for the Add stack Marketplace view and the
 * Marketplaces dialog. Pure data transforms only; components own the prose.
 */
import { DEMO, type MarketplaceSearchService, type MarketplaceSearchStack } from "./api/client.ts";
import { stripServiceSuffix } from "./stack-wizard.ts";
import { gitSource } from "./stacks.ts";

export type MarketplaceStackState = "available" | "added" | "installed" | "needs_update";

/** Daemon icon path for a marketplace dashboard-icons slug; absent in demo so letter tiles draw without 404s. */
export function marketplaceIcon(slug: string | undefined): string | undefined {
  if (!slug || DEMO) return undefined;
  return `/api/marketplaces-icon/${encodeURIComponent(slug)}`;
}

/** Short display label for a stack or marketplace source (owner/repo or host/path). */
export function marketplaceSourceLabel(source: string): string {
  if (source.startsWith("github:")) {
    const [owner, repo] = source.slice(7).split("/");
    return owner && repo ? `${owner}/${repo}` : source.slice(7);
  }
  if (source.startsWith("git+")) {
    try {
      const u = new URL(source.slice(4));
      const p = u.pathname.replace(/\/+$/, "").replace(/\.git$/i, "");
      if (u.host) return `${u.host}${p}`;
      if (p) return p;
    } catch {
      return source;
    }
  }
  return source;
}

/** Converts a marketplace stack source into URL and branch inputs for the Git repository form. */
export function marketplaceSourceGitUrl(source: string): { url: string; branch: string } {
  if (source.startsWith("github:")) {
    const [owner, repo, ...ref] = source.slice(7).split("/");
    if (owner && repo) {
      return { url: `https://github.com/${owner}/${repo}`, branch: ref.join("/") };
    }
  }
  const raw = source.startsWith("git+") ? source.slice(4) : source;
  const [base = "", query = ""] = raw.split("?");
  const branch = new URLSearchParams(query).get("ref") ?? "";
  return { url: base, branch };
}

/** GitHub repository web URL for GitHub sources; null for non-GitHub sources. */
export function githubRepoHref(source: string): string | null {
  if (source.startsWith("github:")) {
    const [owner, repo] = source.slice(7).split("/");
    return owner && repo ? `https://github.com/${owner}/${repo}` : null;
  }
  const m = source.match(/^git\+https:\/\/github\.com\/([\w.-]+)\/([\w.-]+?)(?:\.git)?(?:\/|\?|$)/i);
  return m ? `https://github.com/${m[1]}/${m[2]}` : null;
}

/** Hostname for a service's https upstream link, without a leading www.; null when invalid or not https. */
export function upstreamHost(url: string | undefined): string | null {
  if (!url) return null;
  try {
    const u = new URL(url);
    if (u.protocol !== "https:" || u.username || u.password || !u.hostname) return null;
    return u.hostname.replace(/^www\./, "");
  } catch {
    return null;
  }
}

/** Display label for a service listed in a marketplace result. */
export function marketplaceServiceLabel(svc: Pick<MarketplaceSearchService, "unit" | "label">): string {
  return svc.label || stripServiceSuffix(svc.unit);
}

/** Row state derived from readability and whether the source is already on this host. */
export function marketplaceStackState(s: Pick<MarketplaceSearchStack, "readable" | "installed">): MarketplaceStackState {
  if (!s.readable) return "needs_update";
  if (s.installed?.approved) return "installed";
  if (s.installed) return "added";
  return "available";
}

/** Matched service sub-rows for a query; a stack matched only by name or description shows all its services. */
export function shownServices(
  stack: Pick<MarketplaceSearchStack, "services">,
  hasQuery: boolean,
): { shown: MarketplaceSearchService[]; hiddenCount: number } {
  if (!hasQuery) return { shown: [], hiddenCount: 0 };
  const matched = stack.services.filter((s) => s.matched);
  if (matched.length === 0) return { shown: stack.services, hiddenCount: 0 };
  return { shown: matched, hiddenCount: stack.services.length - matched.length };
}

/** Normalizes a marketplace repository URL or flake reference into a daemon source; null when invalid. */
export function marketplaceAddSource(input: string): string | null {
  const s = input.trim().replace(/\/+$/, "");
  if (!s) return null;
  if (/^github:[\w.-]+\/[\w.-]+(\/[\w./-]+)?$/.test(s)) return s;
  if (/^git\+(?:https|ssh):\/\/[\w.@:/~-]+(?:\?ref=[\w./-]+)?$/.test(s)) return s;
  return gitSource(s, "");
}
