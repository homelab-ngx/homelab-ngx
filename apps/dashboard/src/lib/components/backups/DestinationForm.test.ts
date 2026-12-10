import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import Harness from "./DestinationFormHarness.test.svelte";

const client = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("DestinationForm", () => {
  it("asks new or existing first, labels S3 as cannot be restored, and submits new restic with intent", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        destination: {
          id: 1,
          name: "Offsite",
          kind: "restic",
          restic: { repository: "/mnt/repo", env_names: [] },
          delete_removed: false,
          keep: { daily: 7, weekly: 4, monthly: 6, yearly: 0 },
          password_confirmed: false,
          used_by: [],
          last_check: null,
          summary: null,
          created_at: "",
          updated_at: "",
        },
        generated_password: "gen",
        recovery_kit: "RESTIC_PASSWORD=gen\n",
      },
      response: new Response(),
    } as never);
    const onSaved = vi.fn();
    render(Harness, { props: { client: client(), destination: null, onSaved, onClose: () => {} } });

    expect(screen.getByLabelText(/New Backup Location/)).toBeTruthy();
    expect(screen.getByLabelText(/Existing Backup/)).toBeTruthy();
    expect(screen.getByText("Cannot be restored")).toBeTruthy();

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "Offsite" } });
    await fireEvent.input(screen.getByPlaceholderText(/s3\.example\.com/), { target: { value: "/mnt/repo" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add Destination" }));

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(post).toHaveBeenCalledWith("/backup-destinations", {
      body: expect.objectContaining({
        name: "Offsite",
        kind: "restic",
        restic: expect.objectContaining({ intent: "new", repository: "/mnt/repo" }),
      }),
    });
  });

  it("probes an existing backup, shows its per-server summary before saving, and saves on confirmation", async () => {
    const post = vi.spyOn(api, "POST").mockImplementation(((path: string) => {
      if (path === "/backup-destinations/probe") {
        return Promise.resolve({
          data: {
            ok: true,
            status: "ok",
            detail: "",
            repo_version: 2,
            summary: {
              updated_at: "2026-12-10T10:00:00Z",
              servers: [
                {
                  server_id: "srv-1",
                  server_name: "homelab",
                  stacks: 28,
                  last_backup: "2026-12-09T10:00:00Z",
                  core_version: "0.7.3",
                },
              ],
            },
          },
          response: new Response(),
        });
      }
      return Promise.resolve({
        data: {
          destination: {
            id: 2,
            name: "OldBox",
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
          },
        },
        response: new Response(),
      });
    }) as never);

    const onSaved = vi.fn();
    render(Harness, { props: { client: client(), destination: null, onSaved, onClose: () => {} } });

    await fireEvent.click(screen.getByLabelText(/Existing Backup/));
    expect(screen.queryByLabelText(/S3 storage/)).toBeNull();

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "OldBox" } });
    await fireEvent.input(screen.getByPlaceholderText(/s3\.example\.com/), { target: { value: "b2:bucket:repo" } });
    await fireEvent.input(screen.getByLabelText("Repository Password"), { target: { value: "my-secret" } });

    await fireEvent.click(screen.getByRole("button", { name: "Check Backup" }));
    await waitFor(() => expect(screen.getByText("Found in Backup")).toBeTruthy());
    expect(screen.getByText("homelab")).toBeTruthy();
    expect(screen.getByText("28")).toBeTruthy();
    expect(screen.getByText("0.7.3")).toBeTruthy();
    expect(onSaved).not.toHaveBeenCalled();

    // Changing password invalidates the earlier probe and returns to Check Backup.
    await fireEvent.input(screen.getByLabelText("Repository Password"), { target: { value: "my-secret-2" } });
    expect(screen.queryByText("Found in Backup")).toBeNull();
    expect(screen.getByRole("button", { name: "Check Backup" })).toBeTruthy();

    // Re-probe and then save.
    await fireEvent.click(screen.getByRole("button", { name: "Check Backup" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Add Destination" })).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Add Destination" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(post).toHaveBeenLastCalledWith("/backup-destinations", {
      body: expect.objectContaining({
        name: "OldBox",
        kind: "restic",
        restic: expect.objectContaining({ intent: "existing", repository: "b2:bucket:repo", password: "my-secret-2" }),
      }),
    });
  });

  it("shows the probe error and does not save when the existing backup fails verification", async () => {
    vi.spyOn(api, "POST").mockResolvedValue({
      data: {
        ok: false,
        status: "old_format",
        detail: 'This repository uses restic format 1. Upgrade it with "restic migrate upgrade_repo_v2" before adding it.',
        repo_version: 1,
        summary: null,
      },
      response: new Response(),
    } as never);
    const onSaved = vi.fn();
    render(Harness, { props: { client: client(), destination: null, initialIntent: "existing", onSaved, onClose: () => {} } });

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "Legacy" } });
    await fireEvent.input(screen.getByPlaceholderText(/s3\.example\.com/), { target: { value: "/mnt/v1" } });
    await fireEvent.input(screen.getByLabelText("Repository Password"), { target: { value: "pw" } });
    await fireEvent.click(screen.getByRole("button", { name: "Check Backup" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("restic migrate upgrade_repo_v2"));
    expect(onSaved).not.toHaveBeenCalled();
  });
});
