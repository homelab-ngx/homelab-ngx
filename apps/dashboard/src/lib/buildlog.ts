/** Reading a stack attempt's log: a build's lines start with its package's name and "> ". */

const LINE = /^([^\s>]+)> ?(.*)$/;
const FAILED = /(?:builder for|Cannot build) '\/nix\/store\/[0-9a-z]{32}-([^']+?)\.drv'/;

/** The packages that have output in the log, in the order they first spoke. */
export function logPackages(log: string): string[] {
  const seen = new Set<string>();
  for (const l of log.split("\n")) {
    const m = LINE.exec(l);
    if (m) seen.add(m[1]!);
  }
  return [...seen];
}

/** One package's lines without its name, or the whole log for "". */
export function logOf(log: string, pkg: string): string {
  if (!pkg) return log;
  const out: string[] = [];
  for (const l of log.split("\n")) {
    const m = LINE.exec(l);
    if (m && m[1] === pkg) out.push(m[2]!);
  }
  return out.join("\n");
}

/** The package nix says failed to build, if it has output in the log; "" otherwise. */
export function failedPackage(log: string): string {
  const name = FAILED.exec(log)?.[1] ?? "";
  return name && logPackages(log).includes(name) ? name : "";
}

/** A nix build phase as a word: buildPhase is build. */
export const phaseLabel = (phase: string) => phase.replace(/Phase$/, "");

/** How many packages the log says nix built and fetched. */
export function logTotals(log: string): { built: number; fetched: number } {
  let built = 0;
  let fetched = 0;
  for (const l of log.split("\n")) {
    if (l.startsWith("building '/nix/store/")) built++;
    else if (l.startsWith("copying path '/nix/store/")) fetched++;
  }
  return { built, fetched };
}
