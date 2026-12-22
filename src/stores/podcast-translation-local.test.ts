// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import type {
  LocalAudioChangeEvent,
  LocalAudioItem,
  PodcastSubtitleCuesEvent,
  PodcastTranslationSnapshot,
  PodcastTranslationState,
  PodcastTranslationUpdateEvent,
  TranslateTaskProgress,
} from "../mygo";
import { defaultSettings, useSettings } from "../settings";
import { player } from "../player";
import { useRadio } from "../store";
import { usePlaybackTime } from "./playbackTime";
import { usePodcast } from "./podcast";

type Listener<T> = (payload: T) => void;
const listeners: {
  podcastTranslationUpdate?: Listener<PodcastTranslationUpdateEvent>;
  podcastTranslationState?: Listener<PodcastTranslationState>;
  translateTaskProgress?: Listener<TranslateTaskProgress>;
  localAudioChanged?: Listener<LocalAudioChangeEvent>;
  podcastSubtitleCues?: Listener<PodcastSubtitleCuesEvent>;
} = {};

vi.mock("../mygo", () => ({
  Service: {
    podcastStartTranslation: vi.fn(),
    podcastLoadTranslationSnapshot: vi.fn(),
    podcastCancelTranslation: vi.fn().mockResolvedValue(undefined),
    podcastGetTranslationState: vi.fn().mockResolvedValue({ generation: 0, revision: 0, episodeId: "", status: "idle", translatedCount: 0, totalCount: 0 }),
    podcastGetSubtitleState: vi.fn().mockResolvedValue({ revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 }),
    podcastImportTranscriptDialog: vi.fn(),
    podcastReportProgress: vi.fn().mockResolvedValue(undefined),
    podcastPlayTransient: vi.fn().mockResolvedValue({
      sessionId: 99,
      episode: {
        id: "ephemeral:1",
        feedId: "",
        title: "Transient",
        description: "",
        url: "https://example.test/t.mp3",
        positionMs: 0,
        completed: false,
        sourceOrder: 0,
        feedTitle: "Preview",
        feedAuthor: "",
        feedImage: "",
        saved: false,
        queued: false,
        inInbox: false,
        offlineAvailable: false,
      },
      showSettings: { speed: 1, skipIntroSecs: 0, skipOutroSecs: 0, autoDownload: false },
      playUrl: "https://example.test/t.mp3",
      offline: false,
      ephemeral: true,
      startMs: 0,
      rate: 1,
      skipBack: 15,
      skipForward: 15,
    }),
    localAudioRemove: vi.fn().mockResolvedValue(undefined),
    localAudioList: vi.fn().mockResolvedValue([]),
    translateDoctor: vi.fn().mockResolvedValue({ platform: "linux/amd64", workerOk: true, workerSimd: true, enZhOk: true, zhEnOk: true, ready: true }),
    translateListModels: vi.fn().mockResolvedValue([]),
    translateGetTaskProgress: vi.fn().mockResolvedValue({ revision: 0, kind: "", running: false }),
    updateSettings: vi.fn().mockImplementation(async (patch) => ({ ...defaultSettings, ...patch })),
  },
  events: {
    settingsChanged: { on: vi.fn() },
    podcastBookmarksChanged: { on: vi.fn() },
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
    podcastSubtitleCues: { on: vi.fn((fn: Listener<PodcastSubtitleCuesEvent>) => { listeners.podcastSubtitleCues = fn; }) },
    podcastSubtitleState: { on: vi.fn() },
    speechTaskProgress: { on: vi.fn() },
    podcastTranslationUpdate: { on: vi.fn((fn: Listener<PodcastTranslationUpdateEvent>) => { listeners.podcastTranslationUpdate = fn; }) },
    podcastTranslationState: { on: vi.fn((fn: Listener<PodcastTranslationState>) => { listeners.podcastTranslationState = fn; }) },
    translateTaskProgress: { on: vi.fn((fn: Listener<TranslateTaskProgress>) => { listeners.translateTaskProgress = fn; }) },
    localAudioChanged: { on: vi.fn((fn: Listener<LocalAudioChangeEvent>) => { listeners.localAudioChanged = fn; }) },
  },
}));

describe("translation scheduling, generation isolation, and active local audio removal", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    usePodcast.getState().initListeners();
    useSettings.setState({
      value: {
        ...defaultSettings,
        subtitleTranslationMode: "bilingual",
        subtitleTranslationDirection: "en-zh",
      },
      ready: true,
    });
    usePodcast.setState({
      transcriptEpisodeId: "ep-1",
      transcript: [{ startMs: 0, endMs: 2000, text: "Line one" }],
      transcriptVersion: 1,
      transcriptSource: "import",
      transcriptComplete: true,
      transcriptLoading: false,
      transcriptError: "",
      subtitleJob: null,
      translationEpisodeId: "",
      translationPackId: "",
      translationGen: 0,
      translationUpdateRev: 0,
      translationEntries: {},
      translationJob: null,
    });
  });

  it("coalesces duplicate syncTranslation calls and restarts on same-length transcript re-import", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.podcastStartTranslation)
      .mockResolvedValueOnce({
        generation: 1,
        revision: 1,
        episodeId: "ep-1",
        packId: "en-zh",
        status: "translating",
        translatedCount: 0,
        totalCount: 1,
      })
      .mockResolvedValueOnce({
        generation: 2,
        revision: 2,
        episodeId: "ep-1",
        packId: "en-zh",
        status: "translating",
        translatedCount: 0,
        totalCount: 1,
      });

    // Simulate PodcastSubtitleBar + ZenMode + NowPlayingLayer syncing concurrently.
    await Promise.all([
      usePodcast.getState().syncTranslation("ep-1", 0),
      usePodcast.getState().syncTranslation("ep-1", 0),
      usePodcast.getState().syncTranslation("ep-1", 0),
    ]);
    expect(Service.podcastStartTranslation).toHaveBeenCalledTimes(1);

    // Same-length transcript re-import increments transcriptVersion and triggers fresh start.
    vi.mocked(Service.podcastImportTranscriptDialog).mockResolvedValueOnce([
      { startMs: 0, endMs: 2000, text: "Replaced line one" },
    ]);
    await usePodcast.getState().importTranscriptDialog("ep-1");
    expect(Service.podcastStartTranslation).toHaveBeenCalledTimes(2);
    expect(usePodcast.getState().translationGen).toBe(2);
  });

  it("drops stale out-of-order translation events and RPC replies across generations and episodes", async () => {
    const { Service } = await import("../mygo");
    let resolveOldSnap!: (v: PodcastTranslationSnapshot) => void;
    vi.mocked(Service.podcastLoadTranslationSnapshot).mockReturnValueOnce(
      new Promise((r) => {
        resolveOldSnap = r;
      }),
    );

    const oldLoad = usePodcast.getState().loadTranslations("ep-1", "en-zh");

    // Advance to generation 5 for zh-en.
    listeners.podcastTranslationUpdate?.({
      generation: 5,
      revision: 10,
      episodeId: "ep-1",
      packId: "zh-en",
      reset: true,
      entries: { k1: "Fresh gen 5" },
    });
    listeners.podcastTranslationState?.({
      generation: 5,
      revision: 11,
      episodeId: "ep-1",
      packId: "zh-en",
      status: "done",
      translatedCount: 1,
      totalCount: 1,
    });

    // Delayed event from older generation 4 must be ignored.
    listeners.podcastTranslationUpdate?.({
      generation: 4,
      revision: 99,
      episodeId: "ep-1",
      packId: "en-zh",
      reset: true,
      entries: { k1: "Stale gen 4" },
    });
    listeners.podcastTranslationState?.({
      generation: 4,
      revision: 100,
      episodeId: "ep-1",
      packId: "en-zh",
      status: "cancelled",
      translatedCount: 0,
      totalCount: 1,
    });

    // Delayed event from another episode must be ignored.
    listeners.podcastTranslationUpdate?.({
      generation: 6,
      revision: 1,
      episodeId: "ep-other",
      packId: "en-zh",
      reset: true,
      entries: { k1: "Wrong episode" },
    });

    // Resolve delayed snapshot for gen 3: must be ignored.
    resolveOldSnap({
      generation: 3,
      episodeId: "ep-1",
      packId: "en-zh",
      entries: { k1: "Stale snapshot" },
      job: { generation: 3, revision: 3, episodeId: "ep-1", packId: "en-zh", status: "done", translatedCount: 1, totalCount: 1 },
    });
    await oldLoad;

    expect(usePodcast.getState().translationGen).toBe(5);
    expect(usePodcast.getState().translationPackId).toBe("zh-en");
    expect(usePodcast.getState().translationEntries).toEqual({ k1: "Fresh gen 5" });
    expect(usePodcast.getState().translationJob?.status).toBe("done");
  });

  it("auto-starts translation after model download completes without toggling mode", async () => {
    const { Service } = await import("../mygo");
    vi.mocked(Service.podcastStartTranslation).mockResolvedValueOnce({
      generation: 7,
      revision: 1,
      episodeId: "ep-1",
      packId: "en-zh",
      status: "loading",
      translatedCount: 0,
      totalCount: 1,
    });
    usePodcast.setState({
      translationJob: { generation: 6, revision: 1, episodeId: "ep-1", packId: "en-zh", status: "model_missing", translatedCount: 0, totalCount: 1 },
    });

    listeners.translateTaskProgress?.({
      revision: 10,
      kind: "model-install",
      packId: "en-zh",
      stage: "done",
      running: false,
    });

    await vi.waitFor(() => expect(Service.podcastStartTranslation).toHaveBeenCalledWith("ep-1", -1, "en-zh"));
  });

  it("stops playback, clears UI state, suppresses progress, and clears captions when removing an actively playing local audio item", async () => {
    const { Service } = await import("../mygo");
    const stopSpy = vi.spyOn(player, "stop").mockImplementation(() => {});

    useRadio.setState({
      mediaKind: "podcast",
      sessionId: 55,
      playState: "playing",
      zenOpen: true,
      nowPlayingOpen: true,
      episode: {
        id: "local:active-1",
        feedId: "local",
        title: "Voice Memo",
        description: "",
        url: "",
        positionMs: 5000,
        completed: false,
        sourceOrder: 0,
        feedTitle: "Local Audio",
        feedAuthor: "",
        feedImage: "",
        saved: false,
        queued: false,
        inInbox: false,
        offlineAvailable: true,
      },
    });
    usePlaybackTime.setState({ currentTime: 12, duration: 60, bufferedEnd: 30, playbackRate: 1, seeking: false });
    usePodcast.setState({
      transcriptEpisodeId: "local:active-1",
      transcript: [{ startMs: 0, endMs: 5000, text: "Local memo line" }],
      translationEpisodeId: "local:active-1",
      translationEntries: { k1: "本地备忘" },
      bookmarksEpisodeId: "local:active-1",
      bookmarks: [{ id: "bm-1", episodeId: "local:active-1", positionMs: 2000, note: "note" }],
    });

    await usePodcast.getState().removeLocalAudio("local:active-1");

    expect(stopSpy).toHaveBeenCalled();
    expect(Service.localAudioRemove).toHaveBeenCalledWith("local:active-1");
    expect(useRadio.getState().episode).toBeNull();
    expect(useRadio.getState().playState).toBe("idle");
    expect(useRadio.getState().sessionId).toBe(0);
    expect(useRadio.getState().zenOpen).toBe(false);
    expect(useRadio.getState().nowPlayingOpen).toBe(false);
    expect(usePlaybackTime.getState().currentTime).toBe(0);
    expect(usePodcast.getState().transcript).toEqual([]);
    expect(usePodcast.getState().transcriptEpisodeId).toBe("");
    expect(usePodcast.getState().translationEntries).toEqual({});
    expect(usePodcast.getState().bookmarks).toEqual([]);
    expect(Service.podcastReportProgress).not.toHaveBeenCalled();

    stopSpy.mockRestore();
  });

  it("cancels active translation on stop command and transient episode playback", async () => {
    const { Service } = await import("../mygo");
    const stopSpy = vi.spyOn(player, "stop").mockImplementation(() => {});
    const playVodSpy = vi.spyOn(player, "playVod").mockImplementation(() => {});

    useRadio.getState().handleUICommand("stop");
    expect(Service.podcastCancelTranslation).toHaveBeenCalledWith("");

    vi.mocked(Service.podcastCancelTranslation).mockClear();
    await useRadio.getState().playTransientPodcastEpisode({
      url: "https://example.test/t.mp3",
      title: "Transient",
      feedTitle: "Preview",
    });
    expect(Service.podcastCancelTranslation).toHaveBeenCalledWith("");
    expect(usePodcast.getState().transcriptEpisodeId).toBe("");

    stopSpy.mockRestore();
    playVodSpy.mockRestore();
  });

  it("ignores stale out-of-order localAudioList responses and debounces search queries", async () => {
    vi.useFakeTimers();
    try {
      const { Service } = await import("../mygo");
      vi.mocked(Service.localAudioList).mockReset();

      let resolveFirst!: (items: LocalAudioItem[]) => void;
      let resolveSecond!: (items: LocalAudioItem[]) => void;
      const firstPromise = new Promise<LocalAudioItem[]>((r) => {
        resolveFirst = r;
      });
      const secondPromise = new Promise<LocalAudioItem[]>((r) => {
        resolveSecond = r;
      });
      vi.mocked(Service.localAudioList)
        .mockReturnValueOnce(firstPromise)
        .mockReturnValueOnce(secondPromise);

      // Rapid query updates collapse into one debounced call.
      usePodcast.getState().setLocalAudioFilter({ localAudioQuery: "a" });
      usePodcast.getState().setLocalAudioFilter({ localAudioQuery: "ab" });
      expect(Service.localAudioList).not.toHaveBeenCalled();

      await vi.advanceTimersByTimeAsync(180);
      expect(Service.localAudioList).toHaveBeenCalledTimes(1);
      expect(Service.localAudioList).toHaveBeenLastCalledWith("ab", "all", "newest");

      // Changing status triggers immediately while the previous search is still in flight.
      usePodcast.getState().setLocalAudioFilter({ localAudioStatus: "played" });
      expect(Service.localAudioList).toHaveBeenCalledTimes(2);
      expect(Service.localAudioList).toHaveBeenLastCalledWith("ab", "played", "newest");

      const freshItem: LocalAudioItem = {
        id: "local:fresh",
        fileName: "fresh.wav",
        title: "Fresh",
        mime: "audio/wav",
        sizeBytes: 1000,
        mtimeNs: 1,
        durationMs: 1000,
        positionMs: 0,
        completed: true,
        addedAt: "2026-12-22T00:00:00Z",
        missing: false,
      };
      const staleItem: LocalAudioItem = { ...freshItem, id: "local:stale", title: "Stale" };

      // Second (newer) response resolves first, then first (stale) response resolves late.
      resolveSecond([freshItem]);
      await Promise.resolve();
      await Promise.resolve();
      expect(usePodcast.getState().localAudioItems.map((it) => it.id)).toEqual(["local:fresh"]);

      resolveFirst([staleItem]);
      await Promise.resolve();
      await Promise.resolve();
      expect(usePodcast.getState().localAudioItems.map((it) => it.id)).toEqual(["local:fresh"]);
      expect(usePodcast.getState().localAudioLoading).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });
});
