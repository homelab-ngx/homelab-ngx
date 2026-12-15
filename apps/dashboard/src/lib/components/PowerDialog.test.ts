import { QueryClient } from "@tanstack/svelte-query";
import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import PowerDialogHarness from "./PowerDialogHarness.test.svelte";

describe("PowerDialog", () => {
  it("shows critical warnings for restores and disk operations and offers wait, cancel, and immediate action", async () => {
    const get = vi.spyOn(api, "GET").mockImplementation((path: string) => {
      if (path === "/system/power") {
        return Promise.resolve({
          data: {
            phase: "idle",
            steps: [],
            busy: [],
            affected_jobs: [
              { id: 1, feature: "restore", action: "restore.stack", target_label: "Immich", state: "running", impact: "restore", severity: "critical", can_cancel: false },
              { id: 2, feature: "storage", action: "storage.disk_remove", target_label: "/dev/sdb", state: "running", impact: "disk_operation", severity: "critical", can_cancel: false },
              { id: 3, feature: "backups", action: "backup.run", target_label: "Nightly", state: "running", impact: "backup", severity: "warning", can_cancel: true },
            ],
            frozen: [],
            boot_id: "b1",
            expected_seconds: 90,
          },
          response: new Response(null, { status: 200 }),
        }) as never;
      }
      return Promise.resolve({ data: [], response: new Response(null, { status: 200 }) }) as never;
    });
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        phase: "idle",
        steps: [],
        busy: [],
        affected_jobs: [],
        frozen: [],
        boot_id: "b1",
        expected_seconds: 90,
        deferred: { action: "reboot", job_id: 9, created_at: "2026-12-15T18:00:00Z" },
      },
      response: new Response(null, { status: 202 }),
    } as never);
    const onClose = vi.fn();

    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(PowerDialogHarness, { props: { client, action: "reboot", onClose } });

      await vi.waitFor(() => expect(screen.getByText("Critical work in progress")).toBeTruthy());
      const body = document.body.textContent ?? "";
      expect(body).toContain("Restore Stack: Immich");
      expect(body).toContain("Remove Disk: /dev/sdb");
      expect(body).toContain("Backup Run: Nightly");
      expect(body).toContain("Stopping a restore leaves data incomplete");
      expect(body).toContain("Stopping a disk operation can leave array data unbalanced");
      expect(body).toContain("New scheduled jobs stay on hold while waiting.");

      expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Reboot Now" })).toBeTruthy();
      const waitBtn = screen.getByRole("button", { name: "Reboot When Jobs Finish" });
      expect(waitBtn).toBeTruthy();

      await fireEvent.click(waitBtn);
      await vi.waitFor(() =>
        expect(post).toHaveBeenCalledWith("/system/power", { body: { action: "reboot", thaw: false, wait_for_jobs: true } }),
      );
      expect(onClose).toHaveBeenCalled();
    } finally {
      get.mockRestore();
      post.mockRestore();
    }
  });
});
