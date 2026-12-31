// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { events, Service, type Station } from "../mygo";
import { player } from "../player";
import { defaultSettings, useSettings } from "../settings";
import { useRadio } from "../store";
import { buildCaptionFrame } from "../utils/captionPublisher";
import { computeCueKey } from "../utils/subtitles";
import { EMPTY_LIVE_STATE, readLiveClock, readLivePositionMs, useLiveSubtitles } from "./liveSubtitles";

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

const realPlayStation = useRadio.getState().playStation;

afterEach(() => {
  vi.restoreAllMocks();
  useLiveSubtitles.setState({
    state: EMPTY_LIVE_STATE,
    expectedSessionId: 0,
    blockedSessionId: 0,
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
    playStation: realPlayStation,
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

  it("blocks late active events after stop and prevents stale startForSession snapshot from regressing newer state", async () => {
    vi.spyOn(events.liveSubtitleState, "on").mockReturnValue(() => {});
    vi.spyOn(events.liveSubtitleCues, "on").mockReturnValue(() => {});
    vi.spyOn(events.liveSubtitleTranslation, "on").mockReturnValue(() => {});
    vi.spyOn(Service, "getLiveSubtitleSnapshot").mockResolvedValue({
      state: EMPTY_LIVE_STATE,
      cues: [],
      translations: {},
    });
    vi.spyOn(Service, "stopLiveSubtitlePlayback").mockResolvedValue();

    // 1. Session 11 playing rev=11 -> local stop() -> late active event for session 11 (even rev=12) must be rejected.
    useLiveSubtitles.setState({
      expectedSessionId: 11,
      blockedSessionId: 0,
      state: { ...EMPTY_LIVE_STATE, revision: 11, sessionId: 11, active: true, state: "playing" },
    });
    await useLiveSubtitles.getState().stop();
    expect(useLiveSubtitles.getState().state.active).toBe(false);

    useLiveSubtitles.getState().applyStateEvent({
      ...EMPTY_LIVE_STATE,
      revision: 12,
      sessionId: 11,
      active: true,
      state: "playing",
    });
    expect(useLiveSubtitles.getState().state.active).toBe(false);
    expect(useLiveSubtitles.getState().state.state).toBe("idle");

    // 2. startForSession(12) RPC is pending while event bus already delivers paused rev=6;
    //    late RPC snapshot with connecting rev=3 must NOT regress paused rev=6.
    let resolveStart!: (snap: Awaited<ReturnType<typeof Service.startLiveSubtitlePlayback>>) => void;
    vi.spyOn(Service, "startLiveSubtitlePlayback").mockImplementation(
      () => new Promise((resolve) => { resolveStart = resolve; }),
    );
    const pending = useLiveSubtitles.getState().startForSession(12);
    useLiveSubtitles.getState().applyStateEvent({
      ...EMPTY_LIVE_STATE,
      revision: 6,
      sessionId: 12,
      active: true,
      state: "paused",
    });
    expect(useLiveSubtitles.getState().state.state).toBe("paused");

    resolveStart({
      state: { ...EMPTY_LIVE_STATE, revision: 3, sessionId: 12, active: true, state: "connecting" },
      cues: [],
      translations: {},
    });
    await pending;
    expect(useLiveSubtitles.getState().state.state).toBe("paused");
    expect(useLiveSubtitles.getState().state.revision).toBe(6);
  });

  it("does not resume playback if stop arrives while exitLiveSubtitles updateSettings is pending", async () => {
    let resolveSettings!: (val: typeof defaultSettings) => void;
    vi.spyOn(Service, "updateSettings").mockImplementation(
      () => new Promise((resolve) => { resolveSettings = resolve; }),
    );
    vi.spyOn(Service, "stopLiveSubtitlePlayback").mockResolvedValue();
    vi.spyOn(Service, "reportPlaybackState").mockResolvedValue();
    const playSpy = vi.spyOn(player, "play").mockImplementation(() => {});
    const playStationSpy = vi.spyOn(useRadio.getState(), "playStation").mockResolvedValue();

    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    useLiveSubtitles.setState({
      expectedSessionId: 201,
      state: { ...EMPTY_LIVE_STATE, revision: 2, sessionId: 201, active: true, state: "playing" },
    });
    useRadio.setState({
      mediaKind: "radio",
      station: testStation,
      playState: "playing",
      sessionId: 201,
      sourceId: 1,
    });

    const exitPromise = useRadio.getState().exitLiveSubtitles();
    // Wait one microtask for useSettings.update's promise queue to invoke Service.updateSettings.
    await Promise.resolve();
    useRadio.getState().handleUICommand("stop");
    resolveSettings({ ...defaultSettings, liveSubtitleEnabled: false, subtitleShowBar: true });
    await exitPromise;

    expect(useRadio.getState().playState).toBe("idle");
    expect(playSpy).not.toHaveBeenCalled();
    expect(playStationSpy).not.toHaveBeenCalled();
  });

  it("keeps active live radio playback intact if podcastPlayEpisode rejects", async () => {
    vi.spyOn(Service, "podcastPlayEpisode").mockRejectedValue(new Error("network failed"));
    const stopLiveSpy = vi.spyOn(Service, "stopLiveSubtitlePlayback").mockResolvedValue();

    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    useLiveSubtitles.setState({
      expectedSessionId: 301,
      state: { ...EMPTY_LIVE_STATE, revision: 5, sessionId: 301, active: true, state: "playing" },
    });
    useRadio.setState({
      mediaKind: "radio",
      station: testStation,
      playState: "playing",
      sessionId: 301,
      sourceId: 1,
    });

    await useRadio.getState().playPodcastEpisode("ep-broken");

    // Live radio session must remain active and playing without being prematurely stopped.
    expect(stopLiveSpy).not.toHaveBeenCalled();
    expect(useLiveSubtitles.getState().state.active).toBe(true);
    expect(useLiveSubtitles.getState().state.state).toBe("playing");
    expect(useRadio.getState().playState).toBe("playing");
  });

  it("preserves active live station A when switching to station B fails before selectPlayback", async () => {
    const stationB: Station = { ...testStation, stationuuid: "st-live-2", name: "Broken B", url: "https://example.test/b.mp3", url_resolved: "https://example.test/b.mp3" };
    vi.spyOn(Service, "playStation").mockRejectedValue(new Error("radio:noPlayableURL"));
    const stopLiveSpy = vi.spyOn(Service, "stopLiveSubtitlePlayback").mockResolvedValue();

    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    useLiveSubtitles.setState({
      expectedSessionId: 8,
      state: { ...EMPTY_LIVE_STATE, revision: 4, sessionId: 8, stationUuid: testStation.stationuuid, active: true, state: "playing" },
    });
    useRadio.setState({
      mediaKind: "radio",
      station: testStation,
      playState: "playing",
      sessionId: 8,
      sourceId: 1,
      playbackError: "",
    });

    await useRadio.getState().playStation(stationB);

    // Station A must stay playing on both UI and live store; B must not hijack session to 0/failed.
    expect(stopLiveSpy).not.toHaveBeenCalled();
    expect(useRadio.getState().station?.stationuuid).toBe(testStation.stationuuid);
    expect(useRadio.getState().sessionId).toBe(8);
    expect(useRadio.getState().playState).toBe("playing");
    expect(useLiveSubtitles.getState().state.sessionId).toBe(8);
    expect(useLiveSubtitles.getState().state.active).toBe(true);
  });

  it("rolls back optimistic connecting state when startLiveSubtitlePlayback rejects on URL and station paths", async () => {
    vi.spyOn(events.liveSubtitleState, "on").mockReturnValue(() => {});
    vi.spyOn(events.liveSubtitleCues, "on").mockReturnValue(() => {});
    vi.spyOn(events.liveSubtitleTranslation, "on").mockReturnValue(() => {});
    vi.spyOn(Service, "getLiveSubtitleSnapshot").mockResolvedValue({
      state: EMPTY_LIVE_STATE,
      cues: [],
      translations: {},
    });
    vi.spyOn(Service, "setLiveSubtitleVolume").mockResolvedValue();
    vi.spyOn(Service, "reportPlaybackState").mockResolvedValue();

    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });

    // 1. PlayURL path: PlayURL returns session 9, then startLiveSubtitlePlayback rejects.
    vi.spyOn(Service, "playURL").mockResolvedValue({
      sessionId: 9,
      station: { ...testStation, stationuuid: "", name: "example.test" },
      candidates: ["https://example.test/live.mp3"],
    });
    vi.spyOn(Service, "startLiveSubtitlePlayback").mockRejectedValueOnce(new Error("radio:staleSession"));

    await expect(useRadio.getState().playURL("https://example.test/live.mp3")).rejects.toThrow("radio:staleSession");
    expect(useLiveSubtitles.getState().state.active).toBe(false);
    expect(useLiveSubtitles.getState().state.state).toBe("failed");
    expect(useRadio.getState().playState).toBe("failed");

    // 2. PlayStation path: PlayStation returns session 10, then startLiveSubtitlePlayback rejects.
    vi.spyOn(Service, "playStation").mockResolvedValue({
      sessionId: 10,
      station: testStation,
      candidates: [testStation.url],
    });
    vi.spyOn(Service, "startLiveSubtitlePlayback").mockRejectedValueOnce(new Error("radio:staleSession"));

    await useRadio.getState().playStation(testStation);
    expect(useLiveSubtitles.getState().state.active).toBe(false);
    expect(useLiveSubtitles.getState().state.state).toBe("failed");
    expect(useRadio.getState().playState).toBe("failed");
  });

  it("preserves pause command received while exitLiveSubtitles awaits stopLiveSubtitlePlayback", async () => {
    vi.spyOn(Service, "updateSettings").mockImplementation(async (patch) => ({
      ...useSettings.getState().value,
      ...patch,
    }));
    let resolveStop!: () => void;
    vi.spyOn(Service, "stopLiveSubtitlePlayback").mockImplementation(
      () => new Promise<void>((resolve) => { resolveStop = resolve; }),
    );
    const playSpy = vi.spyOn(player, "play").mockImplementation(() => {});

    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    useLiveSubtitles.setState({
      expectedSessionId: 401,
      state: { ...EMPTY_LIVE_STATE, revision: 3, sessionId: 401, active: true, state: "playing" },
    });
    useRadio.setState({
      mediaKind: "radio",
      station: testStation,
      playState: "playing",
      sessionId: 401,
      sourceId: 1,
    });
    const origPlayStation = useRadio.getState().playStation;
    const playStationSpy = vi.fn().mockResolvedValue(undefined);
    useRadio.setState({ playStation: playStationSpy });

    try {
      const exitPromise = useRadio.getState().exitLiveSubtitles();
      // Wait until stopLiveSubtitlePlayback is in flight.
      await vi.waitFor(() => expect(resolveStop).toBeTypeOf("function"));

      // User pauses while waiting for Go live stop to settle.
      useRadio.getState().handleUICommand("pause");
      expect(useRadio.getState().playState).toBe("paused");

      resolveStop();
      await exitPromise;

      expect(useRadio.getState().playState).toBe("paused");
      expect(playSpy).not.toHaveBeenCalled();
      expect(playStationSpy).not.toHaveBeenCalled();
    } finally {
      useRadio.setState({ playStation: origPlayStation });
    }
  });

  it("prunes stale translations on cue window reset and drops late translations for evicted cues", () => {
    const oldCue = { startMs: 1000, endMs: 3000, text: "Old segment" };
    const keptCue = { startMs: 605000, endMs: 608000, text: "Recent segment" };
    const oldKey = computeCueKey(oldCue);
    const keptKey = computeCueKey(keptCue);

    useLiveSubtitles.setState({
      expectedSessionId: 501,
      state: { ...EMPTY_LIVE_STATE, revision: 2, sessionId: 501, active: true, state: "playing" },
      cues: [oldCue, keptCue],
      translations: { [oldKey]: "旧译文", [keptKey]: "近期译文" },
    });

    // Backend trims window via reset: true keeping only keptCue.
    useLiveSubtitles.getState().applyCuesEvent({
      sessionId: 501,
      reset: true,
      cues: [keptCue],
    });
    expect(useLiveSubtitles.getState().translations).toEqual({ [keptKey]: "近期译文" });

    // Late translation for evicted oldCue must be ignored, while keptCue update is accepted.
    useLiveSubtitles.getState().applyTranslationEvent({
      sessionId: 501,
      reset: false,
      packId: "en-zh",
      entries: { [oldKey]: "迟到旧译文", [keptKey]: "更新后的近期译文" },
    });
    expect(useLiveSubtitles.getState().translations).toEqual({ [keptKey]: "更新后的近期译文" });
  });

  it("tracks bounded live clock extrapolation, freezes on underrun stall, and bumps timelineEpoch on reconnect", () => {
    vi.useFakeTimers();
    try {
      useLiveSubtitles.setState({
        expectedSessionId: 601,
        state: { ...EMPTY_LIVE_STATE, revision: 1, sessionId: 601, active: true, state: "buffering", positionMs: 0 },
        timelineEpoch: 0,
      });

      // Normal advancing live sample.
      useLiveSubtitles.getState().applyStateEvent({
        ...EMPTY_LIVE_STATE,
        revision: 2,
        sessionId: 601,
        active: true,
        state: "playing",
        positionMs: 5000,
      });
      const epoch0 = useLiveSubtitles.getState().timelineEpoch;
      vi.advanceTimersByTime(200);
      expect(readLivePositionMs()).toBe(5200);

      // Network underrun freezes positionMs at 5000 even across later state polls:
      // must freeze monotonically at base + 450ms (matching overlay, NO rewind to 5000ms)
      // and report advancing=false so timers stop spinning.
      vi.advanceTimersByTime(600);
      useLiveSubtitles.getState().applyStateEvent({
        ...EMPTY_LIVE_STATE,
        revision: 3,
        sessionId: 601,
        active: true,
        state: "playing",
        positionMs: 5000,
      });
      expect(useLiveSubtitles.getState().clockAnchor.stalled).toBe(true);
      expect(readLiveClock()).toEqual({ positionMs: 5450, advancing: false });

      // Reconnect resets positionMs back to 0 within the same sessionId.
      useLiveSubtitles.getState().applyStateEvent({
        ...EMPTY_LIVE_STATE,
        revision: 4,
        sessionId: 601,
        active: true,
        state: "playing",
        positionMs: 0,
      });
      expect(useLiveSubtitles.getState().timelineEpoch).toBeGreaterThan(epoch0);
      expect(readLiveClock()).toEqual({ positionMs: 0, advancing: true });
    } finally {
      vi.useRealTimers();
    }
  });

  it("starts pure timeshift, seeks, and hot-toggles live ASR without stopping ingest", async () => {
    vi.spyOn(events.liveSubtitleState, "on").mockReturnValue(() => {});
    vi.spyOn(events.liveSubtitleCues, "on").mockReturnValue(() => {});
    vi.spyOn(events.liveSubtitleTranslation, "on").mockReturnValue(() => {});
    vi.spyOn(Service, "getLiveSubtitleSnapshot").mockResolvedValue({ state: EMPTY_LIVE_STATE, cues: [], translations: {} });
    vi.spyOn(Service, "setLiveSubtitleVolume").mockResolvedValue();
    vi.spyOn(Service, "reportPlaybackState").mockResolvedValue();
    vi.spyOn(Service, "updateSettings").mockImplementation(async (patch) => ({
      ...useSettings.getState().value,
      ...patch,
    }));
    vi.spyOn(Service, "playStation").mockResolvedValue({
      sessionId: 701,
      station: testStation,
      candidates: [testStation.url],
    });
    const startTsSpy = vi.spyOn(Service, "startLiveTimeshiftPlayback").mockResolvedValue({
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 1,
        sessionId: 701,
        stationUuid: testStation.stationuuid,
        stationName: testStation.name,
        active: true,
        asrEnabled: false,
        timeshiftEnabled: true,
        state: "playing",
        targetDelayMs: 2000,
        positionMs: 18000,
        writtenMs: 20000,
        lagMs: 2000,
      },
      cues: [],
      translations: {},
    });
    const setAsrSpy = vi.spyOn(Service, "setLiveASREnabled").mockImplementation(async (sid, enabled) => ({
      ...useLiveSubtitles.getState().state,
      revision: useLiveSubtitles.getState().state.revision + 1,
      sessionId: sid,
      active: true,
      asrEnabled: enabled,
      timeshiftEnabled: true,
      asrStatus: enabled ? "listening" : "idle",
      state: "playing",
    }));
    const seekSpy = vi.spyOn(Service, "seekLivePlaybackByMs").mockImplementation(async (sid, deltaMs) => ({
      ...useLiveSubtitles.getState().state,
      revision: useLiveSubtitles.getState().state.revision + 1,
      sessionId: sid,
      positionMs: Math.max(0, useLiveSubtitles.getState().state.positionMs + deltaMs),
      lagMs: useLiveSubtitles.getState().state.lagMs - deltaMs,
    }));
    const stopLiveSpy = vi.spyOn(Service, "stopLiveSubtitlePlayback").mockResolvedValue();

    useSettings.setState({
      value: { ...defaultSettings, timeshiftEnabled: true, liveSubtitleEnabled: false },
      ready: true,
    });

    await useRadio.getState().playStation(testStation);
    expect(startTsSpy).toHaveBeenCalledWith(701);
    expect(useLiveSubtitles.getState().state.asrEnabled).toBe(false);
    expect(useLiveSubtitles.getState().state.timeshiftEnabled).toBe(true);

    // Seek back 15s while in pure timeshift.
    await useRadio.getState().seekLiveByMs(-15_000);
    expect(seekSpy).toHaveBeenCalledWith(701, -15_000);
    expect(useLiveSubtitles.getState().state.positionMs).toBe(3000);

    // Hot-enable ASR on the active timeshift session without restarting playback.
    await useRadio.getState().setLiveSubtitleEnabled(true);
    expect(setAsrSpy).toHaveBeenCalledWith(701, true);
    expect(useLiveSubtitles.getState().state.asrEnabled).toBe(true);

    // Exiting subtitles while timeshift stays enabled must hot-disable ASR instead of stopping Go engine.
    await useRadio.getState().exitLiveSubtitles();
    expect(setAsrSpy).toHaveBeenCalledWith(701, false);
    expect(stopLiveSpy).not.toHaveBeenCalled();
    expect(useLiveSubtitles.getState().state.active).toBe(true);
    expect(useLiveSubtitles.getState().state.asrEnabled).toBe(false);
  });
});
