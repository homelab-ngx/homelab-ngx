import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Schema, type Stack } from "#lib/api/client.ts";
import { keys } from "#lib/api/queries.ts";
import Harness from "./StackSourceHarness.test.svelte";

const editorCalls: { readonly?: boolean; onChange?: unknown; file?: string }[] = [];

vi.mock("$app/navigation", () => ({ beforeNavigate: vi.fn(), goto: vi.fn(async () => {}) }));
vi.mock("#lib/components/CodeEditor.svelte", async () => {
  const Fake = (await import("./FakeEditor.test.svelte")).default;
  return {
    default: ((anchor: Parameters<typeof Fake>[0], props: Record<string, unknown>) => {
      editorCalls.push({ readonly: props.readonly as boolean | undefined, onChange: props.onChange, file: props.file as string | undefined });
      return Fake(anchor, props as never);
    }) as unknown as typeof Fake,
  };
});

const manifest = '{ "version": 9 }\n';
const files = {
  source: "github:homelab-ngx/stack-media",
  rev: "abcdef0123",
  files: [
    { path: "flake.nix", size: 2, binary: false, content: "{}" },
    { path: "homelab-stack.json", size: manifest.length, binary: false, content: manifest },
    { path: "icon.png", size: 2048, binary: true, content: "" },
  ],
} as Schema<"StackFiles">;
const largeFiles = {
  source: "github:homelab-ngx/stack-media",
  rev: "abcdef0123",
  files: [
    { path: "flake.nix", size: 2, binary: false, content: "{}" },
    { path: "homelab-stack.json", size: manifest.length, binary: false, content: manifest },
    { path: "modules/alpha.nix", size: 3, binary: false, content: "{}\n" },
    { path: "modules/beta.nix", size: 3, binary: false, content: "{}\n" },
    { path: "modules/gamma.nix", size: 3, binary: false, content: "{}\n" },
    { path: "modules/delta.nix", size: 3, binary: false, content: "{}\n" },
    { path: "scripts/seed.sh", size: 10, binary: false, content: "#!/bin/sh\n" },
    { path: "README.md", size: 8, binary: false, content: "# media\n" },
  ],
} as Schema<"StackFiles">;

const github: Schema<"Parts"> = { name: "homelab-ngx/stack-media", owner: "homelab-ngx", web_url: "https://github.com/homelab-ngx/stack-media", local: false };
const stack = (source_parts = github, approved = true) =>
  ({ name: "media", label: "Media", source: files.source, source_parts, approved: approved ? { rev: "abcdef0123", url: "", at: "", manifest: {} } : null }) as unknown as Stack;
const draft = { name: "media", files: files.files, installed_as: ["media"] };
const ok = (data: unknown) => ({ data, response: new Response(null, { status: 200 }) }) as never;

const show = (s = stack(), f = files, client = new QueryClient()) => render(Harness, { props: { client, stack: s, files: f } });

afterEach(() => {
  editorCalls.length = 0;
  cleanup();
  vi.restoreAllMocks();
});

describe("StackSource", () => {
  it("renders read-only tabs, Source rail, bottom snapshot notice, and passes readonly without onChange to CodeEditor", () => {
    show();
    const tablist = screen.getByRole("tablist", { name: "Open files" });
    expect(within(tablist).getByRole("tab", { name: "homelab-stack.json" })).toBeTruthy();
    expect(within(tablist).getByRole("tab", { name: "flake.nix" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "New File" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Discard Edits" })).toBeNull();
    expect(screen.getByText("Read only")).toBeTruthy();
    expect(screen.getByText("Read-only snapshot from commit abcdef0.")).toBeTruthy();
    expect(screen.getByRole("link", { name: "homelab-ngx/stack-media" }).getAttribute("href")).toBe("https://github.com/homelab-ngx/stack-media");
    expect(screen.getByRole("link", { name: "View Repository" }).getAttribute("href")).toBe("https://github.com/homelab-ngx/stack-media");
    expect(editorCalls[0]).toEqual({ readonly: true, onChange: undefined, file: "homelab-stack.json" });
  });

  it("links nothing when the source has no web page", () => {
    show(stack({ name: "git.example.com/me/stack", owner: "git.example.com", local: false }));
    expect(screen.getByText("git.example.com/me/stack")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "git.example.com/me/stack" })).toBeNull();
    expect(screen.queryByRole("link", { name: "View Repository" })).toBeNull();
  });

  it("supports large-repo tab caps, Files quick-picker search, and All Files filtering", async () => {
    show(stack(), largeFiles);
    const tablist = screen.getByRole("tablist", { name: "Open files" });
    expect(within(tablist).getAllByRole("tab")).toHaveLength(5);

    // All Files (8) opens by default for > 4 files with read-only Filter files search.
    expect(screen.getByRole("button", { name: "All Files (8)" }).getAttribute("aria-expanded")).toBe("true");
    const railFilter = screen.getByLabelText("Filter files");
    await fireEvent.input(railFilter, { target: { value: "delta" } });
    const nav = screen.getByRole("navigation", { name: "Files" });
    expect(within(nav).getByRole("button", { name: "delta.nix" })).toBeTruthy();
    expect(within(nav).queryByRole("button", { name: "README.md" })).toBeNull();

    // Quick-picker popover jumps directly to any file in the repo.
    await fireEvent.click(screen.getByRole("button", { name: "Files (8)" }));
    const filters = await screen.findAllByLabelText("Filter files");
    await fireEvent.input(filters.at(-1)!, { target: { value: "scripts/seed" } });
    await fireEvent.click(await screen.findByRole("button", { name: "scripts/seed.sh" }));
    expect(screen.getByLabelText("scripts/seed.sh")).toBeTruthy();
    expect(within(tablist).getByRole("tab", { name: "scripts/seed.sh" }).getAttribute("aria-selected")).toBe("true");
  });

  it("explains why Fork is disabled before a stack is approved", () => {
    show(stack(github, false));
    const forkBtn = screen.getByRole("button", { name: "Fork Stack" }) as HTMLButtonElement;
    const copyBtn = screen.getByRole("button", { name: "Copy to New Draft" }) as HTMLButtonElement;
    expect(forkBtn.disabled).toBe(true);
    expect(forkBtn.title).toBe("Approve the stack first.");
    expect(copyBtn.disabled).toBe(true);
    expect(copyBtn.title).toBe("Approve the stack first.");
    expect(screen.getByText("Approve the stack first.")).toBeTruthy();
  });

  it("shows Directory and disables Fork and Copy for a directory stack", () => {
    show(stack({ ...github, folder: "stacks/media", web_url: "https://github.com/homelab-ngx/stack-media/tree/HEAD/stacks/media" }));
    expect(screen.getByText("stacks/media")).toBeTruthy();
    const forkBtn = screen.getByRole("button", { name: "Fork Stack" }) as HTMLButtonElement;
    const copyBtn = screen.getByRole("button", { name: "Copy to New Draft" }) as HTMLButtonElement;
    expect(forkBtn.disabled).toBe(true);
    expect(forkBtn.title).toBe("Fork a directory's stack by hand.");
    expect(copyBtn.disabled).toBe(true);
    expect(copyBtn.title).toBe("Fork a directory's stack by hand.");
  });

  it("confirms and forks the stack into the draft query cache", async () => {
    const client = new QueryClient();
    const post = vi.spyOn(api, "POST").mockResolvedValue(ok(draft));
    show(stack(), files, client);

    await fireEvent.click(screen.getByRole("button", { name: "Fork Stack" }));
    const dialog = await screen.findByRole("dialog", { name: 'Fork Stack "Media"' });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Fork" }));

    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/stacks/{name}/fork", { params: { path: { name: "media" } } }));
    await vi.waitFor(() => expect(client.getQueryData(keys.draft("media"))).toEqual(draft));
  });

  it("opens the Copy to New Draft modal", async () => {
    show();
    await fireEvent.click(screen.getByRole("button", { name: "Copy to New Draft" }));
    expect(await screen.findByRole("dialog", { name: 'Copy "Media" to New Draft' })).toBeTruthy();
  });
});
