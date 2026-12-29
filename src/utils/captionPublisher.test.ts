// @vitest-environment jsdom
import { createElement } from "react";
import { act, cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { CaptionFrame, PodcastTranscriptCue } from "../mygo";

let publisherId = 0;
const publishFrameMock = vi.fn<(frame: CaptionFrame) => Promise<void>>().mockResolvedValue(undefined);
const getOverlayStateMock = vi.fn().mockResolvedValue({ open: true, locked: false });
let overlayListener: ((st: { open: boolean; locked: boolean }) => void) | null = null;

vi.mock("../player", () => ({
  player: {
    setVolume: vi.fn(),
    setMuted: vi.fn(),
    stop: vi.fn(),
  },
}));
vi.mock("../mygo", () => ({
  Service: {
    nextCaptionPublisher: async () => ++publisherId,
    publishCaptionFrame: (frame: CaptionFrame) => publishFrameMock(frame),
    getCaptionOverlayState: () => getOverlayStateMock(),
  },
  events: {
    overlayState: {
      on: (fn: (st: { open: boolean; locked: boolean }) => void) => {
        overlayListener = fn;
        return () => { overlayListener = null; };
      },
    },
  },
}));

import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import { SubtitleIndex } from "./subtitles";
import { buildCaptionFrame, CaptionPublisher, sliceLookaheadCues } from "./captionPublisher";

const sampleCues: PodcastTranscriptCue[] = Array.from({ length: 20 }, (_, i) => ({
  startMs: i * 5000,
  endMs: i * 5000 + 4000,
  text: `Cue ${i}`,
}));

describe("captionPublisher frame derivation and paused seek publishing", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    overlayListener = null;
  });

  afterEach(() => {
    cleanup();
  });

  it("slices a bounded look-ahead window centered around current position", () => {
    const windowCues = sliceLookaheadCues(sampleCues, 52_000); // index 10
    expect(windowCues[0]?.text).toBe("Cue 8");
    expect(windowCues[windowCues.length - 1]?.text).toBe("Cue 18");
    expect(windowCues.length).toBe(11);
  });

  it("builds consistent CaptionFrame reusing a supplied SubtitleIndex", () => {
    const idx = new SubtitleIndex(sampleCues);
    const frame = buildCaptionFrame({
      publisherId: 1,
      seq: 3,
      episodeId: "ep-1",
      title: "Show Ep",
      playing: true,
      positionMs: 12_345,
      rate: 1.5,
      cues: sampleCues,
      loading: false,
      error: "",
      job: null,
      index: idx,
    });
    expect(frame.seq).toBe(3);
    expect(frame.status).toBe("ready");
    expect(frame.clock).toEqual({ positionMs: 12345, rate: 1.5, playing: true, advancing: true });
    expect(frame.cues.length).toBeGreaterThan(0);
  });

  it("starts a newer generation on remount and ignores stale open-state reads", async () => {
    let resolve!: (value: { open: boolean; locked: boolean }) => void;
    getOverlayStateMock.mockReturnValueOnce(new Promise((done) => { resolve = done; }));
    const first = render(createElement(CaptionPublisher));
    await act(async () => { overlayListener?.({ open: false, locked: false }); });
    await act(async () => { resolve({ open: true, locked: false }); });
    expect(publishFrameMock).not.toHaveBeenCalled();
    act(() => overlayListener?.({ open: true, locked: false }));
    const before = publishFrameMock.mock.calls.at(-1)![0];
    first.unmount();
    await act(async () => { render(createElement(CaptionPublisher)); });
    const after = publishFrameMock.mock.calls.at(-1)![0];
    expect(after.publisherId).toBeGreaterThan(before.publisherId);
    expect(after.seq).toBe(1);
  });

  it("publishes small paused seeks (<1.5s) across a cue boundary immediately", async () => {
    const cues: PodcastTranscriptCue[] = [
      { startMs: 0, endMs: 4000, text: "First" },
      { startMs: 4000, endMs: 8000, text: "Second" },
    ];
    useRadio.setState({
      mediaKind: "podcast",
      podcastEphemeral: false,
      playState: "paused",
      episode: {
        id: "ep-paused",
        feedId: "f1",
        guid: "g1",
        title: "Paused Ep",
        published: "",
        description: "",
        website: "",
        url: "https://example.com/a.mp3",
        mime: "audio/mpeg",
        durationMs: 10_000,
        positionMs: 3500,
        completed: false,
        saved: false,
        queued: false,
        sourceOrder: 0,
        inInbox: false,
        offlineAvailable: false,
        feedTitle: "Show",
        feedAuthor: "Host",
        feedImage: "",
      },
    });
    usePodcast.setState({
      transcriptEpisodeId: "ep-paused",
      transcript: cues,
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
    });
    usePlaybackTime.setState({ currentTime: 3.5, duration: 10, playbackRate: 1 });

    render(createElement(CaptionPublisher));
    await act(async () => {
      overlayListener?.({ open: true, locked: false });
    });

    expect(publishFrameMock).toHaveBeenCalled();
    expect(publishFrameMock.mock.calls.at(-1)?.[0].clock.positionMs).toBe(3500);
    const beforeCount = publishFrameMock.mock.calls.length;

    // Seek 1.0s forward while paused (3.5s -> 4.5s, under the 1.5s threshold, crossing cue boundary at 4.0s).
    act(() => {
      usePlaybackTime.setState({ currentTime: 4.5, duration: 10, playbackRate: 1 });
    });

    expect(publishFrameMock.mock.calls.length).toBeGreaterThan(beforeCount);
    expect(publishFrameMock.mock.calls.at(-1)?.[0].clock.positionMs).toBe(4500);
  });

  it("publishes fine playing scrubs (>0.35s off expected), buffering pauses, and avoids false seek bursts at 2x-3x speed (P1-2, P2-6)", async () => {
    vi.useFakeTimers();
    try {
      useRadio.setState({ playState: "playing" });
      usePlaybackTime.setState({ currentTime: 2.0, duration: 100, playbackRate: 3, seeking: false, buffering: false });

      render(createElement(CaptionPublisher));
      await act(async () => {
        overlayListener?.({ open: true, locked: false });
      });
      const afterMount = publishFrameMock.mock.calls.length;

      // Normal 250ms tick at 3x speed advances media by 0.75s (matches 0.25s * 3 = 0.75s) -> NO extra seek IPC!
      act(() => {
        vi.advanceTimersByTime(250);
        usePlaybackTime.setState({ currentTime: 2.75 });
      });
      expect(publishFrameMock.mock.calls.length).toBe(afterMount);

      // Actual 0.6s scrub off expected position -> publishes immediately.
      act(() => {
        vi.advanceTimersByTime(50);
        usePlaybackTime.setState({ currentTime: 3.5 });
      });
      expect(publishFrameMock.mock.calls.length).toBeGreaterThan(afterMount);
      expect(publishFrameMock.mock.calls.at(-1)?.[0].clock.positionMs).toBe(3500);

      // Entering buffering keeps playing=true (playback intent for Play/Pause button)
      // while setting advancing=false so overlay stops extrapolating.
      act(() => {
        usePlaybackTime.setState({ buffering: true });
      });
      expect(publishFrameMock.mock.calls.at(-1)?.[0].clock.playing).toBe(true);
      expect(publishFrameMock.mock.calls.at(-1)?.[0].clock.advancing).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });
});
