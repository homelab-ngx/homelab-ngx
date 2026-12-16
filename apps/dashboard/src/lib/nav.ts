import { Archive, HardDrive, Layers, LayoutDashboard } from "@lucide/svelte";
import { SECTIONS, settingsGroupFor } from "./settings.ts";

/** The dashboard's top level. */
export interface NavItem {
  label: string;
  href: string;
  icon: typeof LayoutDashboard;
}

export const NAV: NavItem[] = [
  { label: "Overview", href: "/", icon: LayoutDashboard },
  { label: "Stacks", href: "/stacks", icon: Layers },
  { label: "Storage", href: "/storage", icon: HardDrive },
  { label: "Backups", href: "/backups", icon: Archive },
];

/** The sidebar item a path highlights. */
export function current(pathname: string): string {
  if (pathname === "/") return "/";
  if (pathname === "/settings/storage" || pathname.startsWith("/settings/storage/")) return "/storage";
  if (pathname === "/settings/backups" || pathname.startsWith("/settings/backups/")) return "/backups";
  for (const s of SECTIONS) {
    const tile = s.tiles.find((t) => pathname === t.href || pathname.startsWith(`${t.href}/`));
    if (tile) return tile.href;
  }
  return NAV.find((n) => n.href !== "/" && (pathname === n.href || pathname.startsWith(`${n.href}/`)))?.href ?? "";
}

export const activeSettingsGroup = settingsGroupFor;

/** The pages that hold an editor take the whole width: a draft, a stack's source code, and a host file. */
export const wide = (pathname: string) => /^\/(stacks\/(drafts\/[^/]+|[^/]+\/source)|storage\/edit)\/?$/.test(pathname);
