import { QueryClient } from "@tanstack/svelte-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api/client.ts";
import type { Entry, Snapshot } from "../notifications.ts";
import Harness from "./NotificationsDialogHarness.test.svelte";

afterEach(cleanup);

describe("NotificationsDialog", () => {
  it("links open problems and history rows directly, shows urgency pills, hides not sent, and expands only expandable rows", async () => {
    const logEntries: Entry[] = [
      {
        id: 12,
        at: "2026-11-23T10:00:00Z",
        key: "stack:media",
        kind: "opened",
        severity: "alert",
        title: "Stack media failed with a very long headline that truncates",
        body: "Stack media failed\nDetailed container error line",
        deliveries: [{ channel: "ntfy", ok: false, error: "502 bad gateway", at: "2026-11-23T10:00:01Z" }],
      },
      {
        id: 11,
        at: "2026-11-22T09:00:00Z",
        key: null,
        kind: "sent",
        severity: "info",
        path: "/settings/updates",
        title: "Updated to 0.2.5",
        body: "",
        deliveries: [],
      },
      {
        id: 10,
        at: "2026-11-21T08:00:00Z",
        key: "backup:4",
        kind: "resolved",
        severity: "info",
        title: "Resolved: Backup 4 failed",
        body: "",
        deliveries: [],
      },
    ];
    vi.spyOn(api, "GET").mockImplementation(async (path: string) => {
      if (path === "/notifications/log") return { data: logEntries, response: new Response(null, { status: 200 }) } as never;
      return { data: { provider: "none" }, response: new Response(null, { status: 200 }) } as never;
    });

    const snapshot: Snapshot = {
      history: [],
      failing_channels: {},
      open: { "backup:4": { count: 1, opened_at: "2026-11-23T10:00:00Z", title: "Backup 4 failed" } },
      latest_id: 12,
      read_up_to: 12,
      unread: 0,
    };
    const onClose = vi.fn();

    render(Harness, { props: { client: new QueryClient(), snapshot, onClose } });

    const problemLink = await screen.findByRole("link", { name: "Backup 4 failed" });
    expect(problemLink.getAttribute("href")).toBe("/backups/4");
    const channelsLink = screen.getByRole("link", { name: "Edit Channels" });
    expect(channelsLink.getAttribute("href")).toBe("/settings/notifications");

    // History rows link directly instead of showing a separate "Open" link.
    const mediaLink = await screen.findByRole("link", { name: /Stack media failed with a very long headline/ });
    expect(mediaLink.getAttribute("href")).toBe("/stacks/media");
    const updateLink = screen.getByRole("link", { name: /Updated to 0\.2\.5/ });
    expect(updateLink.getAttribute("href")).toBe("/settings/updates");
    expect(updateLink.innerHTML).toContain("text-core");
    expect(screen.queryByRole("link", { name: "Open" })).toBeNull();

    // Urgency labels replace raw kind/sent pills, and "not sent" is hidden when no channels are configured.
    expect(screen.getByText("error")).toBeTruthy();
    expect(screen.getByText("info")).toBeTruthy();
    expect(screen.getByText("resolved")).toBeTruthy();
    expect(screen.queryByText(/not sent/i)).toBeNull();

    // Only the row with extra body / delivery errors gets a chevron expand button.
    expect(screen.queryByRole("button", { name: /Expand Updated to 0\.2\.5/ })).toBeNull();
    expect(screen.queryByText(/Detailed container error line/)).toBeNull();
    const expandBtn = screen.getByRole("button", { name: /Expand Stack media failed/ });
    await fireEvent.click(expandBtn);
    expect(screen.getByText(/Detailed container error line/)).toBeTruthy();
    expect(screen.getByText(/ntfy: 502 bad gateway/)).toBeTruthy();

    await fireEvent.click(mediaLink);
    expect(onClose).toHaveBeenCalled();
    vi.restoreAllMocks();
  });

  it("marks entries read on open, formats filtered delivery without error tone, and clears history while keeping open problems", async () => {
    let logEntries: Entry[] = [
      {
        id: 14,
        at: "2026-11-28T10:00:00Z",
        key: null,
        kind: "sent",
        event: "host.power",
        path: "/settings/system",
        severity: "info",
        title: "Host rebooting",
        body: "",
        deliveries: [{ channel: "Phone", ok: false, filtered: true, error: "", at: "2026-11-28T10:00:01Z" }],
      },
      {
        id: 10,
        at: "2026-11-27T10:00:00Z",
        key: "stack:media",
        kind: "sent",
        path: "/",
        severity: "alert",
        title: "Stack media updated",
        body: "",
        deliveries: [{ channel: "Phone", ok: true, error: "", at: "2026-11-27T10:00:01Z" }],
      },
    ];
    vi.spyOn(api, "GET").mockImplementation(async (path: string) => {
      if (path === "/notifications/log") return { data: logEntries, response: new Response(null, { status: 200 }) } as never;
      return { data: { provider: "none" }, response: new Response(null, { status: 200 }) } as never;
    });
    const postSpy = vi.spyOn(api, "POST").mockResolvedValue({
      data: { read_up_to: 14, unread: 0 },
      response: new Response(null, { status: 200 }),
    } as never);
    const deleteSpy = vi.spyOn(api, "DELETE").mockImplementation(async () => {
      logEntries = [];
      return { data: undefined, response: new Response(null, { status: 204 }) } as never;
    });

    const snapshot: Snapshot = {
      history: [],
      failing_channels: {},
      open: { "backup:4": { count: 1, opened_at: "2026-11-28T09:00:00Z", title: "Backup 4 failed" } },
      latest_id: 14,
      read_up_to: 12,
      unread: 1,
    };

    render(Harness, { props: { client: new QueryClient(), snapshot, onClose: vi.fn() } });

    const rebootLink = await screen.findByRole("link", { name: /Host rebooting/ });
    expect(rebootLink.getAttribute("href")).toBe("/settings/system");
    expect(postSpy).toHaveBeenCalledWith("/notifications/read", { body: { up_to: 14 } });

    expect(screen.getAllByLabelText("Unread")).toHaveLength(1);
    const filteredText = screen.getByText("filtered");
    expect(filteredText.className).not.toContain("text-bad");
    expect(screen.getByText("warning")).toBeTruthy();

    // Clear button clears history while leaving Open problems intact and expandable.
    await fireEvent.click(screen.getByRole("button", { name: "Clear History" }));
    await waitFor(() => expect(deleteSpy).toHaveBeenCalledWith("/notifications/log"));
    expect(await screen.findByText("No notifications in the last 90 days.")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Backup 4 failed" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Expand notification" }));
    expect(screen.getAllByText("Backup 4 failed").length).toBeGreaterThanOrEqual(2);
    vi.restoreAllMocks();
  });

  it("words coded entries and open problems from their fields, and shows uncoded ones as sent", async () => {
    const logEntries: Entry[] = [
      {
        id: 21,
        at: "2026-11-28T10:00:00Z",
        key: "backup:4",
        kind: "opened",
        path: "/backups/4?run=9",
        severity: "alert",
        title: "Backup failed: Media",
        body: "Backup failed: Media · disk full",
        code: "backup_failed",
        fields: { backup: "Media", error: "disk full" },
        deliveries: [],
      },
      {
        id: 20,
        at: "2026-11-27T10:00:00Z",
        key: null,
        kind: "sent",
        severity: "info",
        title: "Old phrase from an older daemon",
        body: "",
        deliveries: [],
      },
    ];
    vi.spyOn(api, "GET").mockImplementation(async (path: string) => {
      if (path === "/notifications/log") return { data: logEntries, response: new Response(null, { status: 200 }) } as never;
      return { data: { provider: "none" }, response: new Response(null, { status: 200 }) } as never;
    });
    const snapshot: Snapshot = {
      history: [],
      failing_channels: {},
      open: {
        "backup:4": {
          count: 1,
          opened_at: "2026-11-28T10:00:00Z",
          title: "Backup failed: Media",
          code: "backup_failed",
          fields: { backup: "Media", error: "disk full" },
          path: "/backups/4?run=9",
        },
      },
      latest_id: 21,
      read_up_to: 21,
      unread: 0,
    };

    render(Harness, { props: { client: new QueryClient(), snapshot, onClose: vi.fn() } });

    await screen.findByText("Old phrase from an older daemon");
    const links = screen.getAllByRole("link", { name: /^Backup Media failed/ });
    expect(links.length).toBe(2);
    for (const l of links) expect(l.getAttribute("href")).toBe("/backups/4?run=9");
    expect(screen.getAllByText(/disk full/).length).toBeGreaterThanOrEqual(1);
    // No key and no path: shown as sent, and not linked by reading its title.
    expect(await screen.findByText("Old phrase from an older daemon")).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Old phrase/ })).toBeNull();
    vi.restoreAllMocks();
  });
});
