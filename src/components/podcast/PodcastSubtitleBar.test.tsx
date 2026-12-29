// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PodcastSubtitleBar } from "./PodcastSubtitleBar";
import { defaultSettings, useSettings } from "../../settings";
import { useRadio } from "../../store";
import { usePlaybackTime } from "../../stores/playbackTime";
import { usePodcast } from "../../stores/podcast";
import { computeCueKey } from "../../utils/subtitles";
import type { PodcastEpisodeDetail } from "../../mygo";

vi.mock("../../mygo", () => ({
  Service: {
    podcastLoadTranscriptDetailed: vi.fn().mockResolvedValue({
      episodeId: "ep-1",
      cues: [],
      source: "",
      complete: false,
      job: { episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
    }),
    podcastStartTranscription: vi.fn().mockResolvedValue({
      episodeId: "ep-1",
      episodeTitle: "Episode 1",
      status: "loading",
      positionMs: 12000,
      coveredWindows: 0,
      totalWindows: 10,
      cueCount: 0,
    }),
    podcastCancelTranscription: vi.fn().mockResolvedValue(undefined),
    podcastImportTranscriptDialog: vi.fn().mockResolvedValue([]),
    podcastLoadTranslations: vi.fn().mockResolvedValue({
      generation: 0,
      episodeId: "ep-1",
      packId: "en-zh",
      entries: {},
      job: { generation: 0, revision: 0, episodeId: "ep-1", status: "idle", translatedCount: 0, totalCount: 0 },
    }),
    podcastLoadTranslationSnapshot: vi.fn().mockResolvedValue({
      generation: 0,
      episodeId: "ep-1",
      packId: "en-zh",
      entries: {},
      job: { generation: 0, revision: 0, episodeId: "ep-1", status: "idle", translatedCount: 0, totalCount: 0 },
    }),
    podcastStartTranslation: vi.fn().mockResolvedValue({
      generation: 1,
      revision: 1,
      episodeId: "ep-1",
      packId: "en-zh",
      status: "translating",
      translatedCount: 0,
      totalCount: 2,
    }),
    podcastCancelTranslation: vi.fn().mockResolvedValue(undefined),
    speechDoctor: vi.fn(),
    speechListModels: vi.fn().mockResolvedValue([]),
    speechGetTaskProgress: vi.fn().mockResolvedValue({ running: false }),
    updateSettings: vi.fn().mockImplementation(async (patch) => ({ ...defaultSettings, ...patch })),
  },
  events: {
    settingsChanged: { on: vi.fn() },
    podcastBookmarksChanged: { on: vi.fn() },
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
    podcastSubtitleCues: { on: vi.fn() },
    podcastSubtitleState: { on: vi.fn() },
    speechTaskProgress: { on: vi.fn() },
  },
}));

const sampleEpisode: PodcastEpisodeDetail = {
  id: "ep-1",
  feedId: "feed-1",
  title: "Episode 1",
  description: "Notes",
  url: "https://example.test/ep1.mp3",
  positionMs: 12000,
  completed: false,
  sourceOrder: 0,
  feedTitle: "Show 1",
  feedAuthor: "Host",
  feedImage: "",
  saved: false,
  queued: false,
  inInbox: false,
  offlineAvailable: false,
};

describe("PodcastSubtitleBar", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useSettings.setState({ value: { ...defaultSettings, subtitleShowBar: true }, ready: true });
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, nowPlayingOpen: false, nowPlayingTab: "notes" });
    usePlaybackTime.setState({ currentTime: 12, duration: 120, bufferedEnd: 60, playbackRate: 1, seeking: false });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [
        { startMs: 0, endMs: 5000, text: "Welcome to the show" },
        { startMs: 10000, endMs: 15000, text: "Live subtitle caption line" },
      ],
      transcriptSource: "local-asr",
      transcriptComplete: true,
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders the active caption cue for the current playback time and opens full transcript tab", () => {
    render(<PodcastSubtitleBar />);
    expect(screen.getByText("Live subtitle caption line")).toBeTruthy();

    fireEvent.click(screen.getByText("Full transcript"));
    expect(useRadio.getState().nowPlayingOpen).toBe(true);
    expect(useRadio.getState().nowPlayingTab).toBe("subtitles");
  });

  it("stays hidden when subtitleShowBar is disabled", () => {
    useSettings.setState({ value: { ...defaultSettings, subtitleShowBar: false }, ready: true });
    const { container } = render(<PodcastSubtitleBar />);
    expect(container.firstChild).toBeNull();
  });

  it("shows live generating pill with cancel button and starts transcription when empty", async () => {
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [],
      transcriptSource: "",
      transcriptComplete: false,
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
    });

    render(<PodcastSubtitleBar />);
    fireEvent.click(screen.getByText("Generate live subtitles"));
    const { Service } = await import("../../mygo");
    expect(Service.podcastStartTranscription).toHaveBeenCalledWith("ep-1", 12000);
  });

  it("offers Settings shortcut when local ASR runtime is not ready and allows retry once doctor is ready", async () => {
    const { Service } = await import("../../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "linux-amd64",
      platformSupported: true,
      ffmpegOk: true,
      runtimeOk: true,
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: true,
    });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [],
      transcriptError: "radio:subtitleRuntime",
      subtitleJob: null,
    });

    render(<PodcastSubtitleBar />);
    fireEvent.click(screen.getByText("Configure speech recognition…"));
    expect(useRadio.getState().settingsOpen).toBe(true);

    await act(async () => {
      await usePodcast.getState().refreshSpeechStatus();
      useRadio.getState().openSettings(false);
    });

    expect(usePodcast.getState().speechDoctor?.ready).toBe(true);
    expect(usePodcast.getState().transcriptError).toBe("");
    const generateBtn = screen.getByText("Generate live subtitles");
    fireEvent.click(generateBtn);
    expect(Service.podcastStartTranscription).toHaveBeenCalledWith("ep-1", 12000);
  });

  it("preserves non-setup transcript errors when doctor reports ready", async () => {
    const { Service } = await import("../../mygo");
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce({
      platform: "linux-amd64",
      platformSupported: true,
      ffmpegOk: true,
      runtimeOk: true,
      modelId: "sensevoice-small-int8",
      modelOk: true,
      ready: true,
    });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [],
      transcriptError: "radio:subtitleDecode",
      subtitleJob: null,
    });

    await act(async () => {
      await usePodcast.getState().refreshSpeechStatus();
    });

    expect(usePodcast.getState().transcriptError).toBe("radio:subtitleDecode");
  });

  it("loads new episode transcript on switch even while previous episode is still loading", async () => {
    let resolveA!: (v: unknown) => void;
    const pendingA = new Promise((r) => {
      resolveA = r;
    });
    const { Service } = await import("../../mygo");
    vi.mocked(Service.podcastLoadTranscriptDetailed)
      .mockReturnValueOnce(pendingA as ReturnType<typeof Service.podcastLoadTranscriptDetailed>)
      .mockResolvedValueOnce({
        episodeId: "ep-2",
        cues: [{ startMs: 10000, endMs: 15000, text: "Episode 2 live caption" }],
        source: "feed",
        complete: true,
        job: { revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
      });

    usePodcast.setState({
      transcriptEpisodeId: "",
      transcript: [],
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
    });

    render(<PodcastSubtitleBar />);
    await waitFor(() => expect(Service.podcastLoadTranscriptDetailed).toHaveBeenCalledWith("ep-1"));
    expect(usePodcast.getState().transcriptLoading).toBe(true);

    // Switch to ep-2 while ep-1 is still loading.
    useRadio.setState({ episode: { ...sampleEpisode, id: "ep-2", title: "Episode 2" } });
    await waitFor(() => expect(Service.podcastLoadTranscriptDetailed).toHaveBeenCalledWith("ep-2"));
    await waitFor(() => expect(screen.getByText("Episode 2 live caption")).toBeTruthy());

    // Resolve stale ep-1 after ep-2 finished; ep-2 must remain visible.
    resolveA({
      episodeId: "ep-1",
      cues: [{ startMs: 10000, endMs: 15000, text: "Stale episode 1 caption" }],
      source: "feed",
      complete: true,
      job: { revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
    });
    await new Promise((r) => setTimeout(r, 10));
    expect(screen.getByText("Episode 2 live caption")).toBeTruthy();
  });

  it("applies configured subtitle font size and font family to the active caption", () => {
    useSettings.setState({
      value: { ...defaultSettings, subtitleShowBar: true, subtitleFontSize: 20, subtitleFontFamily: "mono" },
      ready: true,
    });
    render(<PodcastSubtitleBar />);
    const line = screen.getByText("Live subtitle caption line");
    expect(line.style.fontSize).toBe("20px");
    expect(line.style.fontFamily).toContain("monospace");
  });

  it("renders bilingual and translated-only lines and falls back to original when untranslated", () => {
    const activeCue = { startMs: 10000, endMs: 15000, text: "Live subtitle caption line" };
    const key = computeCueKey(activeCue);

    useSettings.setState({
      value: { ...defaultSettings, subtitleShowBar: true, subtitleTranslationMode: "bilingual" },
      ready: true,
    });
    usePodcast.setState({
      translationEpisodeId: "ep-1",
      translationPackId: "en-zh",
      translationEntries: { [key]: "实时字幕行" },
      translationJob: { generation: 1, revision: 1, episodeId: "ep-1", packId: "en-zh", status: "done", translatedCount: 1, totalCount: 2 },
    });

    const { rerender } = render(<PodcastSubtitleBar />);
    expect(screen.getByText("Live subtitle caption line")).toBeTruthy();
    expect(screen.getByText("实时字幕行")).toBeTruthy();

    act(() => {
      useSettings.setState({
        value: { ...defaultSettings, subtitleShowBar: true, subtitleTranslationMode: "translated" },
        ready: true,
      });
    });
    rerender(<PodcastSubtitleBar />);
    expect(screen.queryByText("Live subtitle caption line")).toBeNull();
    expect(screen.getByText("实时字幕行")).toBeTruthy();

    // Missing translation falls back to original text instead of going blank.
    act(() => {
      usePodcast.setState({ translationEntries: {} });
    });
    rerender(<PodcastSubtitleBar />);
    expect(screen.getByText("Live subtitle caption line")).toBeTruthy();
  });

  it("highlights SenseVoice words progressively when enabled and falls back in translated-only mode", () => {
    const timedCue = {
      startMs: 10000,
      endMs: 15000,
      text: "Hello world today",
      words: [0, 5, 1000, 11, 2500, 17],
    };
    const key = computeCueKey(timedCue);

    useSettings.setState({
      value: {
        ...defaultSettings,
        subtitleShowBar: true,
        subtitleWordHighlight: true,
        subtitleTranslationMode: "bilingual",
      },
      ready: true,
    });
    useRadio.setState({ playState: "playing" });
    usePlaybackTime.setState({ currentTime: 11.5, duration: 120, bufferedEnd: 60, playbackRate: 1, seeking: false });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [timedCue],
      translationEpisodeId: "ep-1",
      translationPackId: "en-zh",
      translationEntries: { [key]: "今天世界你好" },
    });

    const { container, rerender } = render(<PodcastSubtitleBar />);
    const wordEls = Array.from(container.querySelectorAll("[data-word-state]"));
    expect(wordEls.map((el) => [el.textContent, el.getAttribute("data-word-state")])).toEqual([
      ["Hello", "read"],
      [" world", "active"],
      [" today", "unread"],
    ]);
    // Bilingual translation remains static full-line text.
    expect(screen.getByText("今天世界你好")).toBeTruthy();

    // Switching to translated-only mode disables word spans.
    act(() => {
      useSettings.setState({
        value: {
          ...defaultSettings,
          subtitleShowBar: true,
          subtitleWordHighlight: true,
          subtitleTranslationMode: "translated",
        },
        ready: true,
      });
    });
    rerender(<PodcastSubtitleBar />);
    expect(container.querySelectorAll("[data-word-state]").length).toBe(0);
    expect(screen.getByText("今天世界你好")).toBeTruthy();
  });

  it("restores the earlier cue after cue-boundary timer fires and user seeks back and pauses (P1-4)", async () => {
    vi.useFakeTimers();
    const { player } = await import("../../player");
    let liveSec = 0.89;
    const liveSpy = vi.spyOn(player, "liveVodTimeSec").mockImplementation(() => liveSec);
    try {
      useSettings.setState({
        value: { ...defaultSettings, subtitleShowBar: true, subtitleWordHighlight: true },
        ready: true,
      });
      useRadio.setState({ playState: "playing" });
      usePlaybackTime.setState({ currentTime: 0.89, duration: 120, bufferedEnd: 60, playbackRate: 1, seeking: false, buffering: false });
      usePodcast.setState({
        transcriptEpisodeId: "ep-1",
        transcript: [
          { startMs: 0, endMs: 1000, text: "甲乙", words: [0, 1, 500, 2] },
          { startMs: 1000, endMs: 2000, text: "丙丁", words: [0, 1, 500, 2] },
        ],
      });

      const { container } = render(<PodcastSubtitleBar />);
      expect(container.textContent).toContain("甲乙");

      // Exact cue-boundary timer fires at 1004ms while Zustand currentTime is still 0.89s.
      liveSec = 1.004;
      act(() => {
        vi.advanceTimersByTime(120);
      });
      expect(container.textContent).toContain("丙丁");

      // User immediately scrubs back to 0.65s (still inside cue 0, same cueSig as 0.89s) and pauses.
      liveSec = 0.65;
      act(() => {
        usePlaybackTime.setState({ currentTime: 0.65 });
        useRadio.setState({ playState: "paused" });
      });
      expect(container.textContent).toContain("甲乙");
      expect(container.textContent).not.toContain("丙丁");
    } finally {
      liveSpy.mockRestore();
      vi.useRealTimers();
    }
  });
});
