/**
 * Display, source and wizard preselection helpers for the Add stack
 * Marketplace view and the Marketplaces dialog. Pure data transforms only;
 * components own the prose.
 */
import { DEMO, type MarketplaceSearchApp, type Schema } from "./api/client.ts";
import { gitSource } from "./stacks.ts";

export type MarketplaceAppState = "available" | "added" | "installed" | "needs_update";

/** Stable row key for one marketplace app entry. */
export function marketplaceAppKey(app: Pick<MarketplaceSearchApp, "source" | "unit">): string {
  return `${app.source}\0${app.unit}`;
}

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

/** Safe https repository web URL for GitHub and git+https:// sources; null otherwise. */
export function repoHref(source: string): string | null {
  const gh = githubRepoHref(source);
  if (gh) return gh;
  if (source.startsWith("git+https://")) {
    try {
      const u = new URL(source.slice(4));
      if (u.protocol !== "https:" || u.username || u.password || !u.hostname) return null;
      const p = u.pathname.replace(/\/+$/, "").replace(/\.git$/i, "");
      return `${u.origin}${p}`;
    } catch {
      return null;
    }
  }
  return null;
}

/** Hostname for an app's https upstream link, without a leading www.; null when invalid or not https. */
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

/** Row state derived from readability and whether the app's stack is already on this host. */
export function marketplaceAppState(a: Pick<MarketplaceSearchApp, "readable" | "installed">): MarketplaceAppState {
  if (!a.readable) return "needs_update";
  if (a.installed?.approved) return "installed";
  if (a.installed) return "added";
  return "available";
}

/**
 * Main service units to pre-disable in the wizard's Services step when a user
 * picked one app from a multi-service stack. Keeps the picked app, required
 * services, support services (those with no description in the manifest), and
 * their transitive dependencies on, and disables the other apps.
 */
export function preselectedDisabled(
  services: readonly Pick<Schema<"StackServiceVerdict">, "unit" | "needs" | "lock_reason">[],
  manifestServices: readonly Pick<Schema<"StackManifestService">, "unit" | "description">[],
  pickedUnit: string | null | undefined,
): string[] {
  if (!pickedUnit || services.length <= 1) return [];
  const byUnit = new Map(services.map((s) => [s.unit, s]));
  if (!byUnit.has(pickedUnit)) return [];

  const described = new Set(manifestServices.filter((s) => Boolean(s.description?.trim())).map((s) => s.unit));
  const keepOn = new Set<string>([pickedUnit]);
  for (const svc of services) {
    if (svc.lock_reason === "required") keepOn.add(svc.unit);
    if (described.size > 0 && !described.has(svc.unit)) keepOn.add(svc.unit);
  }
  const queue = [...keepOn];
  while (queue.length > 0) {
    const u = queue.pop()!;
    for (const dep of byUnit.get(u)?.needs ?? []) {
      if (byUnit.has(dep) && !keepOn.has(dep)) {
        keepOn.add(dep);
        queue.push(dep);
      }
    }
  }
  const disabled = services.filter((s) => !keepOn.has(s.unit)).map((s) => s.unit);
  return disabled.length >= services.length ? [] : disabled;
}

/** Normalizes a marketplace repository URL or flake reference into a daemon source; null when invalid. */
export function marketplaceAddSource(input: string): string | null {
  const s = input.trim().replace(/\/+$/, "");
  if (!s) return null;
  if (/^github:[\w.-]+\/[\w.-]+(\/[\w./-]+)?$/.test(s)) return s;
  if (/^git\+(?:https|ssh):\/\/[\w.@:/~-]+(?:\?ref=[\w./-]+)?$/.test(s)) return s;
  return gitSource(s, "");
}
