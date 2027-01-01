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

function line(i: number) {
  return { startMs: i * 1000, endMs: (i + 1) * 1000, text: `Line ${i}` };
}

function renderTranscript() {
  usePlaybackTime.setState({ currentTime: 5000, duration: 10001 });
  usePodcast.setState({ transcript: Array.from({ length: 10000 }, (_, i) => line(i + 1)) });
  const size = { height: 480, width: 768 };
  const heights = new Map<HTMLElement, number>();
  let notify: (targets: HTMLElement[]) => void;
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: ResizeObserverCallback) {
      notify = (targets) => callback(targets.map((target) => ({
        target, contentRect: target.getBoundingClientRect(), borderBoxSize: [], contentBoxSize: [], devicePixelContentBoxSize: [],
      })), this);
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  });
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
    return heights.get(this) ?? (parseFloat(this.style.fontSize) * (size.width < 500 ? 4 : 2) + this.childElementCount);
  });
  const { container } = render(<ZenMode />);
  const list = container.querySelector<HTMLElement>('[tabindex="0"]')!;
  const inner = list.firstElementChild as HTMLElement;
  Object.defineProperty(list, "clientHeight", { get: () => size.height });
  Object.defineProperty(inner, "clientWidth", { get: () => size.width });
  const resize = (...targets: HTMLElement[]) => act(() => notify(targets));
  const rows = () => Array.from(inner.querySelectorAll("button"));
  const offset = (row: HTMLElement) => {
    let y = parseFloat(inner.style.paddingTop) - list.scrollTop;
    for (const button of rows()) {
      if (button === row) return y;
      y += button.offsetHeight + 16;
    }
    throw new Error("Anchor unmounted");
  };
  const centered = (text: string) => {
    const row = screen.getByText(text).closest("button")!;
    expect(Math.abs(offset(row) + (row.offsetHeight - size.height) / 2)).toBeLessThan(1);
  };
  const bottom = () => {
    const last = rows().at(-1)!;
    return offset(last) + last.offsetHeight + parseFloat(inner.style.paddingBottom) - size.height;
  };
  return { list, rows, offset, centered, bottom, heights, resize, size };
}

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
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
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
    const middle = screen.getByText("Line 150").closest("button")!;
    const list = middle.closest<HTMLElement>('[tabindex="0"]')!;
    const initial = list.scrollTop;
    expect(initial).toBeGreaterThan(0);
    expect(screen.queryByText("Line 0")).toBeNull();
    expect(screen.queryByText("Line 300")).toBeNull();
    middle.focus();
    fireEvent.keyDown(middle, { key: "End" });
    expect(list.scrollTop).toBeGreaterThan(initial);
    expect(document.activeElement).toBe(list);
    expect(screen.getByRole("button", { name: "Back to current" })).toBeTruthy();
    fireEvent.click(screen.getByText("Line 300"));
    fireEvent.keyDown(list, { key: "Home" });
    expect(list.scrollTop).toBe(0);
    expect(screen.queryByText("Line 300")).toBeNull();
    fireEvent.click(screen.getByText("Line 0"));
    expect(seekSpy.mock.calls).toEqual([[300], [0]]);
  });

  it("bounds the mounted window, follows distant playback and resumes from native scrolling", () => {
    const { list, centered, rows } = renderTranscript();
    const scrollTo = vi.fn();
    list.scrollTo = scrollTo;
    expect(rows().length).toBeLessThan(50);
    expect(list.scrollTop).toBeGreaterThan(200_000);
    centered("Line 5000");
    act(() => usePlaybackTime.setState({ currentTime: 9050 }));
    expect(screen.queryByText("Line 5000")).toBeNull();
    centered("Line 9050");
    expect(scrollTo).not.toHaveBeenCalled();
    fireEvent.scroll(list);
    expect(screen.queryByText("Back to current")).toBeNull();

    // Native scrollbars may consume pointerdown without dispatching it to the page.
    list.scrollTop = 20_000;
    fireEvent.scroll(list);
    expect(screen.queryByText("Line 9050")).toBeNull();
    const before = list.scrollTop;
    act(() => usePlaybackTime.setState({ currentTime: 6000 }));
    expect(list.scrollTop).toBe(before);
    fireEvent.click(screen.getByText("Back to current"));
    centered("Line 6000");
    expect(rows().length).toBeLessThan(50);
  });

  it("accepts smooth scroll frames, interrupts on touch and honors reduced motion", () => {
    const { list, centered } = renderTranscript();
    const scrollTo = vi.fn();
    list.scrollTo = scrollTo;
    act(() => usePlaybackTime.setState({ currentTime: 5001 }));
    expect(scrollTo).toHaveBeenCalledWith(expect.objectContaining({ behavior: "smooth" }));
    const target = scrollTo.mock.calls[0]![0].top;
    expect(Number.isInteger(target)).toBe(true);
    for (const top of [target - 9, target - 1, target]) {
      list.scrollTop = top;
      fireEvent.scroll(list);
    }
    expect(screen.queryByText("Back to current")).toBeNull();
    centered("Line 5001");
    act(() => usePlaybackTime.setState({ currentTime: 5002 }));
    fireEvent.touchMove(list);
    act(() => usePlaybackTime.setState({ currentTime: 5003 }));
    expect(list.scrollTop).toBe(target);
    vi.stubGlobal("matchMedia", () => ({ matches: true }));
    scrollTo.mockClear();
    fireEvent.click(screen.getByText("Back to current"));
    centered("Line 5003");
    act(() => usePlaybackTime.setState({ currentTime: 5004 }));
    centered("Line 5004");
    expect(scrollTo).not.toHaveBeenCalled();
  });

  it("corrects asynchronous measurements and recenters overlapping cues after reflow", () => {
    const { list, centered, resize, size, heights } = renderTranscript();
    const row = screen.getByText("Line 5000").closest("button")!;
    const above = row.previousElementSibling as HTMLElement;
    const before = list.scrollTop;
    heights.set(above, above.offsetHeight + 64);
    heights.set(row, row.offsetHeight + 40);
    resize(above, row);
    expect(list.scrollTop).toBe(before + 84);
    centered("Line 5000");

    const transcript = usePodcast.getState().transcript.slice();
    transcript.splice(5000, 0, { ...transcript[4999]!, text: "Overlapping" });
    act(() => usePodcast.setState({ transcript }));
    expect(list.querySelectorAll('[aria-current="true"]')).toHaveLength(2);
    size.width = 440;
    size.height = 710;
    resize(list);
    centered("Line 5000");
    fireEvent.click(screen.getByText("Timestamps"));
    expect(row.children.length).toBe(1);
    centered("Line 5000");
  });

  it("holds the reading anchor through backfill, row resizing, font changes and playback", () => {
    const { list, rows, offset, heights, resize } = renderTranscript();
    fireEvent.wheel(list);
    list.scrollTop = 12_000;
    fireEvent.scroll(list);
    const anchor = rows().find((row) => offset(row) + row.offsetHeight > 0)!;
    anchor.focus();
    const initial = offset(anchor);
    const before = list.scrollTop;
    const transcript = usePodcast.getState().transcript;
    act(() => usePodcast.setState({ transcript: [line(0), ...transcript] }));
    expect(list.scrollTop).toBeGreaterThan(before + 40);
    expect(document.activeElement).toBe(anchor);
    expect(Math.abs(offset(anchor) - initial)).toBeLessThan(1);
    const above = anchor.previousElementSibling as HTMLElement;
    heights.set(above, above.offsetHeight + 55);
    resize(above);
    expect(Math.abs(offset(anchor) - initial)).toBeLessThan(1);
    act(() => useSettings.setState({
      value: { ...defaultSettings, zenFontScale: 145, subtitleFontFamily: "mono" },
    }));
    expect(Math.abs(offset(anchor) - initial)).toBeLessThan(1);
    act(() => usePlaybackTime.setState({ currentTime: 25 }));
    expect(Math.abs(offset(anchor) - initial)).toBeLessThan(1);
    fireEvent.keyDown(anchor, { key: "PageDown" });
    const page = list.scrollTop;
    fireEvent.keyDown(list, { key: "PageUp" });
    expect(list.scrollTop).toBeLessThan(page - 350);
  });

  it("preserves progress when the reading offset no longer fits after a cue shrinks", () => {
    const { list, heights, resize, offset, size } = renderTranscript();
    const row = screen.getByText("Line 5000").closest("button")!;
    heights.set(row, 1568);
    resize(row);
    fireEvent.wheel(list);
    list.scrollTop += 160;
    fireEvent.scroll(list);
    const progress = -offset(row) / row.offsetHeight;
    expect(progress).toBeGreaterThan(0.4);

    heights.set(row, 680);
    act(() => usePlaybackTime.setState({ currentTime: 5001 }));
    expect(Math.abs(offset(row) + progress * 680)).toBeLessThan(1);
    heights.set(row, 455);
    act(() => useSettings.setState({ value: { ...defaultSettings, zenFontScale: 75 } }));
    expect(Math.abs(offset(row) + progress * 455)).toBeLessThan(1);

    // A large width change can put the old pixel position beyond overscan.
    size.width = 400;
    heights.set(row, 4200);
    resize(list);
    list.scrollTop += Math.round(offset(row)) + 2940;
    fireEvent.scroll(list);
    size.width = 768;
    heights.set(row, 740);
    resize(list);
    expect(Math.abs(offset(row) + 0.7 * 740)).toBeLessThan(1);
  });

  it("keeps valid pixel offsets and the gap before a reading anchor unchanged", () => {
    const { list, heights, resize, offset } = renderTranscript();
    const row = screen.getByText("Line 5000").closest("button")!;
    fireEvent.wheel(list);
    for (const pixels of [30, -8]) {
      heights.set(row, 300);
      resize(row);
      list.scrollTop += Math.round(offset(row)) + pixels;
      fireEvent.scroll(list);
      heights.set(row, 80);
      resize(row);
      expect(Math.abs(offset(row) + pixels)).toBeLessThan(1);
    }
  });

  it("remembers End when a partial transcript still fits in the viewport", () => {
    usePodcast.setState({ transcript: [line(0)] });
    render(<ZenMode />);
    const list = screen.getByText("Line 0").closest<HTMLElement>('[tabindex="0"]')!;
    fireEvent.keyDown(list, { key: "End" });
    expect(list.scrollTop).toBe(0);
    act(() => usePodcast.setState({ transcript: Array.from({ length: 301 }, (_, i) => line(i)) }));
    expect(list.scrollTop).toBeGreaterThan(10000);
    expect(screen.getByText("Line 300")).toBeTruthy();
  });

  it("pins End across appends and resizing, then resets follow on episode change", () => {
    const { list, size, resize, bottom } = renderTranscript();
    fireEvent.keyDown(list, { key: "End" });
    expect(Math.abs(bottom())).toBeLessThan(1);
    const transcript = [...usePodcast.getState().transcript, line(10001)];
    act(() => usePodcast.setState({ transcript }));
    expect(screen.getByText("Line 10001")).toBeTruthy();
    expect(Math.abs(bottom())).toBeLessThan(1);
    size.height += 220;
    resize(list);
    expect(Math.abs(bottom())).toBeLessThan(1);
    act(() => {
      useRadio.setState({ episode: { ...useRadio.getState().episode!, id: "ep-2" } });
      usePodcast.setState({ transcriptEpisodeId: "ep-2", transcript: transcript.slice() });
    });
    expect(screen.queryByText("Back to current")).toBeNull();
    expect(screen.getByText("Line 5000").closest("button")!.getAttribute("aria-current")).toBe("true");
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
    // Repeating ArrowRight updates preview by +1s per press and commits once on keyUp.
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    expect(slider.value).toBe("4");
    expect(seekSpy.mock.calls).toEqual([[26]]);
    fireEvent.keyUp(slider, { key: "ArrowRight" });
    fireEvent.blur(slider);
    expect(skipSpy).not.toHaveBeenCalled();
    expect(seekSpy.mock.calls).toEqual([[26], [4]]);

    // Continuous scrubber (step="any") reaches exact fractional duration without clamping,
    // snaps float tolerance near EOF to exact duration, and keeps earlier fractional positions exact.
    act(() => {
      usePlaybackTime.setState({ currentTime: 585, duration: 600.4, playbackRate: 1 });
    });
    expect(slider.step).toBe("any");
    seekSpy.mockClear();
    fireEvent.pointerDown(slider, { pointerId: 3, button: 0 });
    fireEvent.change(slider, { target: { value: "600.4" } });
    expect(slider.value).toBe("600.4");
    fireEvent.pointerUp(slider, { pointerId: 3 });
    fireEvent.keyDown(slider, { key: "End" });
    fireEvent.keyUp(slider, { key: "End" });
    fireEvent.change(slider, { target: { value: "600.3995" } });
    fireEvent.change(slider, { target: { value: "600" } });
    expect(seekSpy.mock.calls).toEqual([[600.4], [600.4], [600.4], [600]]);
  });

  it("toggles full screen on F and leaves full screen before exiting Zen on Esc", () => {
    render(<ZenMode />);
    fireEvent.keyDown(window, { key: "f" });
    expect(setFullScreenMock).toHaveBeenCalledWith(true);

    // Escape during active scrubber keyboard preview cancels preview without leaving full screen or Zen.
    const slider = screen.getByRole("slider") as HTMLInputElement;
    seekSpy.mockClear();
    setFullScreenMock.mockClear();
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    expect(slider.value).toBe("3");
    fireEvent.keyDown(slider, { key: "Escape" });
    expect(slider.value).toBe("2");
    expect(setFullScreenMock).not.toHaveBeenCalled();
    expect(openZenSpy).not.toHaveBeenCalledWith(false);
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.keyUp(slider, { key: "ArrowRight" });
    expect(seekSpy).not.toHaveBeenCalled();

    // Next Esc (no preview active) leaves full screen without closing Zen.
    fireEvent.keyDown(window, { key: "Escape" });
    expect(setFullScreenMock).toHaveBeenCalledWith(false);
    expect(openZenSpy).not.toHaveBeenCalledWith(false);

    // Following Esc exits Zen mode.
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

  it("highlights words only on a strictly active single cue in Zen mode and falls back during silence pauses", () => {
    useSettings.setState({
      value: { ...defaultSettings, subtitleWordHighlight: true },
      ready: true,
    });
    useRadio.setState({ playState: "playing" });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [
        { startMs: 0, endMs: 3000, text: "Hello world", words: [0, 5, 1000, 11] },
        { startMs: 6000, endMs: 9000, text: "Second line", words: [0, 6, 1000, 11] },
      ],
    });
    usePlaybackTime.setState({ currentTime: 1.5, duration: 120, bufferedEnd: 60, playbackRate: 1, seeking: false });

    const { container } = render(<ZenMode />);
    expect(
      Array.from(container.querySelectorAll("[data-word-state]")).map((el) => [
        el.textContent,
        el.getAttribute("data-word-state"),
      ]),
    ).toEqual([
      ["Hello", "read"],
      [" world", "active"],
    ]);

    // During the silence gap (4.5s between 3s and 6s), cue 0 is only the visual anchor,
    // not strictly active — word highlighting must fall back to whole-line display.
    act(() => {
      usePlaybackTime.setState({ currentTime: 4.5 });
    });
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
    expect(screen.getByText("Hello world")).toBeTruthy();
  });

  it("jumps instantaneously on Zen resume and cue click while keeping smooth playback transitions and ±1px settle tolerance", ({ onTestFinished }) => {
    onTestFinished(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
    const { list, centered } = renderTranscript();
    const scrollToMock = vi.fn();
    list.scrollTo = scrollToMock;

    // Normal cue advance while following uses smooth scroll with an integer target.
    act(() => usePlaybackTime.setState({ currentTime: 5001 }));
    expect(scrollToMock).toHaveBeenCalledTimes(1);
    const firstSmooth = scrollToMock.mock.calls[0]![0] as { top: number; behavior: string };
    expect(firstSmooth.behavior).toBe("smooth");
    expect(Number.isInteger(firstSmooth.top)).toBe(true);
    list.scrollTop = firstSmooth.top;
    fireEvent.scroll(list);
    list.scrollTop = firstSmooth.top + 1;
    fireEvent.scroll(list);
    expect(screen.queryByRole("button", { name: "Back to current" })).toBeNull();

    // Entering manual reading and clicking "Back to current" jumps instantaneously without smooth scroll.
    fireEvent.wheel(list);
    expect(screen.getByRole("button", { name: "Back to current" })).toBeTruthy();
    act(() => usePlaybackTime.setState({ currentTime: 5002 }));
    scrollToMock.mockClear();
    fireEvent.click(screen.getByRole("button", { name: "Back to current" }));
    expect(screen.queryByRole("button", { name: "Back to current" })).toBeNull();
    expect(scrollToMock).not.toHaveBeenCalled();
    centered("Line 5002");

    // Clicking a cue row while paused seeks, jumps instantaneously without smooth scroll, and centers on it.
    fireEvent.wheel(list);
    expect(screen.getByRole("button", { name: "Back to current" })).toBeTruthy();
    seekSpy.mockImplementationOnce((seconds: number) => {
      usePlaybackTime.setState({ currentTime: seconds });
    });
    scrollToMock.mockClear();
    fireEvent.click(screen.getByText("Line 5003").closest("button")!);
    expect(seekSpy).toHaveBeenCalledWith(5003);
    expect(scrollToMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "Back to current" })).toBeNull();
    centered("Line 5003");

    // Clicking the active cue while already in auto-follow mid-smooth-scroll must not clear
    // smoothTarget and flip Zen into manual reading on subsequent animation frames.
    scrollToMock.mockClear();
    const startTop = list.scrollTop;
    act(() => usePlaybackTime.setState({ currentTime: 5004 }));
    expect(scrollToMock).toHaveBeenCalledTimes(1);
    const nextSmooth = scrollToMock.mock.calls[0]![0] as { top: number; behavior: string };
    expect(nextSmooth.behavior).toBe("smooth");
    const midTop = Math.round((startTop + nextSmooth.top) / 2);
    list.scrollTop = midTop;
    fireEvent.scroll(list);
    fireEvent.click(screen.getByText("Line 5004").closest("button")!);
    expect(seekSpy).toHaveBeenCalledWith(5004);
    list.scrollTop = Math.round((midTop + nextSmooth.top) / 2);
    fireEvent.scroll(list);
    list.scrollTop = nextSmooth.top;
    fireEvent.scroll(list);
    expect(screen.queryByRole("button", { name: "Back to current" })).toBeNull();
  });
});
