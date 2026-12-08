import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { GrantRow } from "./GrantsTable.svelte";
import Harness from "./GrantsTableHarness.test.svelte";

afterEach(() => {
  cleanup();
});

const sambaReviewRows: GrantRow[] = [
  {
    key: "announce:_smb._tcp:$SMB_NAME",
    kind: "announce",
    subject: "_smb._tcp",
    fields: [
      { name: "name", old: "", value: "SMB_NAME" },
      { name: "port", value: "445" },
    ],
    change: "changed",
    selectable: true,
    declined: false,
  },
  {
    key: "announce:_device-info._tcp:$SMB_NAME",
    kind: "announce",
    subject: "_device-info._tcp",
    fields: [
      { name: "name", old: "", value: "SMB_NAME" },
      { name: "txt", value: "model=MacSamba" },
    ],
    change: "changed",
    selectable: true,
    declined: true,
  },
];

describe("GrantsTable", () => {
  it("renders samba announce rename as one row per service with old → new and column help", async () => {
    const onToggle = vi.fn();
    render(Harness, { props: { rows: sambaReviewRows, mode: "select", onToggle } });

    const table = screen.getByRole("table");
    // Single-kind announce table uses Service header and dedicated Name, Port, TXT columns.
    expect(within(table).getByRole("columnheader", { name: "Service" })).toBeTruthy();
    expect(within(table).getByRole("button", { name: "Name" })).toBeTruthy();
    expect(within(table).getByRole("columnheader", { name: "Port" })).toBeTruthy();
    expect(within(table).getByRole("button", { name: "TXT" })).toBeTruthy();

    // Two rows, each showing stack name → SMB_NAME (not added + removed).
    const bodyRows = table.querySelectorAll<HTMLElement>("tbody tr");
    expect(bodyRows).toHaveLength(2);
    expect(bodyRows[0]!.textContent).toContain("_smb._tcp");
    expect(bodyRows[0]!.textContent).toContain("stack name");
    expect(bodyRows[0]!.textContent).toContain("SMB_NAME");
    expect(bodyRows[0]!.textContent).toContain("445");
    expect(bodyRows[0]!.textContent).toContain("approved");

    expect(bodyRows[1]!.textContent).toContain("_device-info._tcp");
    expect(bodyRows[1]!.textContent).toContain("model=MacSamba");
    expect(bodyRows[1]!.textContent).toContain("declined");

    // Clicking the Name column header opens its Help explanation.
    await fireEvent.click(within(table).getByRole("button", { name: "Name" }));
    expect(within(table).getByText(/host name when empty/)).toBeTruthy();

    // Toggling the first checkbox calls onToggle with (row, false).
    const boxes = within(table).getAllByRole("checkbox") as HTMLInputElement[];
    expect(boxes.map((b) => b.checked)).toEqual([true, false]);
    await fireEvent.click(boxes[0]!);
    expect(onToggle).toHaveBeenCalledWith(sambaReviewRows[0], false);
  });

  it("shows removed grants in the same table without a checkbox", () => {
    const rows: GrantRow[] = [
      ...sambaReviewRows,
      {
        key: "port:5357/tcp",
        kind: "port",
        subject: "5357/tcp",
        fields: [
          { name: "from", value: "lan" },
          { name: "stack_port", value: "5357" },
        ],
        change: "removed",
        selectable: false,
      },
    ];
    render(Harness, { props: { rows, mode: "select" } });

    const table = screen.getByRole("table");
    const bodyRows = table.querySelectorAll<HTMLElement>("tbody tr");
    expect(bodyRows).toHaveLength(3);
    expect(within(table).getAllByRole("checkbox")).toHaveLength(2);
    expect(within(bodyRows[2]!).getByText("removed")).toBeTruthy();
    expect(within(bodyRows[2]!).getByText("5357/tcp")).toBeTruthy();
  });

  it("switches to compact labelled Fields column when more than 4 distinct field names appear", () => {
    const rows: GrantRow[] = [
      {
        key: "port:445/tcp",
        kind: "port",
        subject: "445/tcp",
        fields: [
          { name: "from", value: "lan, SMB_CLIENTS" },
          { name: "stack_port", value: "445" },
        ],
      },
      {
        key: "discovery:wsd",
        kind: "discovery",
        subject: "wsd",
        fields: [
          { name: "group", value: "239.255.255.250:3702" },
          { name: "mode", value: "searches, announcements" },
        ],
      },
      {
        key: "announce:_smb._tcp:$SMB_NAME",
        kind: "announce",
        subject: "_smb._tcp",
        fields: [
          { name: "name", value: "SMB_NAME" },
          { name: "port", value: "445" },
        ],
      },
      {
        key: "announce:_device-info._tcp:$SMB_NAME",
        kind: "announce",
        subject: "_device-info._tcp",
        fields: [
          { name: "name", value: "SMB_NAME" },
          { name: "txt", value: "model=MacSamba" },
        ],
      },
    ];
    render(Harness, { props: { rows, mode: "manage" } });

    const table = screen.getByRole("table");
    expect(within(table).getByRole("button", { name: "Fields" })).toBeTruthy();
    expect(within(table).getByText("lan, SMB_CLIENTS")).toBeTruthy();
    expect(within(table).getByText("239.255.255.250:3702")).toBeTruthy();
    expect(within(table).getByText("model=MacSamba")).toBeTruthy();
    expect(within(table).getAllByRole("button", { name: "Decline" })).toHaveLength(4);
  });

  it("shows idle state and reason for approved grants that are currently idle", () => {
    const rows: GrantRow[] = [
      {
        key: "egress:$REMOTE:8443/tcp",
        kind: "egress",
        subject: "REMOTE",
        fields: [{ name: "port", value: "8443/tcp" }],
        idle: true,
        idleReason: "Tailscale not set up",
      },
      {
        key: "egress:$HUB:80/tcp",
        kind: "egress",
        subject: "HUB",
        fields: [{ name: "port", value: "80/tcp" }],
        declined: true,
        idle: true,
        idleReason: "Tailscale not set up",
      },
    ];
    render(Harness, { props: { rows, mode: "manage" } });

    const bodyRows = screen.getByRole("table").querySelectorAll<HTMLElement>("tbody tr");
    expect(within(bodyRows[0]!).getByText("idle")).toBeTruthy();
    expect(within(bodyRows[0]!).getByText("Tailscale not set up")).toBeTruthy();
    expect(within(bodyRows[0]!).queryByText("approved")).toBeNull();
    // Declined takes precedence over idle.
    expect(within(bodyRows[1]!).getByText("declined")).toBeTruthy();
    expect(within(bodyRows[1]!).queryByText("Tailscale not set up")).toBeNull();
  });
});
