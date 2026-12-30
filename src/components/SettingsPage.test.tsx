// @vitest-environment jsdom
import { act, cleanup, render } from "@testing-library/react";
import { lazy, Suspense } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { defaultSettings, useSettings } from "../settings";
import { useRadio } from "../store";
import { openSettingsSection } from "./shared";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({ Service: {}, events: {} }));

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
}

describe("SettingsPage lazy section scroll", () => {
  beforeEach(() => {
    useSettings.setState({ value: defaultSettings, ready: true, error: "", saving: false });
    useRadio.setState({ settingsOpen: false });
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
