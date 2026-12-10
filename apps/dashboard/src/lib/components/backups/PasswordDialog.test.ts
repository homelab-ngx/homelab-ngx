import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import type { Destination } from "../../backups.ts";
import PasswordDialog from "./PasswordDialog.svelte";

const dest = {
  id: 5,
  name: "Offsite",
  kind: "restic",
  restic: { repository: "b2:bucket:repo", env_names: ["B2_ACCOUNT_KEY"] },
  delete_removed: false,
  keep: { daily: 7, weekly: 4, monthly: 6, yearly: 0 },
  password_confirmed: false,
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

describe("PasswordDialog", () => {
  it("shows the generated recovery kit and confirms it before closing", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: { ...dest, password_confirmed: true }, response: new Response() } as never);
    const onDone = vi.fn();
    const kit = "# homelab-ngx backup recovery kit: Offsite\nRESTIC_REPOSITORY=b2:bucket:repo\nRESTIC_PASSWORD=gen-pw\nB2_ACCOUNT_KEY=k1\n";

    render(PasswordDialog, { props: { destination: dest, generated: "gen-pw", recoveryKit: kit, onDone } });

    expect(screen.getByLabelText("Recovery kit").textContent).toContain("B2_ACCOUNT_KEY=k1");
    const dl = screen.getByRole("link", { name: "Download Recovery Kit" }) as HTMLAnchorElement;
    expect(dl.getAttribute("download")).toBe("Offsite-recovery-kit.txt");

    await fireEvent.click(screen.getByRole("button", { name: "I Have Saved It" }));
    await waitFor(() => expect(onDone).toHaveBeenCalledWith(true));
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/confirm-password", { params: { path: { id: 5 } } });
  });

  it("reveals the recovery kit behind name confirmation", async () => {
    const kit = "# homelab-ngx backup recovery kit: Offsite\nRESTIC_REPOSITORY=b2:bucket:repo\nRESTIC_PASSWORD=stored-pw\nB2_ACCOUNT_KEY=k1\n";
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: { password: "stored-pw", recovery_kit: kit },
      response: new Response(),
    } as never);

    render(PasswordDialog, { props: { destination: { ...dest, password_confirmed: true }, onDone: () => {} } });

    const btn = screen.getByRole("button", { name: "Show Recovery Kit" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText(/Type Offsite/), { target: { value: "Offsite" } });
    expect(btn.disabled).toBe(false);
    await fireEvent.click(btn);

    await waitFor(() => expect(screen.getByLabelText("Recovery kit").textContent).toContain("RESTIC_PASSWORD=stored-pw"));
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/reveal-password", {
      params: { path: { id: 5 } },
      body: { confirm: "Offsite" },
    });
    expect(screen.getByRole("link", { name: "Download Recovery Kit" })).toBeTruthy();
  });
});
