import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { beforeNavigate, goto } from "$app/navigation";
import { api, type Draft, type DraftCheck } from "#lib/api/client.ts";
import { keys } from "#lib/api/queries.ts";
import Harness from "./DraftEditorHarness.test.svelte";

vi.mock("$app/navigation", () => ({ beforeNavigate: vi.fn(), goto: vi.fn(async () => {}) }));
vi.mock("#lib/components/CodeEditor.svelte", async () => ({ default: (await import("./FakeEditor.test.svelte")).default }));

const manifest = '{ "version": 10 }\n';
const baseDraft = (overrides: Partial<Draft> = {}): Draft =>
  ({
    name: "demo",
    source: "git+file:///var/lib/homelab-daemon/drafts/demo",
    rev: "abcdef0123",
    created_at: "2026-11-26T10:00:00Z",
    saved_at: "2026-11-26T12:00:00Z",
    installed_as: [],
    files: [
      { path: "homelab-stack.json", size: manifest.length, binary: false, content: manifest },
      { path: "flake.nix", size: 2, binary: false, content: "{}" },
    ],
    ...overrides,
  }) as Draft;

const largeDraft = () =>
  baseDraft({
    files: [
      { path: "homelab-stack.json", size: manifest.length, binary: false, content: manifest },
      { path: "flake.nix", size: 2, binary: false, content: "{}" },
      { path: "modules/app.nix", size: 4, binary: false, content: "{ }\n" },
      { path: "modules/db.nix", size: 4, binary: false, content: "{ }\n" },
      { path: "modules/proxy.nix", size: 4, binary: false, content: "{ }\n" },
      { path: "modules/worker.nix", size: 4, binary: false, content: "{ }\n" },
      { path: "scripts/init.sh", size: 4, binary: false, content: "#!/bin/sh\n" },
      { path: "README.md", size: 6, binary: false, content: "# demo\n" },
    ],
  });

const ok = (data: unknown, status = 200) => ({ data, response: new Response(null, { status }) }) as never;

beforeEach(() => {
  localStorage.removeItem("draft-assistant-open");
  vi.spyOn(api, "GET").mockImplementation(((route: string) => {
    if (route === "/settings/assistant") return Promise.resolve(ok({ provider: "none", model: "", audit_model: "", base_url: "", key_set: false }));
    if (route === "/stacks-manifest-schema") return Promise.resolve(ok({}));
    return Promise.resolve(ok({}));
  }) as never);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.mocked(goto).mockClear();
  vi.mocked(beforeNavigate).mockClear();
});

const show = (draft = baseDraft(), embedded = false, client = new QueryClient()) =>
  ({ client, ...render(Harness, { props: { client, draft, embedded } }) });
const typeManifest = (text: string) => fireEvent.input(screen.getByLabelText("homelab-stack.json"), { target: { value: text } });

describe("DraftEditor", () => {
  it("renders standalone header, bottom Save/Discard bar, and moves primary to Save when dirty", async () => {
    show();
    expect(screen.getByRole("link", { name: "Stacks" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "demo" })).toBeTruthy();

    const saveBtn = screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
    const discardBtn = screen.getByRole("button", { name: "Discard Changes" }) as HTMLButtonElement;
    const installBtn = screen.getByRole("button", { name: "Install Stack" }) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(true);
    expect(discardBtn.disabled).toBe(true);
    expect(installBtn.disabled).toBe(false);
    expect(installBtn.className).toContain("btn-primary");
    expect(screen.queryByPlaceholderText("What changed")).toBeNull();

    await typeManifest('{ "version": 10, "name": "demo" }\n');
    expect(saveBtn.disabled).toBe(false);
    expect(discardBtn.disabled).toBe(false);
    expect(installBtn.disabled).toBe(true);
    expect(installBtn.className).not.toContain("btn-primary");
    expect(screen.getByPlaceholderText("What changed")).toBeTruthy();
    expect(screen.getByText("1 unsaved")).toBeTruthy();
  });

  it("discards unsaved changes through a confirmation modal from the bottom action bar", async () => {
    show();
    await typeManifest('{ "changed": true }\n');
    await fireEvent.click(screen.getByRole("button", { name: "Discard Changes" }));
    expect(await screen.findByRole("heading", { name: 'Discard Changes to "demo"' })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect((screen.getByLabelText("homelab-stack.json") as HTMLTextAreaElement).value).toBe(manifest);
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it.each([
    ["draft_check_failed", true],
    ["internal", false],
  ])("after a check that failed with %s, goes on to install: %s", async (code, installs) => {
    const post = vi.spyOn(api, "POST").mockImplementation(((url: string) =>
      Promise.resolve(
        url === "/stacks"
          ? ok({ name: "demo" }, 201)
          : { error: { status: 503, title: "Service Unavailable", detail: "Not checked.", code }, response: new Response(null, { status: 503 }) },
      )) as never);
    show();
    await fireEvent.click(screen.getByRole("button", { name: "Install Stack" }));
    if (installs) {
      await vi.waitFor(() => expect(goto).toHaveBeenCalledWith("/stacks/add?stack=demo"));
    } else {
      expect(await screen.findByText("Not checked.")).toBeTruthy();
      expect(post).not.toHaveBeenCalledWith("/stacks", expect.anything());
    }
  });

  it("confirms draft deletion in a modal before deleting", async () => {
    const del = vi.spyOn(api, "DELETE").mockResolvedValue(ok(null, 204));
    show();
    await fireEvent.keyDown(screen.getByRole("button", { name: "More actions for demo" }), { key: "Enter" });
    await fireEvent.click(await screen.findByRole("menuitem", { name: "Delete Draft" }));
    expect(await screen.findByRole("heading", { name: 'Delete Draft "demo"' })).toBeTruthy();
    expect(del).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    await vi.waitFor(() => expect(del).toHaveBeenCalledWith("/drafts/{name}", { params: { path: { name: "demo" } } }));
    await vi.waitFor(() => expect(goto).toHaveBeenCalledWith("/stacks"));
  });

  it("confirms in a modal before leaving with unsaved edits", async () => {
    show();
    await typeManifest("edited\n");
    const guard = vi.mocked(beforeNavigate).mock.calls.at(-1)![0];
    const cancel = vi.fn();
    guard({ type: "link", to: { url: new URL("http://host/stacks?tab=all") }, cancel } as never);
    expect(cancel).toHaveBeenCalled();
    expect(await screen.findByRole("heading", { name: "Leave Without Saving" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Leave" }));
    expect(goto).toHaveBeenCalledWith("/stacks?tab=all");
  });

  it("replaces the editor buffer with the formatted manifest returned on Save", async () => {
    const formatted = '{\n  "version": 15,\n  "name": "demo"\n}\n';
    const put = vi.spyOn(api, "PUT").mockResolvedValue(
      ok(
        baseDraft({
          rev: "1111111111",
          files: [
            { path: "homelab-stack.json", size: formatted.length, binary: false, content: formatted },
            { path: "flake.nix", size: 2, binary: false, content: "{}" },
          ],
        }),
      ),
    );
    const { rerender } = show();
    await typeManifest('{"name":"demo","version":15}');
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    await rerender({
      client: new QueryClient(),
      draft: baseDraft({
        rev: "1111111111",
        files: [
          { path: "homelab-stack.json", size: formatted.length, binary: false, content: formatted },
          { path: "flake.nix", size: 2, binary: false, content: "{}" },
        ],
      }),
    });
    expect((screen.getByLabelText("homelab-stack.json") as HTMLTextAreaElement).value).toBe(formatted);
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("runs Check Draft and Build Draft in the right rail and opens the full log modal", async () => {
    const checkResult: DraftCheck = {
      checked_at: "2026-11-26T12:05:00Z",
      ok: false,
      saved: true,
      rev: "abcdef0123",
      problems: [{ file: "flake.nix", message: "missing output" }],
    };
    const builtDraft = baseDraft({
      build: {
        rev: "abcdef0123",
        result: "built",
        started_at: "2026-11-26T12:06:00Z",
        finished_at: "2026-11-26T12:06:10Z",
        log: "build complete line",
      },
    });
    const post = vi.spyOn(api, "POST").mockImplementation(((route: string) => {
      if (route === "/drafts/{name}/check") return Promise.resolve(ok(checkResult));
      if (route === "/drafts/{name}/build") return Promise.resolve(ok(builtDraft));
      return Promise.resolve(ok({}));
    }) as never);

    const view = show();
    await fireEvent.click(screen.getByRole("button", { name: "Check Draft" }));
    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/drafts/{name}/check", expect.anything()));
    expect(await screen.findByText("missing output")).toBeTruthy();

    // Clicking the file problem opens flake.nix in the editor.
    const rail = screen.getByRole("complementary", { name: "Draft tools" });
    await fireEvent.click(within(rail).getByRole("button", { name: "flake.nix" }));
    expect(screen.getByLabelText("flake.nix")).toBeTruthy();

    // Build Draft triggers build when clean, updates query cache, and View Full Log shows build log in wide modal.
    await fireEvent.click(screen.getByRole("button", { name: "Build Draft" }));
    await vi.waitFor(() => expect(post).toHaveBeenCalledWith("/drafts/{name}/build", expect.anything()));
    await vi.waitFor(() => expect(view.client.getQueryData(keys.draft("demo"))).toEqual(builtDraft));
    await view.rerender({ client: view.client, draft: builtDraft, embedded: false });
    await fireEvent.click(screen.getByRole("button", { name: "View Full Log" }));
    const dialog = await screen.findByRole("dialog", { name: "Check and Build Log" });
    expect(within(dialog).getByText(/build complete line/)).toBeTruthy();
    await fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));

    // Dirty edits disable Build Draft.
    await fireEvent.input(screen.getByLabelText("flake.nix"), { target: { value: "{ x = 1; }" } });
    expect((screen.getByRole("button", { name: "Build Draft" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a Nix check error with its source line and caret", async () => {
    const message = "line 2, column 7: syntax error, unexpected ';'\n    x = ;\n        ^";
    const checkResult: DraftCheck = {
      checked_at: "2026-11-26T12:05:00Z",
      ok: false,
      saved: true,
      rev: "abcdef0123",
      problems: [{ file: "flake.nix", message }],
    };
    vi.spyOn(api, "POST").mockResolvedValue(ok(checkResult) as never);
    show();
    await fireEvent.click(screen.getByRole("button", { name: "Check Draft" }));
    const pre = await screen.findByText((_, el) => el?.tagName === "PRE" && el.textContent === message);
    expect(pre.className).toContain("font-mono");
  });

  it("caps attached tabs on large repos, supports quick-picker search, All Files filter, and New File modal", async () => {
    show(largeDraft());
    const tablist = screen.getByRole("tablist", { name: "Open files" });
    expect(within(tablist).getAllByRole("tab")).toHaveLength(5);

    // All Files (8) opens automatically for >4 files and renders a Filter files input.
    expect(screen.getByRole("button", { name: "All Files (8)" }).getAttribute("aria-expanded")).toBe("true");
    const railFilter = screen.getByLabelText("Filter files");
    await fireEvent.input(railFilter, { target: { value: "worker" } });
    const nav = screen.getByRole("navigation", { name: "Files" });
    expect(within(nav).getByRole("button", { name: "worker.nix" })).toBeTruthy();
    expect(within(nav).queryByRole("button", { name: "README.md" })).toBeNull();

    // Quick-picker popover filters and switches directly to a file outside the initial 5 tabs.
    await fireEvent.click(screen.getByRole("button", { name: "Files (8)" }));
    const popoverFilter = await screen.findAllByLabelText("Filter files");
    await fireEvent.input(popoverFilter.at(-1)!, { target: { value: "scripts/init" } });
    await fireEvent.click(await screen.findByRole("button", { name: "scripts/init.sh" }));
    expect(screen.getByLabelText("scripts/init.sh")).toBeTruthy();
    expect(within(tablist).getByRole("tab", { name: "scripts/init.sh" }).getAttribute("aria-selected")).toBe("true");

    // + button in tab bar opens New File modal and creates a new file inside the draft.
    await fireEvent.click(within(tablist.parentElement!).getByRole("button", { name: "New File" }));
    const newDialog = await screen.findByRole("dialog", { name: "New File" });
    await fireEvent.input(within(newDialog).getByLabelText("File Path"), { target: { value: "modules/extra.nix" } });
    await fireEvent.click(within(newDialog).getByRole("button", { name: "Create" }));
    expect(await screen.findByLabelText("modules/extra.nix")).toBeTruthy();
    expect(screen.getByText("1 unsaved")).toBeTruthy();
  });
});
