import { describe, expect, it } from "vitest";
import { FOLDER_KIND_LABEL, SERVER_SECTION_LABEL, shortRev } from "./backups.ts";

describe("backup browse helpers", () => {
  it("shortens commits to 7 characters and falls back to en dash", () => {
    expect(shortRev("")).toBe("–");
    expect(shortRev("   ")).toBe("–");
    expect(shortRev("abc12")).toBe("abc12");
    expect(shortRev("1234567890abcdef")).toBe("1234567");
  });

  it("maps folder kinds and server snapshot sections to plain labels", () => {
    expect(FOLDER_KIND_LABEL.state).toBe("State");
    expect(FOLDER_KIND_LABEL.path_variable).toBe("Path variable");
    expect(SERVER_SECTION_LABEL.ssh_keys).toBe("SSH Deploy Keys");
    expect(SERVER_SECTION_LABEL.host_settings).toBe("Host Settings");
  });
});
