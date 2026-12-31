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

vi.mock("../player", () => ({ player: { stop: vi.fn() } }));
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

it("maps dragging the mini scrubber to the rightmost integer step onto the exact fractional duration", () => {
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
  const slider = screen.getByRole("slider", { name: "Episode details" });
  fireEvent.change(slider, { target: { value: "600" } });
  fireEvent.mouseUp(slider);
  expect(seekPodcast).toHaveBeenCalledExactlyOnceWith(600.4);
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
