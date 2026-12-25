// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { Service, type Station } from "../mygo";
import { player } from "../player";
import { defaultSettings, useSettings } from "../settings";
import { useRadio } from "../store";
import { buildCaptionFrame } from "../utils/captionPublisher";
import { computeCueKey } from "../utils/subtitles";
import { EMPTY_LIVE_STATE, useLiveSubtitles } from "./liveSubtitles";

const testStation: Station = {
  stationuuid: "st-live-1",
  name: "BBC Test Radio",
  url: "https://example.test/bbc.mp3",
  url_resolved: "https://example.test/bbc.mp3",
  homepage: "",
  favicon: "",
  tags: "news",
  tagsList: ["news"],
  country: "United Kingdom",
  countrycode: "GB",
  state: "",
  language: "english",
  languagecodes: "en",
  codec: "MP3",
  bitrate: 128,
  votes: 10,
  clickcount: 100,
  hls: 0,
  favorite: false,
  custom: false,
  inactive: false,
};

afterEach(() => {
  vi.restoreAllMocks();
  useLiveSubtitles.setState({
    state: EMPTY_LIVE_STATE,
    expectedSessionId: 0,
    cues: [],
    cuesVersion: 0,
    translations: {},
    translationPackId: "",
    lastOverflowSeen: 0,
    overflowNoticeAt: 0,
  });
  useSettings.setState({ value: defaultSettings, ready: true, saving: false, error: "" });
  useRadio.setState({
    mediaKind: "radio",
    station: null,
    playState: "idle",
    sessionId: 0,
    sourceId: 0,
    playbackError: "",
  });
});

describe("live radio subtitles store and caption frame", () => {
  it("builds desktop overlay CaptionFrame with live cues and bilingual translations", () => {
    const cues = [
      { startMs: 1000, endMs: 4000, text: "Welcome to BBC World Service" },
      { startMs: 4200, endMs: 7500, text: "Here are the top headlines" },
    ];
    const key0 = computeCueKey(cues[0]!);
    const frame = buildCaptionFrame({
      publisherId: 1,
      seq: 1,
      episodeId: "live:42",
      title: "BBC World Service",
      playing: true,
      positionMs: 2200,
      rate: 1,
      cues,
      loading: false,
      error: "",
      job: null,
      translationMode: "bilingual",
      translationEntries: {
        [key0]: "欢迎收听 BBC 国际台",
      },
    });
    expect(frame.episodeId).toBe("live:42");
    expect(frame.status).toBe("ready");
    expect(frame.clock.positionMs).toBe(2200);
    expect(frame.clock.playing).toBe(true);
    expect(frame.cues).toHaveLength(2);
    expect(frame.translatedCues?.[0]).toBe("欢迎收听 BBC 国际台");
  });

  it("isolates stale session cues, translations, and state events from a newer session", () => {
    useLiveSubtitles.setState({
      expectedSessionId: 20,
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 5,
        sessionId: 20,
        active: true,
        state: "playing",
      },
      cues: [],
      translations: {},
    });

    // Stale cues and translations from session 19 must be dropped.
    useLiveSubtitles.getState().applyCuesEvent({
      sessionId: 19,
      reset: false,
      cues: [{ startMs: 0, endMs: 2000, text: "Old station caption" }],
    });
    useLiveSubtitles.getState().applyTranslationEvent({
      sessionId: 19,
      reset: false,
      packId: "en-zh",
      entries: { oldKey: "旧译文" },
    });
    // Stale idle event from session 19 must not overwrite session 20.
    useLiveSubtitles.getState().applyStateEvent({
      ...EMPTY_LIVE_STATE,
      revision: 99,
      sessionId: 19,
      active: false,
      state: "idle",
    });

    expect(useLiveSubtitles.getState().state.sessionId).toBe(20);
    expect(useLiveSubtitles.getState().state.active).toBe(true);
    expect(useLiveSubtitles.getState().cues).toHaveLength(0);
    expect(Object.keys(useLiveSubtitles.getState().translations)).toHaveLength(0);

    // Matching session 20 cue is accepted.
    useLiveSubtitles.getState().applyCuesEvent({
      sessionId: 20,
      reset: false,
      cues: [{ startMs: 1000, endMs: 3000, text: "Current station caption" }],
    });
    expect(useLiveSubtitles.getState().cues).toHaveLength(1);
    expect(useLiveSubtitles.getState().cues[0]?.text).toBe("Current station caption");
  });

  it("transitions playState to idle on stop and restarts playback cleanly after pausing and exiting delayed mode", async () => {
    vi.spyOn(Service, "stopLiveSubtitlePlayback").mockResolvedValue();
    vi.spyOn(Service, "reportPlaybackState").mockResolvedValue();
    vi.spyOn(Service, "updateSettings").mockImplementation(async (patch) => ({
      ...useSettings.getState().value,
      ...patch,
    }));
    const playStationSpy = vi.spyOn(useRadio.getState(), "playStation").mockResolvedValue();
    const webviewToggleSpy = vi.spyOn(player, "toggle").mockImplementation(() => {});

    // 1. Active live playback -> stop -> UI playState must become idle (not stuck playing).
    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    useLiveSubtitles.setState({
      expectedSessionId: 101,
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 3,
        sessionId: 101,
        active: true,
        state: "playing",
      },
    });
    useRadio.setState({
      mediaKind: "radio",
      station: testStation,
      playState: "playing",
      sessionId: 101,
      sourceId: 1,
    });

    useRadio.getState().handleUICommand("stop");
    expect(useRadio.getState().playState).toBe("idle");
    expect(useLiveSubtitles.getState().state.active).toBe(false);

    // 2. Paused in delayed mode -> exit delayed mode -> stays paused, then Play starts station fresh instead of toggling empty WebView.
    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    useLiveSubtitles.setState({
      expectedSessionId: 102,
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 4,
        sessionId: 102,
        active: true,
        state: "paused",
      },
    });
    useRadio.setState({
      mediaKind: "radio",
      station: testStation,
      playState: "paused",
      sessionId: 102,
      sourceId: 1,
    });

    await useRadio.getState().exitLiveSubtitles();
    expect(useRadio.getState().playState).toBe("paused");
    expect(playStationSpy).not.toHaveBeenCalled();

    // Pressing Play now must start the station fresh rather than calling player.toggle() on an empty WebView element.
    useRadio.getState().togglePlay();
    expect(playStationSpy).toHaveBeenCalledWith(testStation);
    expect(webviewToggleSpy).not.toHaveBeenCalled();
  });

  it("tracks overflow notice dismissal cleanly", () => {
    useLiveSubtitles.setState({
      state: { ...EMPTY_LIVE_STATE, active: true, overflowCount: 1 },
      overflowNoticeAt: Date.now(),
    });
    expect(useLiveSubtitles.getState().overflowNoticeAt).toBeGreaterThan(0);
    useLiveSubtitles.getState().dismissOverflowNotice();
    expect(useLiveSubtitles.getState().overflowNoticeAt).toBe(0);
  });
});
