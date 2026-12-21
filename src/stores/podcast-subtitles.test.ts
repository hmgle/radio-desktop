import { beforeEach, describe, expect, it, vi } from "vitest";
import type {
  DoctorReport,
  ModelInfo,
  PodcastSubtitleCuesEvent,
  PodcastSubtitleState,
  PodcastTranscriptSnapshot,
  TaskProgress,
} from "../mygo";

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

let cuesHandler: ((ev: PodcastSubtitleCuesEvent) => void) | null = null;
let stateHandler: ((st: PodcastSubtitleState) => void) | null = null;
let taskHandler: ((t: TaskProgress) => void) | null = null;

vi.mock("../mygo", () => ({
  Service: {
    podcastLoadTranscriptDetailed: vi.fn(),
    podcastLoadFeedTranscript: vi.fn(),
    podcastStartTranscription: vi.fn(),
    podcastCancelTranscription: vi.fn().mockResolvedValue(undefined),
    podcastGetSubtitleState: vi.fn().mockResolvedValue({
      revision: 0,
      episodeId: "",
      episodeTitle: "",
      status: "idle",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 0,
      cueCount: 0,
    }),
    podcastImportTranscriptDialog: vi.fn(),
    speechDoctor: vi.fn(),
    speechListModels: vi.fn(),
    speechGetTaskProgress: vi.fn(),
  },
  events: {
    podcastBookmarksChanged: { on: vi.fn() },
    podcastChanged: { on: vi.fn() },
    podcastDownloadProgress: { on: vi.fn() },
    podcastSubtitleCues: {
      on: vi.fn((cb: (ev: PodcastSubtitleCuesEvent) => void) => {
        cuesHandler = cb;
      }),
    },
    podcastSubtitleState: {
      on: vi.fn((cb: (st: PodcastSubtitleState) => void) => {
        stateHandler = cb;
      }),
    },
    speechTaskProgress: {
      on: vi.fn((cb: (t: TaskProgress) => void) => {
        taskHandler = cb;
      }),
    },
  },
}));

describe("podcast subtitles async races & state transitions", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    cuesHandler = null;
    stateHandler = null;
    taskHandler = null;
  });

  it("preserves existing complete transcript on preflight failure", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    usePodcast.setState({
      transcriptEpisodeId: "ep-a",
      transcript: [{ startMs: 0, endMs: 2000, text: "RSS caption" }],
      transcriptSource: "feed",
      transcriptComplete: true,
      transcriptError: "",
    });

    vi.mocked(Service.podcastStartTranscription).mockRejectedValueOnce(new Error("radio:subtitleRuntime"));

    const ok = await usePodcast.getState().startTranscription("ep-a", 0);
    expect(ok).toBe(false);

    const s = usePodcast.getState();
    expect(s.transcriptComplete).toBe(true);
    expect(s.transcriptSource).toBe("feed");
    expect(s.transcript).toEqual([{ startMs: 0, endMs: 2000, text: "RSS caption" }]);
    expect(s.transcriptError).toContain("radio:subtitleRuntime");
  });

  it("resets old cues on new ASR job and restores persisted cues on cancel", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    usePodcast.setState({
      transcriptEpisodeId: "ep-a",
      transcript: [{ startMs: 0, endMs: 2000, text: "Old RSS" }],
      transcriptSource: "feed",
      transcriptComplete: true,
    });

    vi.mocked(Service.podcastStartTranscription).mockResolvedValueOnce({
      revision: 1,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "loading",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 4,
      cueCount: 0,
    });

    const ok = await usePodcast.getState().startTranscription("ep-a", 0);
    expect(ok).toBe(true);

    // Backend explicitly resets before streaming incremental cues.
    cuesHandler?.({ episodeId: "ep-a", reset: true, cues: [], source: "partial", complete: false });
    cuesHandler?.({
      episodeId: "ep-a",
      reset: false,
      cues: [{ startMs: 5000, endMs: 7000, text: "New ASR" }],
      source: "partial",
      complete: false,
    });

    expect(usePodcast.getState().transcript).toEqual([{ startMs: 5000, endMs: 7000, text: "New ASR" }]);
    expect(usePodcast.getState().transcriptComplete).toBe(false);

    // Cancel restores persisted complete RSS transcript.
    cuesHandler?.({
      episodeId: "ep-a",
      reset: true,
      cues: [{ startMs: 0, endMs: 2000, text: "Old RSS" }],
      source: "feed",
      complete: true,
    });
    stateHandler?.({
      revision: 2,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "cancelled",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 4,
      cueCount: 1,
    });

    const restored = usePodcast.getState();
    expect(restored.transcript).toEqual([{ startMs: 0, endMs: 2000, text: "Old RSS" }]);
    expect(restored.transcriptSource).toBe("feed");
    expect(restored.transcriptComplete).toBe(true);
    expect(restored.subtitleJob?.status).toBe("cancelled");
  });

  it("does not let a slow RSS load for episode B regress subtitleJob after episode A finishes", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    stateHandler?.({
      revision: 2,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "generating",
      positionMs: 15000,
      coveredWindows: 1,
      totalWindows: 4,
      cueCount: 3,
    });

    const slowB = deferred<PodcastTranscriptSnapshot>();
    vi.mocked(Service.podcastLoadTranscriptDetailed).mockReturnValueOnce(slowB.promise);

    const loadB = usePodcast.getState().loadTranscript("ep-b");

    // Episode A finishes while B's RSS fetch is still in flight.
    stateHandler?.({
      revision: 3,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "done",
      positionMs: 60000,
      coveredWindows: 4,
      totalWindows: 4,
      cueCount: 12,
    });
    expect(usePodcast.getState().subtitleJob?.status).toBe("done");

    // B's slow response resolves with an outdated job snapshot from revision 2.
    slowB.resolve({
      episodeId: "ep-b",
      cues: [{ startMs: 0, endMs: 1000, text: "B RSS" }],
      source: "feed",
      complete: true,
      job: {
        revision: 2,
        episodeId: "ep-a",
        episodeTitle: "Ep A",
        status: "generating",
        positionMs: 15000,
        coveredWindows: 1,
        totalWindows: 4,
        cueCount: 3,
      },
    });
    await loadB;

    expect(usePodcast.getState().transcript).toEqual([{ startMs: 0, endMs: 1000, text: "B RSS" }]);
    expect(usePodcast.getState().subtitleJob?.status).toBe("done");
    expect(usePodcast.getState().subtitleJob?.revision).toBe(3);
  });

  it("does not let startTranscription return value regress newer event state", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    const startDef = deferred<PodcastSubtitleState>();
    vi.mocked(Service.podcastStartTranscription).mockReturnValueOnce(startDef.promise);

    const p = usePodcast.getState().startTranscription("ep-a", 0);

    // Events arrive before the RPC return promise resolves.
    stateHandler?.({
      revision: 2,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "generating",
      positionMs: 15000,
      coveredWindows: 1,
      totalWindows: 2,
      cueCount: 1,
    });
    stateHandler?.({
      revision: 3,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "done",
      positionMs: 30000,
      coveredWindows: 2,
      totalWindows: 2,
      cueCount: 4,
    });

    // Now the initial RPC promise resolves with revision 1 ("loading").
    startDef.resolve({
      revision: 1,
      episodeId: "ep-a",
      episodeTitle: "Ep A",
      status: "loading",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 0,
      cueCount: 0,
    });
    await p;

    expect(usePodcast.getState().subtitleJob?.status).toBe("done");
    expect(usePodcast.getState().subtitleJob?.revision).toBe(3);
  });

  it("drops stale transcript load when switching from slow episode A to episode B", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    const defA = deferred<PodcastTranscriptSnapshot>();
    const defB = deferred<PodcastTranscriptSnapshot>();
    vi.mocked(Service.podcastLoadTranscriptDetailed)
      .mockReturnValueOnce(defA.promise)
      .mockReturnValueOnce(defB.promise);

    const loadA = usePodcast.getState().loadTranscript("ep-a");
    const loadB = usePodcast.getState().loadTranscript("ep-b");

    defB.resolve({
      episodeId: "ep-b",
      cues: [{ startMs: 0, endMs: 1000, text: "B cue" }],
      source: "feed",
      complete: true,
      job: { revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
    });
    await loadB;

    // Late resolution of episode A must not overwrite episode B.
    defA.resolve({
      episodeId: "ep-a",
      cues: [{ startMs: 0, endMs: 1000, text: "Stale A cue" }],
      source: "feed",
      complete: true,
      job: { revision: 0, episodeId: "", episodeTitle: "", status: "idle", positionMs: 0, coveredWindows: 0, totalWindows: 0, cueCount: 0 },
    });
    await loadA;

    expect(usePodcast.getState().transcriptEpisodeId).toBe("ep-b");
    expect(usePodcast.getState().transcript).toEqual([{ startMs: 0, endMs: 1000, text: "B cue" }]);
  });

  it("merges snapshot with incremental cues arriving while switching back to generating episode", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    const snapDef = deferred<PodcastTranscriptSnapshot>();
    vi.mocked(Service.podcastLoadTranscriptDetailed).mockReturnValueOnce(snapDef.promise);

    const job: PodcastSubtitleState = {
      revision: 8,
      episodeId: "A",
      episodeTitle: "Episode A",
      status: "generating",
      positionMs: 15000,
      coveredWindows: 1,
      totalWindows: 4,
      cueCount: 1,
    };
    usePodcast.setState({ transcriptEpisodeId: "B", subtitleJob: job });

    const load = usePodcast.getState().loadTranscript("A");
    const earlier = { startMs: 1000, endMs: 2000, text: "earlier" };
    const later = { startMs: 2000, endMs: 3000, text: "later" };

    // Incremental cue arrives before snapshot RPC resolves.
    cuesHandler?.({ episodeId: "A", source: "partial", cues: [later], reset: false, complete: false });

    snapDef.resolve({ episodeId: "A", source: "partial", cues: [earlier], complete: false, job });
    await load;

    expect(usePodcast.getState().transcript).toEqual([earlier, later]);
  });

  it("preserves failure error and newer load when delayed startTranscription RPC resolves", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    const startDef = deferred<PodcastSubtitleState>();
    const loadDef = deferred<PodcastTranscriptSnapshot>();
    vi.mocked(Service.podcastStartTranscription).mockReturnValueOnce(startDef.promise);
    vi.mocked(Service.podcastLoadTranscriptDetailed).mockReturnValueOnce(loadDef.promise);

    const start = usePodcast.getState().startTranscription("A", 0);

    // Newer failure event supersedes the starting job.
    stateHandler?.({
      revision: 12,
      episodeId: "A",
      episodeTitle: "Episode A",
      status: "failed",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 0,
      cueCount: 0,
      error: "radio:subtitleRuntime",
    });

    // Delayed start RPC resolves with older revision 10.
    startDef.resolve({
      revision: 10,
      episodeId: "A",
      episodeTitle: "Episode A",
      status: "loading",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 0,
      cueCount: 0,
    });
    await start;

    expect(usePodcast.getState().transcriptError).toBe("radio:subtitleRuntime");
    expect(usePodcast.getState().subtitleJob?.status).toBe("failed");

    // Also verify a newer load started after failure is not aborted by a delayed start RPC.
    const startDef2 = deferred<PodcastSubtitleState>();
    vi.mocked(Service.podcastStartTranscription).mockReturnValueOnce(startDef2.promise);
    const start2 = usePodcast.getState().startTranscription("A", 0);
    stateHandler?.({
      revision: 14,
      episodeId: "A",
      episodeTitle: "Episode A",
      status: "failed",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 0,
      cueCount: 0,
      error: "radio:subtitleModel",
    });
    const reload = usePodcast.getState().loadTranscript("A");
    startDef2.resolve({
      revision: 13,
      episodeId: "A",
      episodeTitle: "Episode A",
      status: "loading",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 0,
      cueCount: 0,
    });
    await start2;
    expect(usePodcast.getState().transcriptLoading).toBe(true);
    loadDef.resolve({
      episodeId: "A",
      source: "feed",
      cues: [{ startMs: 0, endMs: 1000, text: "Fresh load" }],
      complete: true,
      job: {
        revision: 14,
        episodeId: "A",
        episodeTitle: "Episode A",
        status: "failed",
        positionMs: 0,
        coveredWindows: 0,
        totalWindows: 0,
        cueCount: 0,
        error: "radio:subtitleModel",
      },
    });
    await reload;
    expect(usePodcast.getState().transcript).toEqual([{ startMs: 0, endMs: 1000, text: "Fresh load" }]);
  });

  it.each(["done", "cancelled", "failed"])("refreshes speech resources on external %s and removal", async (stage) => {
    vi.resetModules();
    const { Service, events } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();
    const changed = vi.mocked(events.podcastChanged.on).mock.calls.at(-1)![0];
    const running = { kind: "prepare", running: true, stage: "downloading", taskId: 1, revision: 2 };
    const model = { id: "sensevoice-small-int8", present: true, bytes: 123, license: "", licenseUrl: "", languages: [] };
    const doctor = { platform: "linux", platformSupported: true, ffmpegOk: true, runtimeOk: true,
      modelId: model.id, modelOk: true, ready: true };
    vi.mocked(Service.speechGetTaskProgress).mockResolvedValue(running);
    vi.mocked(Service.speechListModels).mockResolvedValueOnce([model]).mockResolvedValueOnce([{ ...model, present: false }]);
    vi.mocked(Service.speechDoctor).mockResolvedValueOnce(doctor).mockResolvedValueOnce({ ...doctor, modelOk: false, ready: false });
    const loadStorageSummary = vi.fn().mockResolvedValue(undefined);
    usePodcast.setState({ storageLoading: true, loadStorageSummary });
    taskHandler?.(running);
    expect(Service.speechDoctor).not.toHaveBeenCalled();
    const terminal = { ...running, stage, running: false, revision: 3 };
    taskHandler?.(terminal);
    await vi.waitFor(() => expect(usePodcast.getState().speechDoctor?.ready).toBe(true));
    expect(usePodcast.getState().speechModels[0]?.present).toBe(true);
    taskHandler?.(running);
    expect(usePodcast.getState().speechTask).toEqual(terminal);
    changed("speech");
    await vi.waitFor(() => expect(usePodcast.getState().speechDoctor?.ready).toBe(false));
    expect(usePodcast.getState().speechModels[0]?.present).toBe(false);
    expect(usePodcast.getState().speechTask).toEqual(terminal);
    expect(loadStorageSummary).toHaveBeenCalledTimes(2);
    expect(Service.speechDoctor).toHaveBeenCalledTimes(2);
  });

  it("keeps live speechTask progress when slow doctor or failing listModels finishes", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    const doctorDef = deferred<DoctorReport>();
    const modelsDef = deferred<ModelInfo[]>();
    vi.mocked(Service.speechDoctor).mockReturnValueOnce(doctorDef.promise);
    vi.mocked(Service.speechGetTaskProgress).mockResolvedValueOnce({
      revision: 0,
      kind: "",
      running: false,
    });
    vi.mocked(Service.speechListModels).mockReturnValueOnce(modelsDef.promise);

    const p = usePodcast.getState().refreshSpeechStatus();

    // Live task progress arrives while doctor is still running.
    taskHandler?.({
      revision: 5,
      kind: "model-install",
      running: true,
      stage: "downloading",
      modelId: "sensevoice-small-int8",
    });

    modelsDef.reject(new Error("temporary models error"));
    doctorDef.resolve({
      platform: "linux-amd64",
      platformSupported: true,
      ffmpegOk: true,
      runtimeOk: true,
      modelId: "sensevoice-small-int8",
      modelOk: false,
      ready: false,
    });
    await p;

    expect(usePodcast.getState().speechTask?.running).toBe(true);
    expect(usePodcast.getState().speechTask?.revision).toBe(5);
    expect(usePodcast.getState().speechDoctorLoading).toBe(false);
  });

  it("preferFeed calls podcastLoadFeedTranscript and keeps partial cues if feed fetch fails", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    usePodcast.setState({
      transcriptEpisodeId: "ep-a",
      transcript: [{ startMs: 0, endMs: 1000, text: "Partial cue" }],
      transcriptSource: "partial",
      transcriptComplete: false,
    });

    vi.mocked(Service.podcastLoadFeedTranscript).mockRejectedValueOnce(new Error("radio:podcastNoTranscript"));
    await usePodcast.getState().loadTranscript("ep-a", { preferFeed: true });

    expect(Service.podcastLoadFeedTranscript).toHaveBeenCalledWith("ep-a");
    expect(usePodcast.getState().transcript).toEqual([{ startMs: 0, endMs: 1000, text: "Partial cue" }]);
    expect(usePodcast.getState().transcriptSource).toBe("partial");
    expect(usePodcast.getState().transcriptError).toContain("radio:podcastNoTranscript");
  });

  it("C15: preserves existing/incremental cues on load failure while keeping episode isolation and surfacing real errors", async () => {
    vi.resetModules();
    const { Service } = await import("../mygo");
    const { usePodcast } = await import("./podcast");
    usePodcast.getState().initListeners();

    // 1. Same episode has captions; both loadTranscript and startTranscription preflight fail.
    const cues = [{ startMs: 0, endMs: 2000, text: "RSS caption" }];
    usePodcast.setState({
      transcriptEpisodeId: "ep-a",
      transcript: cues,
      transcriptSource: "feed",
      transcriptComplete: true,
      transcriptError: "",
    });
    const snap = deferred<PodcastTranscriptSnapshot>();
    const job = deferred<PodcastSubtitleState>();
    vi.mocked(Service.podcastLoadTranscriptDetailed).mockReturnValueOnce(snap.promise);
    vi.mocked(Service.podcastStartTranscription).mockReturnValueOnce(job.promise);

    const load = usePodcast.getState().loadTranscript("ep-a");
    const start = usePodcast.getState().startTranscription("ep-a");
    snap.reject(new Error("load failed"));
    await load;
    expect(usePodcast.getState().transcript).toEqual(cues);
    expect(usePodcast.getState().transcriptError).toContain("load failed");

    job.reject(new Error("radio:subtitleRuntime"));
    await start;
    expect(usePodcast.getState().transcript).toEqual(cues);
    expect(usePodcast.getState().transcriptSource).toBe("feed");
    expect(usePodcast.getState().transcriptComplete).toBe(true);
    expect(usePodcast.getState().transcriptError).toContain("radio:subtitleRuntime");

    // 2. Switching to ep-b clears ep-a captions even when ep-b load fails, and reports error.
    vi.mocked(Service.podcastLoadTranscriptDetailed).mockRejectedValueOnce(new Error("network down"));
    await usePodcast.getState().loadTranscript("ep-b");
    expect(usePodcast.getState().transcriptEpisodeId).toBe("ep-b");
    expect(usePodcast.getState().transcript).toEqual([]);
    expect(usePodcast.getState().transcriptError).toContain("network down");

    // 3. loadTranscript started during startTranscription preflight is aborted once preflight succeeds,
    //    and incremental cues arriving before failure are preserved.
    const startOk = deferred<PodcastSubtitleState>();
    const loadDuringPreflight = deferred<PodcastTranscriptSnapshot>();
    vi.mocked(Service.podcastStartTranscription).mockReturnValueOnce(startOk.promise);
    vi.mocked(Service.podcastLoadTranscriptDetailed).mockReturnValueOnce(loadDuringPreflight.promise);

    const startP = usePodcast.getState().startTranscription("ep-b");
    const loadP = usePodcast.getState().loadTranscript("ep-b");
    cuesHandler?.({
      episodeId: "ep-b",
      reset: false,
      cues: [{ startMs: 0, endMs: 1000, text: "Live chunk" }],
      source: "partial",
      complete: false,
    });
    startOk.resolve({
      revision: 20,
      episodeId: "ep-b",
      episodeTitle: "Ep B",
      status: "loading",
      positionMs: 0,
      coveredWindows: 0,
      totalWindows: 4,
      cueCount: 1,
    });
    await startP;
    loadDuringPreflight.reject(new Error("stale rss failure"));
    await loadP;

    expect(usePodcast.getState().transcript).toEqual([{ startMs: 0, endMs: 1000, text: "Live chunk" }]);
    expect(usePodcast.getState().transcriptError).toBe("");
    expect(usePodcast.getState().transcriptLoading).toBe(false);
  });
});
