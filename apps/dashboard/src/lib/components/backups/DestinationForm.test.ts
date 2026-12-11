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
    await fireEvent.change(screen.getByRole("combobox"), { target: { value: "local" } });
    await fireEvent.input(screen.getByPlaceholderText("/mnt/usb/backups"), { target: { value: "/mnt/repo" } });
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
    // Backblaze takes the bucket and folder as shown on its page, and the
    // application key in named fields: the key id is a value, never a name.
    await fireEvent.change(screen.getByRole("combobox"), { target: { value: "b2" } });
    await fireEvent.input(screen.getByPlaceholderText("s3.eu-central-003.backblazeb2.com"), { target: { value: "eu-central-003" } });
    await fireEvent.input(screen.getByPlaceholderText("bucket/homelab"), { target: { value: "bucket/repo" } });
    expect(screen.getByText("s3:https://s3.eu-central-003.backblazeb2.com/bucket/repo")).toBeTruthy();
    await fireEvent.input(screen.getByLabelText("Key ID"), { target: { value: "003af0096097f7a0000000013" } });
    await fireEvent.input(screen.getByLabelText("Application Key"), { target: { value: "app-key" } });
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
        restic: expect.objectContaining({
          intent: "existing",
          repository: "s3:https://s3.eu-central-003.backblazeb2.com/bucket/repo",
          password: "my-secret-2",
          env: { AWS_ACCESS_KEY_ID: "003af0096097f7a0000000013", AWS_SECRET_ACCESS_KEY: "app-key" },
        }),
      }),
    });
  });

  it("says what it is doing and how long it has waited while the storage answers", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    let answer: (v: unknown) => void = () => {};
    vi.spyOn(api, "POST").mockReturnValue(new Promise((r) => (answer = r)) as never);
    render(Harness, { props: { client: client(), destination: null, onSaved: () => {}, onClose: () => {} } });

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "Offsite" } });
    await fireEvent.change(screen.getByRole("combobox"), { target: { value: "local" } });
    await fireEvent.input(screen.getByPlaceholderText("/mnt/usb/backups"), { target: { value: "/mnt/repo" } });
    await fireEvent.click(screen.getByRole("button", { name: "Add Destination" }));

    expect(screen.getByRole("status").textContent).toContain("creating the repository");
    await vi.advanceTimersByTimeAsync(12_000);
    expect(screen.getByRole("status").textContent).toContain("12 seconds so far");

    answer({ data: undefined, error: { status: 422, detail: "restic could not reach the repository: Stat: The key is not valid" }, response: new Response(null, { status: 422 }) });
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("The key is not valid"));
    expect(screen.queryByRole("status")).toBeNull();
    vi.useRealTimers();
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
    await fireEvent.change(screen.getByRole("combobox"), { target: { value: "local" } });
    await fireEvent.input(screen.getByPlaceholderText("/mnt/usb/backups"), { target: { value: "/mnt/v1" } });
    await fireEvent.input(screen.getByLabelText("Repository Password"), { target: { value: "pw" } });
    await fireEvent.click(screen.getByRole("button", { name: "Check Backup" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("restic migrate upgrade_repo_v2"));
    expect(onSaved).not.toHaveBeenCalled();
  });
});
