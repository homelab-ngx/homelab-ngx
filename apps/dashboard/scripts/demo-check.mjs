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
  const copies = page.getByRole("button", { name: "Copies", exact: true }).first();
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

const settingsPages = pages.filter((at) => at.startsWith("/settings"));
const MIN_BUTTON_HEIGHT = 24;

// Settings routes at desktop and phone: no sideways page scroll, every visible
// button is at least a 24px touch target, and section headings share one
// computed size and weight. Returns the headings seen on this route.
async function checkSettingsLayout(page, label) {
  const result = await page.evaluate((minHeight) => {
    const visible = (el) => {
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    };
    const short = [...document.querySelectorAll("main .btn, main .btn-sm")]
      .filter(visible)
      .map((el) => {
        const r = el.getBoundingClientRect();
        const text = (el.getAttribute("aria-label") || el.textContent || "button").trim().replace(/\s+/g, " ").slice(0, 40);
        return { text, height: Math.round(r.height * 10) / 10 };
      })
      .filter((b) => b.height < minHeight)
      .map((b) => `${b.text}: ${b.height}px`);
    const headings = [...document.querySelectorAll("main h2:not([class*=\"text-core\"])")]
      .filter(visible)
      .map((el) => ({
        text: (el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40),
        size: parseFloat(getComputedStyle(el).fontSize),
        weight: getComputedStyle(el).fontWeight,
      }));
    const root = document.documentElement;
    return { overflow: root.scrollWidth - root.clientWidth, short, headings };
  }, MIN_BUTTON_HEIGHT);
  assert.ok(result.overflow <= 1, `${label}: horizontal overflow ${result.overflow}px`);
  assert.deepEqual(result.short, [], `${label}: buttons shorter than ${MIN_BUTTON_HEIGHT}px`);
  for (const h of result.headings) {
    assert.equal(h.weight, "600", `${label}: heading "${h.text}" weight ${h.weight}`);
  }
  const sizes = [...new Set(result.headings.map((h) => h.size))];
  assert.ok(sizes.length <= 1, `${label}: settings section headings differ in size: ${sizes.join(", ")}px`);
  return result.headings;
}

const stop = await serveDemo();
const browser = await chromium.launch();
const problems = [];
const headingSamples = { desktop: [], mobile: [] };
try {
  let at = "";
  const watch = (page) => {
    page.on("console", (m) => m.type() === "error" && problems.push(`${at}: console: ${m.text()}`));
    page.on("pageerror", (e) => problems.push(`${at}: ${e.message}`));
    page.on("requestfailed", (r) => problems.push(`${at}: request failed: ${r.url()}`));
    page.on("response", (r) => r.status() >= 400 && problems.push(`${at}: HTTP ${r.status()} ${r.url()}`));
  };
  const page = await browser.newPage({ viewport: { width: 1366, height: 768 } });
  watch(page);
  for (at of pages) {
    await page.goto(DEMO_URL + at);
    await page.waitForLoadState("networkidle");
    // Long enough for the first poll and the first live sample.
    await page.waitForTimeout(2500);
    const text = (await page.locator("main, body").first().innerText()).trim();
    if (text.length < 40) problems.push(`${at}: the page is empty`);
    if (await page.getByText("This is a demo with sample data").count()) problems.push(`${at}: the demo notice is showing`);
    if (at === "/storage") await checkHelp(page);
    if (settingsPages.includes(at)) {
      const headings = await checkSettingsLayout(page, `1366 ${at}`);
      headingSamples.desktop.push(...headings.map((h) => ({ ...h, at })));
    }
    console.log(`${at}: ${text.length} characters`);
  }

  const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
  watch(mobile);
  for (at of settingsPages) {
    await mobile.goto(DEMO_URL + at);
    await mobile.waitForLoadState("networkidle");
    await mobile.waitForTimeout(400);
    const headings = await checkSettingsLayout(mobile, `390 ${at}`);
    headingSamples.mobile.push(...headings.map((h) => ({ ...h, at })));
  }
  console.log(`390: ${settingsPages.length} settings pages checked`);
} finally {
  await browser.close();
  stop();
}
for (const [label, samples] of Object.entries(headingSamples)) {
  const sizes = [...new Set(samples.map((h) => h.size))];
  assert.ok(sizes.length <= 1, `${label} settings section headings differ across routes: ${sizes.join(", ")}px`);
  console.log(`${label} settings headings: ${sizes[0] ?? "none"} at weight 600`);
}
if (problems.length) {
  console.error(problems.join("\n"));
  process.exit(1);
}
console.log(`demo-check: ${pages.length} pages, no errors`);
