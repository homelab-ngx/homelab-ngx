import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, type Stack } from "../api/client.ts";
import { keys } from "../api/queries.ts";
import Harness from "./StackNixpkgsHarness.test.svelte";

const running = "d".repeat(40);
const stack = (over: Partial<Stack> = {}, version = "1.0"): Stack =>
  ({
    name: "ha",
    generation: 5,
    generations: [{ id: 5, rev: "r", built_at: "", failed: false, nixpkgs_rev: running }],
    nixpkgs_rev: running,
    approved: { rev: "r", url: "", at: "", manifest: { version, name: "ha", nixpkgs: "nixos-unstable" } },
    ...over,
  }) as unknown as Stack;

const withChannels = () => {
  const client = new QueryClient();
  client.setQueryData(keys.channels, ["nixos-unstable", "nixos-26.11", "nixos-26.05"]);
  return client;
};

afterEach(cleanup);

describe("StackNixpkgs", () => {
  it("offers the recommendation, the channels and a commit, and saves a choice", async () => {
    const patch = vi
      .spyOn(api, "PATCH")
      .mockResolvedValue({ data: stack({ nixpkgs: "nixos-26.11" }), response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, { props: { client: withChannels(), stack: stack() } });
      const pick = screen.getByRole("combobox") as HTMLSelectElement;
      expect([...pick.options].map((o) => o.textContent)).toEqual([
        "Stack default: Unstable",
        "Unstable",
        "26.11",
        "26.05",
        "Other Commit",
      ]);
      expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(true);
      await fireEvent.change(pick, { target: { value: "nixos-26.11" } });
      await fireEvent.click(screen.getByRole("button", { name: "Apply" }));
      expect(patch).toHaveBeenCalledWith("/stacks/{name}", { params: { path: { name: "ha" } }, body: { nixpkgs: "nixos-26.11" } });
    } finally {
      patch.mockRestore();
    }
  });

  it("lists the inputs that bring their own nixpkgs", () => {
    const own = [
      { input: "deemix", rev: "abc1234" + "0".repeat(33), release: "25.11", modified: "2026-02-03T10:00:00Z" },
      { input: "early", rev: "def5678" + "0".repeat(33), modified: "2026-06-22T00:43:55Z" },
      { input: "tool", modified: "" },
    ];
    const generations = [{ id: 5, rev: "r", built_at: "", failed: false, nixpkgs_rev: running, own_nixpkgs: own }];
    render(Harness, { props: { client: withChannels(), stack: stack({ generations } as Partial<Stack>) } });
    expect(screen.getByText("Pinned in Stack Definition")).toBeTruthy();
    const rows = screen.getAllByRole("row").slice(1).map((r) => [...r.querySelectorAll("td")].map((c) => c.textContent?.trim()));
    // Not found to be of a release: its day shows.
    expect(rows).toEqual([
      ["deemix", "25.11", "abc1234"],
      ["early", "2026-06-22", "def5678"],
      ["tool", "–", "–"],
    ]);
  });

  it("shows no pinned group for a stack without such inputs", () => {
    render(Harness, { props: { client: withChannels(), stack: stack() } });
    expect(screen.queryByText("Pinned in Stack Definition")).toBeNull();
  });

  it("asks for consent before going back to an older version", async () => {
    const patch = vi
      .spyOn(api, "PATCH")
      .mockResolvedValueOnce({
        error: { code: "nixpkgs_downgrade", detail: "older" },
        response: new Response(null, { status: 409 }),
      } as never)
      .mockResolvedValueOnce({ data: stack({ nixpkgs: "nixos-26.05" }), response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, { props: { client: withChannels(), stack: stack() } });
      const save = () => screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement;
      await fireEvent.change(screen.getByRole("combobox"), { target: { value: "nixos-26.05" } });
      await fireEvent.click(save());
      await vi.waitFor(() => expect(screen.getByText(/Older than the version running now/)).toBeTruthy());
      expect(save().disabled).toBe(true);
      await fireEvent.click(screen.getByLabelText(/Go back anyway/));
      expect(save().disabled).toBe(false);
      await fireEvent.click(save());
      expect(patch).toHaveBeenLastCalledWith("/stacks/{name}", {
        params: { path: { name: "ha" } },
        body: { nixpkgs: "nixos-26.05", allow_downgrade: true },
      });
    } finally {
      patch.mockRestore();
    }
  });

  it("takes a commit only when it is a full one", async () => {
    render(Harness, { props: { client: withChannels(), stack: stack() } });
    await fireEvent.change(screen.getByRole("combobox"), { target: { value: "commit" } });
    const input = screen.getByLabelText("nixpkgs commit");
    await fireEvent.input(input, { target: { value: "d5cc683" } });
    expect(screen.getByText(/full 40-character/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.input(input, { target: { value: "a".repeat(40) } });
    expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("shows the commit the next update builds with", () => {
    render(Harness, { props: { client: withChannels(), stack: stack({ nixpkgs: "nixos-26.11", nixpkgs_rev: "e".repeat(40) }) } });
    expect(screen.getByText("After Update")).toBeTruthy();
    expect((screen.getByRole("combobox") as HTMLSelectElement).value).toBe("nixos-26.11");
  });

  it("waits for approval before offering a nixpkgs picker", () => {
    render(Harness, { props: { client: withChannels(), stack: stack({ approved: undefined }) } });
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.getByText(/Approve the stack/)).toBeTruthy();
  });
});

describe("StackNixpkgs (flat)", () => {
  it("renders inline without an outer disclosure and reveals Save only when changed", async () => {
    const patch = vi
      .spyOn(api, "PATCH")
      .mockResolvedValue({ data: stack({ nixpkgs: "nixos-26.11" }), response: new Response(null, { status: 200 }) } as never);
    try {
      const { container } = render(Harness, { props: { client: withChannels(), flat: true, stack: stack() } });
      expect(container.querySelector("details")).toBeNull();
      expect(screen.getByRole("button", { name: "nixpkgs Version" })).toBeTruthy();
      expect(screen.getByText("Running ddddddd · Stack default: Unstable")).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Save" })).toBeNull();

      const pick = screen.getByRole("combobox") as HTMLSelectElement;
      await fireEvent.change(pick, { target: { value: "nixos-26.11" } });
      expect(screen.getByText("The change applies at the next update.")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
      expect(patch).toHaveBeenCalledWith("/stacks/{name}", { params: { path: { name: "ha" } }, body: { nixpkgs: "nixos-26.11" } });
    } finally {
      patch.mockRestore();
    }
  });

  it("shows pending update target and pinned inputs disclosure when flat", async () => {
    const own = [{ input: "deemix", rev: "abc1234" + "0".repeat(33), release: "25.11", modified: "2026-02-03T10:00:00Z" }];
    const generations = [{ id: 5, rev: "r", built_at: "", failed: false, nixpkgs_rev: running, own_nixpkgs: own }];
    render(Harness, {
      props: {
        client: withChannels(),
        flat: true,
        stack: stack({ nixpkgs: "nixos-26.11", nixpkgs_rev: "e".repeat(40), generations } as Partial<Stack>),
      },
    });
    expect(screen.getByText("Running ddddddd · After update: eeeeeee")).toBeTruthy();
    expect(screen.getByText("Pinned in Stack Definition")).toBeTruthy();
  });

  it("validates 40-char commits and handles downgrade consent when flat", async () => {
    const patch = vi
      .spyOn(api, "PATCH")
      .mockResolvedValueOnce({
        error: { code: "nixpkgs_downgrade", detail: "older" },
        response: new Response(null, { status: 409 }),
      } as never)
      .mockResolvedValueOnce({ data: stack({ nixpkgs: "nixos-26.05" }), response: new Response(null, { status: 200 }) } as never);
    try {
      render(Harness, { props: { client: withChannels(), flat: true, stack: stack() } });
      const pick = screen.getByRole("combobox");
      await fireEvent.change(pick, { target: { value: "commit" } });
      const input = screen.getByLabelText("nixpkgs commit");
      await fireEvent.input(input, { target: { value: "d5cc683" } });
      expect(screen.getByText(/full 40-character/)).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Save" })).toBeNull();

      await fireEvent.change(pick, { target: { value: "nixos-26.05" } });
      await fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await vi.waitFor(() => expect(screen.getByText(/Older than the version running now/)).toBeTruthy());
      const save = () => screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
      expect(save().disabled).toBe(true);
      await fireEvent.click(screen.getByLabelText(/Go back anyway/));
      expect(save().disabled).toBe(false);
      await fireEvent.click(save());
      expect(patch).toHaveBeenLastCalledWith("/stacks/{name}", {
        params: { path: { name: "ha" } },
        body: { nixpkgs: "nixos-26.05", allow_downgrade: true },
      });
    } finally {
      patch.mockRestore();
    }
  });

  it("waits for approval before offering a nixpkgs picker when flat", () => {
    render(Harness, { props: { client: withChannels(), flat: true, stack: stack({ approved: undefined }) } });
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.getByText(/Approve the stack/)).toBeTruthy();
  });
});
