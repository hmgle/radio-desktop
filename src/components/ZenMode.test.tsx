// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const setFullScreenMock = vi.fn().mockResolvedValue(undefined);
const isFullScreenMock = vi.fn().mockResolvedValue(false);
const setZenKeepAwakeMock = vi.fn().mockResolvedValue(undefined);

vi.mock("../mygo", () => ({
  Service: {
    setFullScreen: (...args: unknown[]) => setFullScreenMock(...args),
    isFullScreen: () => isFullScreenMock(),
    setZenKeepAwake: (...args: unknown[]) => setZenKeepAwakeMock(...args),
    updateSettings: vi.fn().mockResolvedValue({}),
  },
  events: Object.fromEntries(
    [
      "mediaCommand",
      "mediaSeek",
      "uiCommand",
      "playbackRecovery",
      "icyMeta",
      "syncProgress",
      "syncDone",
      "settingsChanged",
      "sleepTimerChanged",
      "podcastBookmarksChanged",
      "podcastChanged",
      "podcastDownloadProgress",
      "podcastSubtitleCues",
      "podcastSubtitleState",
      "speechTaskProgress",
    ].map((name) => [name, { on: vi.fn() }]),
  ),
}));

vi.mock("../player", () => ({
  player: {
    setVolume: vi.fn(),
    setMuted: vi.fn(),
    arm: vi.fn(),
    armVod: vi.fn(),
    stop: vi.fn(),
    toggle: vi.fn(),
    play: vi.fn(),
    playVod: vi.fn(),
    seek: vi.fn(),
    skipBy: vi.fn(),
    setPlaybackRate: vi.fn(),
    currentTimeSec: vi.fn(() => 2),
    durationSec: vi.fn(() => 100),
    getPlaybackRate: vi.fn(() => 1),
    recover: vi.fn(),
  },
}));

import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { defaultSettings, useSettings } from "../settings";
import { ZenMode } from "./ZenMode";

describe("ZenMode", () => {
  const seekSpy = vi.fn();
  const skipSpy = vi.fn();
  const openZenSpy = vi.fn();

  beforeEach(() => {
    vi.clearAllMocks();
    useSettings.setState({ value: { ...defaultSettings, zenKeepAwake: true, zenFontScale: 100 }, ready: true });
    usePlaybackTime.setState({ currentTime: 2, duration: 100, playbackRate: 1 });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [
        { startMs: 0, endMs: 4000, text: "Opening line" },
        { startMs: 5000, endMs: 9000, text: "Second line" },
      ],
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
    });
    useRadio.setState({
      zenOpen: true,
      openZen: openZenSpy,
      mediaKind: "podcast",
      podcastEphemeral: false,
      playState: "playing",
      seekPodcast: seekSpy,
      skipPodcast: skipSpy,
      episode: {
        id: "ep-1",
        feedId: "feed-1",
        guid: "g1",
        title: "Zen Episode",
        published: "",
        description: "",
        website: "",
        url: "https://example.com/ep1.mp3",
        mime: "audio/mpeg",
        durationMs: 100_000,
        positionMs: 2000,
        completed: false,
        saved: false,
        queued: false,
        sourceOrder: 0,
        inInbox: false,
        offlineAvailable: false,
        feedTitle: "Zen Show",
        feedAuthor: "Host",
        feedImage: "",
      },
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders active cue, seeks on line click, and shows Back to current on wheel", () => {
    render(<ZenMode />);
    expect(screen.getByText("Opening line")).toBeTruthy();
    expect(setZenKeepAwakeMock).toHaveBeenCalledWith(true);

    fireEvent.click(screen.getByText("Second line"));
    expect(seekSpy).toHaveBeenCalledWith(5);

    fireEvent.wheel(screen.getByText("Opening line").parentElement!.parentElement!);
    expect(screen.getByRole("button", { name: "Back to current" })).toBeTruthy();
  });

  it("preserves focused duplicates across backfill and leaves Space to the button", () => {
    const cue = { startMs: 2000, endMs: 3000, text: "Repeated" };
    usePodcast.setState({ transcript: [cue, cue, { ...cue, text: "Other" }] });
    render(<ZenMode />);
    const row = screen.getAllByText("Repeated")[1]!.closest("button")!;
    row.focus();
    act(() => usePodcast.setState({
      transcript: [{ startMs: 0, endMs: 1000, text: "Earlier" }, ...usePodcast.getState().transcript],
    }));
    expect(screen.getAllByText("Repeated")[1]!.closest("button")).toBe(row);
    expect(document.activeElement).toBe(row);
    expect(fireEvent.keyDown(row, { key: " ", code: "Space" })).toBe(true);
  });

  it("pauses follow on scrollbar input and returns keyboard focus to the list", () => {
    render(<ZenMode />);
    const list = screen.getByText("Opening line").closest('[tabindex="0"]')!;
    Object.defineProperty(list, "clientWidth", { value: 600 });
    fireEvent.pointerDown(list, { clientX: 590 });
    expect(screen.queryByText("Back to current")).toBeNull();
    fireEvent.pointerDown(list, { clientX: 605 });
    fireEvent.click(screen.getByText("Back to current"));
    expect(document.activeElement).toBe(list);
    expect(screen.queryByText("Back to current")).toBeNull();
  });

  it("keeps both ends of a long transcript selectable from the middle", () => {
    usePlaybackTime.setState({ currentTime: 150, duration: 301 });
    usePodcast.setState({
      transcript: Array.from({ length: 301 }, (_, i) => ({
        startMs: i * 1000, endMs: (i + 1) * 1000, text: `Line ${i}`,
      })),
    });
    render(<ZenMode />);
    fireEvent.keyDown(window, { key: "End" });
    expect(screen.getByRole("button", { name: "Back to current" })).toBeTruthy();
    fireEvent.click(screen.getByText("Line 300"));
    fireEvent.click(screen.getByText("Line 0"));
    expect(seekSpy.mock.calls).toEqual([[300], [0]]);
  });

  it("discards cancelled drags and seeks only on a completed drag or keyboard change", () => {
    render(<ZenMode />);
    const slider = screen.getByRole("slider") as HTMLInputElement;
    fireEvent.pointerDown(slider, { pointerId: 1, button: 0 });
    fireEvent.change(slider, { target: { value: "24" } });
    expect(slider.value).toBe("24");
    fireEvent.pointerCancel(slider, { pointerId: 1 });
    expect(slider.value).toBe("2");
    fireEvent.keyUp(slider, { key: "Tab" });
    expect(seekSpy).not.toHaveBeenCalled();

    fireEvent.pointerDown(slider, { pointerId: 2, button: 0 });
    fireEvent.change(slider, { target: { value: "25" } });
    fireEvent.change(slider, { target: { value: "26" } });
    fireEvent.pointerUp(slider, { pointerId: 2 });
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.change(slider, { target: { value: "27" } });
    fireEvent.keyUp(slider, { key: "ArrowRight" });
    fireEvent.blur(slider);
    expect(skipSpy).not.toHaveBeenCalled();
    expect(seekSpy.mock.calls).toEqual([[26], [27]]);
  });

  it("toggles full screen on F and leaves full screen before exiting Zen on Esc", () => {
    render(<ZenMode />);
    fireEvent.keyDown(window, { key: "f" });
    expect(setFullScreenMock).toHaveBeenCalledWith(true);

    // First Esc leaves full screen without closing Zen.
    fireEvent.keyDown(window, { key: "Escape" });
    expect(setFullScreenMock).toHaveBeenCalledWith(false);
    expect(openZenSpy).not.toHaveBeenCalledWith(false);

    // Second Esc exits Zen mode.
    fireEvent.keyDown(window, { key: "Escape" });
    expect(openZenSpy).toHaveBeenCalledWith(false);
  });

  it("detaches key listeners and exits Zen-entered full screen when switching to live radio", () => {
    render(<ZenMode />);
    fireEvent.keyDown(window, { key: "f" });
    expect(setFullScreenMock).toHaveBeenCalledWith(true);
    setFullScreenMock.mockClear();

    // Even if zenOpen stayed true when mediaKind flipped to radio, Zen must hide,
    // exit its own full screen, and stop intercepting ArrowRight.
    act(() => {
      useRadio.setState({ mediaKind: "radio", episode: null });
    });
    expect(screen.queryByTestId("zen-mode")).toBeNull();
    expect(setFullScreenMock).toHaveBeenCalledWith(false);

    fireEvent.keyDown(window, { key: "ArrowRight" });
    expect(skipSpy).not.toHaveBeenCalled();
  });

  it("does not exit full screen on radio switch if Zen did not enter full screen", () => {
    render(<ZenMode />);
    act(() => {
      useRadio.setState({ mediaKind: "radio", episode: null });
    });
    expect(setFullScreenMock).not.toHaveBeenCalledWith(false);
  });
});
