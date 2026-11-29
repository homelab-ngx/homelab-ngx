import { describe, expect, it } from "vitest";
import { failedPackage, logOf, logPackages, logTotals, phaseLabel } from "./buildlog.ts";

const hash = "q9ng7zh9kwld1x8hfa4lk2188qnfc48p";
const log = [
  "19:19:01 building 66bc947",
  "these 2 derivations will be built:",
  "hub-0.8.4> compiling",
  "cassava-0.5.3.0> [1 of 31] Compiling Data.Csv",
  "hub-0.8.4> ",
  "hub-0.8.4> boom",
  `error: builder for '/nix/store/${hash}-hub-0.8.4.drv' failed with exit code 1;`,
  "       > boom",
].join("\n");

describe("build log", () => {
  it("lists the packages with output, in order", () => {
    expect(logPackages(log)).toEqual(["hub-0.8.4", "cassava-0.5.3.0"]);
  });
  it("gives one package's lines without its name", () => {
    expect(logOf(log, "hub-0.8.4")).toBe("compiling\n\nboom");
    expect(logOf(log, "")).toBe(log);
  });
  it("names the package that failed", () => {
    expect(failedPackage(log)).toBe("hub-0.8.4");
    expect(failedPackage("hub-0.8.4> fine")).toBe("");
    expect(failedPackage(`error: Cannot build '/nix/store/${hash}-quiet-1.0.drv'.`)).toBe("");
  });
  it("counts what was built and fetched", () => {
    const l = `building '/nix/store/${hash}-a.drv'\ncopying path '/nix/store/${hash}-b' from 'https://cache'\ncopying path '/nix/store/${hash}-c' from 'https://cache'\na> building '/nix/store/x'`;
    expect(logTotals(l)).toEqual({ built: 1, fetched: 2 });
    expect(logTotals("")).toEqual({ built: 0, fetched: 0 });
  });
  it("shortens a phase", () => {
    expect(phaseLabel("buildPhase")).toBe("build");
    expect(phaseLabel("")).toBe("");
  });
});
