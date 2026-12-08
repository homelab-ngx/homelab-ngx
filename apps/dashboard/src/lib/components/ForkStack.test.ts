import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Stack } from "../api/client.ts";
import Harness from "./ForkStackHarness.test.svelte";

const goto = vi.hoisted(() => vi.fn());
vi.mock("$app/navigation", () => ({ goto }));

const stack = { name: "photos", label: "", source: "github:o/photos" } as unknown as Stack;
const ok = (name: string) => ({ data: { name }, response: new Response(null, { status: 201 }) }) as never;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  goto.mockReset();
});

describe("ForkStack", () => {
  it("copies to a new draft under a name of its own", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue(ok("mine"));
    render(Harness, { props: { client: new QueryClient(), stack, onClose: vi.fn() } });
    const fork = screen.getByRole("button", { name: "Copy" }) as HTMLButtonElement;
    expect(fork.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Draft Name"), { target: { value: "Mine" } });
    expect(screen.getByText(/1-32 characters/)).toBeTruthy();
    await fireEvent.input(screen.getByLabelText("Draft Name"), { target: { value: "mine" } });
    await fireEvent.click(fork);
    expect(post).toHaveBeenCalledWith("/drafts", { body: { name: "mine", from: "photos" } });
    await vi.waitFor(() => expect(goto).toHaveBeenCalledWith("/stacks/drafts/mine"));
    expect(post).not.toHaveBeenCalledWith("/stacks/{name}/fork", expect.anything());
  });

  it("shows why the daemon refuses to fork a folder's stack", async () => {
    const detail = "photos is the folder apps/photos of github.com/o/stacks; fork it by hand: copy the repo, then add the copy's folder as a stack";
    vi.spyOn(api, "POST").mockResolvedValue({
      error: { status: 409, code: "fork_folder", detail, folder: "apps/photos" },
      response: new Response(null, { status: 409 }),
    } as never);
    render(Harness, { props: { client: new QueryClient(), stack, onClose: vi.fn() } });
    await fireEvent.input(screen.getByLabelText("Draft name"), { target: { value: "mine" } });
    await fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    expect((await screen.findByRole("alert")).textContent).toBe(detail);
    expect(goto).not.toHaveBeenCalled();
  });
});
