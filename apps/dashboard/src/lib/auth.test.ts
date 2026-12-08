import { describe, expect, it } from "vitest";
import { newPasswordProblem } from "./auth.ts";

describe("newPasswordProblem", () => {
  it("asks for the minimum length first", () => {
    expect(newPasswordProblem("short", "short")).toBe("short");
  });
  it("wants the two entries to match", () => {
    expect(newPasswordProblem("correct horse", "correct horsE")).toBe("differ");
  });
  it("counts bytes against the ceiling, as the daemon does", () => {
    const long = "å".repeat(129); // 258 bytes
    expect(newPasswordProblem(long, long)).toBe("long");
  });
  it("accepts a good pair", () => {
    expect(newPasswordProblem("correct horse", "correct horse")).toBeUndefined();
  });
});
