import { beforeEach, describe, expect, it, vi } from "vitest";
import type { PlayInfo, PodcastPlayInfo, Station } from "./mygo";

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
    seek: vi.fn(),
    skipBy: vi.fn(),
    setPlaybackRate: vi.fn(),
    currentTimeSec: vi.fn(() => 0),
    durationSec: vi.fn(() => 0),
    getPlaybackRate: vi.fn(() => 1),
    recover: vi.fn(),
  },
}));

const takeDeepLinksMock = vi.fn<() => Promise<string[]>>().mockResolvedValue([]);
const resolveDeepLinkMock = vi.fn();
const resolveConfirmedEpisodeMock = vi.fn();
const playStationMock = vi.fn();
const playURLMock = vi.fn();
const podcastPlayEpisodeAtMock = vi.fn();

vi.mock("./mygo", () => ({
  Service: {
    search: vi.fn().mockResolvedValue({ items: [], total: 0 }),
    getStatus: vi.fn().mockResolvedValue({
      volume: 80,
      lastSource: "all",
      lastStationUUID: "old-station-uuid",
      lastMediaKind: "radio",
      lastEpisodeId: "",
      podcastSpeed: 1,
      lastSyncAt: 0,
      catalogSize: 1,
      syncing: false,
    }),
    syncNow: vi.fn(),
    getSleepTimer: vi.fn().mockResolvedValue({ deadline: 0, generation: 0, expired: false }),
    setSleepTimer: vi.fn(),
    setSleepTimerEnd: vi.fn(),
    getPlayInfo: vi.fn(),
    setLastSource: vi.fn().mockResolvedValue(undefined),
    getSettings: vi.fn().mockResolvedValue({
      language: "system",
      appearance: "system",
      resume: "play",
      autoSyncDays: 7,
      closeBehavior: "hide",
      playbackAnimations: false,
      proxyMode: "auto",
      proxyURL: "",
      podcastCountry: "",
      podcastRefreshHours: 6,
      podcastSpeed: 1,
      podcastAutoNext: false,
      podcastDownloadDir: "",
      subtitleShowBar: false,
    }),
    reportPlaybackSource: vi.fn().mockResolvedValue(undefined),
    reportPlaybackState: vi.fn(),
    playStation: (...args: unknown[]) => playStationMock(...args),
    playURL: (...args: unknown[]) => playURLMock(...args),
    podcastPlayEpisode: vi.fn(),
    podcastPlayEpisodeAt: (...args: unknown[]) => podcastPlayEpisodeAtMock(...args),
    podcastPlayTransient: vi.fn(),
    podcastGetPlayInfo: vi.fn(),
    podcastReportProgress: vi.fn().mockResolvedValue(undefined),
    podcastQueueConsume: vi.fn().mockResolvedValue(""),
    podcastListQueue: vi.fn().mockResolvedValue([]),
    podcastListFeeds: vi.fn().mockResolvedValue([]),
    podcastLibrary: vi.fn().mockResolvedValue({ items: [], total: 0, offset: 0, hasMore: false }),
    setVolume: vi.fn().mockResolvedValue(undefined),
    addFavorite: vi.fn(),
    removeFavorite: vi.fn(),
    takeDeepLinks: () => takeDeepLinksMock(),
    resolveDeepLink: (...args: unknown[]) => resolveDeepLinkMock(...args),
    resolveConfirmedPodcastEpisode: (...args: unknown[]) => resolveConfirmedEpisodeMock(...args),
    respondControlRequest: vi.fn().mockResolvedValue(undefined),
    setControlFrontendReady: vi.fn().mockResolvedValue(undefined),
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
      "podcastChanged",
      "podcastDownloadProgress",
      "podcastSubtitleCues",
      "podcastSubtitleState",
      "speechTaskProgress",
    ].map((name) => [name, { on: vi.fn() }]),
  ),
}));

const linkedStation: Station = {
  stationuuid: "11111111-1111-1111-1111-111111111111",
  name: "Deep Link Station",
  url: "https://example.com/live.mp3",
  url_resolved: "https://example.com/live.mp3",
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
  votes: 1,
  clickcount: 10,
  custom: false,
  inactive: false,
  favorite: false,
};

describe("deep link startup and confirmation", () => {
  beforeEach(() => {
    vi.resetModules();
    vi.clearAllMocks();
  });

  it("yields startup resume=play to a cold-start deep link", async () => {
    takeDeepLinksMock.mockResolvedValueOnce(["radiodesktop://station/11111111-1111-1111-1111-111111111111"]);
    resolveDeepLinkMock.mockResolvedValueOnce({
      kind: "station",
      needsConfirmation: false,
      station: linkedStation,
    });
    const playInfo: PlayInfo = { sessionId: 9, station: linkedStation, candidates: [linkedStation.url] };
    playStationMock.mockResolvedValueOnce(playInfo);

    const { useRadio } = await import("./store");
    await useRadio.getState().init();

    expect(playStationMock).toHaveBeenCalledTimes(1);
    expect(playStationMock).toHaveBeenCalledWith(linkedStation.stationuuid);
  });

  it("prompts for confirmation before playing an unknown custom station link", async () => {
    resolveDeepLinkMock.mockResolvedValueOnce({
      kind: "custom_station_confirm",
      needsConfirmation: true,
      host: "indie.example.org",
      customName: "Indie Stream",
      customUrl: "https://indie.example.org/stream.mp3",
    });

    const { useRadio } = await import("./store");
    await useRadio.getState().openDeepLink("radiodesktop://station/custom?name=Indie&url=https://indie.example.org/stream.mp3");

    expect(playURLMock).not.toHaveBeenCalled();
    expect(useRadio.getState().pendingDeepLink?.host).toBe("indie.example.org");
  });

  it("passes explicit startAtMs to podcastPlayEpisodeAt", async () => {
    resolveDeepLinkMock.mockResolvedValueOnce({
      kind: "podcast_episode",
      needsConfirmation: false,
      feedId: "feed-1",
      episodeId: "ep-42",
      startAtMs: 754_000,
    });
    const podInfo: PodcastPlayInfo = {
      sessionId: 12,
      episode: {
        id: "ep-42",
        feedId: "feed-1",
        guid: "g-42",
        title: "Ep 42",
        published: "",
        description: "",
        website: "",
        url: "https://cdn.example.com/42.mp3",
        mime: "audio/mpeg",
        durationMs: 1_800_000,
        positionMs: 754_000,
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
      showSettings: { speed: 1, skipBack: 15, skipForward: 15, skipIntro: 0, skipOutro: 0, completionSeconds: 0, autoDownload: false, autoCleanup: false, sort: "newest" },
      playUrl: "https://cdn.example.com/42.mp3",
      offline: false,
      startMs: 754_000,
      previousPositionMs: 120_000,
      rate: 1,
      skipBack: 15,
      skipForward: 15,
    };
    podcastPlayEpisodeAtMock.mockResolvedValueOnce(podInfo);

    const { useRadio } = await import("./store");
    await useRadio.getState().openDeepLink("radiodesktop://podcast/episode?feed=https://example.com/rss&guid=g-42&t=754");

    expect(podcastPlayEpisodeAtMock).toHaveBeenCalledWith("ep-42", 754_000);
  });

  it("drops stale openDeepLink A result when newer deep link B finishes first", async () => {
    const stationB: Station = { ...linkedStation, stationuuid: "22222222-2222-2222-2222-222222222222", name: "Station B" };
    let resolveA!: (v: unknown) => void;
    let resolveB!: (v: unknown) => void;
    resolveDeepLinkMock
      .mockImplementationOnce(() => new Promise((r) => { resolveA = r; }))
      .mockImplementationOnce(() => new Promise((r) => { resolveB = r; }));
    playStationMock.mockResolvedValue({ sessionId: 2, station: stationB, candidates: [stationB.url] });

    const { useRadio } = await import("./store");
    const pA = useRadio.getState().openDeepLink("radiodesktop://station/" + linkedStation.stationuuid);
    const pB = useRadio.getState().openDeepLink("radiodesktop://station/" + stationB.stationuuid);

    resolveB({ kind: "station", needsConfirmation: false, station: stationB });
    await pB;
    resolveA({ kind: "station", needsConfirmation: false, station: linkedStation });
    await pA;

    expect(playStationMock).toHaveBeenCalledTimes(1);
    expect(playStationMock).toHaveBeenCalledWith(stationB.stationuuid);
  });

  it("drops stale confirmDeepLink preview from A after cancelling A and opening B", async () => {
    let resolveEpA!: (v: unknown) => void;
    resolveConfirmedEpisodeMock.mockImplementationOnce(() => new Promise((r) => { resolveEpA = r; }));
    resolveDeepLinkMock
      .mockResolvedValueOnce({
        kind: "podcast_episode_confirm",
        needsConfirmation: true,
        host: "a.example.org",
        feedUrl: "https://a.example.org/rss.xml",
        guid: "ep-a",
      })
      .mockResolvedValueOnce({
        kind: "podcast_episode_confirm",
        needsConfirmation: true,
        host: "b.example.org",
        feedUrl: "https://b.example.org/rss.xml",
        guid: "ep-b",
      });

    const { useRadio } = await import("./store");
    await useRadio.getState().openDeepLink("radiodesktop://podcast/episode?feed=https://a.example.org/rss.xml&guid=ep-a");
    const confirmA = useRadio.getState().confirmDeepLink();

    // User cancels A and opens B while A's preview fetch is still in flight.
    useRadio.getState().dismissDeepLink();
    await useRadio.getState().openDeepLink("radiodesktop://podcast/episode?feed=https://b.example.org/rss.xml&guid=ep-b");

    // Late A response must not overwrite B's dialog.
    resolveEpA({
      title: "Episode A",
      feedTitle: "Show A",
      url: "https://a.example.org/ep-a.mp3",
    });
    await confirmA;

    expect(useRadio.getState().pendingDeepLink?.host).toBe("b.example.org");
    expect(useRadio.getState().resolvedDeepLinkEpisode).toBeNull();
  });

  it("clears pending confirmation and busy state when a newer deep link fails or is delisted while A is confirming", async () => {
    let resolveEpA!: (v: unknown) => void;
    resolveConfirmedEpisodeMock.mockImplementationOnce(() => new Promise((r) => { resolveEpA = r; }));
    resolveDeepLinkMock
      .mockResolvedValueOnce({
        kind: "podcast_episode_confirm",
        needsConfirmation: true,
        host: "a.example.org",
        feedUrl: "https://a.example.org/rss.xml",
        guid: "ep-a",
      })
      .mockResolvedValueOnce({
        kind: "station_delisted",
        needsConfirmation: false,
      });

    const { useRadio } = await import("./store");
    await useRadio.getState().openDeepLink("radiodesktop://podcast/episode?feed=https://a.example.org/rss.xml&guid=ep-a");
    const confirmA = useRadio.getState().confirmDeepLink();
    expect(useRadio.getState().deepLinkBusy).toBe(true);

    // Newer link B arrives while A's confirmation fetch is still pending, and B resolves to station_delisted.
    await useRadio.getState().openDeepLink("radiodesktop://station/33333333-3333-3333-3333-333333333333");
    expect(useRadio.getState().pendingDeepLink).toBeNull();
    expect(useRadio.getState().deepLinkBusy).toBe(false);

    // A's stale confirmation settles later and must stay dropped without reviving dialog or busy state.
    resolveEpA({
      title: "Episode A",
      feedTitle: "Show A",
      url: "https://a.example.org/ep-a.mp3",
    });
    await confirmA;

    expect(useRadio.getState().pendingDeepLink).toBeNull();
    expect(useRadio.getState().resolvedDeepLinkEpisode).toBeNull();
    expect(useRadio.getState().deepLinkBusy).toBe(false);

    // Same guarantee when B rejects during resolution while a new confirmation C is in flight.
    let resolveEpC!: (v: unknown) => void;
    resolveConfirmedEpisodeMock.mockImplementationOnce(() => new Promise((r) => { resolveEpC = r; }));
    resolveDeepLinkMock
      .mockResolvedValueOnce({
        kind: "podcast_episode_confirm",
        needsConfirmation: true,
        host: "c.example.org",
        feedUrl: "https://c.example.org/rss.xml",
        guid: "ep-c",
      })
      .mockRejectedValueOnce(new Error("radio:deepLinkInvalid"));

    await useRadio.getState().openDeepLink("radiodesktop://podcast/episode?feed=https://c.example.org/rss.xml&guid=ep-c");
    const confirmC = useRadio.getState().confirmDeepLink();
    await useRadio.getState().openDeepLink("radiodesktop://station/invalid");

    resolveEpC({ title: "Episode C", feedTitle: "Show C", url: "https://c.example.org/ep-c.mp3" });
    await confirmC;

    expect(useRadio.getState().pendingDeepLink).toBeNull();
    expect(useRadio.getState().resolvedDeepLinkEpisode).toBeNull();
    expect(useRadio.getState().deepLinkBusy).toBe(false);
  });
});
