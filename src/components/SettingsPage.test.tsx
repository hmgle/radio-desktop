// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { lazy, Suspense } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { defaultSettings, useSettings } from "../settings";
import { useRadio } from "../store";
import { openSettingsSection, useSettingsNav } from "./shared";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({
  Service: {
    speechDoctor: vi.fn().mockResolvedValue(null),
    speechListModels: vi.fn().mockResolvedValue([]),
    speechGetTaskProgress: vi.fn().mockResolvedValue({ kind: "", running: false }),
    translateDoctor: vi.fn().mockResolvedValue(null),
    translateListModels: vi.fn().mockResolvedValue([]),
    translateGetTaskProgress: vi.fn().mockResolvedValue({ kind: "", running: false }),
    storageGetSummary: vi.fn().mockResolvedValue(null),
    getLocalControlSetup: vi.fn().mockResolvedValue(null),
    getUpdateState: vi.fn().mockResolvedValue({ version: "1.0.0", enabled: false, automaticChecks: false, automaticDownloads: false, lastCheckAt: 0, installed: false }),
  },
  events: {},
}));

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
}

describe("SettingsPage lazy section scroll", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useSettings.setState({ value: defaultSettings, ready: true, error: "", saving: false });
    useRadio.setState({ settingsOpen: false });
    useSettingsNav.setState({ category: "general", searchQuery: "" });
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("scrolls to a pending section once a delayed React.lazy SettingsPage finishes mounting", async () => {
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", {
      configurable: true,
      writable: true,
      value: scrollIntoView,
    });

    const loadGate = deferred<{ default: () => React.JSX.Element }>();
    const DelayedSettingsPage = lazy(() => loadGate.promise);

    function Host() {
      const settingsOpen = useRadio((s) => s.settingsOpen);
      return settingsOpen ? <Suspense fallback={null}><DelayedSettingsPage /></Suspense> : null;
    }

    render(<Host />);

    // Open a section before the lazy chunk resolves (more than one frame later).
    act(() => {
      openSettingsSection("subtitle-settings-section");
    });
    expect(useRadio.getState().settingsOpen).toBe(true);
    expect(scrollIntoView).not.toHaveBeenCalled();

    // Simulate several animation frames passing while the lazy chunk is still in flight.
    await act(async () => {
      await new Promise((r) => setTimeout(r, 40));
    });
    expect(scrollIntoView).not.toHaveBeenCalled();

    // Resolve the lazy SettingsPage module and mount it with the target section.
    const { SettingsPage } = await import("./SettingsPage");
    await act(async () => {
      loadGate.resolve({
        default: () => (
          <>
            <SettingsPage />
            <div id="subtitle-settings-section" />
          </>
        ),
      });
      await loadGate.promise;
    });

    expect(scrollIntoView).toHaveBeenCalledTimes(1);
    expect(scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "start" });

    // Calling openSettingsSection while SettingsPage is already mounted scrolls immediately.
    scrollIntoView.mockClear();
    act(() => {
      openSettingsSection("storage-settings");
    });
    expect(scrollIntoView).toHaveBeenCalledTimes(1);
    expect(scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "start" });
  });

  it("clears a pending section if settings close before the lazy page mounts", async () => {
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", {
      configurable: true,
      writable: true,
      value: scrollIntoView,
    });

    const loadGate = deferred<{ default: () => React.JSX.Element }>();
    const DelayedSettingsPage = lazy(() => loadGate.promise);

    function Host() {
      const settingsOpen = useRadio((s) => s.settingsOpen);
      return settingsOpen ? <Suspense fallback={null}><DelayedSettingsPage /></Suspense> : null;
    }

    render(<Host />);

    act(() => {
      openSettingsSection("subtitle-settings");
    });
    // Close settings before the lazy chunk resolves, then reopen normally.
    act(() => {
      useRadio.getState().openSettings(false);
    });
    act(() => {
      useRadio.getState().openSettings(true);
    });

    const { SettingsPage } = await import("./SettingsPage");
    await act(async () => {
      loadGate.resolve({ default: SettingsPage });
      await loadGate.promise;
    });

    expect(scrollIntoView).not.toHaveBeenCalled();
  });
});

describe("SettingsPage categories and search", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useSettings.setState({ value: { ...defaultSettings }, ready: true, error: "", saving: false });
    useRadio.setState({ settingsOpen: true });
    useSettingsNav.setState({ category: "general", searchQuery: "" });
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("mounts only the active category on demand without firing unrelated backend probes", async () => {
    const { SettingsPage } = await import("./SettingsPage");
    const { Service } = await import("../mygo");
    render(<SettingsPage />);

    expect(screen.getByRole("heading", { level: 1, name: "General" })).toBeTruthy();
    expect(screen.getByLabelText("Interface language")).toBeTruthy();
    expect(screen.queryByLabelText("Network proxy")).toBeNull();
    expect(Service.speechDoctor).not.toHaveBeenCalled();
    expect(Service.translateDoctor).not.toHaveBeenCalled();
    expect(Service.storageGetSummary).not.toHaveBeenCalled();
    expect(Service.getLocalControlSetup).not.toHaveBeenCalled();
    expect(Service.getUpdateState).not.toHaveBeenCalled();
  });

  it("hides timeshift buffer duration while timeshift is disabled and shows it when enabled", async () => {
    const { SettingsPage } = await import("./SettingsPage");
    useSettingsNav.setState({ category: "playback", searchQuery: "" });
    const { rerender } = render(<SettingsPage />);

    expect(screen.getByLabelText("Live radio timeshift buffer")).toBeTruthy();
    expect(screen.queryByLabelText("Timeshift buffer length")).toBeNull();

    act(() => {
      useSettings.setState({ value: { ...defaultSettings, timeshiftEnabled: true }, ready: true, error: "", saving: false });
    });
    rerender(<SettingsPage />);
    expect(screen.getByLabelText("Timeshift buffer length")).toBeTruthy();
  });

  it("switches category when opening a cross-section anchor like translation-settings", async () => {
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, writable: true, value: scrollIntoView });

    const { SettingsPage } = await import("./SettingsPage");
    render(<SettingsPage />);
    expect(useSettingsNav.getState().category).toBe("general");

    act(() => {
      openSettingsSection("translation-settings");
    });

    expect(useSettingsNav.getState().category).toBe("translation");
    expect(screen.getByRole("heading", { level: 1, name: "Translation" })).toBeTruthy();
    expect(document.getElementById("translation-settings")).toBeTruthy();
    expect(scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "start" });
  });

  it("searches across categories, jumps to the target section, and handles empty results", async () => {
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, writable: true, value: scrollIntoView });

    const { SettingsPage } = await import("./SettingsPage");
    render(<SettingsPage />);

    const searchInput = screen.getByPlaceholderText("Search settings…") as HTMLInputElement;
    fireEvent.change(searchInput, { target: { value: "socks5" } });

    expect(screen.getByText("Network proxy")).toBeTruthy();
    expect(screen.getByText("Network")).toBeTruthy();
    fireEvent.click(screen.getByText("Network proxy"));

    expect(useSettingsNav.getState().category).toBe("network");
    expect(useSettingsNav.getState().searchQuery).toBe("");
    expect(document.getElementById("proxy-settings")).toBeTruthy();
    expect(scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "start" });

    // Searching and selecting an anchor in the already-active category still scrolls once restored.
    scrollIntoView.mockClear();
    fireEvent.change(searchInput, { target: { value: "proxy" } });
    fireEvent.click(screen.getByText("Network proxy"));
    expect(scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "start" });

    // Unmatched query displays empty state and clear button resets it.
    fireEvent.change(searchInput, { target: { value: "zzzz-no-such-setting" } });
    expect(screen.getByText("No matching settings")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Clear search"));
    expect(useSettingsNav.getState().searchQuery).toBe("");
    expect(screen.getByRole("heading", { level: 1, name: "Network" })).toBeTruthy();
  });
});
