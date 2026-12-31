import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PlayInfo, SearchResult, Station } from "./mygo";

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
    getSettings: vi.fn().mockResolvedValue({
      language: "system",
      appearance: "system",
      resume: "selection",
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
    }),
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
    takeDeepLinks: vi.fn().mockResolvedValue([]),
    resolveDeepLink: vi.fn(),
    resolveConfirmedPodcastEpisode: vi.fn(),
    podcastPlayEpisodeAt: vi.fn(),
    updateSettings: vi.fn().mockImplementation(async (patch: Record<string, unknown>) => patch),
    getLiveSubtitleSnapshot: vi.fn().mockResolvedValue(null),
    startLiveSubtitlePlayback: vi.fn(),
    startLiveTimeshiftPlayback: vi.fn(),
    setLiveASREnabled: vi.fn(),
    seekLivePlaybackByMs: vi.fn(),
    seekLivePlaybackToMs: vi.fn(),
    confirmLiveTakeover: vi.fn(),
    stopLiveSubtitlePlayback: vi.fn().mockResolvedValue(undefined),
    setLiveSubtitleVolume: vi.fn().mockResolvedValue(undefined),
    toggleLiveSubtitlePause: vi.fn(),
    jumpLiveSubtitleToLive: vi.fn(),
    getRecordingState: vi.fn().mockResolvedValue(null),
    recoverRecordings: vi.fn().mockResolvedValue({ recovered: [], failedCount: 0 }),
    startRadioRecording: vi.fn(),
    stopRadioRecording: vi.fn(),
    cancelPendingTakeoverRecording: vi.fn().mockResolvedValue("cancelled"),
    saveRadioClip: vi.fn(),
    recordingsList: vi.fn().mockResolvedValue([]),
    recordingRemove: vi.fn().mockResolvedValue(undefined),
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
      "recordingState",
      "radioLibraryChanged",
      "syncStarted",
      "syncDone",
      "settingsChanged",
      "sleepTimerChanged",
      "podcastBookmarksChanged",
      "podcastEpisodesMarked",
      "podcastChanged",
      "podcastDownloadProgress",
      "liveSubtitleState",
      "liveSubtitleCues",
      "liveSubtitleTranslation",
    ].map((name) => [name, { on: vi.fn() }]),
  ),
}));

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
}

describe("radio store", () => {
  beforeEach(() => { vi.resetModules(); vi.clearAllMocks(); });
  afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });

  it("keeps random browsing to one sample and refreshes from offset zero", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    useRadio.setState({ sort: "random", items: [{ stationuuid: "a" } as Station], total: 500 });
    await useRadio.getState().loadMore();
    expect(Service.search).not.toHaveBeenCalled();
    vi.mocked(Service.search).mockResolvedValue({ items: [{ stationuuid: "b" } as Station], total: 500 });
    await useRadio.getState().refresh();
    expect(Service.search).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ sort: "random", offset: 0, limit: 50 }));
    expect(useRadio.getState().items.map((s) => s.stationuuid)).toEqual(["b"]);
  });

  it("dismisses station details before opening another modal, including menu commands", async () => {
    const { useRadio } = await import("./store");
    for (const action of [() => useRadio.getState().openDialog("add"),
      () => useRadio.getState().handleUICommand("add"),
      () => useRadio.getState().handleUICommand("playURL")]) {
      useRadio.setState({ nowPlayingOpen: true, dialog: null });
      action();
      expect(useRadio.getState().nowPlayingOpen).toBe(false);
      expect(useRadio.getState().dialog).not.toBeNull();
    }
  });

  it("ignores stale search and pagination responses", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    const old = deferred<SearchResult>();
    const fresh = deferred<SearchResult>();
    vi.mocked(Service.search).mockReset().mockReturnValueOnce(old.promise).mockReturnValueOnce(fresh.promise);
    const first = useRadio.getState().refresh();
    const second = useRadio.getState().refresh();
    fresh.resolve({ items: [{ name: "new" } as Station], total: 1 });
    await second;
    old.resolve({ items: [{ name: "old" } as Station], total: 1 });
    await first;
    expect(useRadio.getState().items[0]?.name).toBe("new");

    const page = deferred<SearchResult>();
    vi.mocked(Service.search).mockReturnValueOnce(page.promise).mockResolvedValueOnce({ items: [{ name: "latest" } as Station], total: 1 });
    useRadio.setState({ total: 2 });
    const more = useRadio.getState().loadMore();
    await useRadio.getState().refresh();
    page.resolve({ items: [{ name: "stale page" } as Station], total: 2 });
    await more;
    expect(useRadio.getState().items.map((s) => s.name)).toEqual(["latest"]);
  });

  it("registers event handlers once across repeated initialization", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await Promise.all([useRadio.getState().init(), useRadio.getState().init()]);
    expect(events.mediaCommand.on).toHaveBeenCalledTimes(1);
    expect(events.uiCommand.on).toHaveBeenCalledTimes(1);
    expect(events.playbackRecovery.on).toHaveBeenCalledTimes(1);
    const { player } = await import("./player");
    vi.mocked(events.playbackRecovery.on).mock.calls[0]![0]("resume");
    expect(player.recover).toHaveBeenCalledOnce();
  });

  it("refreshes external library edits and keeps a deleted playing stream detached", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    const { player } = await import("./player");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    await useRadio.getState().init();
    const change = vi.mocked(events.radioLibraryChanged.on).mock.calls[0]![0];
    const station = { stationuuid: "custom-1", url: "https://radio.test", custom: true, favorite: true } as Station;
    useRadio.setState({ source: "custom", station, sessionId: 12 });
    change({ kind: "removed", stationUuid: station.stationuuid });
    expect(Service.search).toHaveBeenLastCalledWith(expect.objectContaining({ source: "custom" }));
    player.onSnapshot!({ mode: "live", station, state: "playing", error: "", episode: null });
    expect(useRadio.getState().station).toMatchObject({ stationuuid: "", favorite: false, custom: false, url: station.url });
    expect(useRadio.getState().sessionId).toBe(12);
    useRadio.setState({ source: "history" });
    change({ kind: "history" });
    expect(Service.search).toHaveBeenLastCalledWith(expect.objectContaining({ source: "history" }));
    const stale = deferred<Awaited<ReturnType<typeof Service.getStatus>>>();
    vi.mocked(Service.getStatus).mockReturnValueOnce(stale.promise);
    vi.mocked(events.syncDone.on).mock.calls[0]![0]({ error: "", total: 1, phase: "full", userRequested: false });
    vi.mocked(events.syncStarted.on).mock.calls[0]![0](true);
    stale.resolve({ ...useRadio.getState().status!, syncing: false, lastStationUUID: station.stationuuid });
    await Promise.resolve();
    expect(useRadio.getState().status?.lastStationUUID).toBe("");
    expect(useRadio.getState().status?.syncing).toBe(true);
  });

  it("keeps automatic sync failures behind action notices after a coalesced manual request", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    const { notifyError, useNotifications } = await import("./notifications");
    const status = { volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false };
    vi.mocked(Service.getStatus).mockResolvedValue(status);
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.syncNow).mockResolvedValue(undefined);
    await useRadio.getState().init();
    const onDone = vi.mocked(events.syncDone.on).mock.calls.at(-1)![0];
    // Bootstrap succeeded; a stale status snapshot still enables another
    // request while the backend is fetching the full automatic catalog.
    onDone({ error: "", total: 50, phase: "bootstrap", userRequested: false });
    await vi.waitFor(() => expect(useRadio.getState().status?.syncing).toBe(false));
    notifyError("Could not save", () => {});
    notifyError("Previous automatic failure", undefined, "background");
    useRadio.getState().syncNow(); // the backend coalesces this request
    await Promise.resolve();
    onDone({ error: "Automatic full sync failed", total: 0, phase: "", userRequested: false });
    expect(Service.syncNow).toHaveBeenCalledOnce();
    expect(useNotifications.getState().notice).toMatchObject({ error: "Could not save", background: false });
    expect(useNotifications.getState().pendingBackground).toMatchObject({ error: "Automatic full sync failed", background: true });
    expect(useRadio.getState().status?.syncing).toBe(false);
  });

  it("recognizes a manual sync completion before its IPC response arrives", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    const { notifyError, useNotifications } = await import("./notifications");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    const response = deferred<void>();
    vi.mocked(Service.syncNow).mockReturnValue(response.promise);
    await useRadio.getState().init();
    const onDone = vi.mocked(events.syncDone.on).mock.calls.at(-1)![0];
    notifyError("Earlier action");
    useRadio.getState().syncNow();
    onDone({ error: "Manual sync failed", total: 0, phase: "", userRequested: true });
    expect(useNotifications.getState().notice).toMatchObject({ error: "Manual sync failed", background: false });
    response.resolve();
    await Promise.resolve();
    expect(useRadio.getState().status?.syncing).toBe(false);
    onDone({ error: "Later automatic sync failed", total: 0, phase: "", userRequested: false });
    expect(useNotifications.getState().notice?.error).toBe("Manual sync failed");
    expect(useNotifications.getState().pendingBackground?.error).toBe("Later automatic sync failed");
  });

  it("treats native play and pause commands as idempotent actions", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    const listener = vi.mocked(events.mediaCommand.on).mock.calls.at(-1)![0];
    const toggle = vi.fn();
    useRadio.setState({ togglePlay: toggle, playState: "playing" });
    listener("play");
    expect(toggle).not.toHaveBeenCalled();
    listener("pause");
    expect(toggle).toHaveBeenCalledOnce();
    useRadio.setState({ playState: "paused" });
    listener("pause");
    expect(toggle).toHaveBeenCalledOnce();
    listener("play");
    expect(toggle).toHaveBeenCalledTimes(2);
    useRadio.setState({ playState: "connecting" });
    listener("play");
    expect(toggle).toHaveBeenCalledTimes(2);
    listener("pause");
    expect(toggle).toHaveBeenCalledTimes(3);
    const { player } = await import("./player");
    listener("stop");
    expect(player.stop).toHaveBeenCalledOnce();
  });

  it("exposes search failures and preserves rows when a later page fails", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.search).mockRejectedValueOnce(new Error("Database busy"));
    await useRadio.getState().refresh();
    expect(useRadio.getState().searchError).toContain("Database busy");
    expect(useRadio.getState().loading).toBe(false);
    vi.mocked(Service.search).mockResolvedValueOnce({ items: [{ name: "first" } as Station], total: 2 });
    await useRadio.getState().refresh();
    expect(useRadio.getState().searchError).toBe("");
    vi.mocked(Service.search).mockRejectedValueOnce(new Error("Page failed"));
    await useRadio.getState().loadMore();
    expect(useRadio.getState().items.map((s) => s.name)).toEqual(["first"]);
    expect(useRadio.getState().searchError).toContain("Page failed");
    vi.mocked(Service.search).mockResolvedValueOnce({ items: [{ name: "second" } as Station], total: 2 });
    await useRadio.getState().loadMore();
    expect(useRadio.getState().searchError).toBe("");
    expect(useRadio.getState().items.map((s) => s.name)).toEqual(["first", "second"]);
  });

  it("clears a pending search and all facets in a single request", async () => {
    vi.useFakeTimers();
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    useRadio.setState({ country: "DE", language: "german", tag: "news", minBitrate: 128 });
    useRadio.getState().setQuery("Berlin");
    useRadio.getState().clearSearch();
    await vi.advanceTimersByTimeAsync(250);
    expect(Service.search).toHaveBeenCalledTimes(1);
    expect(Service.search).toHaveBeenCalledWith(expect.objectContaining({ query: "", country: "", language: "", tag: "", minBitrate: 0 }));
  });

  it("blocks pagination while a changed query waits for its debounce", async () => {
    vi.useFakeTimers();
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    useRadio.setState({ items: [{ name: "old" } as Station], total: 100 });
    useRadio.getState().setQuery("new");
    await useRadio.getState().loadMore();
    expect(Service.search).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(200);
    expect(Service.search).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ query: "new", offset: 0 }));
  });

  it("consumes a pending query debounce when a filter refreshes immediately", async () => {
    vi.useFakeTimers();
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    useRadio.getState().setQuery("new");
    useRadio.getState().setFilter({ country: "FR" });
    await vi.advanceTimersByTimeAsync(250);
    expect(Service.search).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ query: "new", country: "FR", offset: 0 }));
  });

  it("rejects stale metadata and clears an empty track title", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    const listener = vi.mocked(events.icyMeta.on).mock.calls.at(-1)![0];
    useRadio.setState({ station: { stationuuid: "" } as Station, playState: "playing", sessionId: 2, sourceId: 10, title: "current" });
    listener({ sessionId: 1, sourceId: 10, meta: { title: "old", name: "wrong station", genre: "", artworkUrl: "old.jpg" } });
    expect(useRadio.getState().title).toBe("current");
    listener({ sessionId: 2, sourceId: 10, meta: { title: "", name: "", genre: "", artworkUrl: "" } });
    expect(useRadio.getState().title).toBe("");
    expect(useRadio.getState().artworkUrl).toBe("");
  });

  it("clears metadata on every source change and rejects the old candidate", async () => {
    const { Service, events } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    const stream = { stationuuid: "", name: "default", url: "https://test/live" } as Station;
    useRadio.setState({ station: { ...stream, name: "old ICY" }, sessionId: 8, sourceId: 1,
      title: "old song", artworkUrl: "old.jpg", playState: "connecting" });
    player.onSource!(8, 2, 1, stream);
    expect(useRadio.getState()).toMatchObject({ title: "", artworkUrl: "", icyName: "", station: { name: "default" } });
    const onMeta = vi.mocked(events.icyMeta.on).mock.calls.at(-1)![0];
    const meta = { title: "wrong", name: "wrong", genre: "", artworkUrl: "wrong.jpg" };
    onMeta({ sessionId: 8, sourceId: 1, meta });
    expect(useRadio.getState().title).toBe("");
    onMeta({ sessionId: 8, sourceId: 2, meta: { ...meta, title: "new" } });
    expect(useRadio.getState().title).toBe("new");
    useRadio.setState({ playState: "paused" });
    onMeta({ sessionId: 8, sourceId: 2, meta });
    expect(useRadio.getState().title).toBe("new");
    await vi.waitFor(() => expect(Service.reportPlaybackSource).toHaveBeenCalledWith(8, 2, 1));
  });

  it("shows player failure reasons and clears them when playback resumes", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    await useRadio.getState().init();
    player.onSnapshot!({ state: "failed", station: { name: "Test" } as Station, error: "播放被系统阻止，请点击播放重试" });
    expect(useRadio.getState().playbackError).toContain("播放被系统阻止");
    player.onSnapshot!({ state: "playing", station: { name: "Test" } as Station, error: "" });
    expect(useRadio.getState().playbackError).toBe("");
  });

  it("preserves refreshed station details across player snapshots", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    await useRadio.getState().init();
    const original = { stationuuid: "a", name: "Test", favorite: false } as Station;
    useRadio.setState({ station: { ...original, favorite: true } });
    player.onSnapshot!({ state: "paused", station: original, error: "" });
    expect(useRadio.getState().station?.favorite).toBe(true);
    const stream = { stationuuid: "", url: "https://test/live", name: "test" } as Station;
    useRadio.setState({ station: { ...stream, name: "ICY station name" } });
    player.onSnapshot!({ state: "playing", station: stream, error: "" });
    expect(useRadio.getState().station?.name).toBe("ICY station name");
    player.onSnapshot!({ state: "connecting", station: { ...stream, url: "https://test/other", name: "Other" }, error: "" });
    expect(useRadio.getState().station?.name).toBe("Other");
  });

  it("ignores metadata received before a candidate has been selected", async () => {
    const { Service, events } = await import("./mygo");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    const pending = deferred<Awaited<ReturnType<typeof Service.playURL>>>();
    vi.mocked(Service.playURL).mockReturnValue(pending.promise);
    const play = useRadio.getState().playURL("https://example.com/live");
    useRadio.setState({ playState: "connecting" });
    vi.mocked(events.icyMeta.on).mock.calls.at(-1)![0]({ sessionId: 3, sourceId: 1, meta: { title: "early title", name: "", genre: "", artworkUrl: "" } });
    pending.resolve({ sessionId: 3, station: { stationuuid: "" } as Station, candidates: ["https://example.com/live"] });
    await play;
    expect(useRadio.getState().title).toBe("");
  });

  it("cleans up a play response arriving after stop without restarting audio", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const pending = deferred<Awaited<ReturnType<typeof Service.playURL>>>();
    vi.mocked(Service.playURL).mockReturnValue(pending.promise);
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    const play = useRadio.getState().playURL("https://example.com/live");
    useRadio.getState().handleUICommand("stop");
    pending.resolve({ sessionId: 7, station: { stationuuid: "" } as Station, candidates: ["https://example.com/live"] });
    await play;
    expect(player.play).not.toHaveBeenCalled();
    expect(Service.reportPlaybackState).toHaveBeenCalledWith("idle", 7);
  });

  it("reports idle with the active sessionId when stopping a connecting stream", async () => {
    vi.resetModules();
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio",
      lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 1, syncing: false,
    });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    await useRadio.getState().init();
    vi.mocked(Service.reportPlaybackState).mockClear();
    useRadio.setState({
      mediaKind: "radio",
      playState: "connecting",
      sessionId: 19,
      station: { stationuuid: "", name: "stalled.wav", url: "http://media.invalid/stalled.wav" } as Station,
    });
    vi.mocked(player.stop).mockImplementationOnce(() => {
      player.onSnapshot?.({ mode: "live", state: "idle", error: "", station: null });
    });
    useRadio.getState().handleUICommand("pause");
    await vi.waitFor(() => expect(Service.reportPlaybackState).toHaveBeenCalledWith("idle", 19));
    expect(useRadio.getState().sessionId).toBe(0);
    expect(useRadio.getState().playState).toBe("idle");
  });

  it("orders backend playback selections and skips superseded queued choices", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const old = deferred<Awaited<ReturnType<typeof Service.playURL>>>();
    const latest = deferred<Awaited<ReturnType<typeof Service.playURL>>>();
    vi.mocked(Service.playURL).mockReturnValueOnce(old.promise).mockReturnValueOnce(latest.promise);
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    const first = useRadio.getState().playURL("https://test/old");
    const middle = useRadio.getState().playURL("https://test/skipped");
    const last = useRadio.getState().playURL("https://test/latest");
    expect(Service.playURL).toHaveBeenCalledTimes(1);
    old.resolve({ sessionId: 1, station: {} as Station, candidates: ["https://test/old"] });
    await first;
    await vi.waitFor(() => expect(Service.playURL).toHaveBeenCalledTimes(2));
    expect(Service.playURL).toHaveBeenLastCalledWith("https://test/latest");
    latest.resolve({ sessionId: 2, station: {} as Station, candidates: ["https://test/latest"] });
    await Promise.all([middle, last]);
    expect(player.play).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ sessionId: 2 }));
    expect(Service.reportPlaybackState).toHaveBeenCalledWith("idle", 1);
  });

  it("random playback excludes the current station", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    const playStation = vi.fn().mockResolvedValue(undefined);
    useRadio.setState({ station: { stationuuid: "a" } as Station, playStation });
    vi.mocked(Service.search).mockResolvedValue({ items: [{ stationuuid: "a" }, { stationuuid: "b" }] as Station[], total: 2 });
    useRadio.getState().handleUICommand("random");
    await Promise.resolve();
    expect(playStation).toHaveBeenCalledWith(expect.objectContaining({ stationuuid: "b" }));
  });

  it("serializes rapid favorite changes and rolls back to the last saved value", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    for (const firstSucceeds of [true, false]) {
      vi.mocked(Service.removeFavorite).mockClear();
      let finish!: () => void;
      vi.mocked(Service.addFavorite).mockImplementationOnce(() => new Promise<void>((resolve, reject) => {
        finish = () => firstSucceeds ? resolve() : reject(new Error("write failed"));
      }));
      vi.mocked(Service.removeFavorite).mockRejectedValueOnce(new Error("remove failed"));
      useRadio.setState({ station: { stationuuid: "a", favorite: false } as Station });
      const first = useRadio.getState().toggleFavorite(useRadio.getState().station!);
      const second = useRadio.getState().toggleFavorite(useRadio.getState().station!);
      await Promise.resolve();
      expect(Service.removeFavorite).not.toHaveBeenCalled();
      finish();
      await Promise.all([first, second]);
      expect(useRadio.getState().station?.favorite).toBe(firstSucceeds);
    }
  });

  it("keeps a pending favorite through refresh and lets the next click undo it", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    const station = { stationuuid: "a", favorite: false } as Station;
    const add = deferred<void>();
    vi.mocked(Service.addFavorite).mockReset().mockReturnValue(add.promise);
    vi.mocked(Service.removeFavorite).mockReset().mockResolvedValue(undefined);
    vi.mocked(Service.search).mockResolvedValue({ items: [station], total: 1 });
    useRadio.setState({ items: [station], total: 1 });

    const first = useRadio.getState().toggleFavorite(station);
    await useRadio.getState().refresh();
    expect(useRadio.getState().items[0]?.favorite).toBe(true);
    const undo = useRadio.getState().toggleFavorite(useRadio.getState().items[0]!);
    expect(useRadio.getState().items[0]?.favorite).toBe(false);
    expect(Service.removeFavorite).not.toHaveBeenCalled();
    add.resolve();
    await Promise.all([first, undo]);
    expect(Service.addFavorite).toHaveBeenCalledExactlyOnceWith("a");
    expect(Service.removeFavorite).toHaveBeenCalledExactlyOnceWith("a");
    expect(useRadio.getState().items[0]?.favorite).toBe(false);
  });

  it("keeps a saved favorite when an older page arrives afterward", async () => {
    const { Service } = await import("./mygo");
    const { useRadio } = await import("./store");
    const station = { stationuuid: "a", favorite: false } as Station;
    const page = deferred<SearchResult>();
    vi.mocked(Service.search).mockReturnValueOnce(page.promise);
    vi.mocked(Service.addFavorite).mockReset().mockResolvedValue(undefined);
    useRadio.setState({ items: [{ stationuuid: "b" } as Station], total: 2, station });

    const more = useRadio.getState().loadMore();
    await useRadio.getState().toggleFavorite(station);
    page.resolve({ items: [station], total: 2 });
    await more;
    expect(useRadio.getState().items[1]?.favorite).toBe(true);
  });

  it.each([false, true])("keeps a favorite toggle made during playback loading (initial favorite: %s)", async (favorite) => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const station = { stationuuid: "a", favorite } as Station;
    const pending = deferred<PlayInfo>();
    vi.mocked(Service.playStation).mockReturnValueOnce(pending.promise);
    vi.mocked(Service.addFavorite).mockReset().mockResolvedValue(undefined);
    vi.mocked(Service.removeFavorite).mockReset().mockResolvedValue(undefined);
    useRadio.setState({ items: [station], total: 1 });

    const play = useRadio.getState().playStation(station);
    expect(Service.playStation).toHaveBeenCalledWith("a");
    await useRadio.getState().toggleFavorite(station);
    pending.resolve({ station, sessionId: 1, candidates: ["https://test/live"] });
    await play;

    const { items, station: playing } = useRadio.getState();
    await useRadio.getState().toggleFavorite(items[0]!);
    expect(Service.addFavorite).toHaveBeenCalledExactlyOnceWith("a");
    expect(Service.removeFavorite).toHaveBeenCalledExactlyOnceWith("a");
    expect(items[0]?.favorite).toBe(!favorite);
    expect(playing?.favorite).toBe(!favorite);
    expect(player.play).toHaveBeenCalledWith(expect.objectContaining({ station: playing }));
    expect(useRadio.getState().station?.favorite).toBe(favorite);
  });

  it.each([
    { favorite: false, hidden: false },
    { favorite: true, hidden: false },
    { favorite: false, hidden: true },
  ])("keeps a saved favorite when playback retry fails ($favorite, hidden: $hidden)", async ({ favorite, hidden }) => {
    const { Service } = await import("./mygo");
    const { useNotifications } = await import("./notifications");
    const { useRadio } = await import("./store");
    const station = { stationuuid: "a", favorite } as Station;
    vi.mocked(Service.playStation)
      .mockRejectedValueOnce(new Error("Playback failed"))
      .mockRejectedValueOnce(new Error("Retry failed"));
    vi.mocked(Service.addFavorite).mockReset().mockResolvedValue(undefined);
    vi.mocked(Service.removeFavorite).mockReset().mockResolvedValue(undefined);
    useRadio.setState({ items: [station], total: 1 });

    await useRadio.getState().playStation(station);
    const retry = useNotifications.getState().notice?.retry;
    expect(retry).toBeDefined();
    await useRadio.getState().toggleFavorite(station);
    if (hidden) useRadio.setState({ items: [], station: { stationuuid: "b" } as Station });
    await retry?.();

    expect(Service.playStation).toHaveBeenCalledTimes(2);
    expect(Service.playStation).toHaveBeenLastCalledWith("a");
    expect(useRadio.getState()).toMatchObject({ playState: "failed", station: { stationuuid: "a", favorite: !favorite } });
    expect(useNotifications.getState().notice?.error).toContain("Retry failed");
  });

  it("keeps a favorite toggle made while restoring the startup selection", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const station = { stationuuid: "last", favorite: false } as Station;
    const pending = deferred<PlayInfo>();
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "last", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 1, syncing: false });
    vi.mocked(Service.getPlayInfo).mockReturnValueOnce(pending.promise);
    vi.mocked(Service.addFavorite).mockReset().mockResolvedValue(undefined);
    vi.mocked(Service.search).mockResolvedValue({ items: [{ ...station, favorite: true }], total: 1 });
    useRadio.setState({ items: [station], total: 1 });

    const init = useRadio.getState().init();
    await vi.waitFor(() => expect(Service.getPlayInfo).toHaveBeenCalledWith("last"));
    await useRadio.getState().toggleFavorite(station);
    pending.resolve({ station, sessionId: 0, candidates: ["https://test/live"] });
    await init;

    const { station: selected } = useRadio.getState();
    expect(selected?.favorite).toBe(true);
    expect(player.arm).toHaveBeenCalledWith(selected, ["https://test/live"]);
  });

  it("flushes pending volume and recovers a value newer than the backend", async () => {
    vi.useFakeTimers();
    const values = new Map<string, string>();
    vi.stubGlobal("localStorage", { setItem: (key: string, value: string) => values.set(key, value), getItem: (key: string) => values.get(key) ?? null });
    const { Service } = await import("./mygo");
    let { useRadio } = await import("./store");
    vi.mocked(Service.setVolume).mockClear();
    useRadio.getState().setVolume(37);
    expect(values.get("radio.volume")).toBe("37");
    expect(Service.setVolume).not.toHaveBeenCalled();
    await useRadio.getState().flushVolume();
    expect(Service.setVolume).toHaveBeenCalledWith(37);
    useRadio.getState().setVolume(42);
    vi.clearAllTimers(); // simulate closing before the debounce fires
    vi.resetModules();
    ({ useRadio } = await import("./store"));
    vi.mocked(Service.getStatus).mockResolvedValue({ volume: 37, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false });
    await useRadio.getState().init();
    expect(useRadio.getState().volume).toBe(42);
    expect(Service.setVolume).toHaveBeenLastCalledWith(42);
  });
});

it.each(["off", "selection", "play"])("restores startup mode %s", async (resume) => {
  vi.resetModules();
  const { Service } = await import("./mygo");
  const { player } = await import("./player");
  const { defaultSettings } = await import("./settings");
  const { useRadio } = await import("./store");
  vi.mocked(Service.getSettings).mockResolvedValue({ ...defaultSettings, resume, playbackAnimations: false });
  vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "favorites", lastStationUUID: "last", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 1, syncing: false });
  const station = { stationuuid: "last", name: "Last" } as Station;
  vi.mocked(Service.getPlayInfo).mockResolvedValue({ station, candidates: ["https://test/stream"], sessionId: 0 });
  const play = vi.fn().mockResolvedValue(undefined);
  useRadio.setState({ playStation: play });
  vi.mocked(player.arm).mockClear();
  await useRadio.getState().init();
  expect(useRadio.getState().source).toBe(resume === "off" ? "all" : "favorites");
  expect(player.arm).toHaveBeenCalledTimes(resume === "selection" ? 1 : 0);
  expect(play).toHaveBeenCalledTimes(resume === "play" ? 1 : 0);
});

it("does not arm an old startup selection after the listener stops", async () => {
  vi.resetModules();
  const { Service } = await import("./mygo");
  const { player } = await import("./player");
  const { defaultSettings } = await import("./settings");
  const { useRadio } = await import("./store");
  vi.mocked(Service.getSettings).mockResolvedValue({ ...defaultSettings, resume: "selection", playbackAnimations: false });
  vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "last", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 1, syncing: false });
  const info = deferred<Awaited<ReturnType<typeof Service.getPlayInfo>>>();
  vi.mocked(Service.getPlayInfo).mockReturnValue(info.promise);
  vi.mocked(player.arm).mockClear();
  const init = useRadio.getState().init();
  await vi.waitFor(() => expect(Service.getPlayInfo).toHaveBeenCalled());
  useRadio.getState().handleUICommand("stop");
  info.resolve({ station: { stationuuid: "last" } as Station, candidates: ["https://test/stream"], sessionId: 0 });
  await init;
  expect(player.arm).not.toHaveBeenCalled();
});

it("stops pending playback at sleep expiry and ignores stale timer events", async () => {
  vi.resetModules();
  const { Service, events } = await import("./mygo");
  const { player } = await import("./player");
  const { useRadio } = await import("./store");
  vi.mocked(Service.getStatus).mockResolvedValue({ volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 1, syncing: false });
  await useRadio.getState().init();
  const timer = vi.mocked(events.sleepTimerChanged.on).mock.calls.at(-1)![0];
  timer({ generation: 3, deadline: Date.now()+60000, expired: false });
  vi.mocked(player.stop).mockClear();
  timer({ generation: 2, deadline: 0, expired: true });
  expect(player.stop).not.toHaveBeenCalled();
  const info = deferred<Awaited<ReturnType<typeof Service.playURL>>>();
  vi.mocked(Service.playURL).mockReturnValue(info.promise);
  vi.mocked(player.play).mockClear();
  const play = useRadio.getState().playURL("https://test/live");
  timer({ generation: 3, deadline: 0, expired: true });
  expect(player.stop).toHaveBeenCalledOnce();
  info.resolve({ sessionId: 11, station: {} as Station, candidates: ["https://test/live"] });
  await play;
  expect(player.play).not.toHaveBeenCalled();
  expect(Service.reportPlaybackState).toHaveBeenLastCalledWith("idle", 11);
});

it("aborts an in-flight search request when a newer search starts", async () => {
  vi.resetModules();
  const { Service } = await import("./mygo");
  const { useRadio } = await import("./store");
  const signals: AbortSignal[] = [];
  let rejectFirst: (reason: unknown) => void = () => {};
  const firstPromise = new Promise<{ total: number; items: Station[] }>((_resolve, reject) => { rejectFirst = reject; });
  const second = deferred<{ total: number; items: Station[] }>();
  const origSearch = Service.search;
  (Service as { search: unknown }).search = Object.assign(
    vi.fn(),
    {
      with({ signal }: { signal?: AbortSignal }) {
        if (signal) signals.push(signal);
        return () => (signals.length === 1 ? firstPromise : second.promise);
      },
    },
  );
  try {
    const p1 = useRadio.getState().refresh();
    expect(signals).toHaveLength(1);
    expect(signals[0]!.aborted).toBe(false);

    const p2 = useRadio.getState().refresh();
    expect(signals).toHaveLength(2);
    expect(signals[0]!.aborted).toBe(true);
    expect(signals[1]!.aborted).toBe(false);

    rejectFirst(new DOMException("aborted", "AbortError"));
    second.resolve({ total: 1, items: [{ stationuuid: "s2", name: "Second FM" } as Station] });
    await Promise.all([p1, p2]);

    expect(useRadio.getState().searchError).toBe("");
    expect(useRadio.getState().items.map((s) => s.stationuuid)).toEqual(["s2"]);
  } finally {
    (Service as { search: unknown }).search = origSearch;
  }
});

describe("podcast progress persistence and playback intent races", () => {
  beforeEach(() => { vi.resetModules(); vi.clearAllMocks(); });
  afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });

  const makePodcastPlayInfo = (id: string, sessionId: number) => ({
    sessionId,
    episode: {
      id,
      feedId: "feed-1",
      title: `Episode ${id}`,
      description: "",
      url: `https://example.test/${id}.mp3`,
      positionMs: 0,
      durationMs: 600_000,
      completed: false,
      sourceOrder: 0,
      feedTitle: "Test Pod",
      feedAuthor: "Host",
      feedImage: "",
      saved: false,
      queued: true,
      inInbox: false,
      offlineAvailable: false,
    },
    showSettings: {
      speed: 1,
      sort: "",
      skipBack: 15,
      skipForward: 30,
      skipIntro: 0,
      skipOutro: 0,
      completionSeconds: 30,
      autoDownload: false,
      autoCleanup: false,
    },
    playUrl: `https://example.test/${id}.mp3`,
    offline: false,
    startMs: 0,
    rate: 1,
    skipBack: 15,
    skipForward: 30,
  });

  it("keeps completed=true on 5s ticks after threshold, and never flushes false or 0 after stop/end", async () => {
    vi.useFakeTimers();
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { useSettings } = await import("./settings");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.podcastPlayEpisode)
      .mockResolvedValueOnce(makePodcastPlayInfo("ep1", 10))
      .mockResolvedValueOnce(makePodcastPlayInfo("ep2", 11))
      .mockResolvedValueOnce(makePodcastPlayInfo("ep2", 12));
    vi.mocked(Service.podcastQueueConsume).mockResolvedValue("ep2");
    vi.mocked(Service.podcastReportProgress).mockResolvedValue(undefined);

    await useRadio.getState().init();
    useSettings.setState((st) => ({ ...st, value: { ...st.value, podcastAutoNext: true } }));

    await useRadio.getState().playPodcastEpisode("ep1", { queueMode: true });
    useRadio.setState({ playState: "playing" });
    vi.mocked(player.currentTimeSec).mockReturnValue(575);
    vi.mocked(player.durationSec).mockReturnValue(600);

    // Threshold triggers completed=true.
    (player as unknown as { onVodCompletionThreshold: (ep: unknown, sid: number) => void })
      .onVodCompletionThreshold(useRadio.getState().episode, 10);
    await vi.advanceTimersByTimeAsync(0);
    expect(Service.podcastReportProgress).toHaveBeenLastCalledWith(10, "ep1", 575_000, 600_000, true, 1);

    // 5s timer after threshold MUST keep completed=true.
    vi.mocked(player.currentTimeSec).mockReturnValue(580);
    await vi.advanceTimersByTimeAsync(5000);
    expect(Service.podcastReportProgress).toHaveBeenLastCalledWith(10, "ep1", 580_000, 600_000, true, 1);

    // Natural end advances to ep2 WITHOUT flushing completed=false on ep1.
    vi.mocked(player.currentTimeSec).mockReturnValue(600);
    vi.mocked(Service.podcastReportProgress).mockClear();
    useRadio.setState({ playState: "idle" });
    (player as unknown as { onVodEnded: (ep: unknown, sid: number) => void })
      .onVodEnded(useRadio.getState().episode, 10);
    await vi.advanceTimersByTimeAsync(0);

    expect(Service.podcastReportProgress).toHaveBeenCalledTimes(1);
    expect(Service.podcastReportProgress).toHaveBeenCalledWith(10, "ep1", 600_000, 600_000, true, 1);
    expect(useRadio.getState().episode?.id).toBe("ep2");

    // Stop ep2 at 123s -> flushes 123s, clears player to 0, keeps episode in idle.
    // Starting ep2 again MUST NOT flush 0 before PodcastPlayEpisode.
    useRadio.setState({ playState: "playing" });
    vi.mocked(player.currentTimeSec).mockReturnValue(123);
    vi.mocked(Service.podcastReportProgress).mockClear();
    useRadio.getState().handleUICommand("stop");
    vi.mocked(player.currentTimeSec).mockReturnValue(0);
    useRadio.setState({ playState: "idle" });
    await vi.advanceTimersByTimeAsync(0);
    expect(Service.podcastReportProgress).toHaveBeenCalledTimes(1);
    expect(Service.podcastReportProgress).toHaveBeenCalledWith(11, "ep2", 123_000, 600_000, false, 1);

    vi.mocked(Service.podcastReportProgress).mockClear();
    await useRadio.getState().playPodcastEpisode("ep2");
    expect(Service.podcastReportProgress).not.toHaveBeenCalled();
    expect(useRadio.getState().sessionId).toBe(12);
  });

  it("protects playSeq during flush await so stop or a newer choice is never hijacked", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");

    const slowFlush = deferred<void>();
    vi.mocked(Service.podcastReportProgress).mockReturnValueOnce(slowFlush.promise).mockResolvedValue(undefined);
    vi.mocked(Service.podcastPlayEpisode)
      .mockResolvedValueOnce(makePodcastPlayInfo("ep1", 20))
      .mockResolvedValueOnce(makePodcastPlayInfo("ep2", 21));
    vi.mocked(Service.playStation).mockResolvedValue({
      sessionId: 22,
      station: { stationuuid: "st1", name: "Radio One", tagsList: [] } as unknown as Station,
      candidates: ["https://radio.test/live.mp3"],
    });

    await useRadio.getState().playPodcastEpisode("ep1");
    useRadio.setState({ playState: "playing" });
    vi.mocked(player.currentTimeSec).mockReturnValue(90);
    vi.mocked(player.durationSec).mockReturnValue(600);
    vi.mocked(player.playVod).mockClear();

    // Start switching to ep2 (blocked awaiting slowFlush of ep1).
    const staleSwitch = useRadio.getState().playPodcastEpisode("ep2");
    // While flush is pending, user clicks Stop!
    useRadio.getState().handleUICommand("stop");
    slowFlush.resolve();
    await staleSwitch;

    expect(Service.podcastPlayEpisode).toHaveBeenCalledTimes(1); // ep2 load never even ran
    expect(player.playVod).not.toHaveBeenCalled();

    // Now test radio switch racing against a newer station choice during flush.
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(makePodcastPlayInfo("ep1", 23));
    await useRadio.getState().playPodcastEpisode("ep1");
    useRadio.setState({ playState: "playing" });
    const slowFlush2 = deferred<void>();
    vi.mocked(Service.podcastReportProgress).mockReturnValueOnce(slowFlush2.promise).mockResolvedValue(undefined);

    const oldRadio = useRadio.getState().playStation({ stationuuid: "st-old", name: "Old", tagsList: [] } as unknown as Station);
    const newRadio = useRadio.getState().playStation({ stationuuid: "st1", name: "Radio One", tagsList: [] } as unknown as Station);
    slowFlush2.resolve();
    await Promise.all([oldRadio, newRadio]);

    expect(Service.playStation).toHaveBeenCalledTimes(1);
    expect(Service.playStation).toHaveBeenCalledWith("st1");
    expect(useRadio.getState().station?.stationuuid).toBe("st1");
  });

  it("cancels auto-next when user stops or switches during queueConsume and keeps timer on failed switch", async () => {
    vi.useFakeTimers();
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { useSettings } = await import("./settings");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.podcastPlayEpisode)
      .mockReset()
      .mockResolvedValueOnce(makePodcastPlayInfo("ep1", 30))
      .mockRejectedValueOnce(new Error("boom"));
    const consumeDeferred = deferred<string>();
    vi.mocked(Service.podcastQueueConsume).mockReturnValueOnce(consumeDeferred.promise);
    vi.mocked(Service.podcastReportProgress).mockResolvedValue(undefined);

    await useRadio.getState().init();
    useSettings.setState((st) => ({ ...st, value: { ...st.value, podcastAutoNext: true } }));

    await useRadio.getState().playPodcastEpisode("ep1", { queueMode: true });
    useRadio.setState({ playState: "playing" });
    vi.mocked(player.currentTimeSec).mockReturnValue(100);
    vi.mocked(player.durationSec).mockReturnValue(600);

    // Attempt switching to ep-bad which fails: original ep1 MUST keep saving periodically.
    await useRadio.getState().playPodcastEpisode("ep-bad");
    vi.mocked(Service.podcastReportProgress).mockClear();
    vi.mocked(player.currentTimeSec).mockReturnValue(105);
    await vi.advanceTimersByTimeAsync(5000);
    expect(Service.podcastReportProgress).toHaveBeenCalledWith(30, "ep1", 105_000, 600_000, false, 1);

    // Trigger onVodEnded; while podcastQueueConsume is pending, user clicks Stop.
    useRadio.setState({ playState: "idle" });
    (player as unknown as { onVodEnded: (ep: unknown, sid: number) => void })
      .onVodEnded(useRadio.getState().episode, 30);
    useRadio.getState().handleUICommand("stop");
    consumeDeferred.resolve("ep3");
    await vi.advanceTimersByTimeAsync(0);

    // ep3 must NOT have been auto-started.
    expect(Service.podcastPlayEpisode).toHaveBeenCalledTimes(2);
    expect(useRadio.getState().episode?.id).toBe("ep1");
  });

  it("lets an already-pending manual station switch win when the old podcast ends mid-load", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { useSettings } = await import("./settings");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    useSettings.setState((st) => ({ ...st, value: { ...st.value, podcastAutoNext: true } }));

    const station = { stationuuid: "manual", name: "Manual FM", tagsList: [] } as unknown as Station;
    const loading = deferred<PlayInfo>();
    vi.mocked(Service.playStation).mockReturnValue(loading.promise);
    vi.mocked(Service.podcastQueueConsume).mockResolvedValue("ep-next");
    vi.mocked(Service.podcastReportProgress).mockResolvedValue(undefined);

    const ep = makePodcastPlayInfo("ep-A", 1).episode;
    useRadio.setState({ mediaKind: "podcast", episode: ep, sessionId: 1, playState: "playing", podcastQueueMode: true });

    const manualSwitch = useRadio.getState().playStation(station);
    await vi.waitFor(() => expect(Service.playStation).toHaveBeenCalledWith("manual"));

    // Old episode finishes while manual station switch is still pending.
    (player as unknown as { onVodEnded: (e: unknown, sid: number) => void }).onVodEnded(ep, 1);
    await new Promise((r) => setTimeout(r, 15));

    loading.resolve({ sessionId: 2, station, candidates: ["https://example.test/live.mp3"] });
    await manualSwitch;
    await new Promise((r) => setTimeout(r, 15));

    expect(Service.podcastPlayEpisode).not.toHaveBeenCalled();
    expect(useRadio.getState().mediaKind).toBe("radio");
    expect(useRadio.getState().station?.stationuuid).toBe("manual");
  });

  it("advances to explicit Play Next episode from standalone playback while respecting sleep/end", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { usePodcast } = await import("./stores/podcast");
    const { useSettings } = await import("./settings");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    useSettings.setState((st) => ({ ...st, value: { ...st.value, podcastAutoNext: true } }));

    const epA = makePodcastPlayInfo("epA", 40);
    const epB = makePodcastPlayInfo("epB", 41);
    vi.mocked(Service.podcastPlayEpisode)
      .mockResolvedValueOnce(epA)
      .mockResolvedValueOnce(epB);
    // Standalone epA is NOT in podcast_queue, so podcastQueueConsume returns ""
    // while podcastListQueue has epB at head from explicit Play Next.
    vi.mocked(Service.podcastQueueConsume).mockResolvedValue("");
    vi.mocked(Service.podcastListQueue).mockResolvedValue([epB.episode]);

    // Play A standalone (queueMode=false), then click Play Next on B.
    await useRadio.getState().playPodcastEpisode("epA");
    useRadio.setState({ playState: "playing" });
    await usePodcast.getState().queueNext("epB", "epA");
    expect(useRadio.getState().podcastExplicitNextIds).toEqual(["epB"]);

    // End A -> advances to B!
    useRadio.setState({ playState: "idle" });
    (player as unknown as { onVodEnded: (e: unknown, sid: number) => void }).onVodEnded(useRadio.getState().episode, 40);
    await vi.waitFor(() => {
      expect(Service.podcastPlayEpisode).toHaveBeenCalledWith("epB", false);
    });
    expect(useRadio.getState().episode?.id).toBe("epB");

    // Now test sleep/end takes priority over explicit Play Next.
    const epC = makePodcastPlayInfo("epC", 42);
    vi.mocked(Service.podcastListQueue).mockResolvedValue([epC.episode]);
    vi.mocked(Service.setSleepTimer).mockResolvedValue({ deadline: 0, mode: "", generation: 2, expired: false });
    useRadio.setState({ playState: "playing", podcastQueueMode: false, sleepTimer: { deadline: 0, mode: "end", generation: 1, expired: false } });
    await usePodcast.getState().queueNext("epC", "epB");
    useRadio.setState({ playState: "idle" });
    (player as unknown as { onVodEnded: (e: unknown, sid: number) => void }).onVodEnded(useRadio.getState().episode, 41);
    await new Promise((r) => setTimeout(r, 15));
    expect(Service.podcastPlayEpisode).toHaveBeenCalledTimes(2);

    // If the explicit Play Next target is removed/cleared and an unrelated episode X is queued,
    // finishing standalone playback MUST NOT advance to unrelated X.
    const epD = makePodcastPlayInfo("epD", 43);
    const epX = makePodcastPlayInfo("epX", 44);
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(epD);
    useRadio.setState({ sleepTimer: { deadline: 0, mode: "", generation: 3, expired: false } });
    await useRadio.getState().playPodcastEpisode("epD");
    useRadio.setState({ playState: "playing" });
    await usePodcast.getState().queueNext("epC", "epD");
    await usePodcast.getState().queueRemove("epC");
    vi.mocked(Service.podcastListQueue).mockResolvedValue([epX.episode]);
    useRadio.setState({ playState: "idle" });
    (player as unknown as { onVodEnded: (e: unknown, sid: number) => void }).onVodEnded(useRadio.getState().episode, 43);
    await new Promise((r) => setTimeout(r, 15));
    expect(Service.podcastPlayEpisode).toHaveBeenCalledTimes(3); // only epA, epB, epD — NOT epX!

    // When standalone epE is ALREADY in the queue ([epX, epE, epF]), Play Next inserts epF
    // right after epE; finishing epE must pick q[idx(epE)+1] (epF) without consuming epX/epE.
    const epE = makePodcastPlayInfo("epE", 45);
    const epF = makePodcastPlayInfo("epF", 46);
    vi.mocked(Service.podcastPlayEpisode)
      .mockResolvedValueOnce(epE)
      .mockResolvedValueOnce(epF);
    vi.mocked(Service.podcastQueueConsume).mockClear();
    await useRadio.getState().playPodcastEpisode("epE");
    useRadio.setState({ playState: "playing" });
    await usePodcast.getState().queueNext("epF", "epE");
    vi.mocked(Service.podcastListQueue).mockResolvedValue([epX.episode, epE.episode, epF.episode]);
    useRadio.setState({ playState: "idle" });
    (player as unknown as { onVodEnded: (e: unknown, sid: number) => void }).onVodEnded(useRadio.getState().episode, 45);
    await vi.waitFor(() => {
      expect(Service.podcastPlayEpisode).toHaveBeenCalledWith("epF", false);
    });
    expect(Service.podcastQueueConsume).not.toHaveBeenCalled();
    expect(useRadio.getState().episode?.id).toBe("epF");
  });

  it("preserves all refreshed download fields across a stale VOD snapshot", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();
    const original = makePodcastPlayInfo("ep-download", 70).episode;
    const current = { ...original, offlineAvailable: true, downloadState: "complete",
      downloadBytes: 100, downloadTotalBytes: 100, downloadSpeed: 0, downloadError: undefined };
    useRadio.setState({ mediaKind: "podcast", episode: current, sessionId: 70 });
    player.onSnapshot!({ mode: "vod", state: "paused", station: null, error: "",
      episode: { ...original, offlineAvailable: false, downloadState: "failed",
        downloadBytes: 10, downloadTotalBytes: 50, downloadSpeed: 5, downloadError: "stale" } });
    expect(useRadio.getState().episode).toEqual(current);
  });

  it("preserves updated saved and completed fields across player.onSnapshot updates", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();

    const staleEp = makePodcastPlayInfo("ep-snap", 70).episode;
    useRadio.setState({ mediaKind: "podcast", episode: staleEp, sessionId: 70, playState: "playing" });

    // Favorite & completion threshold update store episode.
    useRadio.getState().handleUICommand("favorite");
    await vi.waitFor(() => expect(useRadio.getState().episode?.saved).toBe(true));
    (player as unknown as { onVodCompletionThreshold: (e: unknown, sid: number) => void }).onVodCompletionThreshold(staleEp, 70);
    expect(useRadio.getState().episode?.completed).toBe(true);

    // Pause/resume snapshot carrying original staleEp MUST NOT overwrite saved or completed.
    (player as unknown as { onSnapshot: (snap: unknown) => void }).onSnapshot({
      mode: "vod",
      state: "paused",
      episode: staleEp,
      station: null,
      error: "",
    });
    expect(useRadio.getState().episode?.saved).toBe(true);
    expect(useRadio.getState().episode?.completed).toBe(true);
  });

  it("toggles podcast episode saved state repeatedly via native favorite command and restores volume on unmute from 0", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");

    const ep = makePodcastPlayInfo("ep-fav", 50).episode;
    useRadio.setState({ mediaKind: "podcast", episode: ep, sessionId: 50, playState: "playing" });

    // First favorite command saves episode and updates store episode.saved.
    useRadio.getState().handleUICommand("favorite");
    await vi.waitFor(() => expect(useRadio.getState().episode?.saved).toBe(true));
    expect(Service.podcastSaveEpisode).toHaveBeenLastCalledWith("ep-fav", true);

    // Second favorite command unsaves episode.
    useRadio.getState().handleUICommand("favorite");
    await vi.waitFor(() => expect(useRadio.getState().episode?.saved).toBe(false));
    expect(Service.podcastSaveEpisode).toHaveBeenLastCalledWith("ep-fav", false);

    // Dragging volume from 65 -> 0, then clicking unmute restores 65 (not 0).
    useRadio.getState().setVolume(65);
    useRadio.getState().setVolume(0);
    expect(useRadio.getState().volume).toBe(0);
    expect(useRadio.getState().muted).toBe(true);
    useRadio.getState().toggleMute();
    expect(useRadio.getState().muted).toBe(false);
    expect(useRadio.getState().volume).toBe(65);
    expect(player.setVolume).toHaveBeenLastCalledWith(65);
    expect(player.setMuted).toHaveBeenLastCalledWith(false);
  });

  it("replays from a skip after completion only once, without overwriting the finished session", async () => {
    vi.useFakeTimers();
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();

    const { episode } = makePodcastPlayInfo("ep-ended", 70);
    vi.mocked(Service.podcastPlayEpisodeAt).mockImplementationOnce(async (id, startMs) => ({
      ...makePodcastPlayInfo(id, 71), startMs,
    }));
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(makePodcastPlayInfo(episode.id, 72));
    useRadio.setState({ mediaKind: "podcast", episode, sessionId: 70, playState: "idle" });
    vi.mocked(player.durationSec).mockReturnValue(600);
    player.onVodEnded!(episode, 70);
    let position = 600;
    vi.mocked(player.currentTimeSec).mockImplementation(() => position);
    vi.mocked(player.skipBy).mockImplementationOnce((delta) => { position += delta; });
    useRadio.getState().skipPodcast(-15);
    useRadio.getState().togglePlay();
    await vi.advanceTimersByTimeAsync(0);
    expect(Service.podcastReportProgress).toHaveBeenCalledExactlyOnceWith(70, episode.id, 600_000, 600_000, true, 1);
    expect(Service.podcastPlayEpisodeAt).toHaveBeenCalledExactlyOnceWith(episode.id, 585_000);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 71, startMs: 585_000 }));

    position = 600;
    player.onVodEnded!(episode, 71);
    useRadio.getState().togglePlay();
    await vi.advanceTimersByTimeAsync(0);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 72, startMs: 0 }));
  });

  it("preserves explicit seek while armed/ready for same-episode play without reporting session 0, and ignores it for fromStart or another episode", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");

    const ep1 = makePodcastPlayInfo("ep-ready", 60);
    const ep2 = makePodcastPlayInfo("ep-other", 61);
    vi.mocked(Service.podcastPlayEpisodeAt)
      .mockReset()
      .mockImplementationOnce(async (id, startMs) => ({ ...makePodcastPlayInfo(id, 60), startMs }));
    vi.mocked(Service.podcastPlayEpisode)
      .mockReset()
      .mockResolvedValueOnce(ep1)
      .mockResolvedValueOnce(ep2);
    vi.mocked(Service.podcastReportProgress).mockClear();

    // Armed/ready state (e.g. startup resume="selection").
    useRadio.setState({ mediaKind: "podcast", episode: ep1.episode, sessionId: 0, playState: "ready" });
    vi.mocked(player.currentTimeSec).mockReturnValue(1.2);
    useRadio.getState().seekPodcast(1.2);
    expect(Service.podcastReportProgress).not.toHaveBeenCalled();

    // Pressing play on the same armed episode syncs the seeked start to backend & player.
    await useRadio.getState().playPodcastEpisode("ep-ready");
    expect(Service.podcastPlayEpisodeAt).toHaveBeenCalledExactlyOnceWith("ep-ready", 1200);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ startMs: 1200 }));

    // Re-arm and seek, then explicitly play from start -> ignores ready seek.
    useRadio.setState({ mediaKind: "podcast", episode: ep1.episode, sessionId: 0, playState: "ready" });
    vi.mocked(player.currentTimeSec).mockReturnValue(55);
    useRadio.getState().seekPodcast(55);
    await useRadio.getState().playPodcastEpisode("ep-ready", { fromStart: true });
    expect(Service.podcastPlayEpisode).toHaveBeenCalledWith("ep-ready", true);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ startMs: 0 }));

    // Re-arm and seek on ep1, then play ep2 -> ignores ep1's ready seek.
    useRadio.setState({ mediaKind: "podcast", episode: ep1.episode, sessionId: 0, playState: "ready" });
    vi.mocked(player.currentTimeSec).mockReturnValue(88);
    useRadio.getState().seekPodcast(88);
    await useRadio.getState().playPodcastEpisode("ep-other");
    expect(Service.podcastPlayEpisode).toHaveBeenLastCalledWith("ep-other", false);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ startMs: 0 }));
  });

  it("clears pending EOF seek on skip/scrub back to end, explicit mark, or Stop, and handles in-flight seek without leaking", async () => {
    const { Service, events } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { useNotifications } = await import("./notifications");
    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio", lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    await useRadio.getState().init();

    const { episode } = makePodcastPlayInfo("ep-edge", 90);
    const durSec = 600.4;
    let position = durSec;
    vi.mocked(player.durationSec).mockImplementation(() => durSec);
    vi.mocked(player.currentTimeSec).mockImplementation(() => position);
    vi.mocked(player.skipBy).mockImplementation((delta) => {
      position = Math.min(durSec, Math.max(0, position + delta));
    });
    vi.mocked(player.seek).mockImplementation((sec) => {
      position = Math.min(durSec, Math.max(0, sec));
    });

    // 1. -15s then +15s back to fractional EOF restores normal replay.
    useRadio.setState({ mediaKind: "podcast", episode, sessionId: 90, playState: "idle" });
    player.onVodEnded!(episode, 90);
    useRadio.getState().skipPodcast(-15);
    useRadio.getState().skipPodcast(15);
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(makePodcastPlayInfo(episode.id, 91));
    await useRadio.getState().playPodcastEpisode(episode.id);
    expect(Service.podcastPlayEpisodeAt).not.toHaveBeenCalled();
    expect(Service.podcastPlayEpisode).toHaveBeenLastCalledWith(episode.id, false);

    // 2. Scrubbing back and then all the way to fractional EOF (600.4s) restores normal replay.
    useRadio.setState({ playState: "idle" });
    player.onVodEnded!(episode, 91);
    useRadio.getState().seekPodcast(585);
    useRadio.getState().seekPodcast(durSec);
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(makePodcastPlayInfo(episode.id, 92));
    await useRadio.getState().playPodcastEpisode(episode.id);
    expect(Service.podcastPlayEpisodeAt).not.toHaveBeenCalled();

    // 3. In-flight seek during start RPC honors the latest seek and does not leak to the next EOF.
    useRadio.setState({ playState: "idle" });
    player.onVodEnded!(episode, 92);
    position = durSec;
    useRadio.getState().skipPodcast(-15); // 585.4s
    const inflight = deferred<ReturnType<typeof makePodcastPlayInfo>>();
    vi.mocked(Service.podcastPlayEpisodeAt).mockReturnValueOnce(inflight.promise);
    const playPromise = useRadio.getState().playPodcastEpisode(episode.id);
    useRadio.getState().skipPodcast(-15); // 570.4s while RPC is in flight
    inflight.resolve({ ...makePodcastPlayInfo(episode.id, 93), startMs: 585_400 });
    await playPromise;
    expect(Service.podcastPlayEpisodeAt).toHaveBeenLastCalledWith(episode.id, 585_400);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 93, startMs: 570_400 }));

    position = durSec;
    useRadio.setState({ playState: "idle" });
    player.onVodEnded!(episode, 93);
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(makePodcastPlayInfo(episode.id, 94));
    await useRadio.getState().playPodcastEpisode(episode.id);
    expect(Service.podcastPlayEpisodeAt).toHaveBeenCalledTimes(1);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 94, startMs: 0 }));

    // 4. Failed start restores pending seek for retry without deep-link toast, and newer seek supersedes it.
    useRadio.setState({ playState: "idle" });
    player.onVodEnded!(episode, 94);
    position = durSec;
    useRadio.getState().skipPodcast(-15); // 585.4s
    vi.mocked(Service.podcastPlayEpisodeAt).mockRejectedValueOnce(new Error("busy"));
    await useRadio.getState().playPodcastEpisode(episode.id);
    const retryAfterFail = useNotifications.getState().notice?.retry;
    expect(retryAfterFail).toBeTypeOf("function");

    useNotifications.setState({ notice: null });
    vi.mocked(Service.podcastPlayEpisodeAt).mockResolvedValueOnce({
      ...makePodcastPlayInfo(episode.id, 95),
      startMs: 585_400,
      previousPositionMs: 600_400,
    });
    await retryAfterFail!();
    expect(Service.podcastPlayEpisodeAt).toHaveBeenLastCalledWith(episode.id, 585_400);
    expect(useNotifications.getState().notice).toBeNull();

    // Failure followed by a newer seek before retry uses the newer position.
    useRadio.setState({ playState: "idle" });
    player.onVodEnded!(episode, 95);
    position = durSec;
    useRadio.getState().skipPodcast(-15);
    vi.mocked(Service.podcastPlayEpisodeAt).mockRejectedValueOnce(new Error("busy-2"));
    await useRadio.getState().playPodcastEpisode(episode.id);
    const retryAfterFail2 = useNotifications.getState().notice?.retry;
    useRadio.getState().seekPodcast(500);
    vi.mocked(Service.podcastPlayEpisodeAt).mockResolvedValueOnce({
      ...makePodcastPlayInfo(episode.id, 96),
      startMs: 500_000,
    });
    await retryAfterFail2!();
    expect(Service.podcastPlayEpisodeAt).toHaveBeenLastCalledWith(episode.id, 500_000);

    // 5. Explicit mark unplayed clears pending seek for that episode.
    const onMarked = vi.mocked(events.podcastEpisodesMarked.on).mock.calls.at(-1)?.[0];
    expect(onMarked).toBeTypeOf("function");
    useRadio.setState({ playState: "idle" });
    player.onVodEnded!(episode, 96);
    position = durSec;
    useRadio.getState().skipPodcast(-15);
    onMarked!({ episodeIds: ["unrelated-ep"], played: false });
    onMarked!({ episodeIds: [episode.id], played: false });
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce(makePodcastPlayInfo(episode.id, 97));
    await useRadio.getState().playPodcastEpisode(episode.id);
    expect(Service.podcastPlayEpisode).toHaveBeenLastCalledWith(episode.id, false);

    // 6. Manual Stop clears VOD duration; skipping while stopped must not override saved progress with 0.
    useRadio.setState({ playState: "playing", sessionId: 97 });
    useRadio.getState().handleUICommand("stop");
    vi.mocked(player.durationSec).mockReturnValue(0);
    vi.mocked(player.currentTimeSec).mockReturnValue(0);
    useRadio.getState().skipPodcast(-15);
    vi.mocked(Service.podcastPlayEpisode).mockResolvedValueOnce({
      ...makePodcastPlayInfo(episode.id, 98),
      startMs: 240_000,
    });
    await useRadio.getState().playPodcastEpisode(episode.id);
    expect(Service.podcastPlayEpisode).toHaveBeenLastCalledWith(episode.id, false);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 98, startMs: 240_000 }));
  });

  it("honors seek in failed state and avoids false deep-link toast when transient episode resolves after EOF skip", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { useNotifications } = await import("./notifications");

    const { episode } = makePodcastPlayInfo("ep-failed", 101);
    useRadio.setState({ mediaKind: "podcast", episode, sessionId: 101, playState: "failed" });
    vi.mocked(player.durationSec).mockReturnValue(600);
    vi.mocked(player.currentTimeSec).mockReturnValue(300);
    useRadio.getState().seekPodcast(300);
    vi.mocked(Service.podcastPlayEpisodeAt).mockResolvedValueOnce({
      ...makePodcastPlayInfo(episode.id, 102),
      startMs: 300_000,
    });
    useRadio.getState().togglePlay();
    await Promise.resolve();
    expect(Service.podcastPlayEpisodeAt).toHaveBeenCalledExactlyOnceWith(episode.id, 300_000);
    expect(player.playVod).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 102, startMs: 300_000 }));

    // Deep-link transient episode subscribed mid-play: replaying after EOF skip must not show deepLinkStartedAt toast.
    useNotifications.setState({ notice: null });
    const req = {
      title: "Deep Link Preview",
      feedTitle: "Show",
      url: "https://example.test/dl.mp3",
      startAtMs: 120_000,
    };
    vi.mocked(Service.podcastPlayTransient).mockResolvedValueOnce({
      ...makePodcastPlayInfo("ephemeral:dl", 103),
      ephemeral: true,
      startMs: 120_000,
    });
    await useRadio.getState().playTransientPodcastEpisode(req);

    useRadio.setState({ playState: "idle" });
    vi.mocked(player.durationSec).mockReturnValue(600);
    vi.mocked(player.currentTimeSec).mockReturnValue(585);
    useRadio.getState().skipPodcast(-15);
    vi.mocked(Service.podcastPlayTransient).mockResolvedValueOnce({
      ...makePodcastPlayInfo("local-sub-ep", 104),
      ephemeral: false,
      startMs: 585_000,
      previousPositionMs: 120_000,
    });
    useRadio.getState().togglePlay();
    await Promise.resolve();
    expect(Service.podcastPlayTransient).toHaveBeenLastCalledWith({ ...req, startAtMs: 585_000 });
    expect(useNotifications.getState().notice).toBeNull();
  });

  it("plays transient podcast episodes without saving, subtitle auto-load, or queue auto-next, and replays from idle", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { useSettings } = await import("./settings");
    const { usePodcast } = await import("./stores/podcast");

    const loadTranscriptSpy = vi.spyOn(usePodcast.getState(), "loadTranscript").mockResolvedValue();
    useSettings.setState((s) => ({ value: { ...s.value, subtitleShowBar: true, podcastAutoNext: true } }));

    const transientInfo = {
      ...makePodcastPlayInfo("ephemeral:abc123", 81),
      ephemeral: true,
      subscriptionUrl: "https://example.test/show.xml",
    };
    const req = {
      title: "Preview Episode",
      feedTitle: "Preview Show",
      url: "https://example.test/preview.mp3",
      subscriptionUrl: "https://example.test/show.xml",
    };
    vi.mocked(Service.podcastPlayTransient).mockResolvedValue(transientInfo);
    vi.mocked(Service.podcastSaveEpisode).mockClear();
    vi.mocked(Service.podcastQueueConsume).mockClear();

    await useRadio.getState().playTransientPodcastEpisode(req);
    expect(useRadio.getState().mediaKind).toBe("podcast");
    expect(useRadio.getState().podcastEphemeral).toBe(true);
    expect(useRadio.getState().podcastSubscriptionUrl).toBe("https://example.test/show.xml");
    expect(useRadio.getState().podcastQueueMode).toBe(false);
    expect(loadTranscriptSpy).not.toHaveBeenCalled();

    // Favorite shortcut is ignored for ephemeral playback.
    useRadio.getState().handleUICommand("favorite");
    expect(Service.podcastSaveEpisode).not.toHaveBeenCalled();

    // Replaying from idle re-invokes podcastPlayTransient instead of podcastPlayEpisode.
    vi.mocked(Service.podcastPlayEpisode).mockClear();
    useRadio.setState({ playState: "idle" });
    vi.mocked(player.durationSec).mockReturnValue(600);
    vi.mocked(player.currentTimeSec).mockReturnValue(585);
    useRadio.getState().skipPodcast(-15);
    useRadio.getState().togglePlay();
    await Promise.resolve();
    expect(Service.podcastPlayTransient).toHaveBeenCalledTimes(2);
    expect(Service.podcastPlayTransient).toHaveBeenLastCalledWith({ ...req, startAtMs: 585_000 });
    expect(useRadio.getState().podcastTransientRequest).toEqual(req);
    expect(Service.podcastPlayEpisode).not.toHaveBeenCalled();

    // When backend resolves a subscribed local episode (ephemeral: false), podcastEphemeral clears.
    vi.mocked(Service.podcastPlayTransient).mockResolvedValueOnce({
      ...makePodcastPlayInfo("local-ep-1", 82),
      ephemeral: false,
    });
    await useRadio.getState().playTransientPodcastEpisode(req);
    expect(useRadio.getState().podcastEphemeral).toBe(false);
    expect(useRadio.getState().episode?.id).toBe("local-ep-1");
  });

  it("with init() subscriptions active, preserves live station A on pre-handoff failure, rolls back failed start without clobbering newer sessions, and honors pause during exitLiveSubtitles", async () => {
    const { Service, events } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { defaultSettings, useSettings } = await import("./settings");
    const { EMPTY_LIVE_STATE, useLiveSubtitles } = await import("./stores/liveSubtitles");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80,
      lastSource: "all",
      lastStationUUID: "",
      lastMediaKind: "radio",
      lastEpisodeId: "",
      podcastSpeed: 1,
      lastSyncAt: 0,
      catalogSize: 0,
      syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    vi.mocked(Service.getSettings).mockResolvedValue({
      ...defaultSettings,
      liveSubtitleEnabled: true,
      subtitleShowBar: true,
    });
    vi.mocked(Service.updateSettings).mockImplementation(async (patch) => ({
      ...useSettings.getState().value,
      ...patch,
    }));

    await useRadio.getState().init();
    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });

    const stationA = { stationuuid: "st-a", name: "Station A", url: "https://example.test/a.mp3" } as Station;
    const stationB = { stationuuid: "st-b", name: "Station B", url: "https://example.test/b.mp3" } as Station;
    const onLiveState = vi.mocked(events.liveSubtitleState.on).mock.calls[0]![0];

    // Boot station A into playing live-subtitle session 8.
    vi.mocked(Service.playStation).mockResolvedValueOnce({
      sessionId: 8,
      station: stationA,
      candidates: [stationA.url],
    } as PlayInfo);
    vi.mocked(Service.startLiveSubtitlePlayback).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, revision: 1, sessionId: 8, stationUuid: "st-a", active: true, state: "connecting" },
      cues: [],
      translations: {},
    });
    await useRadio.getState().playStation(stationA);
    onLiveState({ ...EMPTY_LIVE_STATE, revision: 2, sessionId: 8, stationUuid: "st-a", active: true, state: "playing" });
    expect(useRadio.getState().playState).toBe("playing");
    expect(useRadio.getState().sessionId).toBe(8);

    // 1. Pre-handoff failure when switching to B must preserve station A session 8 playing.
    vi.mocked(Service.playStation).mockRejectedValueOnce(new Error("radio:noPlayableURL"));
    await useRadio.getState().playStation(stationB);
    expect(useRadio.getState().station?.stationuuid).toBe("st-a");
    expect(useRadio.getState().sessionId).toBe(8);
    expect(useRadio.getState().playState).toBe("playing");
    expect(useLiveSubtitles.getState().state.sessionId).toBe(8);
    expect(useLiveSubtitles.getState().state.active).toBe(true);

    // 2. Post-handoff startLiveSubtitlePlayback rejection must roll back both stores out of connecting.
    vi.mocked(Service.playURL).mockResolvedValueOnce({
      sessionId: 9,
      station: { ...stationB, stationuuid: "", name: "example.test" },
      candidates: [stationB.url],
    } as PlayInfo);
    vi.mocked(Service.startLiveSubtitlePlayback).mockRejectedValueOnce(new Error("radio:staleSession"));
    await expect(useRadio.getState().playURL(stationB.url)).rejects.toThrow("radio:staleSession");
    expect(useLiveSubtitles.getState().state.active).toBe(false);
    expect(useLiveSubtitles.getState().state.state).toBe("failed");
    expect(useRadio.getState().playState).toBe("failed");
    expect(useRadio.getState().sessionId).toBe(0);

    // Stale start rejection must NOT roll back a newer session 10.
    let rejectStale!: (err: Error) => void;
    vi.mocked(Service.startLiveSubtitlePlayback)
      .mockImplementationOnce(() => new Promise((_, reject) => { rejectStale = reject; }))
      .mockResolvedValueOnce({
        state: { ...EMPTY_LIVE_STATE, revision: 1, sessionId: 10, stationUuid: "st-a", active: true, state: "playing" },
        cues: [],
        translations: {},
      });
    vi.mocked(Service.playStation)
      .mockResolvedValueOnce({ sessionId: 9, station: stationB, candidates: [stationB.url] } as PlayInfo)
      .mockResolvedValueOnce({ sessionId: 10, station: stationA, candidates: [stationA.url] } as PlayInfo);
    const stalePlay = useRadio.getState().playStation(stationB);
    await vi.waitFor(() => expect(rejectStale).toBeTypeOf("function"));
    await useRadio.getState().playStation(stationA);
    rejectStale(new Error("radio:staleSession"));
    await stalePlay;
    expect(useLiveSubtitles.getState().state.sessionId).toBe(10);
    expect(useLiveSubtitles.getState().state.active).toBe(true);
    expect(useRadio.getState().sessionId).toBe(10);
    expect(useRadio.getState().playState).toBe("playing");

    // 3. Pause command arriving while exitLiveSubtitles awaits stopLiveSubtitlePlayback must prevent WebView play.
    const stopGate = deferred<void>();
    vi.mocked(Service.stopLiveSubtitlePlayback).mockReturnValueOnce(stopGate.promise);
    vi.mocked(player.play).mockClear();
    const exitP = useRadio.getState().exitLiveSubtitles();
    await vi.waitFor(() => expect(Service.stopLiveSubtitlePlayback).toHaveBeenCalledWith(10));
    useRadio.getState().handleUICommand("pause");
    expect(useRadio.getState().playState).toBe("paused");
    stopGate.resolve();
    await exitP;
    expect(useRadio.getState().playState).toBe("paused");
    expect(player.play).not.toHaveBeenCalled();

    // 4. Pause command arriving during exitLiveSubtitles's FIRST await (updateSettings)
    // with a delayed toggleLiveSubtitlePause reply must also prevent WebView play.
    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    vi.mocked(Service.playStation).mockResolvedValueOnce({
      sessionId: 11,
      station: stationA,
      candidates: [stationA.url],
    } as PlayInfo);
    vi.mocked(Service.startLiveSubtitlePlayback).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, revision: 1, sessionId: 11, stationUuid: "st-a", active: true, state: "playing" },
      cues: [],
      translations: {},
    });
    await useRadio.getState().playStation(stationA);
    expect(useRadio.getState().playState).toBe("playing");

    const settingsGate = deferred<typeof defaultSettings>();
    const pauseReplyGate = deferred<typeof EMPTY_LIVE_STATE>();
    vi.mocked(Service.updateSettings).mockReturnValueOnce(settingsGate.promise);
    vi.mocked(Service.toggleLiveSubtitlePause).mockReturnValueOnce(pauseReplyGate.promise);
    vi.mocked(Service.stopLiveSubtitlePlayback).mockResolvedValueOnce(undefined);
    vi.mocked(player.play).mockClear();

    const exitFirstAwait = useRadio.getState().exitLiveSubtitles();
    useRadio.getState().handleUICommand("pause");
    expect(useRadio.getState().playState).toBe("paused");

    // Settings and stop resolve BEFORE toggleLiveSubtitlePause replies.
    settingsGate.resolve({ ...defaultSettings, liveSubtitleEnabled: false, subtitleShowBar: true });
    await exitFirstAwait;
    expect(useRadio.getState().playState).toBe("paused");
    expect(player.play).not.toHaveBeenCalled();

    // Late toggleLiveSubtitlePause reply is blocked by clearLocal().
    pauseReplyGate.resolve({
      ...EMPTY_LIVE_STATE,
      revision: 2,
      sessionId: 11,
      stationUuid: "st-a",
      active: true,
      state: "paused",
    });
    await Promise.resolve();
    expect(useLiveSubtitles.getState().state.active).toBe(false);

    // 5. Idle handleUICommand("stop") must NOT emit a spurious stopLiveSubtitlePlayback(0).
    vi.mocked(Service.stopLiveSubtitlePlayback).mockClear();
    useLiveSubtitles.setState({ state: EMPTY_LIVE_STATE, expectedSessionId: 0, blockedSessionId: 0 });
    useRadio.setState({ playState: "idle", sessionId: 0 });
    useRadio.getState().handleUICommand("stop");
    expect(Service.stopLiveSubtitlePlayback).not.toHaveBeenCalled();

    // 6. Explicit pause -> play during exitLiveSubtitles updateSettings must win
    // over a late paused event from the earlier pause command.
    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    vi.mocked(Service.playStation)
      .mockResolvedValueOnce({ sessionId: 12, station: stationA, candidates: [stationA.url] } as PlayInfo)
      .mockResolvedValueOnce({ sessionId: 13, station: stationA, candidates: [stationA.url] } as PlayInfo);
    vi.mocked(Service.startLiveSubtitlePlayback).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, revision: 2, sessionId: 12, stationUuid: "st-a", active: true, state: "playing" },
      cues: [],
      translations: {},
    });
    await useRadio.getState().playStation(stationA);
    expect(useRadio.getState().playState).toBe("playing");

    const settingsGate2 = deferred<typeof defaultSettings>();
    const pauseReply1 = deferred<typeof EMPTY_LIVE_STATE>();
    const resumeReply2 = deferred<typeof EMPTY_LIVE_STATE>();
    vi.mocked(Service.updateSettings).mockReturnValueOnce(settingsGate2.promise);
    vi.mocked(Service.toggleLiveSubtitlePause)
      .mockReturnValueOnce(pauseReply1.promise)
      .mockReturnValueOnce(resumeReply2.promise);
    vi.mocked(Service.stopLiveSubtitlePlayback).mockResolvedValueOnce(undefined);
    vi.mocked(player.play).mockClear();

    const exitResumeP = useRadio.getState().exitLiveSubtitles();
    useRadio.getState().handleUICommand("pause");
    useRadio.getState().handleUICommand("play");
    // Late paused event from the first pause arrives after the user already pressed play.
    onLiveState({
      ...EMPTY_LIVE_STATE,
      revision: 3,
      sessionId: 12,
      stationUuid: "st-a",
      active: true,
      state: "paused",
    });
    expect(useRadio.getState().playState).toBe("paused");

    settingsGate2.resolve({ ...defaultSettings, liveSubtitleEnabled: false, subtitleShowBar: true });
    await exitResumeP;
    expect(player.play).toHaveBeenCalledTimes(1);
    pauseReply1.resolve({ ...EMPTY_LIVE_STATE, revision: 3, sessionId: 12, active: true, state: "paused" });
    resumeReply2.resolve({ ...EMPTY_LIVE_STATE, revision: 4, sessionId: 12, active: true, state: "playing" });

    // 7. Explicit pause -> play -> late paused rev 3 -> explicit pause during exitLiveSubtitles
    // must honor the final explicit pause and NOT call player.play.
    useSettings.setState({
      value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
      ready: true,
    });
    vi.mocked(Service.playStation).mockResolvedValueOnce({
      sessionId: 14,
      station: stationA,
      candidates: [stationA.url],
    } as PlayInfo);
    vi.mocked(Service.startLiveSubtitlePlayback).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, revision: 2, sessionId: 14, stationUuid: "st-a", active: true, state: "playing" },
      cues: [],
      translations: {},
    });
    await useRadio.getState().playStation(stationA);
    expect(useRadio.getState().playState).toBe("playing");

    const settingsGate3 = deferred<typeof defaultSettings>();
    vi.mocked(Service.updateSettings).mockReturnValueOnce(settingsGate3.promise);
    vi.mocked(Service.toggleLiveSubtitlePause).mockReturnValue(deferred<typeof EMPTY_LIVE_STATE>().promise);
    vi.mocked(Service.stopLiveSubtitlePlayback).mockResolvedValueOnce(undefined);
    vi.mocked(player.play).mockClear();

    const exitFinalPauseP = useRadio.getState().exitLiveSubtitles();
    useRadio.getState().handleUICommand("pause");
    useRadio.getState().handleUICommand("play");
    onLiveState({
      ...EMPTY_LIVE_STATE,
      revision: 3,
      sessionId: 14,
      stationUuid: "st-a",
      active: true,
      state: "paused",
    });
    expect(useRadio.getState().playState).toBe("paused");
    useRadio.getState().handleUICommand("pause");

    settingsGate3.resolve({ ...defaultSettings, liveSubtitleEnabled: false, subtitleShowBar: true });
    await exitFinalPauseP;
    expect(useRadio.getState().playState).toBe("paused");
    expect(player.play).not.toHaveBeenCalled();

    // 8. Pause initiated BEFORE exitLiveSubtitles whose paused event arrives while
    // updateSettings is pending: subsequent "play" or "toggle" must resume via WebView.
    for (const [idx, resumeCmd] of (["play", "toggle"] as const).entries()) {
      const liveSid = 15 + idx * 2;
      const webSid = liveSid + 1;
      useSettings.setState({
        value: { ...defaultSettings, liveSubtitleEnabled: true, subtitleShowBar: true },
        ready: true,
      });
      vi.mocked(Service.playStation)
        .mockResolvedValueOnce({ sessionId: liveSid, station: stationA, candidates: [stationA.url] } as PlayInfo)
        .mockResolvedValueOnce({ sessionId: webSid, station: stationA, candidates: [stationA.url] } as PlayInfo);
      vi.mocked(Service.startLiveSubtitlePlayback).mockResolvedValueOnce({
        state: { ...EMPTY_LIVE_STATE, revision: 2, sessionId: liveSid, stationUuid: "st-a", active: true, state: "playing" },
        cues: [],
        translations: {},
      });
      await useRadio.getState().playStation(stationA);
      expect(useRadio.getState().playState).toBe("playing");

      const settingsGatePre = deferred<typeof defaultSettings>();
      vi.mocked(Service.toggleLiveSubtitlePause).mockReturnValue(deferred<typeof EMPTY_LIVE_STATE>().promise);
      vi.mocked(Service.updateSettings).mockReturnValueOnce(settingsGatePre.promise);
      vi.mocked(Service.stopLiveSubtitlePlayback).mockResolvedValueOnce(undefined);
      vi.mocked(player.play).mockClear();

      // Pause BEFORE exitLiveSubtitles while toggleLiveSubtitlePause stays pending.
      useRadio.getState().handleUICommand("pause");
      const exitPreP = useRadio.getState().exitLiveSubtitles();

      // Paused event from pre-exit pause arrives while updateSettings is pending.
      onLiveState({
        ...EMPTY_LIVE_STATE,
        revision: 3,
        sessionId: liveSid,
        stationUuid: "st-a",
        active: true,
        state: "paused",
      });
      expect(useRadio.getState().playState).toBe("paused");

      // User resumes via "play" or "toggle", then settings & stop settle.
      useRadio.getState().handleUICommand(resumeCmd);
      settingsGatePre.resolve({ ...defaultSettings, liveSubtitleEnabled: false, subtitleShowBar: true });
      await exitPreP;
      expect(player.play).toHaveBeenCalledTimes(1);
    }
  });

  it("falls back cleanly to WebView playback when pure timeshift reports missing FFmpeg without disabling the global setting", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { defaultSettings, useSettings } = await import("./settings");
    const { EMPTY_LIVE_STATE, useLiveSubtitles } = await import("./stores/liveSubtitles");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80,
      lastSource: "all",
      lastStationUUID: "",
      lastMediaKind: "radio",
      lastEpisodeId: "",
      podcastSpeed: 1,
      lastSyncAt: 0,
      catalogSize: 0,
      syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    vi.mocked(Service.getSettings).mockResolvedValue({
      ...defaultSettings,
      timeshiftEnabled: true,
      liveSubtitleEnabled: false,
    });

    await useRadio.getState().init();
    const hlsStation = { stationuuid: "st-hls", name: "HLS Radio", url: "https://example.test/live.m3u8", url_resolved: "https://example.test/live.m3u8", homepage: "", favicon: "", country: "", countrycode: "", state: "", language: "", languagecodes: "", tags: "", tagsList: [] as string[], codec: "AAC", bitrate: 128, hls: 1, votes: 0, clickcount: 0, favorite: false, custom: false, inactive: false };
    useSettings.setState({ value: { ...defaultSettings, timeshiftEnabled: true, liveSubtitleEnabled: false }, ready: true });
    vi.mocked(Service.playStation).mockResolvedValueOnce({ sessionId: 88, station: hlsStation, candidates: [hlsStation.url] });
    vi.mocked(Service.startLiveTimeshiftPlayback).mockResolvedValueOnce({
      state: {
        ...EMPTY_LIVE_STATE,
        revision: 1,
        sessionId: 88,
        stationUuid: "st-hls",
        stationName: "HLS Radio",
        active: true,
        asrEnabled: false,
        timeshiftEnabled: true,
        state: "connecting",
        targetDelayMs: 2000,
      },
      cues: [],
      translations: {},
    });

    await useRadio.getState().playStation(hlsStation);
    expect(player.play).not.toHaveBeenCalled();

    useLiveSubtitles.getState().applyStateEvent({
      ...EMPTY_LIVE_STATE,
      revision: 2,
      sessionId: 88,
      stationUuid: "st-hls",
      stationName: "HLS Radio",
      active: false,
      asrEnabled: false,
      timeshiftEnabled: false,
      state: "failed",
      error: "radio:timeshiftRequiresFfmpeg",
    });

    expect(player.play).toHaveBeenCalledTimes(1);
    expect(useSettings.getState().value.timeshiftEnabled).toBe(true);
    expect(useRadio.getState().playState).toBe("connecting");
  });

  it("performs two-phase paused takeover without dual audio and blocks Zen Mode during pure timeshift", async () => {
    const { Service } = await import("./mygo");
    const { player } = await import("./player");
    const { useRadio } = await import("./store");
    const { defaultSettings, useSettings } = await import("./settings");
    const { EMPTY_LIVE_STATE } = await import("./stores/liveSubtitles");

    vi.mocked(Service.getStatus).mockResolvedValue({
      volume: 80, lastSource: "all", lastStationUUID: "", lastMediaKind: "radio",
      lastEpisodeId: "", podcastSpeed: 1, lastSyncAt: 0, catalogSize: 0, syncing: false,
    });
    vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
    vi.mocked(Service.reportPlaybackState).mockResolvedValue(undefined);
    vi.mocked(Service.getSettings).mockResolvedValue({ ...defaultSettings, timeshiftEnabled: false, liveSubtitleEnabled: false });

    await useRadio.getState().init();
    const st = { stationuuid: "st-rec", name: "Rec Radio", url: "https://example.test/live.mp3", url_resolved: "https://example.test/live.mp3", homepage: "", favicon: "", country: "", countrycode: "", state: "", language: "", languagecodes: "", tags: "", tagsList: [] as string[], codec: "MP3", bitrate: 128, hls: 0, votes: 0, clickcount: 0, favorite: false, custom: false, inactive: false };
    useRadio.setState({ mediaKind: "radio", station: st, sessionId: 91, sourceId: 0, playState: "playing" });
    useSettings.setState({ value: { ...defaultSettings, timeshiftEnabled: false, liveSubtitleEnabled: false }, ready: true });

    const callOrder: string[] = [];
    vi.mocked(player.stop).mockImplementation(() => { callOrder.push("webview-stop"); });
    // User pauses DURING the pre-warm wait: confirmLiveTakeover must receive LIVE paused=true + takeoverRunId!
    vi.mocked(Service.startRadioRecording).mockImplementationOnce(async () => {
      useRadio.setState({ playState: "paused" });
      return {
        revision: 1, active: true, status: "recording", sessionId: 91,
        stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
        temporaryLive: true, takeoverRunId: 7,
      };
    });
    vi.mocked(Service.confirmLiveTakeover).mockImplementationOnce(async (sid, runId, paused) => {
      callOrder.push(`confirm:${sid}:${runId}:${paused}`);
      return {
        ...EMPTY_LIVE_STATE, revision: 2, sessionId: sid, active: true, asrEnabled: false, timeshiftEnabled: true,
        pendingTakeover: false, state: paused ? "paused" : "playing", targetDelayMs: 2000,
      };
    });

    await useRadio.getState().startRadioRecording("now", 0);
    expect(callOrder).toEqual(["webview-stop", "confirm:91:7:true"]);
    expect(useRadio.getState().playState).toBe("paused");

    // Failed confirmLiveTakeover on an active playing session must cancel ONLY that takeover run,
    // reset sourceId back to WebView, and restore WebView playback via player.play().
    const { useNotifications } = await import("./notifications");
    const { useRecording, EMPTY_RECORDING_STATE } = await import("./stores/recording");
    vi.mocked(Service.playStation).mockResolvedValueOnce({
      station: st, candidates: ["https://example.test/live.mp3"], sessionId: 93,
    });
    await useRadio.getState().playStation(st);
    useRadio.setState({ playState: "playing" });
    vi.mocked(player.play).mockClear();
    vi.mocked(Service.stopRadioRecording).mockClear();
    vi.mocked(Service.cancelPendingTakeoverRecording).mockClear();
    vi.mocked(Service.getLiveSubtitleSnapshot).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, active: false }, cues: [], translations: {},
    });
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 3, recordingId: 10, active: true, status: "recording", sessionId: 93,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 8,
    });
    vi.mocked(Service.confirmLiveTakeover).mockRejectedValueOnce(new Error("radio:staleTakeover"));
    await useRadio.getState().startRadioRecording("now", 0);
    expect(Service.stopRadioRecording).not.toHaveBeenCalled();
    expect(Service.cancelPendingTakeoverRecording).toHaveBeenCalledWith(93, 8);
    expect(useRadio.getState().sourceId).toBe(0);
    expect(player.play).toHaveBeenCalled();

    // Late confirmLiveTakeover failure from older session 93 AFTER switching to session 94
    // must NOT stop session 94's recording or reset session 94's sourceId/playback ownership!
    const stB = { ...st, stationuuid: "st-rec-b", name: "Rec Radio B" };
    let rejectLateConfirm!: (err: Error) => void;
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 4, recordingId: 11, active: true, status: "recording", sessionId: 93,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 9,
    });
    vi.mocked(Service.confirmLiveTakeover).mockImplementationOnce(
      () => new Promise((_, reject) => { rejectLateConfirm = reject; }),
    );
    const oldReqPromise = useRadio.getState().startRadioRecording("now", 0);
    await Promise.resolve();
    await Promise.resolve();

    // Switch to station B (session 94) with Go engine active (sourceId=1) while session 93's confirm is still in flight.
    useRadio.setState({ mediaKind: "radio", station: stB, sessionId: 94, sourceId: 1, playState: "playing" });
    vi.mocked(Service.stopRadioRecording).mockClear();
    vi.mocked(Service.cancelPendingTakeoverRecording).mockClear();
    vi.mocked(player.play).mockClear();

    rejectLateConfirm(new Error("radio:staleTakeover"));
    await oldReqPromise;

    expect(Service.stopRadioRecording).not.toHaveBeenCalled();
    expect(Service.cancelPendingTakeoverRecording).toHaveBeenCalledWith(93, 9);
    expect(useRadio.getState().sessionId).toBe(94);
    expect(useRadio.getState().sourceId).toBe(1);
    expect(player.play).not.toHaveBeenCalled();

    // Double IPC failure: confirm rejects + snapshot rejects + cancel says "confirmed" ->
    // MUST NOT restore WebView (prevents dual audio!).
    vi.mocked(Service.playStation).mockResolvedValueOnce({
      station: st, candidates: ["https://example.test/live.mp3"], sessionId: 95,
    });
    await useRadio.getState().playStation(st);
    useRadio.setState({ playState: "playing" });
    vi.mocked(player.play).mockClear();
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 5, recordingId: 12, active: true, status: "recording", sessionId: 95,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 10,
    });
    vi.mocked(Service.confirmLiveTakeover).mockRejectedValueOnce(new Error("ipc timeout"));
    vi.mocked(Service.getLiveSubtitleSnapshot).mockRejectedValueOnce(new Error("ipc timeout"));
    vi.mocked(Service.cancelPendingTakeoverRecording).mockResolvedValueOnce("confirmed");
    await useRadio.getState().startRadioRecording("now", 0);
    expect(player.play).not.toHaveBeenCalled();
    expect(useRadio.getState().sourceId).toBe(1);

    // Triple IPC failure: confirm + snapshot + cancel ALL reject -> MUST NOT blindly start WebView!
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 6, recordingId: 13, active: true, status: "recording", sessionId: 95,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 11,
    });
    vi.mocked(Service.confirmLiveTakeover).mockRejectedValueOnce(new Error("ipc down"));
    vi.mocked(Service.getLiveSubtitleSnapshot).mockRejectedValueOnce(new Error("ipc down"));
    vi.mocked(Service.cancelPendingTakeoverRecording).mockRejectedValueOnce(new Error("ipc down"));
    await useRadio.getState().startRadioRecording("now", 0);
    expect(player.play).not.toHaveBeenCalled();

    // Same-session fast retry (P1-1): run 12 fails confirm and awaits cancel, while user starts run 13
    // on the SAME session 95 and run 13 succeeds. When run 12's cancel resolves late with "cancelled",
    // it MUST NOT reset sourceId or call player.play() (preventing dual audio!).
    let resolveRun12Cancel!: (status: string) => void;
    vi.mocked(player.play).mockClear();
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 7, recordingId: 14, active: true, status: "recording", sessionId: 95,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 12,
    });
    vi.mocked(Service.confirmLiveTakeover).mockRejectedValueOnce(new Error("stale 12"));
    vi.mocked(Service.getLiveSubtitleSnapshot).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, active: false }, cues: [], translations: {},
    });
    vi.mocked(Service.cancelPendingTakeoverRecording).mockImplementationOnce(
      () => new Promise<string>((resolve) => { resolveRun12Cancel = resolve; }),
    );
    const run12Promise = useRadio.getState().startRadioRecording("now", 0);
    for (let i = 0; i < 6; i++) await Promise.resolve();

    // User retries on the SAME session 95 -> run 13 confirms cleanly on Go engine!
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 8, recordingId: 15, active: true, status: "recording", sessionId: 95,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 13,
    });
    vi.mocked(Service.confirmLiveTakeover).mockResolvedValueOnce({
      ...EMPTY_LIVE_STATE, revision: 9, sessionId: 95, active: true, asrEnabled: false,
      timeshiftEnabled: true, pendingTakeover: false, state: "playing", targetDelayMs: 2000,
    });
    await useRadio.getState().startRadioRecording("now", 0);
    expect(useRadio.getState().sourceId).toBe(1);

    // Run 12's cancel finally returns "cancelled" late: MUST be ignored by takeoverOpSeq!
    resolveRun12Cancel("cancelled");
    await run12Promise;
    expect(useRadio.getState().sourceId).toBe(1);
    expect(player.play).not.toHaveBeenCalled();

    // Failed retry on same session must NOT invalidate an earlier in-flight run's cancellation recovery!
    let resolveRun14Cancel!: (status: string) => void;
    vi.mocked(player.play).mockClear();
    vi.mocked(Service.startRadioRecording).mockResolvedValueOnce({
      revision: 10, recordingId: 16, active: true, status: "recording", sessionId: 95,
      stationUuid: "st-rec", stationName: "Rec Radio", durationMs: 0, bytes: 0,
      temporaryLive: true, takeoverRunId: 14,
    });
    vi.mocked(Service.confirmLiveTakeover).mockRejectedValueOnce(new Error("stale 14"));
    vi.mocked(Service.getLiveSubtitleSnapshot).mockResolvedValueOnce({
      state: { ...EMPTY_LIVE_STATE, active: false }, cues: [], translations: {},
    });
    vi.mocked(Service.cancelPendingTakeoverRecording).mockImplementationOnce(
      () => new Promise<string>((resolve) => { resolveRun14Cancel = resolve; }),
    );
    const run14Promise = useRadio.getState().startRadioRecording("now", 0);
    for (let i = 0; i < 6; i++) await Promise.resolve();

    // Retry fails (startRadioRecording rejects): must NOT bump takeoverOpSeq or start WebView prematurely.
    vi.mocked(Service.startRadioRecording).mockRejectedValueOnce(new Error("radio:recordingAlreadyActive"));
    await useRadio.getState().startRadioRecording("now", 0);
    expect(player.play).not.toHaveBeenCalled();

    // Now run 14's cancel completes cleanly -> restores WebView playback without silent state!
    resolveRun14Cancel("cancelled");
    await run14Promise;
    expect(useRadio.getState().sourceId).toBe(0);
    expect(player.play).toHaveBeenCalledOnce();

    // P2-4: Auto-finish with warning + hadGap + indexFailed merges all details into ONE notice without overwrite,
    // and duplicate finish event with same recordingId does not re-toast.
    useRecording.setState({
      state: { ...EMPTY_RECORDING_STATE, revision: 10, recordingId: 42, active: true, status: "recording" },
    });
    useNotifications.setState({ notice: null });
    useRecording.getState().applyStateEvent({
      ...EMPTY_RECORDING_STATE,
      revision: 11,
      recordingId: 42,
      active: false,
      status: "idle",
      durationMs: 12_000,
      hadGap: true,
      warning: "radio:recordingDisconnected",
      indexFailed: true,
      lastPath: "/recordings/test.m4a",
    });
    const mergedNotice = useNotifications.getState().notice;
    expect(mergedNotice?.error).toContain("0:12");
    expect(mergedNotice?.error).toContain("/recordings/test.m4a");
    expect(mergedNotice?.error).toContain("gap");
    const firstId = mergedNotice?.id;
    useRecording.getState().applyStateEvent({
      ...EMPTY_RECORDING_STATE,
      revision: 12,
      recordingId: 42,
      active: false,
      status: "idle",
      durationMs: 12_000,
      hadGap: true,
    });
    expect(useNotifications.getState().notice?.id).toBe(firstId);

    // P2-8: Pure timeshift (asrEnabled=false) must NOT open empty Zen Mode.
    useRadio.getState().openZen(true);
    expect(useRadio.getState().zenOpen).toBe(false);
  });
});
