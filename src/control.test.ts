import { beforeEach, describe, expect, it, vi } from "vitest";
import type { PodcastEpisodeDetail, Station } from "./mygo";

let currentTime = 60;
let duration = 300;
let rate = 1.0;

vi.mock("./player", () => ({
  player: {
    setVolume: vi.fn(),
    setMuted: vi.fn(),
    arm: vi.fn(),
    armVod: vi.fn(),
    stop: vi.fn(),
    toggle: vi.fn(),
    play: vi.fn(),
    playVod: vi.fn(),
    seek: vi.fn((sec: number) => {
      currentTime = Math.max(0, Math.min(duration, sec));
    }),
    skipBy: vi.fn((delta: number) => {
      currentTime = Math.max(0, Math.min(duration, currentTime + delta));
    }),
    setPlaybackRate: vi.fn((r: number) => {
      rate = r;
    }),
    currentTimeSec: vi.fn(() => currentTime),
    durationSec: vi.fn(() => duration),
    getPlaybackRate: vi.fn(() => rate),
    recover: vi.fn(),
  },
}));

const updateSettingsMock = vi.fn().mockResolvedValue({});
const getStationMock = vi.fn();
const playStationServiceMock = vi.fn();

vi.mock("./mygo", () => ({
  Service: {
    search: vi.fn().mockResolvedValue({ items: [], total: 0 }),
    getStatus: vi.fn().mockResolvedValue({ volume: 80, lastSource: "all", syncing: false }),
    syncNow: vi.fn(),
    getSleepTimer: vi.fn().mockResolvedValue({ deadline: 0, generation: 0, expired: false }),
    setSleepTimer: vi.fn(),
    setSleepTimerEnd: vi.fn(),
    consumeSleepTimerEnd: vi.fn().mockResolvedValue({ timer: { deadline: 0, generation: 0, expired: false }, consumed: false }),
    podcastGetEpisode: vi.fn(),
    getPlayInfo: vi.fn(),
    setLastSource: vi.fn().mockResolvedValue(undefined),
    getSettings: vi.fn().mockResolvedValue({ podcastSpeed: 1 }),
    updateSettings: (...args: unknown[]) => updateSettingsMock(...args),
    reportPlaybackSource: vi.fn().mockResolvedValue(undefined),
    reportPlaybackState: vi.fn(),
    playStation: (...args: unknown[]) => playStationServiceMock(...args),
    getStation: (...args: unknown[]) => getStationMock(...args),
    playURL: vi.fn(),
    podcastPlayEpisode: vi.fn(),
    podcastPlayTransient: vi.fn(),
    podcastGetPlayInfo: vi.fn(),
    podcastReportProgress: vi.fn().mockResolvedValue(undefined),
    podcastQueueConsume: vi.fn().mockResolvedValue(""),
    podcastQueueNext: vi.fn().mockResolvedValue(undefined),
    podcastQueueRemove: vi.fn().mockResolvedValue(undefined),
    podcastQueueClear: vi.fn().mockResolvedValue(undefined),
    podcastListQueue: vi.fn().mockResolvedValue([]),
    podcastSaveEpisode: vi.fn().mockResolvedValue(undefined),
    podcastLibrary: vi.fn().mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false }),
    podcastListFeeds: vi.fn().mockResolvedValue([]),
    setVolume: vi.fn().mockResolvedValue(undefined),
    addFavorite: vi.fn(),
    removeFavorite: vi.fn(),
    respondControlRequest: vi.fn().mockResolvedValue(undefined),
    setControlFrontendReady: vi.fn().mockResolvedValue(undefined),
    takeDeepLinks: vi.fn().mockResolvedValue([]),
  },
  events: Object.fromEntries(
    [
      "controlRequest",
      "deepLinkPending",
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
      "podcastEpisodesMarked",
      "podcastChanged",
      "podcastDownloadProgress",
      "podcastSubtitleCues",
      "podcastSubtitleState",
      "speechTaskProgress",
    ].map((name) => [name, { on: vi.fn() }]),
  ),
}));

const sampleEpisode: PodcastEpisodeDetail = {
  id: "ep-1",
  feedId: "feed-1",
  guid: "guid-1",
  title: "Episode One",
  published: "",
  description: "",
  website: "",
  url: "https://example.com/ep1.mp3",
  mime: "audio/mpeg",
  durationMs: 300_000,
  positionMs: 60_000,
  completed: false,
  saved: false,
  queued: false,
  sourceOrder: 0,
  inInbox: false,
  offlineAvailable: false,
  feedTitle: "Podcast Show",
  feedAuthor: "Host",
  feedImage: "",
};

const sampleStation: Station = {
  stationuuid: "11111111-1111-1111-1111-111111111111",
  name: "Jazz FM",
  url: "https://example.com/jazz",
  url_resolved: "https://example.com/jazz",
  homepage: "",
  favicon: "",
  country: "US",
  countrycode: "US",
  state: "",
  language: "english",
  languagecodes: "en",
  tags: "jazz",
  tagsList: ["jazz"],
  codec: "MP3",
  bitrate: 128,
  hls: 0,
  votes: 10,
  clickcount: 100,
  custom: false,
  inactive: false,
  favorite: false,
};

describe("frontend control IPC handler", () => {
  beforeEach(() => {
    vi.resetModules();
    vi.clearAllMocks();
    currentTime = 60;
    duration = 300;
    rate = 1.0;
  });

  it("accumulates back-to-back relative seeks and clamps at boundaries", async () => {
    const { useRadio, handleControlRequest } = await import("./store");
    useRadio.setState({
      mediaKind: "podcast",
      episode: sampleEpisode,
      playState: "playing",
      sessionId: 7,
    });

    const r1 = await handleControlRequest({ requestId: "1", method: "playback.seek", deltaMs: -15_000, expectedSessionId: 7 });
    const r2 = await handleControlRequest({ requestId: "2", method: "playback.seek", deltaMs: -15_000, expectedSessionId: 7 });
    expect(r1.ok).toBe(true);
    expect(r2.ok).toBe(true);
    expect(r2.status?.positionMs).toBe(30_000);

    const r3 = await handleControlRequest({ requestId: "3", method: "playback.seek_to", positionMs: 90_000, expectedSessionId: 7 });
    expect(r3.ok).toBe(true);
    expect(r3.status?.positionMs).toBe(90_000);
  });

  it("rejects seek and rate on live radio without mutating settings", async () => {
    const { useRadio, handleControlRequest } = await import("./store");
    useRadio.setState({
      mediaKind: "radio",
      station: sampleStation,
      episode: null,
      playState: "playing",
      sessionId: 5,
    });

    const seekRes = await handleControlRequest({ requestId: "s1", method: "playback.seek", deltaMs: -15_000 });
    expect(seekRes.ok).toBe(false);
    expect(seekRes.errorCode).toBe("unsupported");

    const rateRes = await handleControlRequest({ requestId: "r1", method: "playback.rate", rate: 1.5 });
    expect(rateRes.ok).toBe(false);
    expect(rateRes.errorCode).toBe("unsupported");
    expect(updateSettingsMock).not.toHaveBeenCalled();
  });

  it("guards temporary playback and forwards the exact episode and timestamp", async () => {
    const { useRadio, handleControlRequest } = await import("./store");
    const playURL = vi.fn().mockResolvedValue(undefined);
    const playTransientPodcastEpisode = vi.fn().mockResolvedValue(undefined);
    const transient = { url: "https://example.test/audio", feedTitle: "Show", title: "Sample", guid: "t", startAtMs: 0 };
    useRadio.setState({ playState: "playing", sessionId: 12, playURL, playTransientPodcastEpisode });
    const requests = [
      { requestId: "r", method: "stations.play_url", url: "https://radio.test/live" },
      { requestId: "p", method: "episodes.play_transient", transient },
    ];
    for (const req of requests) {
      expect((await handleControlRequest({ ...req, ifIdle: true })).errorCode).toBe("busy_playing");
      expect((await handleControlRequest({ ...req, expectedSessionId: 11 })).errorCode).toBe("stale_session");
    }
    expect(playURL).not.toHaveBeenCalled();
    expect(playTransientPodcastEpisode).not.toHaveBeenCalled();
    for (const req of requests) {
      expect((await handleControlRequest({ ...req, expectedSessionId: 12 })).accepted).toBe(true);
    }
    expect(playURL).toHaveBeenCalledWith("https://radio.test/live");
    expect(playTransientPodcastEpisode).toHaveBeenCalledWith(transient);
  });

  it("guards episode starts and passes an explicit timestamp to the normal player", async () => {
    const { useRadio, handleControlRequest } = await import("./store");
    const playPodcastEpisode = vi.fn().mockResolvedValue(undefined);
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", sessionId: 10, playPodcastEpisode });
    const req = { requestId: "ep", method: "episodes.play", episodeId: "next", startAtMs: 1234 };
    expect((await handleControlRequest({ ...req, ifIdle: true })).errorCode).toBe("busy_playing");
    expect((await handleControlRequest({ ...req, expectedSessionId: 9 })).errorCode).toBe("stale_session");
    expect((await handleControlRequest({ ...req, fromStart: true })).errorCode).toBe("invalid_argument");
    expect(playPodcastEpisode).not.toHaveBeenCalled();
    useRadio.setState({ playState: "paused" });
    expect((await handleControlRequest({ ...req, expectedSessionId: 10 })).accepted).toBe(true);
    expect(playPodcastEpisode).toHaveBeenCalledWith("next", { startAtMs: 1234 });
  });

  it("enforces expectedSessionId and ifIdle guards", async () => {
    const { useRadio, handleControlRequest } = await import("./store");
    useRadio.setState({
      mediaKind: "podcast",
      episode: sampleEpisode,
      playState: "playing",
      sessionId: 10,
    });

    const stale = await handleControlRequest({ requestId: "g1", method: "playback.pause", expectedSessionId: 9 });
    expect(stale.ok).toBe(false);
    expect(stale.errorCode).toBe("stale_session");

    const busy = await handleControlRequest({ requestId: "g2", method: "playback.play", ifIdle: true });
    expect(busy.ok).toBe(false);
    expect(busy.errorCode).toBe("busy_playing");
  });

  it("persists podcastSpeed on playback.rate for podcasts", async () => {
    const { useRadio, handleControlRequest } = await import("./store");
    useRadio.setState({
      mediaKind: "podcast",
      episode: sampleEpisode,
      playState: "playing",
      sessionId: 11,
    });

    const res = await handleControlRequest({ requestId: "p1", method: "playback.rate", rate: 1.25 });
    expect(res.ok).toBe(true);
    expect(res.status?.rate).toBe(1.25);
    expect(updateSettingsMock).toHaveBeenCalledWith({ podcastSpeed: 1.25 });
  });

  it("re-checks ifIdle, expectedSessionId, and stop after awaiting Service.getStation in stations.play", async () => {
    const { useRadio, handleControlRequest } = await import("./store");

    // 1. ifIdle: user manually starts podcast while stations.play awaits getStation.
    let resolveStation!: (st: Station) => void;
    getStationMock.mockImplementationOnce(
      () => new Promise<Station>((r) => { resolveStation = r; }),
    );
    useRadio.setState({ mediaKind: "radio", station: null, episode: null, items: [], playState: "idle", sessionId: 0 });

    const req1 = handleControlRequest({
      requestId: "sp-1",
      method: "stations.play",
      stationUuid: sampleStation.stationuuid,
      ifIdle: true,
    });
    // Manual podcast starts while getStation is pending.
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", sessionId: 21 });
    resolveStation(sampleStation);

    const res1 = await req1;
    expect(res1.ok).toBe(false);
    expect(res1.errorCode).toBe("busy_playing");
    expect(playStationServiceMock).not.toHaveBeenCalled();

    // 2. expectedSessionId + stop during getStation invalidates stations.play.
    let resolveStation2!: (st: Station) => void;
    getStationMock.mockImplementationOnce(
      () => new Promise<Station>((r) => { resolveStation2 = r; }),
    );
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", sessionId: 22 });

    const req2 = handleControlRequest({
      requestId: "sp-2",
      method: "stations.play",
      stationUuid: sampleStation.stationuuid,
      expectedSessionId: 22,
    });
    useRadio.getState().handleUICommand("stop");
    resolveStation2(sampleStation);

    const res2 = await req2;
    expect(res2.ok).toBe(false);
    expect(res2.errorCode).toBe("stale_session");
    expect(playStationServiceMock).not.toHaveBeenCalled();

    // 3. Even without expectedSessionId/ifIdle, a concurrent stop during getStation cancels stations.play.
    let resolveStation3!: (st: Station) => void;
    getStationMock.mockImplementationOnce(
      () => new Promise<Station>((r) => { resolveStation3 = r; }),
    );
    useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", sessionId: 23 });

    const req3 = handleControlRequest({
      requestId: "sp-3",
      method: "stations.play",
      stationUuid: sampleStation.stationuuid,
    });
    useRadio.getState().handleUICommand("stop");
    resolveStation3(sampleStation);

    const res3 = await req3;
    expect(res3.ok).toBe(false);
    expect(res3.errorCode).toBe("stale_session");
    expect(playStationServiceMock).not.toHaveBeenCalled();
  });

  it("queue_cleared event clears explicit next IDs and reloads queue", async () => {
    const { useRadio } = await import("./store");
    const { usePodcast } = await import("./stores/podcast");
    const { events } = await import("./mygo");

    usePodcast.getState().initListeners();
    usePodcast.setState({ queue: [sampleEpisode] });
    useRadio.setState({ podcastExplicitNextIds: [sampleEpisode.id] });

    const onChanged = vi.mocked(events.podcastChanged.on).mock.calls.at(-1)?.[0];
    expect(onChanged).toBeTypeOf("function");
    onChanged!("queue_cleared");
    await new Promise((r) => setTimeout(r, 0));

    expect(useRadio.getState().podcastExplicitNextIds).toEqual([]);
    expect(usePodcast.getState().queue).toEqual([]);
  });

  it("playback.volume returns internal_error when persistence fails", async () => {
    const { handleControlRequest } = await import("./store");
    const { Service } = await import("./mygo");
    vi.mocked(Service.setVolume).mockRejectedValueOnce(new Error("disk full"));

    const res = await handleControlRequest({
      requestId: "vol-err",
      method: "playback.volume",
      volume: 40,
    });
    expect(res.ok).toBe(false);
    expect(res.errorCode).toBe("internal_error");

    // Retrying unmute after a failed persistence still flushes dirty volume.
    await handleControlRequest({ requestId: "vol-z", method: "playback.volume", volume: 0 });
    vi.mocked(Service.setVolume).mockRejectedValueOnce(new Error("busy"));
    const failedUnmute = await handleControlRequest({ requestId: "unmute-fail", method: "playback.mute", muted: false });
    expect(failedUnmute.ok).toBe(false);
    vi.mocked(Service.setVolume).mockResolvedValueOnce(undefined);
    const retryUnmute = await handleControlRequest({ requestId: "unmute-retry", method: "playback.mute", muted: false });
    expect(retryUnmute.ok).toBe(true);
    expect(retryUnmute.status?.muted).toBe(false);
    expect(retryUnmute.status?.volume).toBe(40);
  });

  it("paused episode marked unplayed externally suppresses stop writeback immediately even before async refresh or after concurrent save/queue events", async () => {
    const { handleControlRequest, useRadio } = await import("./store");
    const { Service, events } = await import("./mygo");

    await useRadio.getState().init();
    useRadio.setState({
      mediaKind: "podcast",
      episode: { ...sampleEpisode, positionMs: 0, completed: false },
      playState: "paused",
      sessionId: 7,
      podcastEphemeral: false,
    });
    vi.mocked(Service.podcastReportProgress).mockClear();
    vi.mocked(Service.podcastGetEpisode).mockResolvedValue({
      ...sampleEpisode,
      saved: true,
      queued: false,
      positionMs: 0,
      completed: false,
    });

    const onMarked = vi.mocked(events.podcastEpisodesMarked.on).mock.calls.at(-1)?.[0];
    const onChanged = vi.mocked(events.podcastChanged.on).mock.calls.at(-1)?.[0];
    expect(onMarked).toBeTypeOf("function");
    expect(onChanged).toBeTypeOf("function");

    // Emit mark + immediate save + queue_cleared, then STOP synchronously without waiting for any refresh!
    onMarked!({ episodeIds: [sampleEpisode.id], played: false });
    onChanged!("episodes");
    onChanged!("queue_cleared");

    const stopRes = await handleControlRequest({
      requestId: "stop-immediate",
      method: "playback.stop",
      expectedSessionId: 7,
    });
    expect(stopRes.ok).toBe(true);
    await useRadio.getState().flushPodcastProgress(false);
    expect(Service.podcastReportProgress).not.toHaveBeenCalled();
  });

  it("explicit mark scopes invalidation to affected episodes so marking B never drops A's completion", async () => {
    const { useRadio } = await import("./store");
    const { Service, events } = await import("./mygo");

    await useRadio.getState().init();
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce({
      episode: { ...sampleEpisode, positionMs: 60_000, completed: false },
      playUrl: "https://example.com/ep1.mp3",
      fallbackUrl: "",
      startMs: 60_000,
      rate: 1.0,
      sessionId: 8,
      offline: false,
      skipBack: 15,
      skipForward: 15,
      showSettings: { sort: "newest", speed: 1, skipIntro: 0, skipOutro: 0, skipBack: 15, skipForward: 15, autoDownload: false, autoCleanup: false, completionSeconds: 0 },
      ephemeral: false,
    });
    await useRadio.getState().playPodcastEpisode(sampleEpisode.id);
    useRadio.setState({ playState: "playing" });

    const onMarked = vi.mocked(events.podcastEpisodesMarked.on).mock.calls.at(-1)?.[0];
    const onChanged = vi.mocked(events.podcastChanged.on).mock.calls.at(-1)?.[0];
    expect(onMarked).toBeTypeOf("function");
    expect(onChanged).toBeTypeOf("function");

    // 1. Marking an unrelated episode B must NOT drop A's queued completion report.
    vi.mocked(Service.podcastReportProgress).mockClear();
    let releaseB!: () => void;
    vi.mocked(Service.podcastReportProgress)
      .mockImplementationOnce(() => new Promise<void>((r) => { releaseB = r; }))
      .mockResolvedValue(undefined);
    const normB = useRadio.getState().flushPodcastProgress(false);
    const completeA = useRadio.getState().flushPodcastProgress(true);
    await new Promise((r) => setTimeout(r, 0));
    onMarked!({ episodeIds: ["ep-other"], played: false });
    onChanged!("episodes");
    releaseB();
    await Promise.all([normB, completeA]);
    expect(Service.podcastReportProgress).toHaveBeenCalledTimes(2);
    expect(vi.mocked(Service.podcastReportProgress).mock.calls[1]?.[4]).toBe(true);

    // 2. Marking A itself unplayed drops A's queued stale completion report.
    onMarked!({ episodeIds: [sampleEpisode.id], played: false });
    vi.mocked(Service.podcastReportProgress).mockClear();
    let releaseA!: () => void;
    vi.mocked(Service.podcastReportProgress)
      .mockImplementationOnce(() => new Promise<void>((r) => { releaseA = r; }))
      .mockResolvedValue(undefined);
    const normA = useRadio.getState().flushPodcastProgress(false);
    const staleCompleteA = useRadio.getState().flushPodcastProgress(true);
    await new Promise((r) => setTimeout(r, 0));
    onMarked!({ episodeIds: [sampleEpisode.id], played: false });
    releaseA();
    await Promise.all([normA, staleCompleteA]);
    expect(Service.podcastReportProgress).toHaveBeenCalledTimes(1);
    expect(vi.mocked(Service.podcastReportProgress).mock.calls[0]?.[4]).toBe(false);
  });

  it("playback.volume and playback.mute update audio, persistence, and status snapshot", async () => {
    const { handleControlRequest, useRadio } = await import("./store");
    const { Service } = await import("./mygo");
    const { player } = await import("./player");

    vi.mocked(Service.setVolume).mockClear();
    const resVol = await handleControlRequest({
      requestId: "vol-1",
      method: "playback.volume",
      volume: 35,
    });
    expect(resVol.ok).toBe(true);
    expect(resVol.status?.volume).toBe(35);
    expect(resVol.status?.muted).toBe(false);
    expect(useRadio.getState().volume).toBe(35);
    expect(player.setVolume).toHaveBeenLastCalledWith(35);
    expect(Service.setVolume).toHaveBeenLastCalledWith(35);

    const resMute = await handleControlRequest({
      requestId: "mute-1",
      method: "playback.mute",
      muted: true,
    });
    expect(resMute.ok).toBe(true);
    expect(resMute.status?.volume).toBe(35);
    expect(resMute.status?.muted).toBe(true);
    expect(player.setMuted).toHaveBeenLastCalledWith(true);

    const resUnmute = await handleControlRequest({
      requestId: "mute-2",
      method: "playback.mute",
      muted: false,
    });
    expect(resUnmute.ok).toBe(true);
    expect(resUnmute.status?.volume).toBe(35);
    expect(resUnmute.status?.muted).toBe(false);
    expect(player.setMuted).toHaveBeenLastCalledWith(false);

    // Setting volume to 0 mutes; unmuting restores the previous non-zero volume.
    const resZero = await handleControlRequest({
      requestId: "vol-0",
      method: "playback.volume",
      volume: 0,
    });
    expect(resZero.ok).toBe(true);
    expect(resZero.status?.volume).toBe(0);
    expect(resZero.status?.muted).toBe(true);

    const resRestore = await handleControlRequest({
      requestId: "mute-3",
      method: "playback.mute",
      muted: false,
    });
    expect(resRestore.ok).toBe(true);
    expect(resRestore.status?.volume).toBe(35);
    expect(resRestore.status?.muted).toBe(false);
  });

  it("pushes control status on UI mute, rate, paused seek, and coalesced volume changes once ready", async () => {
    vi.useFakeTimers();
    try {
      const { useRadio } = await import("./store");
      const { Service } = await import("./mygo");

      // Before init() marks control frontend ready, UI changes do not push.
      useRadio.getState().toggleMute();
      expect(Service.respondControlRequest).not.toHaveBeenCalled();

      // Restore unmuted state and initialize control frontend.
      useRadio.setState({ volume: 80, muted: false });
      await useRadio.getState().init();
      vi.mocked(Service.respondControlRequest).mockClear();

      // Immediate push on toggleMute with requestId: "" and updated muted flag.
      useRadio.getState().toggleMute();
      expect(Service.respondControlRequest).toHaveBeenCalledTimes(1);
      expect(Service.respondControlRequest).toHaveBeenLastCalledWith(
        expect.objectContaining({
          requestId: "",
          ok: true,
          status: expect.objectContaining({ muted: true, volume: 80 }),
        }),
      );

      useRadio.getState().toggleMute();
      expect(Service.respondControlRequest).toHaveBeenCalledTimes(2);
      expect(Service.respondControlRequest).toHaveBeenLastCalledWith(
        expect.objectContaining({
          requestId: "",
          ok: true,
          status: expect.objectContaining({ muted: false, volume: 80 }),
        }),
      );

      // Immediate push on podcast playback rate change.
      useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "playing", sessionId: 42 });
      vi.mocked(Service.respondControlRequest).mockClear();
      useRadio.getState().setPodcastRate(1.75);
      expect(Service.respondControlRequest).toHaveBeenCalledTimes(1);
      expect(Service.respondControlRequest).toHaveBeenLastCalledWith(
        expect.objectContaining({
          requestId: "",
          ok: true,
          status: expect.objectContaining({ rate: 1.75 }),
        }),
      );

      // Immediate push on paused UI seek (seekPodcast & skipPodcast).
      useRadio.setState({ mediaKind: "podcast", episode: sampleEpisode, playState: "paused", sessionId: 42 });
      currentTime = 10;
      vi.mocked(Service.respondControlRequest).mockClear();
      useRadio.getState().seekPodcast(60);
      expect(Service.respondControlRequest).toHaveBeenCalledTimes(1);
      expect(Service.respondControlRequest).toHaveBeenLastCalledWith(
        expect.objectContaining({
          requestId: "",
          ok: true,
          status: expect.objectContaining({ state: "paused", positionMs: 60_000 }),
        }),
      );
      vi.mocked(Service.respondControlRequest).mockClear();
      useRadio.getState().skipPodcast(15);
      expect(Service.respondControlRequest).toHaveBeenCalledTimes(1);
      expect(Service.respondControlRequest).toHaveBeenLastCalledWith(
        expect.objectContaining({
          requestId: "",
          ok: true,
          status: expect.objectContaining({ state: "paused", positionMs: 75_000 }),
        }),
      );

      // Rapid volume slider drags coalesce into a single unsolicited push with the latest volume.
      vi.mocked(Service.respondControlRequest).mockClear();
      useRadio.getState().setVolume(60);
      useRadio.getState().setVolume(50);
      useRadio.getState().setVolume(42);
      expect(Service.respondControlRequest).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(100);
      expect(Service.respondControlRequest).toHaveBeenCalledTimes(1);
      expect(Service.respondControlRequest).toHaveBeenLastCalledWith(
        expect.objectContaining({
          requestId: "",
          ok: true,
          status: expect.objectContaining({ volume: 42, muted: false }),
        }),
      );
    } finally {
      vi.useRealTimers();
    }
  });
});
