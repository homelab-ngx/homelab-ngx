import { cleanup, render } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vitest";
import StatusMark from "./StatusMark.svelte";

afterEach(cleanup);

describe("StatusMark", () => {
  it("renders dual rotating arcs for running and keeps static info as a diamond", () => {
    const { container: runBox } = render(StatusMark, { props: { tone: "running" } });
    const runGroup = runBox.querySelector("svg > g");
    expect(runGroup?.classList.contains("motion-safe:animate-mark-spin")).toBe(true);
    expect(runGroup?.querySelectorAll("path").length).toBe(2);

    const { container: infoBox } = render(StatusMark, { props: { tone: "info" } });
    expect(infoBox.querySelector("svg > g")).toBeNull();
    expect(infoBox.querySelectorAll("svg > path").length).toBe(1);
  });
});
