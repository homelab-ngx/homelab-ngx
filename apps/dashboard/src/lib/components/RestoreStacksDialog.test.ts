import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api/client.ts";
import Harness from "./RestoreStacksDialogHarness.test.svelte";

afterEach(cleanup);

function pickFile(input: HTMLInputElement, name: string, content: string | Uint8Array, type = "text/plain") {
  const bytes = typeof content === "string" ? new TextEncoder().encode(content) : new Uint8Array(content);
  const file = new File([bytes], name, { type });
  Object.defineProperty(file, "text", { value: async () => (typeof content === "string" ? content : new TextDecoder().decode(bytes)) });
  Object.defineProperty(file, "arrayBuffer", { value: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) });
  return fireEvent.change(input, { target: { files: [file] } });
}

describe("RestoreStacksDialog", () => {
  it("restores from the host lock with an age key and displays restored, re-sealed, and skipped results", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { restored: ["immich"], resealed: ["immich", "caddy"], skipped: { plex: "already installed", jelly: "x" }, skips: [{ stack: "plex", code: "installed" }, { stack: "jelly", code: "not_started", error: "unit failed" }] },
      response: new Response(null, { status: 200 }),
    } as never);
    const onClose = vi.fn();
    try {
      render(Harness, { props: { client: new QueryClient(), onClose } });
      await fireEvent.input(screen.getByLabelText("Age Key"), { target: { value: "  AGE-SECRET-KEY-1OLD  " } });
      await fireEvent.click(screen.getByRole("button", { name: "Restore" }));
      expect(await screen.findByText("Restored Stacks")).toBeTruthy();
      expect(post).toHaveBeenCalledWith("/stacks-lock/restore", {
        body: { use_host_lock: true, age_key: "AGE-SECRET-KEY-1OLD" },
      });
      expect(screen.getAllByText("immich")).toHaveLength(2);
      expect(screen.getByText("caddy")).toBeTruthy();
      expect(screen.getByText("plex")).toBeTruthy();
      expect(screen.getByText("Already installed")).toBeTruthy();
      expect(screen.getByText("Restored, not started")).toBeTruthy();
      expect(screen.getByText("unit failed")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Done" }));
      expect(onClose).toHaveBeenCalled();
    } finally {
      post.mockRestore();
    }
  });

  it("shows an older daemon's skip reasons as they are", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { restored: [], resealed: [], skipped: { plex: "already installed" } },
      response: new Response(null, { status: 200 }),
    } as never);
    try {
      render(Harness, { props: { client: new QueryClient(), onClose: () => {} } });
      await fireEvent.click(screen.getByRole("button", { name: "Restore" }));
      expect(await screen.findByText("already installed")).toBeTruthy();
      expect(screen.getByText("plex")).toBeTruthy();
    } finally {
      post.mockRestore();
    }
  });

  it("restores from an uploaded stacks.lock.json file", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { restored: ["immich"], resealed: [], skipped: {} },
      response: new Response(null, { status: 200 }),
    } as never);
    try {
      render(Harness, { props: { client: new QueryClient(), onClose: () => {} } });
      const lockInput = screen.getByLabelText("Backup or Lock File") as HTMLInputElement;
      const entry = { name: "immich", source: "github:o/r", url: "https://example.com/r", rev: "aaaaaaa1", want_running: true, subnet: "10.99.0.0/29", api: false, gpu: false, ports: [], egress: [], storage: [], folders: [], manifest: "{}" };
      await pickFile(lockInput, "stacks.lock.json", JSON.stringify({ version: 1, stacks: [entry] }), "application/json");
      expect(screen.getByText("stacks.lock.json · 1 stack")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Restore" }));
      await vi.waitFor(() => expect(post).toHaveBeenCalled());
      expect(post).toHaveBeenCalledWith("/stacks-lock/restore", {
        body: { version: 1, stacks: [entry] },
      });
    } finally {
      post.mockRestore();
    }
  });

  it("restores from a passphrase-encrypted .age stacks backup archive", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        restored: ["immich"],
        restored_variables: ["immich"],
        restored_drafts: ["custom"],
        restored_links: 2,
        skipped: {},
        skips: [],
      },
      response: new Response(null, { status: 200 }),
    } as never);
    try {
      render(Harness, { props: { client: new QueryClient(), onClose: () => {} } });
      const fileInput = screen.getByLabelText("Backup or Lock File") as HTMLInputElement;
      await pickFile(fileInput, "homelab-stacks-2026-12-09.age", new Uint8Array([65, 66, 67]), "application/octet-stream");
      expect(await screen.findByLabelText("Backup Passphrase")).toBeTruthy();
      expect((screen.getByRole("button", { name: "Restore" }) as HTMLButtonElement).disabled).toBe(true);
      await fireEvent.input(screen.getByLabelText("Backup Passphrase"), { target: { value: "my-secret-pass" } });
      await fireEvent.click(screen.getByRole("button", { name: "Restore" }));
      expect(await screen.findByText("Restored Drafts")).toBeTruthy();
      expect(post).toHaveBeenCalledWith("/stacks-backup/restore", {
        body: { bundle: "QUJD", passphrase: "my-secret-pass" },
      });
      expect(screen.getByText("custom")).toBeTruthy();
      expect(screen.getByText("2 links")).toBeTruthy();
    } finally {
      post.mockRestore();
    }
  });

  it("rejects invalid lock JSON locally without calling the daemon", async () => {
    const post = vi.spyOn(api, "POST");
    try {
      render(Harness, { props: { client: new QueryClient(), onClose: () => {} } });
      const lockInput = screen.getByLabelText("Backup or Lock File") as HTMLInputElement;
      await pickFile(lockInput, "bad.json", "{not json", "application/json");
      expect(screen.getByRole("alert").textContent).toContain("Could not read lock file JSON.");
      expect((screen.getByRole("button", { name: "Restore" }) as HTMLButtonElement).disabled).toBe(true);
      expect(post).not.toHaveBeenCalled();
    } finally {
      post.mockRestore();
    }
  });

  it("lists the host lock's stacks to start and leaves the unticked ones stopped", async () => {
    const get = vi.spyOn(api, "GET").mockResolvedValue({
      data: { version: 1, stacks: [{ name: "immich" }, { name: "plex" }] },
      response: new Response(null, { status: 200 }),
    } as never);
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { restored: ["immich", "plex"], starting: ["immich"], resealed: [], skipped: {}, skips: [] },
      response: new Response(null, { status: 200 }),
    } as never);
    try {
      render(Harness, { props: { client: new QueryClient(), onClose: () => {} } });
      const plex = (await screen.findByLabelText("plex")) as HTMLInputElement;
      expect(plex.checked).toBe(true);
      await fireEvent.click(plex);
      await fireEvent.click(screen.getByRole("button", { name: "Restore" }));
      expect(await screen.findByText("Starting in Order")).toBeTruthy();
      expect(post).toHaveBeenCalledWith("/stacks-lock/restore", {
        body: { use_host_lock: true, start: ["immich"] },
      });
    } finally {
      get.mockRestore();
      post.mockRestore();
    }
  });
});
