// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useRadio } from "../store";
import { usePodcast } from "../stores/podcast";
import { useRecording } from "../stores/recording";
import { Sidebar } from "./Sidebar";
import { useSettingsNav } from "./settingsNav";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({ Service: {}, events: {} }));

describe("Sidebar settings navigation", () => {
  beforeEach(() => {
    useRadio.setState({ settingsOpen: false, source: "all", status: null, syncProgress: null, lastSyncResult: null });
    usePodcast.setState({ queue: [], downloads: [] });
    useRecording.setState((s) => ({ state: { ...s.state, active: false } }));
    useSettingsNav.setState({ category: "general", searchQuery: "" });
  });

  afterEach(() => {
    cleanup();
  });

  it("shows main navigation and catalog sync when settings are closed", () => {
    render(<Sidebar onAddStation={vi.fn()} onPlayURL={vi.fn()} />);

    expect(screen.getByRole("navigation", { name: "Radio" })).toBeTruthy();
    expect(screen.getByRole("navigation", { name: "Podcasts" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Settings" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Update catalog" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Settings" })).toBeNull();
  });

  it("switches to settings categories, hides main nav and sync footer, and navigates cleanly", () => {
    useRadio.setState({ settingsOpen: true });
    render(<Sidebar onAddStation={vi.fn()} onPlayURL={vi.fn()} />);

    expect(screen.queryByRole("navigation", { name: "Radio" })).toBeNull();
    expect(screen.queryByRole("navigation", { name: "Podcasts" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Update catalog" })).toBeNull();

    const nav = screen.getByRole("navigation", { name: "Settings" });
    expect(nav).toBeTruthy();

    const generalBtn = screen.getByRole("button", { name: "General" });
    expect(generalBtn.getAttribute("aria-current")).toBe("page");

    const translationBtn = screen.getByRole("button", { name: "Translation" });
    fireEvent.click(translationBtn);
    expect(useSettingsNav.getState().category).toBe("translation");
    expect(translationBtn.getAttribute("aria-current")).toBe("page");
    expect(generalBtn.getAttribute("aria-current")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(useRadio.getState().settingsOpen).toBe(false);
  });
});
