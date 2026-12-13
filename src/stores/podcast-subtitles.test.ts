import { beforeEach, describe, expect, it, vi } from "vitest";
import type {
  PodcastSubtitleCuesEvent,
  PodcastSubtitleState,
  PodcastTranscriptSnapshot,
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

vi.mock("../mygo", () => ({
  Service: {
    podcastLoadTranscriptDetailed: vi.fn(),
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
  },
  events: {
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
    speechTaskProgress: { on: vi.fn() },
  },
}));

describe("podcast subtitles async races & state transitions", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    cuesHandler = null;
    stateHandler = null;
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
});
