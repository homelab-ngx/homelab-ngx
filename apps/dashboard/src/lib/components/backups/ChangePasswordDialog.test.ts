import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import type { Destination } from "../../backups.ts";
import ChangePasswordDialog from "./ChangePasswordDialog.svelte";

const dest = {
  id: 5,
  name: "Offsite",
  kind: "restic",
  restic: { repository: "b2:bucket:repo", env_names: [] },
  delete_removed: false,
  keep: { daily: 7, weekly: 4, monthly: 6, yearly: 0 },
  password_confirmed: true,
  used_by: [],
  last_check: null,
  summary: null,
  created_at: "",
  updated_at: "",
} as Destination;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("ChangePasswordDialog", () => {
  it("sends a chosen password once the name is typed, and hands back the new kit", async () => {
    const result = { destination: dest, recovery_kit: "RESTIC_PASSWORD=chosen-password-1\n", key_id: "k" };
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: result, response: new Response() } as never);
    const onChanged = vi.fn();
    render(ChangePasswordDialog, { props: { destination: dest, onChanged, onClose: () => {} } });

    const button = screen.getByRole("button", { name: "Change Password" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Type Offsite to change it"), { target: { value: "Offsite" } });
    await fireEvent.input(screen.getByPlaceholderText("Generated"), { target: { value: "short" } });
    expect(screen.getByText(/12 to 128 characters/)).toBeTruthy();
    expect(button.disabled).toBe(true);
    await fireEvent.input(screen.getByPlaceholderText("Generated"), { target: { value: "chosen-password-1" } });
    expect(button.disabled).toBe(false);
    await fireEvent.click(button);

    await waitFor(() => expect(onChanged).toHaveBeenCalledWith(result));
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/change-password", {
      params: { path: { id: 5 } },
      body: { confirm: "Offsite", password: "chosen-password-1" },
    });
  });

  it("leaves the password out to have one generated, and shows the server's refusal", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      error: { status: 409, code: "destination_busy", detail: "destination is in use: a backup copies to it; try again when it ends" },
      response: new Response(null, { status: 409 }),
    } as never);
    const onChanged = vi.fn();
    render(ChangePasswordDialog, { props: { destination: dest, onChanged, onClose: () => {} } });
    await fireEvent.input(screen.getByLabelText("Type Offsite to change it"), { target: { value: "Offsite" } });
    await fireEvent.click(screen.getByRole("button", { name: "Change Password" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toMatch(/backup copies to it/));
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/change-password", {
      params: { path: { id: 5 } },
      body: { confirm: "Offsite" },
    });
    expect(onChanged).not.toHaveBeenCalled();
  });
});
