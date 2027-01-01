// Serves the built demo (`make demo`) for the scripts here, and stops it.
import { spawn } from "node:child_process";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const dashboard = join(dirname(fileURLToPath(import.meta.url)), "..");
export const DEMO_URL = "http://127.0.0.1:3002";

export async function serveDemo() {
  // A server left on the port would answer for this build with another one.
  if (await fetch(DEMO_URL).then(() => true, () => false)) {
    throw new Error(`something already serves ${DEMO_URL}; stop it first`);
  }
  // Its own process group: npm starts vite, and killing npm alone leaves it.
  const child = spawn("npm", ["run", "preview:demo", "--", "--host", "127.0.0.1"], { cwd: dashboard, stdio: "ignore", detached: true });
  const stop = () => {
    try {
      process.kill(-child.pid);
    } catch {
      // Already gone.
    }
  };
  // A script that fails part way must not leave the server behind either.
  process.on("exit", stop);
  for (let i = 0; i < 60; i++) {
    const up = await fetch(DEMO_URL).then((r) => r.ok, () => false);
    if (up) return stop;
    await new Promise((r) => setTimeout(r, 250));
  }
  stop();
  throw new Error(`the demo did not come up at ${DEMO_URL}; run make demo first`);
}
