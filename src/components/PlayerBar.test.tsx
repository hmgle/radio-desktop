// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { PlayerBar } from "./PlayerBar";
import { useRadio } from "../store";
import { EMPTY_LIVE_STATE, useLiveSubtitles } from "../stores/liveSubtitles";
import { usePlaybackTime } from "../stores/playbackTime";
import { EMPTY_RECORDING_STATE, useRecording } from "../stores/recording";
import { player } from "../player";
import type { Station } from "../mygo";

vi.mock("../player", () => ({
  player: {
    stop: vi.fn(),
    liveVodTimeSec: vi.fn(() => null),
  },
}));
vi.mock("../mygo", () => ({ Service: {}, events: {} }));
afterEach(cleanup);

it("stops a connecting stream while keeping its station selected", () => {
  const station = { stationuuid: "test", name: "Test" } as Station;
  useRadio.setState({ station, playState: "connecting", sessionId: 3 });
  render(<PlayerBar />);
  fireEvent.click(screen.getByRole("button", { name: "Stop playback" }));
  expect(player.stop).toHaveBeenCalledOnce();
  expect(useRadio.getState().sessionId).toBe(0);
  expect(useRadio.getState().station).toBe(station);

  act(() => useRadio.setState({ station: null, playState: "idle", nowPlayingOpen: false }));
  fireEvent.click(screen.getByTitle("View station details"));
  expect(useRadio.getState().nowPlayingOpen).toBe(false);
});

it("shows Preview label and hides CC subtitle toggle for ephemeral podcast playback", () => {
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: {
      id: "ephemeral:1",
      feedId: "",
      title: "Preview Ep",
      description: "",
      url: "https://example.test/ep.mp3",
      positionMs: 0,
      durationMs: 300_000,
      completed: false,
      sourceOrder: 0,
      feedTitle: "Preview Show",
      feedAuthor: "Host",
      feedImage: "",
      saved: false,
      queued: false,
      inInbox: false,
      offlineAvailable: false,
    },
    podcastEphemeral: true,
    playState: "playing",
    sessionId: 5,
  });
  render(<PlayerBar />);
  expect(screen.getByText("Preview Show · Preview")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Toggle live subtitles" })).toBeNull();
});

it("supports continuous fractional scrubbing to exact EOF without integer clamping", () => {
  const seekPodcast = vi.fn();
  usePlaybackTime.setState({ currentTime: 585, duration: 600.4, playbackRate: 1 });
  useRadio.setState({
    mediaKind: "podcast",
    station: null,
    episode: {
      id: "ep-frac",
      feedId: "feed-1",
      title: "Fractional Ep",
      description: "",
      url: "https://example.test/ep.mp3",
      positionMs: 0,
      durationMs: 600_400,
      completed: true,
      sourceOrder: 0,
      feedTitle: "Show",
      feedAuthor: "Host",
      feedImage: "",
      saved: false,
      queued: false,
      inInbox: false,
      offlineAvailable: false,
    },
    podcastEphemeral: false,
    playState: "idle",
    sessionId: 0,
    seekPodcast,
  });
  render(<PlayerBar />);
  const slider = screen.getByRole("slider", { name: "Episode details" }) as HTMLInputElement;
  expect(slider.step).toBe("any");
  fireEvent.pointerDown(slider, { pointerId: 1, button: 0 });
  fireEvent.change(slider, { target: { value: "600.4" } });
  expect(slider.value).toBe("600.4");
  fireEvent.pointerUp(slider, { pointerId: 1 });
  expect(seekPodcast).toHaveBeenCalledExactlyOnceWith(600.4);

  // Sub-second positions near the end of a short recording do not prematurely snap to EOF,
  // while dragging to the exact fractional end reaches 100% and cancels cleanly on pointerCancel.
  seekPodcast.mockClear();
  act(() => {
    usePlaybackTime.setState({ currentTime: 4.2, duration: 12.87, playbackRate: 1 });
  });
  fireEvent.pointerDown(slider, { pointerId: 2, button: 0 });
  fireEvent.change(slider, { target: { value: "12.3" } });
  expect(slider.value).toBe("12.3");
  fireEvent.pointerUp(slider, { pointerId: 2 });
  expect(seekPodcast).toHaveBeenCalledExactlyOnceWith(12.3);

  seekPodcast.mockClear();
  fireEvent.pointerDown(slider, { pointerId: 3, button: 0 });
  fireEvent.change(slider, { target: { value: "12.87" } });
  expect(slider.value).toBe("12.87");
  fireEvent.pointerUp(slider, { pointerId: 3 });
  expect(seekPodcast).toHaveBeenCalledExactlyOnceWith(12.87);

  seekPodcast.mockClear();
  fireEvent.pointerDown(slider, { pointerId: 4, button: 0 });
  fireEvent.change(slider, { target: { value: "9.5" } });
  expect(slider.value).toBe("9.5");
  fireEvent.pointerCancel(window, { pointerId: 4 });
  expect(slider.value).toBe("4.2");
  expect(seekPodcast).not.toHaveBeenCalled();

  // Dragging out of the slider and releasing on window commits without needing setPointerCapture.
  const captureSpy = vi.fn();
  slider.setPointerCapture = captureSpy;
  seekPodcast.mockClear();
  fireEvent.pointerDown(slider, { pointerId: 5, button: 0 });
  expect(captureSpy).not.toHaveBeenCalled();
  fireEvent.change(slider, { target: { value: "12.87" } });
  // Extra pointer cancel/up from an unrelated pointerId must not interrupt the active drag.
  fireEvent.pointerCancel(window, { pointerId: 99 });
  fireEvent.pointerUp(window, { pointerId: 99 });
  expect(seekPodcast).not.toHaveBeenCalled();
  fireEvent.pointerUp(window, { pointerId: 5 });
  expect(seekPodcast).toHaveBeenCalledExactlyOnceWith(12.87);

  // Blurring mid-drag cancels the gesture and ignores residual native input moves until release.
  seekPodcast.mockClear();
  fireEvent.pointerDown(slider, { pointerId: 6, button: 0 });
  fireEvent.change(slider, { target: { value: "7.5" } });
  fireEvent.blur(slider);
  fireEvent.change(slider, { target: { value: "8.5" } });
  fireEvent.change(slider, { target: { value: "9.5" } });
  fireEvent.pointerUp(window, { pointerId: 6 });
  expect(seekPodcast).not.toHaveBeenCalled();

  // Multi-touch: a second pointer pressing down cancels the drag and ignores all native input
  // (even if a key like Shift is pressed mid-cancel) until all pointers release.
  seekPodcast.mockClear();
  fireEvent.pointerDown(slider, { pointerId: 7, button: 0, pointerType: "touch" });
  fireEvent.change(slider, { target: { value: "6.4" } });
  fireEvent.pointerDown(slider, { pointerId: 8, button: 0, pointerType: "touch" });
  fireEvent.keyDown(slider, { key: "Shift" });
  fireEvent.change(slider, { target: { value: "11.4" } });
  fireEvent.pointerUp(window, { pointerId: 7, pointerType: "touch" });
  fireEvent.change(slider, { target: { value: "11.8" } });
  fireEvent.pointerUp(window, { pointerId: 8, pointerType: "touch" });
  expect(seekPodcast).not.toHaveBeenCalled();

  // Pressing nav keys while a pointer is held prevents native 1% big-steps without seeking.
  fireEvent.pointerDown(slider, { pointerId: 9, button: 0 });
  expect(fireEvent.keyDown(slider, { key: "ArrowRight" })).toBe(false);
  fireEvent.pointerUp(window, { pointerId: 9 });
  expect(seekPodcast).not.toHaveBeenCalled();

  // Overlapping nav keys: releasing a superseded key does not prematurely commit the active key's preview.
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "End" });
  fireEvent.keyUp(slider, { key: "ArrowRight" });
  expect(seekPodcast).not.toHaveBeenCalled();
  fireEvent.keyDown(slider, { key: "Escape" });
  fireEvent.keyUp(slider, { key: "End" });
  expect(seekPodcast).not.toHaveBeenCalled();

  // Keyboard navigation steps by fixed ±1s (and ±10s PageUp/PageDown, Home/End) regardless of duration,
  // commits once on keyUp, and prevents native big-steps on Ctrl/Meta/Alt modified nav keys while keeping bubbling.
  act(() => {
    usePlaybackTime.setState({ currentTime: 100, duration: 3600, playbackRate: 1 });
  });
  const winKeyEvents: KeyboardEvent[] = [];
  const onWinKey = (e: KeyboardEvent) => winKeyEvents.push(e);
  window.addEventListener("keydown", onWinKey);
  try {
    for (const mods of [{ altKey: true }, { ctrlKey: true }, { metaKey: true }]) {
      const notPrevented = fireEvent.keyDown(slider, { key: "ArrowRight", ...mods });
      expect(notPrevented).toBe(false);
      fireEvent.keyUp(slider, { key: "ArrowRight", ...mods });
    }
    expect(winKeyEvents).toHaveLength(3);
    expect(seekPodcast).not.toHaveBeenCalled();
  } finally {
    window.removeEventListener("keydown", onWinKey);
  }

  fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  expect(slider.value).toBe("102");
  expect(seekPodcast).not.toHaveBeenCalled();
  fireEvent.keyUp(slider, { key: "ArrowRight" });
  expect(seekPodcast).toHaveBeenCalledExactlyOnceWith(102);

  seekPodcast.mockClear();
  fireEvent.keyDown(slider, { key: "End" });
  fireEvent.keyUp(slider, { key: "End" });
  fireEvent.keyDown(slider, { key: "Home" });
  fireEvent.keyUp(slider, { key: "Home" });
  expect(seekPodcast.mock.calls).toEqual([[3600], [0]]);
});

it("smoothly advances short-recording scrubber via rAF, recovers after hold-without-move, supports timeout branch, and skips polling on long podcasts", () => {
  vi.useFakeTimers();
  let nextRafId = 1;
  const activeRafs = new Map<number, FrameRequestCallback>();
  const rafSpy = vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
    const id = nextRafId++;
    activeRafs.set(id, cb);
    return id;
  });
  const cancelSpy = vi.spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    activeRafs.delete(id);
  });
  const flushRaf = () => {
    const entries = [...activeRafs.entries()];
    activeRafs.clear();
    for (const [, cb] of entries) cb(performance.now());
  };
  let liveSec: number | null = 1.0;
  const liveMock = vi.mocked((player as { liveVodTimeSec?: () => number | null }).liveVodTimeSec!);
  liveMock.mockImplementation(() => liveSec);

  try {
    const seekPodcast = vi.fn();
    usePlaybackTime.setState({ currentTime: 1.0, duration: 12.87, playbackRate: 1, seeking: false, buffering: false });
    useRadio.setState({
      mediaKind: "podcast",
      station: null,
      episode: {
        id: "rec-short",
        feedId: "local",
        title: "Short Clip",
        description: "",
        url: "file:///short.m4a",
        positionMs: 1000,
        durationMs: 12_870,
        completed: false,
        sourceOrder: 0,
        feedTitle: "Recordings",
        feedAuthor: "",
        feedImage: "",
        saved: false,
        queued: false,
        inInbox: false,
        offlineAvailable: true,
      },
      podcastEphemeral: false,
      playState: "playing",
      sessionId: 7,
      seekPodcast,
    });
    render(<PlayerBar />);
    const slider = screen.getByRole("slider", { name: "Episode details" }) as HTMLInputElement;
    expect(activeRafs.size).toBe(1);

    // Advance live audio clock without emitting a 4Hz timeupdate snapshot.
    liveSec = 1.18;
    flushRaf();
    expect(slider.value).toBe("1.18");
    expect(activeRafs.size).toBe(1);

    // First keyboard ArrowRight uses live audio clock / DOM value (1.72), not stale store snapshot (1.0).
    liveSec = 1.72;
    flushRaf();
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.keyUp(slider, { key: "ArrowRight" });
    expect(seekPodcast).toHaveBeenCalledTimes(1);
    expect(seekPodcast.mock.calls[0]![0]).toBeCloseTo(2.72, 6);
    liveSec = 1.18;
    flushRaf();

    // Clicking/holding the thumb without moving pauses rAF and freezes thumb, then resumes rAF on pointerUp.
    fireEvent.pointerDown(slider, { pointerId: 10, button: 0 });
    expect(activeRafs.size).toBe(0);
    liveSec = 1.5;
    act(() => {
      usePlaybackTime.setState({ currentTime: 1.5 });
    });
    expect(slider.value).toBe("1.18");
    fireEvent.pointerUp(window, { pointerId: 10 });
    expect(activeRafs.size).toBe(1);
    liveSec = 1.62;
    flushRaf();
    expect(slider.value).toBe("1.62");

    // Opening a full-screen overlay (NowPlaying / Zen) pauses the occluded bar scrubber's rAF and resumes on close.
    act(() => {
      useRadio.setState({ nowPlayingOpen: true });
    });
    expect(activeRafs.size).toBe(0);
    act(() => {
      useRadio.setState({ nowPlayingOpen: false, zenOpen: true });
    });
    expect(activeRafs.size).toBe(0);
    act(() => {
      useRadio.setState({ zenOpen: false });
    });
    expect(activeRafs.size).toBe(1);

    // Medium duration (~60s at 320px width -> ~94ms step) uses timeout branch instead of rAF.
    act(() => {
      usePlaybackTime.setState({ currentTime: 10, duration: 60, playbackRate: 1 });
    });
    expect(activeRafs.size).toBe(0);
    liveSec = 10.12;
    vi.advanceTimersByTime(100);
    expect(slider.value).toBe("10.12");

    // Switching to a 1-hour podcast cancels both rAF and pending timeout polling completely.
    rafSpy.mockClear();
    liveSec = 100;
    act(() => {
      usePlaybackTime.setState({ currentTime: 100, duration: 3600, playbackRate: 1 });
    });
    expect(activeRafs.size).toBe(0);
    expect(rafSpy).not.toHaveBeenCalled();
    liveSec = 105;
    vi.advanceTimersByTime(500);
    expect(slider.value).toBe("100");
  } finally {
    liveMock.mockImplementation(() => null);
    rafSpy.mockRestore();
    cancelSpy.mockRestore();
    vi.useRealTimers();
  }
});

it("shows live radio timeshift rewind, forward, and jump-to-live controls when active", () => {
  const station = { stationuuid: "ts-1", name: "Timeshift FM" } as Station;
  const seekLiveByMs = vi.fn().mockResolvedValue(undefined);
  const jumpLiveToLive = vi.fn().mockResolvedValue(undefined);
  useRadio.setState({ mediaKind: "radio", station, episode: null, playState: "playing", sessionId: 9, seekLiveByMs, jumpLiveToLive });
  useLiveSubtitles.setState({
    state: {
      ...EMPTY_LIVE_STATE,
      revision: 2,
      sessionId: 9,
      active: true,
      asrEnabled: false,
      timeshiftEnabled: true,
      state: "playing",
      targetDelayMs: 2000,
      oldestMs: 0,
      writtenMs: 40_000,
      positionMs: 20_000,
      lagMs: 20_000,
    },
  });
  render(<PlayerBar />);
  fireEvent.click(screen.getByRole("button", { name: "Rewind 15s" }));
  expect(seekLiveByMs).toHaveBeenCalledWith(-15_000);
  fireEvent.click(screen.getByRole("button", { name: "Forward 15s" }));
  expect(seekLiveByMs).toHaveBeenCalledWith(15_000);
  fireEvent.click(screen.getByRole("button", { name: "Back to live" }));
  expect(jumpLiveToLive).toHaveBeenCalledOnce();
  useLiveSubtitles.setState({ state: EMPTY_LIVE_STATE });
});

it("exposes recording menu with pre-roll, playback point, clip action, and active stop timer", () => {
  const station = { stationuuid: "rec-1", name: "Record FM" } as Station;
  const startRadioRecording = vi.fn().mockResolvedValue(undefined);
  const stopRadioRecording = vi.fn().mockResolvedValue(undefined);
  const saveRadioClip = vi.fn().mockResolvedValue(undefined);
  useRadio.setState({
    mediaKind: "radio",
    station,
    episode: null,
    playState: "playing",
    sessionId: 12,
    startRadioRecording,
    stopRadioRecording,
    saveRadioClip,
  });
  useLiveSubtitles.setState({
    state: {
      ...EMPTY_LIVE_STATE,
      revision: 3,
      sessionId: 12,
      active: true,
      asrEnabled: false,
      timeshiftEnabled: true,
      state: "playing",
      targetDelayMs: 2000,
      oldestMs: 0,
      writtenMs: 60_000,
      positionMs: 40_000,
      lagMs: 20_000,
    },
  });
  useRecording.setState({ state: EMPTY_RECORDING_STATE, clipBusy: false });

  render(<PlayerBar />);
  fireEvent.click(screen.getByRole("button", { name: "Recording options" }));
  fireEvent.click(screen.getByRole("menuitem", { name: "Record from 30s ago" }));
  expect(startRadioRecording).toHaveBeenCalledWith("preroll", 30);

  fireEvent.click(screen.getByRole("button", { name: "Recording options" }));
  fireEvent.click(screen.getByRole("menuitem", { name: "Save last 30s clip" }));
  expect(saveRadioClip).toHaveBeenCalledWith(30);

  act(() => {
    useRecording.setState({
      state: { ...EMPTY_RECORDING_STATE, revision: 2, active: true, status: "recording", sessionId: 12, durationMs: 65_000 },
    });
  });
  fireEvent.click(screen.getByRole("button", { name: "Stop recording" }));
  expect(stopRadioRecording).toHaveBeenCalledOnce();

  // Verify exact pre-roll and clip thresholds (P2-2): with 30s buffered and rewound to oldestMs (0s heard),
  // 60s pre-roll is hidden and 30s clip is disabled.
  act(() => {
    useRecording.setState({ state: EMPTY_RECORDING_STATE });
    useLiveSubtitles.setState({
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 4,
        sessionId: 12,
        active: true,
        asrEnabled: false,
        timeshiftEnabled: true,
        state: "playing",
        targetDelayMs: 2000,
        oldestMs: 10_000,
        writtenMs: 40_000, // 30s buffered
        positionMs: 10_000, // 0s heard before current position
        lagMs: 30_000,
      },
    });
  });
  fireEvent.click(screen.getByRole("button", { name: "Recording options" }));
  expect(screen.queryByRole("menuitem", { name: "Record from 60s ago" })).toBeNull();
  expect(screen.getByRole("menuitem", { name: "Record from 30s ago" })).toBeTruthy();
  expect((screen.getByRole("menuitem", { name: "Save last 30s clip" }) as HTMLButtonElement).disabled).toBe(true);

  // Dynamic clip label (P2-4): when only 12s has been heard, menu displays and saves 12s.
  act(() => {
    useLiveSubtitles.setState({
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 5,
        sessionId: 12,
        active: true,
        asrEnabled: false,
        timeshiftEnabled: true,
        state: "playing",
        targetDelayMs: 2000,
        oldestMs: 10_000,
        writtenMs: 40_000,
        positionMs: 22_000, // 12s heard
        lagMs: 18_000,
      },
    });
  });
  const clip12 = screen.getByRole("menuitem", { name: "Save last 12s clip" }) as HTMLButtonElement;
  expect(clip12.disabled).toBe(false);
  fireEvent.click(clip12);
  expect(saveRadioClip).toHaveBeenCalledWith(12);

  useLiveSubtitles.setState({ state: EMPTY_LIVE_STATE });
  useRecording.setState({ state: EMPTY_RECORDING_STATE });
});
