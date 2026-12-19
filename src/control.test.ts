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

vi.mock("./mygo", () => ({
  Service: {
    search: vi.fn(),
    getStatus: vi.fn(),
    syncNow: vi.fn(),
    getSleepTimer: vi.fn().mockResolvedValue({ deadline: 0, generation: 0, expired: false }),
    setSleepTimer: vi.fn(),
    setSleepTimerEnd: vi.fn(),
    getPlayInfo: vi.fn(),
    setLastSource: vi.fn().mockResolvedValue(undefined),
    getSettings: vi.fn().mockResolvedValue({ podcastSpeed: 1 }),
    updateSettings: (...args: unknown[]) => updateSettingsMock(...args),
    reportPlaybackSource: vi.fn().mockResolvedValue(undefined),
    reportPlaybackState: vi.fn(),
    playStation: vi.fn(),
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
  },
  events: Object.fromEntries(
    [
      "controlRequest",
      "mediaCommand",
      "mediaSeek",
      "uiCommand",
      "playbackRecovery",
      "icyMeta",
      "syncProgress",
      "syncDone",
      "settingsChanged",
      "sleepTimerChanged",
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
});
