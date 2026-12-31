import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { createRawSnippet, tick } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import SettingsRow from "./SettingsRow.svelte";
import SettingsSection from "./SettingsSection.svelte";
import SegmentedControl from "./SegmentedControl.svelte";

const snippet = (html: string) => createRawSnippet(() => ({ render: () => html }));

afterEach(() => cleanup());

describe("settings components", () => {
  it("SegmentedControl is a radiogroup and reports the chosen value", async () => {
    const onChange = vi.fn();
    render(SegmentedControl, {
      props: {
        label: "Theme",
        value: "system",
        options: [
          { value: "system", label: "System" },
          { value: "dark", label: "Dark" },
        ],
        onChange,
      },
    });
    expect(screen.getByRole("radiogroup", { name: "Theme" })).toBeTruthy();
    expect(screen.getByRole("radio", { name: "System" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("radio", { name: "Dark" }).getAttribute("aria-checked")).toBe("false");
    await fireEvent.click(screen.getByRole("radio", { name: "Dark" }));
    expect(onChange).toHaveBeenCalledWith("dark");
  });

  it("SettingsSection renders one heading, description and body wrapper", () => {
    render(SettingsSection, {
      props: {
        title: "Account",
        description: "Browser theme and session.",
        children: snippet("<p>Fields</p>"),
      },
    });
    expect(screen.getByRole("heading", { level: 2, name: "Account" })).toBeTruthy();
    expect(screen.getByText("Browser theme and session.")).toBeTruthy();
    expect(screen.getByText("Fields").parentElement?.className).toContain("mt-4");
  });

  it("SettingsSection renders a description even when there is no title", () => {
    render(SettingsSection, {
      props: {
        description: "Shared by every backup.",
        children: snippet("<p>Fields</p>"),
      },
    });
    expect(screen.getByText("Shared by every backup.")).toBeTruthy();
  });

  it("SettingsRow renders the label, description and right-aligned control", async () => {
    const control = snippet('<span role="img" aria-label="Control"></span>');
    render(SettingsRow, {
      props: { label: "Theme", description: "Used on this browser.", control },
    });
    await tick();
    expect(screen.getByText("Theme")).toBeTruthy();
    expect(screen.getByText("Used on this browser.")).toBeTruthy();
    const slot = screen.getByRole("img", { name: "Control" }).parentElement;
    expect(slot?.className).toContain("shrink-0");
  });

  it("SettingsRow renders optional detail facts and SegmentedControl disables its radios", async () => {
    const detail = snippet('<span>Current server</span>');
    render(SettingsRow, { props: { label: "Time Sync", description: "Sync the host clock.", detail } });
    expect(screen.getByText("Current server")).toBeTruthy();
    cleanup();
    render(SegmentedControl, {
      props: {
        label: "Format",
        value: "24h",
        disabled: true,
        options: [
          { value: "24h", label: "24-Hour" },
          { value: "12h", label: "12-Hour" },
        ],
        onChange: vi.fn(),
      },
    });
    expect((screen.getByRole("radio", { name: "12-Hour" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
