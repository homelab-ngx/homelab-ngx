import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

/**
 * Pages name the answers they want and say what changed. The keys, how
 * often an answer is read again and what a change makes stale are decided
 * in lib/api/sync.ts and nowhere else: these rules keep it so.
 */
const root = join(import.meta.dirname, ".");
const exempt = (path: string) => path.startsWith("lib/api/") || path.startsWith("demo/") || /\.test\.(ts|svelte)$/.test(path) || path.endsWith(".gen.ts");

function sources(dir = ""): string[] {
  return readdirSync(join(root, dir), { withFileTypes: true }).flatMap((e) => {
    const path = dir ? `${dir}/${e.name}` : e.name;
    if (e.isDirectory()) return sources(path);
    return /\.(svelte|ts)$/.test(e.name) && !exempt(path) ? [path] : [];
  });
}

const rules: { name: string; fix: string; breaks: (line: string) => boolean }[] = [
  {
    name: "a query key is spelled out",
    fix: "use a key from `keys` in lib/api/sync.ts, adding it there if it is new",
    breaks: (line) => /\[\s*"daemon"/.test(line),
  },
  {
    name: "a refresh interval is a number",
    fix: "use `poll.live`, `poll.normal` or `poll.slow`, or `pollWhile(...)`",
    breaks: (line) => /refetchInterval\b[^\n]*\b\d[\d_]{2,}\b/.test(line),
  },
  {
    name: "the cache is made stale by hand",
    fix: "call `markStale(client, ...)` with what changed, adding the kind to lib/api/sync.ts if it is new",
    breaks: (line) => /\b(invalidateQueries|refetchQueries)\b/.test(line),
  },
];

describe("data sync rules", () => {
  const files = sources().map((path) => ({ path, lines: readFileSync(join(root, path), "utf8").split("\n") }));
  it("finds the dashboard's sources", () => expect(files.length).toBeGreaterThan(100));
  for (const rule of rules) {
    it(`nowhere outside lib/api: ${rule.name}`, () => {
      const found = files.flatMap((f) => f.lines.flatMap((line, i) => (rule.breaks(line) ? [`${f.path}:${i + 1}`] : [])));
      expect(found, `${rule.fix}`).toEqual([]);
    });
  }
});
