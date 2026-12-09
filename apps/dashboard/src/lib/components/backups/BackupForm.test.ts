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
      folders: [
        { key: "UPLOAD_DIR", label: "Library", host_path: "/pool/immich", excludes: [{ pattern: "/thumbs/**", reason: "rebuilt" }], problem: "", covered_by: ["Other"], ignored: false },
        { key: "/var/backup", label: "Database dumps", host_path: "/cache/appdata/stacks/immich/root/var/backup", excludes: [], problem: "", covered_by: [], ignored: true },
      ],
    },
    {
      stack: "stopped-app",
      running: false,
      prepare: "",
      folders: [
        { key: "/data", label: "Stopped data", host_path: "/pool/stopped", excludes: [], problem: "", covered_by: [], ignored: false },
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
  it("creates a backup from the ticked folders, the server settings and a destination", async () => {
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: {}, response: new Response() } as never);
    const onSaved = vi.fn();
    const onConfirmPassword = vi.fn();
    render(BackupForm, {
      props: { backup: null, coverage, destinations, preselect: [{ stack: "immich", key: "/var/backup" }], onSaved, onClose: () => {}, onConfirmPassword },
    });

    expect(screen.getByText(/Also in Other/)).toBeTruthy();
    expect((screen.getByLabelText(/Database dumps/) as HTMLInputElement).checked).toBe(true);
    const save = screen.getByRole("button", { name: "Create Backup" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "Everything" } });
    await fireEvent.click(screen.getByLabelText(/^Server Settings/));
    await fireEvent.click(screen.getByLabelText(/Backblaze/));
    // A restic destination whose password is not saved offers the way to save it.
    await fireEvent.click(screen.getByRole("button", { name: "Save Password…" }));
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
          { kind: "core", excludes: [], size_only: false },
          { kind: "stack", stack: "immich", folder: "/var/backup", excludes: [], size_only: false },
        ],
      },
    });
  });

  it("selects every folder that can be found, per stack and for all, and posts what is left ticked", async () => {
    const wide: Coverage = {
      uncovered: 4,
      warn: true,
      stacks: [
        ...coverage.stacks,
        {
          stack: "media",
          running: true,
          prepare: "",
          folders: [
            { key: "/cache/appdata", label: "App settings", host_path: "/x/appdata", excludes: [], problem: "", covered_by: [], ignored: false },
            { key: "/var/lib/qui", label: "qui settings", host_path: "/x/qui", excludes: [], problem: "", covered_by: [], ignored: false },
            { key: "MISSING_DIR", label: "Lost folder", host_path: "", excludes: [], problem: "the variable has no value", covered_by: [], ignored: false },
          ],
        },
      ],
    };
    const post = vi.spyOn(api, "POST").mockResolvedValue({ data: {}, response: new Response() } as never);
    const onSaved = vi.fn();
    render(BackupForm, { props: { backup: null, coverage: wide, destinations, onSaved, onClose: () => {}, onConfirmPassword: () => {} } });
    const box = (name: RegExp) => screen.getByLabelText(name) as HTMLInputElement;

    // One stack.
    await fireEvent.click(screen.getByRole("button", { name: "Select all folders of media" }));
    expect(box(/App settings/).checked && box(/qui settings/).checked).toBe(true);
    expect(box(/Lost folder/).checked).toBe(false);
    expect(box(/Lost folder/).disabled).toBe(true);
    expect(box(/Library/).checked).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Deselect all folders of media" }));
    expect(box(/App settings/).checked).toBe(false);

    // Everything, then one off again.
    await fireEvent.click(screen.getByRole("button", { name: "Select all recommended folders" }));
    expect(screen.getByRole("button", { name: "Deselect all recommended folders" })).toBeTruthy();
    expect(box(/^Server Settings/).checked).toBe(false);
    await fireEvent.click(box(/qui settings/));
    expect(screen.getByRole("button", { name: "Select all recommended folders" })).toBeTruthy();

    await fireEvent.input(screen.getByLabelText("Name"), { target: { value: "All of it" } });
    await fireEvent.click(screen.getByLabelText(/Backblaze/));
    await fireEvent.click(screen.getByRole("button", { name: "Create Backup" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const sent = post.mock.calls.at(-1)?.[1] as unknown as { body: { sources: { stack?: string; folder?: string }[] } };
    expect(sent.body.sources.map((s) => `${s.stack}:${s.folder}`)).toEqual(["immich:UPLOAD_DIR", "immich:/var/backup", "media:/cache/appdata"]);
  });

  it("hides stopped stacks from a new backup while keeping already-selected stopped folders intact when editing", async () => {
    const patch = vi.spyOn(api, "PATCH").mockResolvedValue({ data: {}, response: new Response() } as never);
    const onSaved = vi.fn();

    // New backup: stopped-app is hidden, ignored folder on running immich stays selectable.
    const first = render(BackupForm, {
      props: { backup: null, coverage, destinations, onSaved, onClose: () => {}, onConfirmPassword: () => {} },
    });
    expect(screen.queryByText(/Stopped data/)).toBeNull();
    expect(screen.getByLabelText(/Database dumps/)).toBeTruthy();
    first.unmount();

    // Existing backup including stopped-app:/data keeps it intact and not as an orphan.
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
          folder: "/data",
          path: "",
          remote_path: null,
          excludes: [],
          declared_excludes: [],
          size_only: false,
          label: "stopped-app: Stopped data",
          host_path: "/pool/stopped",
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
    expect(screen.queryByText("No Longer Recommended")).toBeNull();
    expect((screen.getByLabelText(/Stopped data/) as HTMLInputElement).checked).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const sent = patch.mock.calls.at(-1)?.[1] as unknown as { body: { sources: { stack?: string; folder?: string }[] } };
    expect(sent.body.sources.map((s) => `${s.stack}:${s.folder}`)).toEqual(["stopped-app:/data"]);
  });
});
