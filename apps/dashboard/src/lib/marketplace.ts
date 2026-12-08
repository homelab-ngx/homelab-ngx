/**
 * Display and wizard preselection helpers for the Add stack Marketplace view
 * and the Marketplaces dialog. Pure data transforms only; components own the
 * prose. A source is the daemon's to read: its parts come with it.
 */
import { DEMO, type MarketplaceSearchApp, type Schema } from "./api/client.ts";

/** Stable row key for one marketplace app entry. */
export function marketplaceAppKey(app: Pick<MarketplaceSearchApp, "source" | "unit">): string {
  return `${app.source}\0${app.unit}`;
}

/** Daemon icon path for a marketplace dashboard-icons slug; absent in demo so letter tiles draw without 404s. */
export function marketplaceIcon(slug: string | undefined): string | undefined {
  if (!slug || DEMO) return undefined;
  return `/api/marketplaces-icon/${encodeURIComponent(slug)}`;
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
