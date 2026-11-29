import { describe, expect, it } from "vitest";
import { followEnd } from "./follow.ts";

/** A box 100 high holding content of the given height; jsdom lays nothing out. */
function box(height: number) {
  const fold = document.createElement("details");
  const node = document.createElement("pre");
  fold.append(node);
  let h = height;
  Object.defineProperty(node, "scrollHeight", { get: () => h });
  Object.defineProperty(node, "clientHeight", { get: () => 100 });
  return { node, fold, grow: (to: number) => (h = to) };
}

describe("followEnd", () => {
  it("goes to the end, and again as the output grows", () => {
    const { node, grow } = box(500);
    const stop = followEnd("a")(node) as () => void;
    expect(node.scrollTop).toBe(500);
    stop();
    grow(900);
    followEnd("ab")(node);
    expect(node.scrollTop).toBe(900);
  });

  it("stays put once scrolled up, and follows again from the end", () => {
    const { node, grow } = box(500);
    followEnd("a")(node);
    node.scrollTop = 100;
    node.dispatchEvent(new Event("scroll"));
    grow(900);
    followEnd("ab")(node);
    expect(node.scrollTop).toBe(100);
    node.scrollTop = 790;
    node.dispatchEvent(new Event("scroll"));
    grow(1200);
    followEnd("abc")(node);
    expect(node.scrollTop).toBe(1200);
  });

  it("goes to the end when the fold around it opens", () => {
    const { node, fold, grow } = box(0);
    followEnd("a")(node);
    grow(500);
    fold.dispatchEvent(new Event("toggle"));
    expect(node.scrollTop).toBe(500);
  });
});
