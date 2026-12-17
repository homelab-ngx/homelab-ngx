/**
 * Display helpers for the Add stack Marketplace view
 * and the Marketplaces dialog. Pure data transforms only; components own the
 * prose. A source is the daemon's to read: its parts come with it.
 */
import { DEMO, demoIcon, type MarketplaceSearchApp } from "./api/client.ts";

/** Stable row key for one marketplace app entry. */
export function marketplaceAppKey(app: Pick<MarketplaceSearchApp, "source" | "unit">): string {
  return `${app.source}\0${app.unit}`;
}

/**
 * Icon address for a search result's icon name (a dashboard-icons slug, or
 * url.<hash> for an icon the daemon fetched). In demo mode, resolves bundled icons.
 */
export function marketplaceIcon(name: string | undefined): string | undefined {
  if (!name) return undefined;
  return DEMO ? demoIcon(name) : `/api/marketplaces-icon/${encodeURIComponent(name)}`;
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

