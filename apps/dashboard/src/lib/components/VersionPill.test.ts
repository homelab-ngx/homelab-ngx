import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { tick } from "svelte";
import { afterEach, expect, it } from "vitest";
import { help } from "../help.svelte.ts";
import VersionPill from "./VersionPill.svelte";

// jsdom has no top layer, so an open popover still counts as hidden.
const tooltip = () => screen.queryByRole("tooltip", { hidden: true });
const facts = () =>
  Object.fromEntries([...tooltip()!.querySelectorAll("dt")].map((dt) => [dt.textContent, dt.nextElementSibling?.textContent]));
const sixDaysAgo = () => Math.floor(Date.now() / 1000) - 6 * 86400;

afterEach(() => {
  cleanup();
  help.active = null;
});

it("opens on hover with the Help switch off and lists the host's facts", async () => {
  render(VersionPill, { props: { version: "0.7.20", bootedAt: sixDaysAgo() } });
  const pill = screen.getByRole("button", { name: "Live Extension 0.7.20" });
  expect(help.enabled).toBe(false);
  expect(tooltip()).toBeNull();
  await fireEvent.pointerEnter(pill, { pointerType: "mouse" });
  expect(tooltip()!.textContent).toContain("homelab-ngx");
  expect(facts()).toEqual({ "Live Extension": "0.7.20", Dashboard: __DASHBOARD_BUILD__, Uptime: expect.stringContaining("6") });
  expect(pill.getAttribute("aria-describedby")).toBe(tooltip()!.id);
});

it("opens on keyboard focus, and Escape closes only the tooltip", async () => {
  render(VersionPill, { props: { version: "0.7.20" } });
  const pill = screen.getByRole("button");
  pill.focus();
  await tick();
  expect(Object.keys(facts())).toEqual(["Live Extension", "Dashboard"]);
  let reachedPage = false;
  const onPage = () => (reachedPage = true);
  window.addEventListener("keydown", onPage);
  await fireEvent.keyDown(pill, { key: "Escape" });
  window.removeEventListener("keydown", onPage);
  expect(tooltip()).toBeNull();
  expect(reachedPage).toBe(false);
  expect(document.activeElement).toBe(pill);
});

it("opens on a tap and closes on a tap outside", async () => {
  render(VersionPill, { props: { version: "0.7.20" } });
  const pill = screen.getByRole("button");
  await fireEvent.pointerEnter(pill, { pointerType: "touch" });
  expect(tooltip()).toBeNull();
  await fireEvent.click(pill);
  expect(tooltip()).toBeTruthy();
  await fireEvent.pointerDown(document.body);
  expect(tooltip()).toBeNull();
});
