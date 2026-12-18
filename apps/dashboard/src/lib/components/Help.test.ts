import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { createRawSnippet, tick } from "svelte";
import { afterEach, expect, it } from "vitest";
import { help, toggleHelp } from "../help.svelte.ts";
import Disclosure from "./Disclosure.svelte";
import Help from "./Help.svelte";

// jsdom applies the browser's hidden popover stylesheet but has no top layer.
// Check mounting and ARIA here. The browser check covers visibility and geometry.
const tooltip = () => screen.queryByRole("tooltip", { hidden: true });
const children = createRawSnippet(() => ({ render: () => "<span>Explanation</span>" }));

afterEach(() => {
  cleanup();
  help.enabled = false;
  help.active = null;
  localStorage.removeItem("homelab-help");
});

it("opens only the active label and dismisses its tooltip without moving focus", async () => {
  render(Help, { props: { label: "First", children } });
  render(Help, { props: { label: "Second", children } });
  const first = screen.getByRole("button", { name: "First" });
  const second = screen.getByRole("button", { name: "Second" });
  await fireEvent.pointerEnter(first, { pointerType: "mouse" });
  expect(tooltip()).toBeNull();

  toggleHelp();
  await tick();
  expect(tooltip()).toBeNull();
  await fireEvent.pointerEnter(first, { pointerType: "mouse" });
  const tip = tooltip()!;
  expect(tip.getAttribute("popover")).toBe("manual");
  expect(first.getAttribute("aria-describedby")).toBe(tip.id);

  second.focus();
  await tick();
  expect(first.hasAttribute("aria-describedby")).toBe(false);
  expect(second.getAttribute("aria-describedby")).toBe(tooltip()?.id);
  await fireEvent.keyDown(second, { key: "Escape" });
  expect(tooltip()).toBeNull();
  expect(document.activeElement).toBe(second);
  toggleHelp();
  toggleHelp();
  await tick();
  expect(tooltip()).toBeTruthy();
  toggleHelp();
  await tick();
  expect(tooltip()).toBeNull();
});

it("handles taps and outside dismissal without toggling the disclosure", async () => {
  render(Disclosure, { props: { label: "Options", help: children, children } });
  const button = screen.getByRole("button", { name: "Help for Options" });
  const details = button.closest("details")!;
  toggleHelp();
  await fireEvent.pointerEnter(button, { pointerType: "touch" });
  expect(tooltip()).toBeNull();
  await fireEvent.click(button);
  expect(tooltip()).toBeTruthy();
  expect(details.open).toBe(false);
  await fireEvent.pointerDown(document.body);
  expect(tooltip()).toBeNull();
  toggleHelp();
  await fireEvent.click(button);
  expect(tooltip()).toBeTruthy();
  await fireEvent.click(button);
  expect(tooltip()).toBeNull();
});
