/**
 * Bundled stack and service icons for the demo build, so the demo shows icons
 * with no network access. Only imported from src/demo/index.ts; excluded from
 * the normal production build.
 *
 * Source: https://github.com/homarr-labs/dashboard-icons (Apache-2.0)
 * Commit: a3b1928ca23eb004d33577c7473474aeb0d58bef (svg/<slug>.svg)
 * Product names and marks belong to their respective projects.
 */
const modules = import.meta.glob<string>("./icons/*.svg", {
  eager: true,
  import: "default",
});

const icons = new Map<string, string>(
  Object.entries(modules).map(([path, url]) => [
    path.replace(/^\.\/icons\/|\.svg$/g, ""),
    url,
  ]),
);

/** Asset URL for a bundled demo icon slug, or undefined when not bundled. */
export function demoIconUrl(slug: string): string | undefined {
  return icons.get(slug);
}
