// Loads every page of the built demo in a browser and fails on a console
// error, a failed request or an API answer the page did not expect. Run it
// through `make demo-check`.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";
import { DEMO_URL, serveDemo } from "./demo-server.mjs";

const pages = [
  "/", "/?updated=0.2.5&from=0.2.2", "/stacks", "/stacks/photos", "/stacks/home", "/stacks/photos/configuration", "/stacks/photos/logs",
  "/stacks/photos/history", "/stacks/photos/access", "/stacks/add", "/routes", "/storage", "/storage/browse", "/storage/browse?path=/media",
  "/backups", "/backups/1", "/backups/destinations/1", "/jobs",
  "/backups/destinations/1?server=00000000-0000-4000-8000-000000000001",
  "/backups/destinations/1?server=00000000-0000-4000-8000-000000000001&stack=photos",
  "/settings", "/settings/proxy-rules", "/settings/domain", "/settings/vpn", "/settings/lan",
  "/settings/system", "/settings/performance", "/settings/updates", "/settings/logs",
  "/settings/notifications", "/settings/security",
  "/?installer",
];

// jsdom cannot verify top-layer positioning or table layout. Exercise a
// clipped card and a table header in the built app, including direct handoff.
async function checkHelp(page) {
  const copies = page.getByRole("button", { name: "Default Copies" }).first();
  const profile = page.getByRole("button", { name: "Profile", exact: true }).first();
  const tooltip = page.getByRole("tooltip");
  const layout = () => Promise.all([copies.boundingBox(), profile.boundingBox()]);
  const before = await layout();
  await page.keyboard.press("F1");
  await copies.hover();
  await tooltip.waitFor();
  assert.deepEqual(await layout(), before);
  await profile.focus();
  await tooltip.waitFor();
  assert.equal(await profile.getAttribute("aria-describedby"), await tooltip.getAttribute("id"));
  assert.deepEqual(await layout(), before);
  await page.keyboard.press("Escape");
  await tooltip.waitFor({ state: "hidden" });
  await page.keyboard.press("F1");
}

const stop = await serveDemo();
const browser = await chromium.launch();
const problems = [];
try {
  const page = await browser.newPage({ viewport: { width: 1366, height: 768 } });
  let at = "";
  page.on("console", (m) => m.type() === "error" && problems.push(`${at}: console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`${at}: ${e.message}`));
  page.on("requestfailed", (r) => problems.push(`${at}: request failed: ${r.url()}`));
  page.on("response", (r) => r.status() >= 400 && problems.push(`${at}: HTTP ${r.status()} ${r.url()}`));
  for (at of pages) {
    await page.goto(DEMO_URL + at);
    await page.waitForLoadState("networkidle");
    // Long enough for the first poll and the first live sample.
    await page.waitForTimeout(2500);
    const text = (await page.locator("main, body").first().innerText()).trim();
    if (text.length < 40) problems.push(`${at}: the page is empty`);
    if (await page.getByText("This is a demo with sample data").count()) problems.push(`${at}: the demo notice is showing`);
    if (at === "/storage") await checkHelp(page);
    console.log(`${at}: ${text.length} characters`);
  }
} finally {
  await browser.close();
  stop();
}
if (problems.length) {
  console.error(problems.join("\n"));
  process.exit(1);
}
console.log(`demo-check: ${pages.length} pages, no errors`);
