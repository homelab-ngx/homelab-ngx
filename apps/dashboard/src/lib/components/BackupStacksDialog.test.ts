import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api/client.ts";
import BackupStacksDialog from "./BackupStacksDialog.svelte";

afterEach(cleanup);

describe("BackupStacksDialog", () => {
  it("validates passphrase length and confirmation before enabling download", async () => {
    render(BackupStacksDialog, { props: { onClose: () => {} } });
    const submit = screen.getByRole("button", { name: "Download Backup" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    await fireEvent.input(screen.getByLabelText("Passphrase"), { target: { value: "short" } });
    expect(screen.getByText("Use at least 8 characters.")).toBeTruthy();
    expect(submit.disabled).toBe(true);

    await fireEvent.input(screen.getByLabelText("Passphrase"), { target: { value: "long-passphrase" } });
    await fireEvent.input(screen.getByLabelText("Confirm Passphrase"), { target: { value: "different" } });
    expect(screen.getByText("Passphrases do not match.")).toBeTruthy();
    expect(submit.disabled).toBe(true);

    await fireEvent.input(screen.getByLabelText("Confirm Passphrase"), { target: { value: "long-passphrase" } });
    expect(submit.disabled).toBe(false);
  });

  it("downloads the encrypted archive and closes on success", async () => {
    const blob = new Blob(["encrypted-age-bytes"], { type: "application/octet-stream" });
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: blob,
      response: new Response(blob, {
        status: 200,
        headers: { "Content-Disposition": 'attachment; filename="homelab-stacks-2026-12-09.age"' },
      }),
    } as never);
    const createUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:test");
    const revokeUrl = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const onClose = vi.fn();
    try {
      render(BackupStacksDialog, { props: { onClose } });
      await fireEvent.input(screen.getByLabelText("Passphrase"), { target: { value: "strong-passphrase" } });
      await fireEvent.input(screen.getByLabelText("Confirm Passphrase"), { target: { value: "strong-passphrase" } });
      await fireEvent.click(screen.getByRole("button", { name: "Download Backup" }));
      await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
      expect(post).toHaveBeenCalledWith("/stacks-backup", {
        body: { passphrase: "strong-passphrase" },
        parseAs: "blob",
      });
    } finally {
      post.mockRestore();
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });
});
