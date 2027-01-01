// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { SettingsPage } from "./SettingsPage";
import { useSettingsNav } from "./settingsNav";
import { Service, type UpdateState } from "../mygo";
import { defaultSettings, useSettings } from "../settings";

let onUpdateState: ((state: UpdateState) => void) | undefined;

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({
  Service: {
    getUpdateState: vi.fn(),
    setUpdateAutomaticChecks: vi.fn(),
    setUpdateAutomaticDownloads: vi.fn(),
    checkForUpdates: vi.fn(),
  },
  events: {
    updateStateChanged: {
      on: vi.fn((fn: (state: UpdateState) => void) => {
        onUpdateState = fn;
        return () => {
          if (onUpdateState === fn) onUpdateState = undefined;
        };
      }),
    },
  },
}));

beforeEach(() => {
  vi.clearAllMocks();
  onUpdateState = undefined;
  useSettings.setState({ value: defaultSettings, ready: true, error: "", saving: false });
  useSettingsNav.setState({ category: "about", searchQuery: "" });
});
afterEach(cleanup);

it("loads update state, saves preferences, triggers manual checks, and reacts to events", async () => {
  const initial: UpdateState = {
    version: "0.3.0",
    enabled: true,
    automaticChecks: true,
    automaticDownloads: false,
    lastCheckAt: 0,
    installed: false,
  };
  vi.mocked(Service.getUpdateState).mockResolvedValue(initial);
  vi.mocked(Service.setUpdateAutomaticDownloads).mockResolvedValue({ ...initial, automaticDownloads: true });
  vi.mocked(Service.setUpdateAutomaticChecks).mockResolvedValue({ ...initial, automaticChecks: false, automaticDownloads: true });
  vi.mocked(Service.checkForUpdates).mockResolvedValue(undefined);

  render(<SettingsPage />);

  await screen.findByText("Radio Desktop 0.3.0");
  expect(screen.getByText("Not checked yet. Checks and downloads follow your network proxy setting.")).toBeTruthy();

  const autoCheck = screen.getByRole("combobox", { name: "Check for updates automatically" }) as HTMLSelectElement;
  const autoDownload = screen.getByRole("combobox", { name: "Download and install updates automatically" }) as HTMLSelectElement;
  expect(autoCheck.value).toBe("true");
  expect(autoDownload.disabled).toBe(false);

  fireEvent.change(autoDownload, { target: { value: "true" } });
  await waitFor(() => expect(Service.setUpdateAutomaticDownloads).toHaveBeenCalledWith(true));
  expect(autoDownload.value).toBe("true");

  fireEvent.change(autoCheck, { target: { value: "false" } });
  await waitFor(() => expect(Service.setUpdateAutomaticChecks).toHaveBeenCalledWith(false));
  expect(autoDownload.disabled).toBe(true);

  fireEvent.click(screen.getByRole("button", { name: "Check for updates…" }));
  expect(Service.checkForUpdates).toHaveBeenCalledTimes(1);

  act(() => {
    onUpdateState?.({ ...initial, availableVersion: "0.4.0" });
  });
  expect(screen.getByText("Version 0.4.0 is available.")).toBeTruthy();

  act(() => {
    onUpdateState?.({ ...initial, availableVersion: "0.4.0", installed: true });
  });
  expect(screen.getByText("An update is ready and will be applied the next time you restart.")).toBeTruthy();
});

it("keeps controls disabled before update state finishes loading", async () => {
  let resolveState: (s: UpdateState) => void = () => {};
  vi.mocked(Service.getUpdateState).mockReturnValue(new Promise<UpdateState>((resolve) => { resolveState = resolve; }));

  render(<SettingsPage />);

  expect((screen.getByRole("button", { name: "Check for updates…" }) as HTMLButtonElement).disabled).toBe(true);
  expect((screen.getByRole("combobox", { name: "Check for updates automatically" }) as HTMLSelectElement).disabled).toBe(true);
  expect((screen.getByRole("combobox", { name: "Download and install updates automatically" }) as HTMLSelectElement).disabled).toBe(true);

  act(() => {
    resolveState({
      version: "0.3.0",
      enabled: true,
      automaticChecks: true,
      automaticDownloads: false,
      lastCheckAt: 0,
      installed: false,
    });
  });

  await waitFor(() => expect((screen.getByRole("button", { name: "Check for updates…" }) as HTMLButtonElement).disabled).toBe(false));
});

it("disables automatic update toggles when self-updates are unavailable", async () => {
  vi.mocked(Service.getUpdateState).mockResolvedValue({
    version: "0.3.0",
    enabled: false,
    automaticChecks: true,
    automaticDownloads: false,
    lastCheckAt: 0,
    installed: false,
  });

  render(<SettingsPage />);

  await screen.findByText("In-app updates are unavailable for development builds or system package installations (such as .deb or .rpm).");
  expect((screen.getByRole("combobox", { name: "Check for updates automatically" }) as HTMLSelectElement).disabled).toBe(true);
  expect((screen.getByRole("combobox", { name: "Download and install updates automatically" }) as HTMLSelectElement).disabled).toBe(true);
});
