import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import type { Destination, RestoreOperation, RestorePlan } from "../../backups.ts";
import RestoreDialog from "./RestoreDialog.svelte";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const resticDest: Destination = {
  id: 3,
  name: "Offsite",
  kind: "restic",
  restic: { repository: "/mnt/repo", env_names: [] },
  delete_removed: false,
  keep: { daily: 7, weekly: 0, monthly: 0, yearly: 0 },
  password_confirmed: true,
  used_by: [],
  last_check: null,
  summary: {
    updated_at: "2026-12-10T22:00:00Z",
    servers: [
      {
        server_id: "srv-old",
        server_name: "oldbox",
        stacks: 2,
        last_backup: "2026-12-10T20:00:00Z",
        core_version: "0.7.10",
      },
    ],
  },
  created_at: "",
  updated_at: "",
};

describe("RestoreDialog", () => {
  it("shows folder checklist, blocks missing array until fixed or skipped, shows D17 refusal, and starts restore", async () => {
    const plan: RestorePlan = {
      destination_id: 3,
      destination_name: "Offsite",
      server_id: "srv-old",
      app_data_path: "/var/lib/homelab/appdata/stacks",
      arrays: ["/pool"],
      stacks: [
        {
          stack: "pgcheck",
          snapshot_id: "snap-pg-full",
          short_id: "snap-pg",
          taken_at: "2026-12-10T20:00:00Z",
          core_version: "0.7.10",
          commit: "01234567",
          nixpkgs_rev: "fedcba98",
          installed: false,
          error_code: "",
          error: "",
          folders: [
            {
              key: "PGDATA",
              label: "PostgreSQL",
              kind: "path_variable",
              variable: "PGDATA",
              original_path: "/pool2/pgcheck",
              default_target: "/pool2/pgcheck",
              size_bytes: 4096,
              missing_array: true,
              missing_array_path: "/pool2",
            },
          ],
        },
        {
          stack: "future",
          snapshot_id: "snap-future",
          short_id: "snap-fut",
          taken_at: "2026-12-10T20:00:00Z",
          core_version: "0.9.0",
          commit: "",
          nixpkgs_rev: "",
          installed: false,
          update_required: "0.9.0",
          error_code: "update_required",
          error: "Update this server to core 0.9.0 or later first",
          folders: [],
        },
      ],
    };

    const startedOp: RestoreOperation = {
      id: 9,
      destination_id: 3,
      destination_name: "Offsite",
      server_id: "srv-old",
      started_at: "2026-12-10T22:01:00Z",
      finished_at: null,
      result: "running",
      error: "",
      stacks: [],
    };

    const post = vi.spyOn(api, "POST").mockImplementation(((path: string) => {
      if (path === "/backup-destinations/{id}/restore-plan") {
        return Promise.resolve({ data: plan, response: new Response() });
      }
      if (path === "/backup-destinations/{id}/restore") {
        return Promise.resolve({ data: startedOp, response: new Response() });
      }
      throw new Error("unexpected POST " + path);
    }) as never);

    const onStarted = vi.fn();
    render(RestoreDialog, { props: { destination: resticDest, onStarted, onClose: () => {} } });

    await waitFor(() => expect(screen.getByText("Update this server to core 0.9.0 or later first")).toBeTruthy());

    // Submit is disabled while PGDATA targets missing array /pool2.
    const submit = screen.getByRole("button", { name: "Restore 1 Stack" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    // Changing the target path to mounted /pool unlocks restore.
    const input = screen.getByLabelText("Target path for PostgreSQL in pgcheck");
    await fireEvent.input(input, { target: { value: "/pool/pgcheck" } });
    await waitFor(() => expect(submit.disabled).toBe(false));

    await fireEvent.click(submit);
    await waitFor(() => expect(onStarted).toHaveBeenCalledWith(startedOp));
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/restore", {
      params: { path: { id: 3 } },
      body: {
        server_id: "srv-old",
        stacks: [
          {
            stack: "pgcheck",
            snapshot_id: "snap-pg-full",
            folders: [{ key: "PGDATA", target: "/pool/pgcheck", skip: false }],
          },
        ],
      },
    });
  });

  it("handles installed-stack newer-commit guard and sends restore_settings and restore_version", async () => {
    const plan: RestorePlan = {
      destination_id: 3,
      destination_name: "Offsite",
      server_id: "srv-old",
      app_data_path: "/cache/appdata",
      arrays: ["/cache", "/pool"],
      stacks: [
        {
          stack: "photos",
          snapshot_id: "snap-photos-2",
          short_id: "snap-pho",
          taken_at: "2026-12-10T20:00:00Z",
          core_version: "0.7.10",
          commit: "22222222",
          nixpkgs_rev: "fedcba98",
          installed: true,
          state_dir: "/cache/appdata/photos",
          autostart: true,
          running: true,
          installed_commit: "11111111",
          newer_commit: true,
          error_code: "",
          error: "",
          folders: [
            {
              key: "/var/lib/photos",
              label: "Database",
              kind: "state",
              original_path: "/cache/appdata/photos/root/var/lib/photos",
              default_target: "/cache/appdata/photos/root/var/lib/photos",
              size_bytes: 2048,
              missing_array: false,
            },
          ],
        },
      ],
    };

    const startedOp: RestoreOperation = {
      id: 10,
      destination_id: 3,
      destination_name: "Offsite",
      server_id: "srv-old",
      started_at: "2026-12-10T22:01:00Z",
      finished_at: null,
      result: "running",
      error: "",
      stacks: [],
    };

    const post = vi.spyOn(api, "POST").mockImplementation(((path: string) => {
      if (path === "/backup-destinations/{id}/restore-plan") {
        return Promise.resolve({ data: plan, response: new Response() });
      }
      if (path === "/backup-destinations/{id}/restore") {
        return Promise.resolve({ data: startedOp, response: new Response() });
      }
      throw new Error("unexpected POST " + path);
    }) as never);

    const onStarted = vi.fn();
    render(RestoreDialog, {
      props: {
        destination: resticDest,
        initialServerId: "srv-old",
        initialStacks: [{ stack: "photos", snapshot_id: "snap-photos-2" }],
        onStarted,
        onClose: () => {},
      },
    });

    const submit = (await screen.findByRole("button", { name: "Restore 1 Stack" })) as HTMLButtonElement;
    // Visible warning at the top of the plan when an installed stack is ticked.
    expect(screen.getByRole("status").textContent).toContain("replaces the current data of 1 installed stack");
    expect(screen.getByRole("status").textContent).toContain("photos.old");
    // Blocked because snapshot is from a newer commit and Restore Version is unchecked.
    expect(submit.disabled).toBe(true);

    await fireEvent.click(screen.getByRole("checkbox", { name: "Restore Settings for photos" }));
    await fireEvent.click(screen.getByRole("checkbox", { name: "Restore Version for photos" }));
    await waitFor(() => expect(submit.disabled).toBe(false));

    await fireEvent.click(submit);
    await waitFor(() => expect(onStarted).toHaveBeenCalledWith(startedOp));
    expect(post).toHaveBeenCalledWith("/backup-destinations/{id}/restore", {
      params: { path: { id: 3 } },
      body: {
        server_id: "srv-old",
        stacks: [
          {
            stack: "photos",
            snapshot_id: "snap-photos-2",
            restore_settings: true,
            restore_version: true,
            folders: undefined,
          },
        ],
      },
    });
  });
});
