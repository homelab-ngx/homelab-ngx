import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "#lib/api/client.ts";
import type { HostSettings } from "#lib/host.ts";
import NetworkCard from "./NetworkCard.svelte";

const settings = (lan: string[]) =>
  ({
    network: { lan, ipv4: { mode: "dhcp", dns: [] } },
    wired: [{ name: "enp3s0", mac: "02:00:5e:00:53:10", addresses: ["192.0.2.10"], subnets: ["192.0.2.0/24"] }],
  }) as unknown as HostSettings;

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("NetworkCard", () => {
  it("offers the wired subnet while no LAN is set", async () => {
    render(NetworkCard, { props: { settings: settings([]), readOnly: false, onSaved: () => {} } });
    const status = screen.getByRole("status");
    expect(status.textContent).toContain("LAN port grants stay idle until LAN subnets are set.");
    await fireEvent.click(screen.getByRole("button", { name: "Use 192.0.2.0/24" }));
    expect((screen.getByLabelText("LAN Subnets") as HTMLInputElement).value).toBe("192.0.2.0/24");
    expect(screen.queryByRole("button", { name: /^Use / })).toBeNull();
  });

  it("says nothing once a LAN is set", () => {
    render(NetworkCard, { props: { settings: settings(["10.0.0.0/24"]), readOnly: false, onSaved: () => {} } });
    expect(screen.queryByText(/LAN port grants stay idle/)).toBeNull();
  });

  it("shows the wired interface summary and resets the copied MAC state after 2 seconds", async () => {
    vi.useFakeTimers();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    render(NetworkCard, { props: { settings: settings(["10.0.0.0/24"]), readOnly: false, onSaved: () => {} } });

    expect(screen.getByText("enp3s0")).toBeTruthy();
    expect(screen.getByText("192.0.2.10")).toBeTruthy();
    expect(screen.getByText("192.0.2.0/24")).toBeTruthy();
    expect(screen.getByText("02:00:5e:00:53:10")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    expect(writeText).toHaveBeenCalledWith("02:00:5e:00:53:10");
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Copied" })).toBeTruthy());

    await vi.advanceTimersByTimeAsync(2000);
    expect(screen.getByRole("button", { name: "Copy" })).toBeTruthy();
  });

  it("marks DNS edits dirty on input without losing trailing commas", async () => {
    const put = vi.spyOn(api, "PUT").mockResolvedValue({
      data: {
        network: { lan: ["10.0.0.0/24"], ipv4: { mode: "static", address: "192.0.2.10/24", gateway: "192.0.2.1", dns: ["1.1.1.1", "8.8.8.8"] } },
        wired: [],
      },
      response: new Response(null, { status: 200 }),
    } as never);

    render(NetworkCard, {
      props: {
        settings: {
          network: { lan: ["10.0.0.0/24"], ipv4: { mode: "static", address: "192.0.2.10/24", gateway: "192.0.2.1", dns: [] } },
          wired: [],
        } as unknown as HostSettings,
        readOnly: false,
        onSaved: () => {},
      },
    });

    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull();

    const dnsInput = screen.getByLabelText("DNS") as HTMLInputElement;
    await fireEvent.input(dnsInput, { target: { value: "1.1.1.1," } });
    expect(dnsInput.value).toBe("1.1.1.1,");
    const applyBtn = screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement;
    expect(applyBtn.disabled).toBe(false);

    await fireEvent.input(dnsInput, { target: { value: "1.1.1.1, 8.8.8.8" } });
    await fireEvent.click(applyBtn);

    await vi.waitFor(() => expect(put).toHaveBeenCalled());
    expect(put.mock.calls[0]![0]).toBe("/host-settings/network");
    expect(put.mock.calls[0]![1]).toEqual({
      body: {
        lan: ["10.0.0.0/24"],
        ipv4: {
          mode: "static",
          address: "192.0.2.10/24",
          gateway: "192.0.2.1",
          dns: ["1.1.1.1", "8.8.8.8"],
        },
      },
    });
  });
});
