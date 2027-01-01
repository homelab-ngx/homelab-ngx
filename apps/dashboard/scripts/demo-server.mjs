// Serves the built demo (`make demo`) for the scripts here, and stops it.
import { spawn } from "node:child_process";
import { createServer } from "node:net";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const dashboard = join(dirname(fileURLToPath(import.meta.url)), "..");
// A free port for each run: two checkouts may check their demos at once, and a
// server on a shared port would answer for one build with another one.
const port = await new Promise((resolve, reject) => {
  const probe = createServer().on("error", reject);
  probe.listen(0, "127.0.0.1", () => {
    const { port } = probe.address();
    probe.close(() => resolve(port));
  });
});
export const DEMO_URL = `http://127.0.0.1:${port}`;

export async function serveDemo() {
  // Its own process group: npm starts vite, and killing npm alone leaves it.
  const child = spawn("npm", ["run", "preview:demo", "--", "--host", "127.0.0.1", "--port", String(port)], {
    cwd: dashboard,
    stdio: "ignore",
    detached: true,
  });
  const stop = () => {
    try {
      process.kill(-child.pid);
    } catch {
      // Already gone.
    }
  };
  // A script that fails part way must not leave the server behind either.
  process.on("exit", stop);
  for (let i = 0; i < 60 && child.exitCode === null; i++) {
    const up = await fetch(DEMO_URL).then((r) => r.ok, () => false);
    if (up) return stop;
    await new Promise((r) => setTimeout(r, 250));
  }
  stop();
  throw new Error(`the demo did not come up at ${DEMO_URL}; run make demo first`);
}
