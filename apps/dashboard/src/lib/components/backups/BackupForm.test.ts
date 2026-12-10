import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../../api/client.ts";
import type { Backup, Coverage, Destination } from "../../backups.ts";
import BackupForm from "./BackupForm.svelte";

const coverage: Coverage = {
  uncovered: 1,
  warn: true,
  stacks: [
    {
      stack: "immich",
      running: true,
      prepare: "",
      covered_by: ["Other"],
      ignored: false,
      folders: [
        { key: "UPLOAD_DIR", label: "Library", host_path: "/pool/immich", excludes: [{ pattern: "/thumbs/**", reason: "rebuilt" }], problem: "", covered_by: ["Other"] },
        { key: "/var/backup", label: "Database dumps", host_path: "/cache/appdata/stacks/immich/root/var/backup", excludes: [], problem: "", covered_by: [] },
      ],
    },
    {
      stack: "stopped-app",
      running: false,
      prepare: "",
      covered_by: [],
      ignored: false,
      folders: [
        { key: "/data", label: "Stopped data", host_path: "/pool/stopped", excludes: [], problem: "", covered_by: [] },
      ],
    },
  ],
};
const destinations = [
  { id: 3, name: "Backblaze", kind: "s3", password_confirmed: false, used_by: [] },
  { id: 4, name: "Disk", kind: "restic", password_confirmed: false, used_by: [] },
] as unknown as Destination[];

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("BackupForm", () => {
  it("creates a backup from whole stacks with skipped folders, server settings and a destination", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: {}, response: new Response() } as never);
    const onSaved = vi.fn();
    const onConfirmPassword = vi.fn();
    render(BackupForm, {
      props: { backup: null, coverage, destinations, preselect: ["immich"], onSaved, onClose: () => {}, onConfirmPassword },
    });

    expect(screen.getByText(/Also in Other/)).toBeTruthy();
    expect((screen.getByLabelText("immich") as HTMLInputElement).checked).toBe(true);
    // Untick Library to skip it while keeping Database dumps.
    const libraryBox = screen.getByLabelText("immich: Library") as HTMLInputElement;
    expect(libraryBox.checked).toBe(true);
    await fireEvent.click(libraryBox);
    expect(libraryBox.checked).toBe(false);

    const save = screen.getByRole("button", { name: "Create Backup" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "Everything" } });
    await fireEvent.click(screen.getByLabelText(/^Server Settings/));
    await fireEvent.click(screen.getByLabelText(/Backblaze/));
    // A restic destination whose recovery kit is not saved offers the way to save it.
    await fireEvent.click(screen.getByRole("button", { name: "Save Recovery Kit…" }));
    expect(onConfirmPassword).toHaveBeenCalledWith(destinations[1]);

    expect(save.disabled).toBe(false);
    await fireEvent.click(save);
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(post).toHaveBeenCalledWith("/backups", {
      body: {
        name: "Everything",
        enabled: true,
        schedule: "0 4 * * *",
        bwlimit: "",
        transfers: 0,
        healthcheck_url: "",
        destination_ids: [3],
        sources: [
          { kind: "server", excludes: [], size_only: false },
          { kind: "stack", stack: "immich", skip_folders: ["UPLOAD_DIR"], excludes: [], size_only: false },
        ],
      },
    });
  });

  it("selects all running stacks and posts what is left ticked", async () => {
    const wide: Coverage = {
      uncovered: 2,
      warn: true,
      stacks: [
        ...coverage.stacks,
        {
          stack: "media",
          running: true,
          prepare: "",
          covered_by: [],
          ignored: false,
          folders: [],
        },
      ],
    };
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: {}, response: new Response() } as never);
    const onSaved = vi.fn();
    render(BackupForm, { props: { backup: null, coverage: wide, destinations, onSaved, onClose: () => {}, onConfirmPassword: () => {} } });
    const box = (name: string | RegExp) => screen.getByLabelText(name) as HTMLInputElement;

    await fireEvent.click(screen.getByRole("button", { name: "Select all stacks" }));
    expect(screen.getByRole("button", { name: "Deselect all stacks" })).toBeTruthy();
    expect(box(/^Server Settings/).checked).toBe(false);
    expect(box("immich").checked && box("media").checked).toBe(true);
    await fireEvent.click(box("media"));
    expect(screen.getByRole("button", { name: "Select all stacks" })).toBeTruthy();

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "All of it" } });
    await fireEvent.click(screen.getByLabelText(/Backblaze/));
    await fireEvent.click(screen.getByRole("button", { name: "Create Backup" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const sent = post.mock.calls.at(-1)?.[1] as unknown as { body: { sources: { stack?: string }[] } };
    expect(sent.body.sources.map((s) => s.stack)).toEqual(["immich"]);
  });

  it("hides stopped stacks from a new backup while keeping already-selected stopped stacks intact when editing", async () => {
    const patch = vi.spyOn(api, "PATCH").mockResolvedValue({ data: {}, response: new Response() } as never);
    const onSaved = vi.fn();

    // New backup: stopped-app is hidden.
    const first = render(BackupForm, {
      props: { backup: null, coverage, destinations, onSaved, onClose: () => {}, onConfirmPassword: () => {} },
    });
    expect(screen.queryByText(/stopped-app/)).toBeNull();
    first.unmount();

    // Existing backup including stopped-app keeps it intact and not as an orphan.
    const existing = {
      id: 7,
      name: "Nightly",
      enabled: true,
      schedule: "0 4 * * *",
      bwlimit: "",
      transfers: 0,
      healthcheck_url: "",
      destinations: [{ id: 3, name: "Backblaze", kind: "s3", ready: true }],
      sources: [
        {
          kind: "stack",
          stack: "stopped-app",
          skip_folders: [],
          path: "",
          remote_path: null,
          excludes: [],
          size_only: false,
          label: "stopped-app",
          host_path: "",
          folders: [{ key: "/data", label: "Stopped data", host_path: "/pool/stopped", skipped: false, excludes: [], problem: "" }],
          problem: "",
        },
      ],
      running: false,
      previewing: false,
      has_preview: false,
      overdue: false,
      last_run: null,
      last_success: null,
      next_run: null,
      recent_runs: [],
      created_at: "",
      updated_at: "",
    } as Backup;

    render(BackupForm, {
      props: { backup: existing, coverage, destinations, onSaved, onClose: () => {}, onConfirmPassword: () => {} },
    });
    expect(screen.queryByText("Removed Stacks")).toBeNull();
    expect((screen.getByLabelText("stopped-app") as HTMLInputElement).checked).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const sent = patch.mock.calls.at(-1)?.[1] as unknown as { body: { sources: { stack?: string }[] } };
    expect(sent.body.sources.map((s) => s.stack)).toEqual(["stopped-app"]);
  });
});
