import { create } from "zustand";
import { callWithSignal, isAbortError } from "./cancellable";
import { formatTimeSec } from "./components/podcast/format";
import { messages as m } from "./locales";
import {
  events, Service,
  type ControlFrontendRequest, type ControlFrontendResponse, type DeepLinkTarget, type PlaybackMeta,
  type PlaybackStatus, type PlayInfo, type PodcastEpisodeDetail, type PodcastPlayInfo,
  type PodcastShowSettings, type PodcastTransientEpisode, type Progress, type SleepTimer,
  type Station, type StationSource, type Status, type SyncResult,
} from "./mygo";
import { notifyError, notifyInfo } from "./notifications";
import { player, type PlayState, type VodPlayInfo } from "./player";
import { useSettings } from "./settings";
import { isLiveAsrActive, useLiveSubtitles } from "./stores/liveSubtitles";
import { usePlaybackTime } from "./stores/playbackTime";
import { setPodcastStoreHooks, usePodcast } from "./stores/podcast";
import { useRecording, type RecordingStartMode } from "./stores/recording";

export type RadioSource = "all" | "favorites" | "history" | "custom" | "subscriptions" | "recordings";
export type PodcastNavSource =
  | "podcast-subscriptions" | "podcast-discover" | "podcast-library"
  | "podcast-queue" | "podcast-downloads" | "podcast-local";
export type Source = RadioSource | PodcastNavSource;
export type SortKey = "popularity" | "votes" | "name" | "bitrate" | "random";
export type MediaKind = "radio" | "podcast";
export type NowPlayingTab = "notes" | "chapters" | "bookmarks" | "subtitles";
type DialogKind = "add" | "url" | "add-podcast" | "add-playlist" | null;

export function isPodcastSource(s: Source): s is PodcastNavSource { return s.startsWith("podcast-"); }

export function isMatchingPodcastEpisode(
  state: Pick<RadioState, "mediaKind" | "episode" | "podcastSourceUrl">,
  candidate: { url?: string; guid?: string; feedId?: string },
): boolean {
  if (state.mediaKind !== "podcast" || !state.episode) return false;
  if (candidate.url && (state.episode.url === candidate.url || state.podcastSourceUrl === candidate.url)) return true;
  return Boolean(candidate.guid && state.episode.guid === candidate.guid && candidate.feedId && state.episode.feedId === candidate.feedId);
}

const PAGE_SIZE = 50, VOLUME_KEY = "radio.volume", PROGRESS_COMMIT_MS = 5000, CONTROL_VOLUME_PUSH_MS = 75;
const VALID_SOURCES: Source[] = [
  "all", "favorites", "history", "custom", "subscriptions", "recordings",
  "podcast-subscriptions", "podcast-discover", "podcast-library", "podcast-queue", "podcast-downloads", "podcast-local",
];
const CLEAR_DEEP_LINK = { pendingDeepLink: null as DeepLinkTarget | null, resolvedDeepLinkEpisode: null as PodcastTransientEpisode | null, deepLinkBusy: false };
const CLEAR_PODCAST_META = {
  episode: null as PodcastEpisodeDetail | null, podcastShowSettings: null as PodcastShowSettings | null,
  podcastOffline: false, podcastEphemeral: false, podcastSubscriptionUrl: "", podcastSourceUrl: "",
  podcastTransientRequest: null as PodcastTransientEpisode | null, podcastQueueMode: false,
  podcastExplicitNextIds: [] as string[],
};
const CLEAR_SESSION_META = { sessionId: 0, sourceId: 0, title: "", icyName: "", artworkUrl: "", playbackError: "" };

const INITIAL_RADIO = {
  source: "all" as Source, query: "", country: "", language: "", tag: "", minBitrate: 0, sort: "popularity" as SortKey,
  items: [] as Station[], total: 0, loading: false, loadingMore: false, searchError: "",
  stationSources: [] as StationSource[], selectedSourceId: "", stationSourcesLoading: false,
  refreshingSourceIds: {} as Record<string, boolean>,
  status: null as Status | null, syncProgress: null as Progress | null, lastSyncResult: null as SyncResult | null,
  dialog: null as DialogKind, ...CLEAR_DEEP_LINK,
  nowPlayingOpen: false, nowPlayingTab: "notes" as NowPlayingTab, zenOpen: false, settingsOpen: false,
  sleepTimer: { deadline: 0, mode: "", generation: 0, expired: false } as SleepTimer, sleepError: "",
  mediaKind: "radio" as MediaKind, playState: "idle" as PlayState, station: null as Station | null,
  ...CLEAR_PODCAST_META, ...CLEAR_SESSION_META, skipBack: 15, skipForward: 15, volume: 80, muted: false,
};

type RadioData = typeof INITIAL_RADIO;
interface RadioState extends RadioData {
  openSettings: (open: boolean) => void;
  openZen: (open: boolean) => void;
  setSleepTimer: (minutes: number) => Promise<void>;
  setSleepTimerEnd: () => Promise<void>;
  openDialog: (d: DialogKind) => void;
  loadStationSources: () => Promise<void>;
  selectStationSource: (sourceId: string) => void;
  refreshStationSource: (sourceId: string) => Promise<void>;
  setStationSourceAutoRefresh: (sourceId: string, enabled: boolean) => Promise<void>;
  unsubscribeStationSource: (sourceId: string) => Promise<void>;
  openNowPlaying: (v: boolean, tab?: NowPlayingTab) => void;
  setNowPlayingTab: (tab: NowPlayingTab) => void;
  handleUICommand: (action: string) => void;
  setSource: (s: Source) => void;
  setQuery: (q: string) => void;
  clearSearch: () => void;
  setFilter: (patch: Partial<Pick<RadioData, "country" | "language" | "tag" | "minBitrate" | "sort">>) => void;
  refresh: (silent?: boolean) => Promise<void>;
  loadMore: () => Promise<void>;
  playStation: (station: Station) => Promise<void>;
  playLastStation: () => Promise<void>;
  playURL: (url: string) => Promise<void>;
  playPodcastEpisode: (episodeId: string, opts?: { fromStart?: boolean; queueMode?: boolean; startAtMs?: number }) => Promise<void>;
  playTransientPodcastEpisode: (req: PodcastTransientEpisode, opts?: { usePendingSeek?: boolean }) => Promise<void>;
  openDeepLink: (raw: string) => Promise<void>;
  confirmDeepLink: (mode?: "play" | "save") => Promise<void>;
  playResolvedDeepLinkEpisode: () => Promise<void>;
  dismissDeepLink: () => void;
  seekPodcast: (seconds: number) => void;
  skipPodcast: (deltaSeconds: number) => void;
  setPodcastRate: (rate: number) => void;
  flushPodcastProgress: (completed?: boolean) => Promise<void>;
  togglePlay: () => void;
  toggleLiveSubtitles: () => Promise<void>;
  setLiveSubtitleEnabled: (enabled: boolean) => Promise<void>;
  exitLiveSubtitles: () => Promise<void>;
  setTimeshiftEnabled: (enabled: boolean) => Promise<void>;
  seekLiveByMs: (deltaMs: number) => Promise<void>;
  jumpLiveToLive: () => Promise<void>;
  startRadioRecording: (mode?: RecordingStartMode, preRollSecs?: number) => Promise<void>;
  stopRadioRecording: () => Promise<void>;
  saveRadioClip: (durationSecs?: number) => Promise<void>;
  setVolume: (v: number) => void;
  setMuted: (muted: boolean) => void;
  toggleMute: () => void;
  flushVolume: () => Promise<void>;
  toggleFavorite: (station: Station) => Promise<void>;
  removeHistory: (station: Station) => Promise<void>;
  removeCustomStation: (station: Station) => Promise<void>;
  syncNow: () => void;
  init: () => Promise<void>;
}

type LiveExitIntent = "none" | "initial-play" | "initial-pause" | "play" | "pause";
type PendingPodcastSeek = { episodeId: string; positionMs: number };
type FavoriteRead = "search" | "playback";

let volumeTimer: ReturnType<typeof setTimeout> | null = null;
let controlStatusPushTimer: ReturnType<typeof setTimeout> | null = null;
let controlFrontendReady = false, controlRequestDepth = 0;
let searchTimer: ReturnType<typeof setTimeout> | null = null;
let progressTimer: ReturnType<typeof setInterval> | null = null;
let searchAbort: AbortController | null = null;
let searchSeq = 0, initialized = false, playSeq = 0, restoreSeq = 0, deepLinkSeq = 0;
let sourceSave = Promise.resolve(), playbackReports = Promise.resolve();
let playbackQueue: Promise<unknown> | null = null;
let pendingPlayback = false, activeControlRequestId: string | null = null;
let liveEngineOwnsRadio = false, liveModeOpSeq = 0, liveExitInFlightOpSeq = 0, takeoverOpSeq = 0;
let liveExitIntent: LiveExitIntent = "none";
let lastLivePlayInfo: PlayInfo | null = null;
let podcastProgressQueue: Promise<void> = Promise.resolve();
let podcastProgressPending = 0, podcastSessionCompleted = false, podcastSessionEnded = false;
let pendingPodcastSeek: PendingPodcastSeek | null = null, pendingPodcastSeekSeq = 0;
let lastNonZeroVolume = 80, volumeTouched = false, mutedTouched = false, volumeDirty = false;
let volumeSaveSeq = 0, volumeSaveQueue: Promise<void> = Promise.resolve();
let activeEpisodeRefreshSeq = 0, episodeEventGen = 0, podcastProgressEpoch = 0, podcastProgressSuppressed = false;
let loadingMarks: Map<string, boolean> | null = null, catalogRevision = 0;
let playbackRetry: { station: Station } | null = null;

const favoriteSaves = new Map<string, { queue: Promise<void>; confirmed: boolean; desired: boolean; revision: number }>();
const favoriteReads = new Map<FavoriteRead, Map<string, boolean>>();
const removedDuringPlaybackRead = new Set<string>();

const EP_FLAG_KEYS = ["saved", "inInbox", "queued", "offlineAvailable", "downloadState", "downloadBytes", "downloadTotalBytes", "downloadSpeed", "downloadError"] as const;
const hasActiveLiveExitHandoff = (kind: MediaKind) => kind === "radio" && liveExitInFlightOpSeq !== 0 && liveExitInFlightOpSeq === liveModeOpSeq;
const asTemporaryStream = (st: Station): Station => ({ ...st, stationuuid: "", custom: false, favorite: false });
const findStation = (st: RadioState, uuid: string) => (st.station?.stationuuid === uuid ? st.station : st.items.find((it) => it.stationuuid === uuid));
const isPendingSeekState = (ps: PlayState) => ps === "ready" || ps === "idle" || ps === "failed";
const pendingPodcastSeekFor = (epId: string) => (pendingPodcastSeek?.episodeId === epId ? pendingPodcastSeek : null);
const setPendingPodcastSeek = (next: PendingPodcastSeek | null) => { pendingPodcastSeek = next; pendingPodcastSeekSeq++; };
const takePendingPodcastSeek = () => { const c = pendingPodcastSeek; pendingPodcastSeek = null; return c; };
const reportPlayback = (send: () => Promise<void>) => { playbackReports = playbackReports.then(send).catch((e) => console.warn("playback report failed", e)); };
const canFlushPodcast = (s: RadioState) => s.mediaKind === "podcast" && s.episode !== null && s.sessionId > 0 && !podcastSessionEnded && (s.playState === "playing" || s.playState === "paused");
const needsPodcastFlush = (s: RadioState) => canFlushPodcast(s) || podcastProgressPending > 0;
const stopProgressTimer = () => { if (progressTimer !== null) { clearInterval(progressTimer); progressTimer = null; } };
const startProgressTimer = () => {
  stopProgressTimer();
  progressTimer = setInterval(() => {
    const s = useRadio.getState();
    if (s.mediaKind === "podcast" && s.episode && s.sessionId > 0 && !podcastSessionEnded && s.playState === "playing") void s.flushPodcastProgress(false);
  }, PROGRESS_COMMIT_MS);
};

function applyLiveExitIntent(desired: "play" | "pause", set: (p: Partial<RadioState>) => void) {
  liveExitIntent = desired;
  set({ playState: desired === "pause" ? "paused" : "connecting" });
  if (liveEngineOwnsRadio && useLiveSubtitles.getState().state.active) void useLiveSubtitles.getState().togglePause().catch(() => {});
}

function preserveEpisodeFlags(base: PodcastEpisodeDetail, src: PodcastEpisodeDetail, includeProgress = false): PodcastEpisodeDetail {
  return {
    ...base, saved: src.saved, inInbox: src.inInbox, queued: src.queued, offlineAvailable: src.offlineAvailable,
    downloadState: src.downloadState, downloadBytes: src.downloadBytes, downloadTotalBytes: src.downloadTotalBytes,
    downloadSpeed: src.downloadSpeed, downloadError: src.downloadError,
    ...(includeProgress ? { completed: src.completed, positionMs: src.positionMs } : {}),
  };
}

const buildVodPlayInfo = (info: PodcastPlayInfo, sessionId: number, startMs = info.startMs): VodPlayInfo => ({
  sessionId, episode: info.episode, candidates: info.fallbackUrl ? [info.playUrl, info.fallbackUrl] : [info.playUrl],
  offline: info.offline, startMs, rate: info.rate, skipIntroSec: info.showSettings.skipIntro || 0,
  skipOutroSec: info.showSettings.skipOutro || 0, completionSec: info.showSettings.completionSeconds || 0,
});

function loadPodcastSource(source: PodcastNavSource, coldInit = false) {
  const pod = usePodcast.getState();
  if (source === "podcast-subscriptions") void pod.loadFeeds();
  else if (source === "podcast-discover") {
    void pod.loadCategories();
    if (coldInit) void pod.loadCharts();
    else if (pod.discoverMode !== "search" && !pod.discoverLoading && pod.discoverItems.length === 0) void pod.loadCharts({ random: pod.discoverMode === "random" });
  } else if (source === "podcast-library") void pod.loadLibrary(true);
  else if (source === "podcast-queue") void pod.loadQueue();
  else if (source === "podcast-downloads") void pod.loadDownloads();
  else if (source === "podcast-local" && coldInit) void pod.loadLocalAudio();
}

function persistVolumeStrict(): Promise<void> {
  if (volumeTimer !== null) { clearTimeout(volumeTimer); volumeTimer = null; }
  const seq = ++volumeSaveSeq, target = useRadio.getState().volume;
  const run = volumeSaveQueue.catch(() => {}).then(async () => {
    await Service.setVolume(target);
    if (seq === volumeSaveSeq) volumeDirty = false;
  });
  return (volumeSaveQueue = run);
}

function refreshActiveEpisode(epId: string, startSessionId: number) {
  if (typeof Service.podcastGetEpisode !== "function") return;
  const seq = ++activeEpisodeRefreshSeq;
  void Service.podcastGetEpisode(epId).then((fresh) => {
    useRadio.setState((cur) => {
      if (seq !== activeEpisodeRefreshSeq || cur.mediaKind !== "podcast" || cur.episode?.id !== epId || cur.sessionId !== startSessionId || cur.podcastEphemeral) return cur;
      return EP_FLAG_KEYS.every((k) => cur.episode![k] === fresh[k]) ? cur : { episode: preserveEpisodeFlags(cur.episode, fresh) };
    });
  }).catch(() => {});
}

function applyExplicitEpisodeMark(episodeIds: string[], played: boolean) {
  if (loadingMarks) for (const id of episodeIds) loadingMarks.set(id, played);
  if (pendingPodcastSeek && episodeIds.includes(pendingPodcastSeek.episodeId)) setPendingPodcastSeek(null);
  const st = useRadio.getState();
  if (st.mediaKind !== "podcast" || !st.episode || st.podcastEphemeral || !episodeIds.includes(st.episode.id)) return;
  podcastProgressEpoch++;
  podcastSessionCompleted = played;
  if (!played && st.playState !== "playing") podcastProgressSuppressed = true;
  const activeEpId = st.episode.id, durMs = st.episode.observedDurationMs || st.episode.durationMs || 0;
  const nextPosMs = played ? (durMs > 0 ? durMs : st.episode.positionMs) : 0;
  useRadio.setState((cur) =>
    cur.mediaKind === "podcast" && cur.episode?.id === activeEpId && !cur.podcastEphemeral
      ? { episode: { ...cur.episode, completed: played, positionMs: nextPosMs } } : cur,
  );
}

function enqueuePodcastProgress(sessionId: number, episodeId: string, posMs: number, durMs: number, completed: boolean, rate: number): Promise<void> {
  if (sessionId <= 0 || !episodeId) return podcastProgressQueue;
  const eff = completed || podcastSessionCompleted;
  if (eff) podcastSessionCompleted = true;
  const epoch = podcastProgressEpoch;
  podcastProgressPending++;
  const next = podcastProgressQueue.then(async () => {
    try { if (epoch === podcastProgressEpoch) await Service.podcastReportProgress(sessionId, episodeId, posMs, durMs, eff, rate); }
    catch { /* best-effort */ } finally { podcastProgressPending--; }
  });
  return (podcastProgressQueue = next);
}

function trackFavoriteRead(read: FavoriteRead) {
  if (read === "playback") removedDuringPlaybackRead.clear();
  const favs = new Map<string, boolean>();
  for (const [uuid, save] of favoriteSaves) favs.set(uuid, save.desired);
  favoriteReads.set(read, favs);
  return favs;
}
const finishFavoriteRead = (read: FavoriteRead, favs: ReadonlyMap<string, boolean>) => { if (favoriteReads.get(read) === favs) favoriteReads.delete(read); };
function mergeFavorite(station: Station, favs: ReadonlyMap<string, boolean>) {
  if (favs === favoriteReads.get("playback") && removedDuringPlaybackRead.has(station.stationuuid)) return asTemporaryStream(station);
  const fav = favs.get(station.stationuuid) ?? station.favorite;
  return station.favorite === fav ? station : { ...station, favorite: fav };
}

function runPodcastSeek(get: () => RadioState, op: () => void) {
  const s = get();
  if (s.mediaKind !== "podcast" || !s.episode) return;
  podcastProgressSuppressed = false;
  op();
  const targetMs = Math.max(0, Math.round(player.currentTimeSec() * 1000));
  if (!s.podcastEphemeral) usePodcast.getState().followSubtitlePosition(s.episode.id, targetMs);
  if (isPendingSeekState(s.playState)) {
    setPendingPodcastSeek(s.playState !== "idle" || targetMs < Math.round(player.durationSec() * 1000) ? { episodeId: s.episode.id, positionMs: targetMs } : null);
  } else {
    void s.flushPodcastProgress(false);
  }
  pushControlStatus();
}

function applyFavoriteState(uuid: string, favorite: boolean, save: { desired: boolean }) {
  save.desired = favorite;
  for (const favs of favoriteReads.values()) favs.set(uuid, favorite);
  if (playbackRetry?.station.stationuuid === uuid) playbackRetry.station = { ...playbackRetry.station, favorite };
  useRadio.setState((cur) => ({
    items: cur.items.map((it) => (it.stationuuid === uuid ? { ...it, favorite } : it)),
    station: cur.station?.stationuuid === uuid ? { ...cur.station, favorite } : cur.station,
  }));
}

async function mutateFavorite(uuid: string, nextDesired: (cur: boolean) => boolean, opts?: { fallbackStation?: Station; throwOnError?: boolean }) {
  const prevConfirmed = findStation(useRadio.getState(), uuid)?.favorite ?? opts?.fallbackStation?.favorite ?? false;
  const save = favoriteSaves.get(uuid) ?? { queue: Promise.resolve(), confirmed: prevConfirmed, desired: prevConfirmed, revision: 0 };
  const desired = nextDesired(save.desired);
  favoriteSaves.set(uuid, save);
  const revision = ++save.revision;
  applyFavoriteState(uuid, desired, save);
  let opErr: unknown = null;
  save.queue = save.queue.then(async () => {
    try {
      await (desired ? Service.addFavorite(uuid) : Service.removeFavorite(uuid));
      save.confirmed = desired;
    } catch (e) {
      opErr = e;
      if (save.revision === revision) {
        applyFavoriteState(uuid, save.confirmed, save);
        if (!opts?.throwOnError) {
          console.error("favorite failed", e);
          notifyError(e, () => {
            const s = useRadio.getState(), cur = findStation(s, uuid) ?? { ...(opts?.fallbackStation as Station), favorite: save.confirmed };
            if (cur.favorite !== desired) return s.toggleFavorite(cur);
          });
        }
      }
    } finally {
      if (save.revision === revision) {
        favoriteSaves.delete(uuid);
        if (useRadio.getState().source === "favorites") void useRadio.getState().refresh();
      }
    }
  });
  await save.queue;
  if (opErr && opts?.throwOnError) throw opErr;
}

function applySleepTimer(timer: SleepTimer) {
  const s = useRadio.getState();
  if (timer.generation < s.sleepTimer.generation || (timer.generation === s.sleepTimer.generation && s.sleepTimer.expired && !timer.expired)) return;
  const newlyExpired = timer.expired && !(s.sleepTimer.generation === timer.generation && s.sleepTimer.expired);
  useRadio.setState({ sleepTimer: timer });
  if (newlyExpired) s.handleUICommand("stop");
}

function applyMetadata(ev: PlaybackMeta) {
  const s = useRadio.getState();
  const allowPausedLive = s.playState === "paused" && liveEngineOwnsRadio && ev.sourceId === 1;
  if (s.mediaKind !== "radio" || pendingPlayback || ev.sessionId !== s.sessionId || !s.sessionId || ev.sourceId !== s.sourceId || !s.sourceId || (!allowPausedLive && ["idle", "failed", "paused", "ready"].includes(s.playState))) return;
  useRadio.setState({
    title: ev.meta.title, icyName: ev.meta.name, artworkUrl: ev.meta.artworkUrl,
    station: s.station && !s.station.stationuuid && ev.meta.name ? { ...s.station, name: ev.meta.name } : s.station,
  });
}

function queuePlaybackLoad<T>(seq: number, load: () => Promise<T>): Promise<T | null> {
  const loading = playbackQueue ? playbackQueue.catch(() => null).then(() => (seq === playSeq ? load() : null)) : load();
  playbackQueue = loading;
  const clear = () => { if (playbackQueue === loading) playbackQueue = null; };
  void loading.then(clear, clear);
  return loading as Promise<T | null>;
}

async function startPlayback(load: () => Promise<PlayInfo>, failedStation?: Station) {
  restoreSeq++; liveModeOpSeq++;
  const seq = ++playSeq;
  pendingPlayback = true;
  const hadActiveLive = useRadio.getState().mediaKind === "radio" && (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active);
  let handedOff = false, takenSessionId = 0;
  const favorites = trackFavoriteRead("playback");
  try {
    if (needsPodcastFlush(useRadio.getState())) { await useRadio.getState().flushPodcastProgress(false); if (seq !== playSeq) return; }
    const info = await queuePlaybackLoad(seq, load);
    if (!info) return;
    if (seq !== playSeq) { void Service.reportPlaybackState("idle", info.sessionId).catch(() => {}); return; }
    handedOff = true; takenSessionId = info.sessionId; pendingPlayback = false; activeControlRequestId = null;
    stopProgressTimer(); podcastSessionCompleted = false; podcastSessionEnded = false; setPendingPodcastSeek(null);
    const station = mergeFavorite(info.station, favorites);
    lastLivePlayInfo = { ...info, station };
    const settingsVal = useSettings.getState().value;
    const liveAsrEnabled = settingsVal.liveSubtitleEnabled;
    const timeshiftEnabled = Boolean(settingsVal.timeshiftEnabled);
    const useGoLive = liveAsrEnabled || timeshiftEnabled;
    if (useGoLive) { liveEngineOwnsRadio = true; player.stop(); } else liveEngineOwnsRadio = false;
    usePlaybackTime.getState().reset();
    useRadio.setState({
      mediaKind: "radio", zenOpen: false, station, ...CLEAR_PODCAST_META, ...CLEAR_SESSION_META,
      sessionId: info.sessionId, sourceId: useGoLive ? 1 : 0, ...(useGoLive ? { playState: "connecting" as PlayState } : {}),
    });
    if (useGoLive) {
      const { volume, muted } = useRadio.getState();
      useLiveSubtitles.getState().setVolume(volume, muted);
      if (liveAsrEnabled) await useLiveSubtitles.getState().startForSession(info.sessionId);
      else await useLiveSubtitles.getState().startTimeshiftForSession(info.sessionId);
    } else player.play({ ...info, station });
  } catch (e) {
    if (seq !== playSeq) return;
    pendingPlayback = false; activeControlRequestId = null;
    if (!handedOff && hadActiveLive && useLiveSubtitles.getState().state.active) throw e;
    liveEngineOwnsRadio = false;
    if (handedOff && takenSessionId > 0) void Service.reportPlaybackState("idle", takenSessionId).catch(() => {});
    if (failedStation) {
      stopProgressTimer(); podcastSessionCompleted = false; podcastSessionEnded = false; player.stop();
      const station = mergeFavorite(findStation(useRadio.getState(), failedStation.stationuuid) ?? failedStation, favorites);
      useRadio.setState({ mediaKind: "radio", station, episode: null, playState: "failed", ...CLEAR_SESSION_META, playbackError: String(e) });
    } else if (handedOff) useRadio.setState({ playState: "failed", playbackError: String(e), sessionId: 0, sourceId: 0 });
    throw e;
  } finally { finishFavoriteRead("playback", favorites); }
}

async function startPodcastPlayback(
  load: () => Promise<PodcastPlayInfo>, queueMode: boolean, fromStart = false,
  transientReq: PodcastTransientEpisode | null = null, explicitStart = false, consumedSeek: PendingPodcastSeek | null = null,
) {
  restoreSeq++; liveModeOpSeq++;
  const seq = ++playSeq;
  pendingPlayback = true; pendingPodcastSeek = null;
  const seekSeqAtStart = pendingPodcastSeekSeq;
  let loadMarks: Map<string, boolean> | null = null;
  try {
    if (needsPodcastFlush(useRadio.getState())) { await useRadio.getState().flushPodcastProgress(false); if (seq !== playSeq) return; }
    const startEventGen = episodeEventGen;
    loadMarks = new Map<string, boolean>(); loadingMarks = loadMarks;
    let info: PodcastPlayInfo | null;
    try { info = await queuePlaybackLoad(seq, load); } finally { if (loadingMarks === loadMarks) loadingMarks = null; }
    if (!info) return;
    if (seq !== playSeq) { void Service.reportPlaybackState("idle", info.sessionId).catch(() => {}); return; }
    const inFlightSeek = takePendingPodcastSeek();
    pendingPlayback = false; activeControlRequestId = null;
    const ephemeral = Boolean(info.ephemeral);
    const markedDuringLoad = !ephemeral ? loadMarks.get(info.episode.id) : undefined;
    const effectiveEpisode = markedDuringLoad !== undefined
      ? { ...info.episode, completed: markedDuringLoad, positionMs: markedDuringLoad ? (info.episode.observedDurationMs || info.episode.durationMs || info.episode.positionMs) : 0 }
      : info.episode;
    podcastSessionCompleted = Boolean(effectiveEpisode.completed);
    podcastSessionEnded = false; podcastProgressSuppressed = false;
    const startMs = !fromStart && !explicitStart && markedDuringLoad === undefined && inFlightSeek?.episodeId === info.episode.id ? inFlightSeek.positionMs : info.startMs;
    if (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active) { liveEngineOwnsRadio = false; useLiveSubtitles.getState().clearLocal(); }
    lastLivePlayInfo = null;
    useRadio.setState({
      mediaKind: "podcast", station: null, episode: effectiveEpisode, podcastShowSettings: info.showSettings,
      podcastOffline: info.offline, podcastEphemeral: ephemeral, podcastSubscriptionUrl: info.subscriptionUrl ?? "",
      podcastSourceUrl: transientReq?.url ?? "", podcastTransientRequest: ephemeral ? transientReq : null,
      podcastQueueMode: ephemeral ? false : queueMode, podcastExplicitNextIds: [],
      skipBack: info.skipBack || 15, skipForward: info.skipForward || 15, sessionId: info.sessionId, sourceId: 0,
      title: info.episode.title, icyName: info.episode.feedTitle, artworkUrl: info.episode.feedImage, playbackError: "",
    });
    player.playVod(buildVodPlayInfo(info, info.sessionId, startMs));
    startProgressTimer();
    if (!ephemeral && episodeEventGen !== startEventGen) refreshActiveEpisode(info.episode.id, info.sessionId);
    if (!ephemeral && useSettings.getState().value.subtitleShowBar) void usePodcast.getState().loadTranscript(info.episode.id);
    if (explicitStart && info.previousPositionMs && info.previousPositionMs > 0) {
      const prevMs = info.previousPositionMs;
      notifyInfo(m.deepLinkStartedAt(formatTimeSec(startMs / 1000)), () => useRadio.getState().seekPodcast(prevMs / 1000), m.deepLinkResumeFrom(formatTimeSec(prevMs / 1000)));
    }
  } catch (e) {
    if (seq !== playSeq) return;
    pendingPlayback = false; activeControlRequestId = null;
    const cur = useRadio.getState(), marked = loadMarks?.has(consumedSeek?.episodeId ?? "") ?? false;
    if (consumedSeek && pendingPodcastSeekSeq === seekSeqAtStart && !marked && cur.mediaKind === "podcast" && cur.episode?.id === consumedSeek.episodeId && isPendingSeekState(cur.playState)) {
      pendingPodcastSeek = consumedSeek;
    }
    throw e;
  }
}

export function samplePlaybackStatus(): PlaybackStatus {
  const s = useRadio.getState(), effectiveState = pendingPlayback ? "connecting" : s.playState;
  const isPodcast = s.mediaKind === "podcast" && s.episode !== null, isRadio = s.mediaKind === "radio" && s.station !== null;
  const durSec = isPodcast ? player.durationSec() : 0;
  return {
    mediaKind: isPodcast ? "podcast" : isRadio ? "radio" : null,
    stationUuid: isRadio ? s.station!.stationuuid || null : null,
    episodeId: isPodcast ? s.episode!.id : null,
    title: isPodcast ? s.episode!.title || s.title || null : isRadio ? s.title || s.station!.name || null : null,
    showTitle: isPodcast ? s.episode!.feedTitle || s.icyName || null : isRadio ? s.station!.name || null : null,
    state: effectiveState, positionMs: isPodcast ? Math.max(0, Math.round(player.currentTimeSec() * 1000)) : null,
    durationMs: isPodcast && durSec > 0 ? Math.round(durSec * 1000) : null, rate: isPodcast ? player.getPlaybackRate() : null,
    volume: s.volume, muted: s.muted,
    capabilities: { canPlay: effectiveState !== "playing" && effectiveState !== "connecting", canPause: effectiveState === "playing" || effectiveState === "connecting", canStop: effectiveState !== "idle", canSeek: isPodcast, canSetRate: isPodcast },
    sessionId: !pendingPlayback && s.sessionId > 0 && effectiveState !== "idle" ? s.sessionId : null,
    requestId: activeControlRequestId ?? undefined, sampledAt: new Date().toISOString(), source: "frontend",
  };
}

const ctrlOk = (req: ControlFrontendRequest, accepted = true): ControlFrontendResponse => ({ requestId: req.requestId, ok: true, ...(accepted ? { accepted: true } : {}), status: samplePlaybackStatus() });
const ctrlFail = (req: ControlFrontendRequest, errorCode: string, errorMessage: string): ControlFrontendResponse => ({ requestId: req.requestId, ok: false, errorCode, errorMessage });

function clearControlStatusPushTimer() {
  if (controlStatusPushTimer !== null) { clearTimeout(controlStatusPushTimer); controlStatusPushTimer = null; }
}

function pushControlStatus() {
  clearControlStatusPushTimer();
  if (!controlFrontendReady || controlRequestDepth > 0) return;
  if (typeof Service.respondControlRequest !== "function") return;
  void Promise.resolve(Service.respondControlRequest({ requestId: "", ok: true, status: samplePlaybackStatus() })).catch(() => {});
}

function scheduleControlStatusPush(delayMs: number) {
  clearControlStatusPushTimer();
  if (!controlFrontendReady || controlRequestDepth > 0) return;
  controlStatusPushTimer = setTimeout(() => {
    controlStatusPushTimer = null;
    pushControlStatus();
  }, delayMs);
}

function checkPlaybackGuards(req: ControlFrontendRequest): ControlFrontendResponse | null {
  const s = useRadio.getState();
  if (req.expectedSessionId !== undefined) {
    const cur = pendingPlayback ? 0 : s.sessionId;
    if (cur !== req.expectedSessionId) return ctrlFail(req, "stale_session", `session mismatch: expected ${req.expectedSessionId}, current ${cur}`);
  }
  if (req.ifIdle && (pendingPlayback || s.playState === "playing" || s.playState === "connecting")) return ctrlFail(req, "busy_playing", "playback is already active");
  return null;
}

export async function handleControlRequest(req: ControlFrontendRequest): Promise<ControlFrontendResponse> {
  controlRequestDepth++;
  try {
    return await handleControlRequestInner(req);
  } finally {
    controlRequestDepth--;
  }
}

async function handleControlRequestInner(req: ControlFrontendRequest): Promise<ControlFrontendResponse> {
  if (req.method === "status") return ctrlOk(req, false);
  const guardErr = checkPlaybackGuards(req);
  if (guardErr) return guardErr;
  const s = useRadio.getState();
  const isBusy = pendingPlayback || s.playState === "playing" || s.playState === "connecting";
  const isPodcast = s.mediaKind === "podcast" && s.episode !== null;

  switch (req.method) {
    case "playback.play":
      if (!isBusy) { if (s.playState !== "paused") activeControlRequestId = req.requestId; s.togglePlay(); }
      return ctrlOk(req);
    case "playback.pause": if (isBusy) s.handleUICommand("pause"); return ctrlOk(req);
    case "playback.stop": activeControlRequestId = null; s.handleUICommand("stop"); return ctrlOk(req);
    case "playback.toggle":
      if (!isBusy && s.playState !== "paused") activeControlRequestId = req.requestId;
      s.togglePlay(); return ctrlOk(req);
    case "playback.seek":
      if (!isPodcast) return ctrlFail(req, "unsupported", "relative seek is only supported for podcasts");
      s.skipPodcast((req.deltaMs ?? 0) / 1000); return ctrlOk(req);
    case "playback.seek_to":
      if (!isPodcast) return ctrlFail(req, "unsupported", "absolute seek is only supported for podcasts");
      s.seekPodcast(Math.max(0, req.positionMs ?? 0) / 1000); return ctrlOk(req);
    case "playback.rate":
      if (!isPodcast) return ctrlFail(req, "unsupported", "playback rate is only supported for podcasts");
      if (req.rate === undefined || !Number.isFinite(req.rate) || req.rate < 0.5 || req.rate > 3.0) return ctrlFail(req, "invalid_argument", "rate must be between 0.5 and 3.0");
      s.setPodcastRate(req.rate); return ctrlOk(req);
    case "playback.volume":
      if (req.volume === undefined || !Number.isInteger(req.volume) || req.volume < 0 || req.volume > 100) return ctrlFail(req, "invalid_argument", "volume must be an integer between 0 and 100");
      s.setVolume(req.volume);
      try { await persistVolumeStrict(); } catch (e) { return ctrlFail(req, "internal_error", String(e)); }
      return ctrlOk(req);
    case "playback.mute":
      if (typeof req.muted !== "boolean") return ctrlFail(req, "invalid_argument", "muted boolean is required");
      s.setMuted(req.muted);
      if (volumeDirty || volumeTimer !== null) { try { await persistVolumeStrict(); } catch (e) { return ctrlFail(req, "internal_error", String(e)); } }
      return ctrlOk(req);
    case "stations.play_url":
      if (!req.url) return ctrlFail(req, "invalid_argument", "Stream URL required");
      activeControlRequestId = req.requestId; void s.playURL(req.url).catch(() => {}); return ctrlOk(req);
    case "episodes.play_transient": {
      const ep = req.transient;
      if (!ep?.url || (ep.startAtMs !== undefined && (!Number.isSafeInteger(ep.startAtMs) || ep.startAtMs < 0))) return ctrlFail(req, "invalid_argument", "Invalid episode or start position");
      activeControlRequestId = req.requestId; void s.playTransientPodcastEpisode(ep); return ctrlOk(req);
    }
    case "episodes.play": {
      const id = req.episodeId?.trim();
      if (!id || (req.startAtMs !== undefined && (req.fromStart || !Number.isSafeInteger(req.startAtMs) || req.startAtMs < 0))) return ctrlFail(req, "invalid_argument", "Invalid episode or start position");
      activeControlRequestId = req.requestId; void s.playPodcastEpisode(id, { fromStart: req.fromStart, startAtMs: req.startAtMs }); return ctrlOk(req);
    }
    case "stations.play": {
      const uuid = (req.stationUuid ?? "").trim();
      if (!uuid) return ctrlFail(req, "invalid_argument", "stationUuid is required");
      const startPlaySeq = playSeq;
      let station = findStation(s, uuid);
      if (!station) {
        try { station = await Service.getStation(uuid); } catch (e) { return ctrlFail(req, "not_found", String(e)); }
        const postGuard = checkPlaybackGuards(req);
        if (postGuard) return postGuard;
        if (playSeq !== startPlaySeq) return ctrlFail(req, "stale_session", "playback changed or stopped while resolving station");
      }
      activeControlRequestId = req.requestId; void useRadio.getState().playStation(station).catch(() => {}); return ctrlOk(req);
    }
    case "favorites.add":
    case "favorites.remove": {
      const uuid = (req.stationUuid ?? "").trim();
      if (!uuid) return ctrlFail(req, "invalid_argument", "stationUuid is required");
      try { await mutateFavorite(uuid, () => req.method === "favorites.add", { throwOnError: true }); } catch (e) { return ctrlFail(req, "internal_error", String(e)); }
      return ctrlOk(req);
    }
    case "queue.add": case "queue.play_next": case "queue.move": case "queue.remove": {
      const epId = (req.episodeId ?? "").trim();
      if (!epId) return ctrlFail(req, "invalid_argument", "episodeId is required");
      try {
        await usePodcast.getState().mutateQueueStrict(req.method.slice("queue.".length) as "add" | "play_next" | "move" | "remove", epId, {
          afterEpisodeId: isPodcast ? s.episode!.id : "", toIndex: req.toIndex,
        });
      } catch (e) { return ctrlFail(req, "internal_error", String(e)); }
      return ctrlOk(req);
    }
    default: return ctrlFail(req, "unsupported", `unsupported frontend control method: ${req.method}`);
  }
}

async function fetchStations(
  get: () => RadioState, set: (p: Partial<RadioState> | ((s: RadioState) => Partial<RadioState>)) => void, mode: "refresh" | "silent" | "more",
) {
  const s = get(), isMore = mode === "more";
  if (isPodcastSource(s.source)) return;
  if (isMore && (s.loading || s.loadingMore || s.items.length >= s.total || (s.sort === "random" && s.source !== "history" && s.source !== "subscriptions"))) return;
  if (!isMore && searchTimer !== null) { clearTimeout(searchTimer); searchTimer = null; }
  searchAbort?.abort();
  const controller = (searchAbort = new AbortController());
  const seq = isMore ? searchSeq : ++searchSeq, favorites = trackFavoriteRead("search");
  if (mode === "refresh") set({ loading: true, loadingMore: false, searchError: "", items: [], total: 0 });
  else if (mode === "silent" && s.loadingMore) set({ loadingMore: false });
  else if (isMore) set({ loadingMore: true, searchError: "" });
  try {
    const isSub = s.source === "subscriptions";
    const res = await callWithSignal(Service.search, controller.signal, {
      query: s.query, country: isSub ? "" : s.country, language: isSub ? "" : s.language, tag: isSub ? "" : s.tag,
      minBitrate: isSub ? 0 : s.minBitrate, sort: isSub ? "" : s.sort, source: s.source,
      sourceId: isSub ? s.selectedSourceId : "", limit: PAGE_SIZE, offset: isMore ? s.items.length : 0,
    });
    if (seq !== searchSeq) return;
    const mapped = res.items.map((item) => mergeFavorite(item, favorites));
    if (isMore) set((st) => ({ items: [...st.items, ...mapped], loadingMore: false }));
    else set({ items: mapped, total: res.total, loading: false, loadingMore: false, searchError: "" });
  } catch (e) {
    if (controller.signal.aborted || isAbortError(e)) { if (isMore && seq === searchSeq) set({ loadingMore: false }); return; }
    if (seq === searchSeq) {
      if (mode === "silent") set({ loadingMore: false });
      else { set({ loading: false, loadingMore: false, searchError: String(e) }); notifyError(e, () => (isMore ? get().loadMore() : get().refresh())); }
    }
    console.error(isMore ? "loadMore failed" : "search failed", e);
  } finally {
    if (searchAbort === controller) searchAbort = null;
    finishFavoriteRead("search", favorites);
  }
}

export const useRadio = create<RadioState>((set, get) => ({
  ...INITIAL_RADIO,

  openSettings: (settingsOpen) => set({ settingsOpen, nowPlayingOpen: false, zenOpen: false, dialog: null }),
  openZen: (zenOpen) => set((s) => ({
    zenOpen: zenOpen && ((s.mediaKind === "podcast" && s.episode !== null) || (s.mediaKind === "radio" && s.station !== null && isLiveAsrActive(useLiveSubtitles.getState().state))),
    nowPlayingOpen: zenOpen ? false : s.nowPlayingOpen, settingsOpen: zenOpen ? false : s.settingsOpen,
  })),
  setSleepTimer: async (minutes) => {
    set({ sleepError: "" });
    try { applySleepTimer(await Service.setSleepTimer(minutes)); } catch (e) { set({ sleepError: String(e) }); notifyError(e, () => get().setSleepTimer(minutes)); }
  },
  setSleepTimerEnd: async () => {
    set({ sleepError: "" });
    try { applySleepTimer(await Service.setSleepTimerEnd()); } catch (e) { set({ sleepError: String(e) }); notifyError(e, () => get().setSleepTimerEnd()); }
  },
  openDialog: (dialog) => set((s) => ({ dialog, nowPlayingOpen: dialog ? false : s.nowPlayingOpen })),
  openNowPlaying: (nowPlayingOpen, tab) => set((s) => ({ nowPlayingOpen, nowPlayingTab: tab ?? s.nowPlayingTab })),
  setNowPlayingTab: (nowPlayingTab) => set({ nowPlayingTab }),

  handleUICommand: (action) => {
    const s = get();
    if (["settings", "add", "playURL"].includes(action) && (s.dialog || (typeof document !== "undefined" && document.querySelector('[role="dialog"][aria-modal="true"]')))) return;
    switch (action) {
      case "settings": s.openSettings(true); break;
      case "zen": if (s.mediaKind === "podcast" && s.episode) s.openZen(!s.zenOpen); break;
      case "openSubtitles": if (s.mediaKind === "podcast" && s.episode) { s.openZen(false); s.openNowPlaying(true, "subtitles"); } break;
      case "toggle": s.togglePlay(); break;
      case "play":
        if (hasActiveLiveExitHandoff(s.mediaKind)) { if (liveExitIntent === "pause" || liveExitIntent === "initial-pause") applyLiveExitIntent("play", set); break; }
        if (s.playState !== "playing" && s.playState !== "connecting" && !pendingPlayback) s.togglePlay();
        break;
      case "pause":
        if (pendingPlayback) s.handleUICommand("stop");
        else if (hasActiveLiveExitHandoff(s.mediaKind)) { if (liveExitIntent === "play" || liveExitIntent === "initial-play") applyLiveExitIntent("pause", set); }
        else if (s.playState === "playing" || s.playState === "connecting") s.togglePlay();
        break;
      case "next": if (s.mediaKind === "podcast" && s.episode) s.skipPodcast(s.skipForward); break;
      case "previous": if (s.mediaKind === "podcast" && s.episode) s.skipPodcast(-s.skipBack); break;
      case "random": {
        const req = ++restoreSeq;
        void Service.search({ query: "", country: "", language: "", tag: "", minBitrate: 0, sort: "random", source: "all", limit: 2, offset: 0 })
          .then((res) => { if (req !== restoreSeq) return; const st = res.items.find((it) => it.stationuuid !== get().station?.stationuuid); if (st) return get().playStation(st); })
          .catch((e) => notifyError(e, () => get().handleUICommand("random")));
        break;
      }
      case "favorite":
        if (s.mediaKind === "radio" && s.station) void s.toggleFavorite(s.station);
        else if (s.mediaKind === "podcast" && s.episode && !s.podcastEphemeral) void usePodcast.getState().toggleSaveEpisode(s.episode);
        break;
      case "stop": {
        if (canFlushPodcast(s) && s.episode && !podcastProgressSuppressed) {
          podcastSessionEnded = true;
          void enqueuePodcastProgress(s.sessionId, s.episode.id, Math.max(0, Math.round(player.currentTimeSec() * 1000)), Math.max(0, Math.round(player.durationSec() * 1000)), podcastSessionCompleted, player.getPlaybackRate());
        } else podcastSessionEnded = true;
        stopProgressTimer(); setPendingPodcastSeek(null); restoreSeq++; liveModeOpSeq++; playSeq++; pendingPlayback = false; activeControlRequestId = null;
        const wasLiveOwned = liveEngineOwnsRadio || useLiveSubtitles.getState().state.active, prevSessionId = s.sessionId;
        liveEngineOwnsRadio = false; lastLivePlayInfo = null; player.stop();
        const liveStopId = useLiveSubtitles.getState().state.sessionId || useLiveSubtitles.getState().expectedSessionId || (wasLiveOwned ? prevSessionId : 0);
        if (liveStopId > 0 || useLiveSubtitles.getState().state.active) void useLiveSubtitles.getState().stop(liveStopId);
        if (wasLiveOwned && prevSessionId > 0) reportPlayback(() => Service.reportPlaybackState("idle", prevSessionId));
        usePlaybackTime.getState().reset(); void usePodcast.getState().cancelTranslation("");
        set({ playState: "idle", ...CLEAR_SESSION_META, zenOpen: false, podcastQueueMode: false, podcastExplicitNextIds: [], podcastSourceUrl: "" });
        break;
      }
      case "add": s.openDialog("add"); break;
      case "playURL": s.openDialog("url"); break;
    }
  },

  setSource: (source) => {
    restoreSeq++;
    sourceSave = sourceSave.then(() => Service.setLastSource(source)).catch((e) => notifyError(e, () => get().setSource(get().source)));
    if (isPodcastSource(source)) {
      if (searchTimer !== null) { clearTimeout(searchTimer); searchTimer = null; }
      searchSeq++; searchAbort?.abort(); searchAbort = null;
      set({ source, settingsOpen: false, loading: false, loadingMore: false });
      loadPodcastSource(source); return;
    }
    set({ source, settingsOpen: false });
    if (source === "subscriptions") void get().loadStationSources();
    if (source === "recordings") { void useRecording.getState().loadRecordings(); return; }
    void get().refresh();
  },

  loadStationSources: async () => {
    set({ stationSourcesLoading: true });
    try {
      const list = await Service.listStationSources();
      set((s) => ({ stationSources: list, stationSourcesLoading: false, selectedSourceId: s.selectedSourceId && !list.some((it) => it.id === s.selectedSourceId) ? "" : s.selectedSourceId }));
    } catch (e) { set({ stationSourcesLoading: false }); notifyError(e, () => get().loadStationSources()); }
  },
  selectStationSource: (selectedSourceId) => {
    restoreSeq++; set({ selectedSourceId, settingsOpen: false });
    if (get().source !== "subscriptions") get().setSource("subscriptions"); else void get().refresh();
  },
  refreshStationSource: async (sourceId) => {
    set((s) => ({ refreshingSourceIds: { ...s.refreshingSourceIds, [sourceId]: true } }));
    try {
      const updated = await Service.refreshStationSource(sourceId);
      set((s) => ({ stationSources: s.stationSources.map((src) => (src.id === updated.id ? updated : src)) }));
      if (get().source === "subscriptions") void get().refresh(true);
    } catch (e) { notifyError(e, () => get().refreshStationSource(sourceId)); void get().loadStationSources(); }
    finally { set((s) => { const next = { ...s.refreshingSourceIds }; delete next[sourceId]; return { refreshingSourceIds: next }; }); }
  },
  setStationSourceAutoRefresh: async (sourceId, enabled) => {
    try {
      const updated = await Service.setStationSourceAutoRefresh(sourceId, enabled);
      set((s) => ({ stationSources: s.stationSources.map((src) => (src.id === updated.id ? updated : src)) }));
    } catch (e) { notifyError(e); }
  },
  unsubscribeStationSource: async (sourceId) => {
    try {
      await Service.unsubscribeStationSource(sourceId);
      set((s) => ({ stationSources: s.stationSources.filter((src) => src.id !== sourceId), selectedSourceId: s.selectedSourceId === sourceId ? "" : s.selectedSourceId }));
      if (["subscriptions", "favorites", "history"].includes(get().source)) void get().refresh(true);
    } catch (e) { notifyError(e); }
  },

  setQuery: (query) => {
    restoreSeq++; searchSeq++; searchAbort?.abort(); searchAbort = null;
    set({ query, loading: true, loadingMore: false });
    if (searchTimer) clearTimeout(searchTimer);
    searchTimer = setTimeout(() => void get().refresh(), 200);
  },
  setFilter: (patch) => { restoreSeq++; set(patch); void get().refresh(); },
  clearSearch: () => { restoreSeq++; if (searchTimer) clearTimeout(searchTimer); set({ query: "", country: "", language: "", tag: "", minBitrate: 0 }); void get().refresh(); },
  refresh: (silent = false) => fetchStations(get, set, silent ? "silent" : "refresh"),
  loadMore: () => fetchStations(get, set, "more"),

  playStation: async (station) => {
    const uuid = station.stationuuid, current = findStation(get(), uuid) ?? station;
    try { await startPlayback(() => Service.playStation(uuid), current); }
    catch (e) {
      console.error("playStation failed", e);
      const retry = { station: findStation(get(), uuid) ?? current };
      playbackRetry = retry;
      notifyError(e, () => { if (playbackRetry === retry) playbackRetry = null; return get().playStation(retry.station); });
    }
  },
  playLastStation: async () => {
    const status = get().status;
    if (status?.lastMediaKind === "podcast" && status.lastEpisodeId) return get().playPodcastEpisode(status.lastEpisodeId);
    if (!status?.lastStationUUID) return;
    try { await startPlayback(() => Service.playStation(status.lastStationUUID)); }
    catch (e) { console.error("resume failed", e); notifyError(e, () => get().playLastStation()); }
  },
  playURL: async (url) => {
    try { await startPlayback(() => Service.playURL(url)); }
    catch (e) { console.error("playURL failed", e); notifyError(e, () => get().playURL(url)); throw e; }
  },
  playPodcastEpisode: async (episodeId, opts) => {
    const fromStart = Boolean(opts?.fromStart), hasStartAt = opts?.startAtMs !== undefined && Number.isFinite(opts.startAtMs);
    const consumedSeek = !hasStartAt && !fromStart && isPendingSeekState(get().playState) ? pendingPodcastSeekFor(episodeId) : null;
    const startAtMs = hasStartAt ? Math.max(0, Math.round(opts!.startAtMs!)) : consumedSeek?.positionMs;
    try {
      await startPodcastPlayback(
        () => (startAtMs !== undefined ? Service.podcastPlayEpisodeAt(episodeId, startAtMs) : Service.podcastPlayEpisode(episodeId, fromStart)),
        Boolean(opts?.queueMode), fromStart, null, hasStartAt, consumedSeek,
      );
    } catch (e) { console.error("playPodcastEpisode failed", e); notifyError(e, () => get().playPodcastEpisode(episodeId, opts)); }
  },
  playTransientPodcastEpisode: async (req, opts) => {
    void usePodcast.getState().cancelTranslation("");
    usePodcast.getState().clearEpisodeTranscriptState();
    const s = get();
    const consumedSeek = opts?.usePendingSeek && s.mediaKind === "podcast" && s.podcastEphemeral && s.episode && isPendingSeekState(s.playState) ? pendingPodcastSeekFor(s.episode.id) : null;
    try {
      await startPodcastPlayback(
        () => Service.podcastPlayTransient(consumedSeek === null ? req : { ...req, startAtMs: consumedSeek.positionMs }),
        false, false, req, consumedSeek === null && req.startAtMs !== undefined, consumedSeek,
      );
    } catch (e) { console.error("playTransientPodcastEpisode failed", e); notifyError(e, () => get().playTransientPodcastEpisode(req, opts)); }
  },

  openDeepLink: async (raw) => {
    const seq = ++deepLinkSeq;
    set(CLEAR_DEEP_LINK);
    try {
      const target = await Service.resolveDeepLink(raw);
      if (seq !== deepLinkSeq) return;
      if (target.kind === "station" && target.station) { set({ ...CLEAR_DEEP_LINK, settingsOpen: false }); await get().playStation(target.station); }
      else if (target.kind === "station_delisted") notifyError(m.deepLinkStationDelisted());
      else if (target.kind === "podcast_show" && target.feedId) { set({ ...CLEAR_DEEP_LINK, settingsOpen: false }); get().setSource("podcast-subscriptions"); await usePodcast.getState().openShow(target.feedId); }
      else if (target.kind === "podcast_episode" && target.episodeId) {
        set({ ...CLEAR_DEEP_LINK, settingsOpen: false }); get().setSource("podcast-subscriptions");
        if (target.feedId) void usePodcast.getState().openShow(target.feedId);
        await get().playPodcastEpisode(target.episodeId, { startAtMs: target.startAtMs });
      } else if (["custom_station_confirm", "podcast_show_confirm", "podcast_episode_confirm"].includes(target.kind)) {
        set({ ...CLEAR_DEEP_LINK, pendingDeepLink: target, settingsOpen: false });
      }
    } catch (e) { if (seq === deepLinkSeq) notifyError(e); }
  },
  confirmDeepLink: async (mode = "play") => {
    const target = get().pendingDeepLink;
    if (!target || get().deepLinkBusy) return;
    const seq = deepLinkSeq;
    set({ deepLinkBusy: true });
    try {
      if (target.kind === "custom_station_confirm" && target.customUrl) {
        if (mode === "save") {
          const saved = await Service.addCustomStation(target.customName || target.host || "Custom Station", target.customUrl, target.customHomepage || "");
          if (seq !== deepLinkSeq || get().pendingDeepLink !== target) return;
          set(CLEAR_DEEP_LINK); await get().playStation(saved);
        } else { deepLinkSeq++; set(CLEAR_DEEP_LINK); await get().playURL(target.customUrl); }
      } else if (target.kind === "podcast_show_confirm") {
        deepLinkSeq++; set(CLEAR_DEEP_LINK); get().setSource("podcast-discover");
        await usePodcast.getState().openBrowseShow(target.feedUrl || target.fallbackUrl || "", target.feedUrl ? target.fallbackUrl || "" : "");
      } else if (target.kind === "podcast_episode_confirm") {
        const ep = await Service.resolveConfirmedPodcastEpisode(target.feedUrl || "", target.fallbackUrl || "", target.guid || "", target.enclosure || "", target.startAtMs ?? null);
        if (seq === deepLinkSeq && get().pendingDeepLink === target) set({ resolvedDeepLinkEpisode: ep, deepLinkBusy: false });
      } else set(CLEAR_DEEP_LINK);
    } catch (e) { if (seq === deepLinkSeq && get().pendingDeepLink === target) { set({ deepLinkBusy: false }); notifyError(e); } }
  },
  playResolvedDeepLinkEpisode: async () => {
    const ep = get().resolvedDeepLinkEpisode;
    if (!ep) return;
    deepLinkSeq++; set(CLEAR_DEEP_LINK); await get().playTransientPodcastEpisode(ep);
  },
  dismissDeepLink: () => { deepLinkSeq++; set(CLEAR_DEEP_LINK); },

  seekPodcast: (seconds) => runPodcastSeek(get, () => player.seek(seconds)),
  skipPodcast: (deltaSeconds) => runPodcastSeek(get, () => player.skipBy(deltaSeconds)),
  setPodcastRate: (rate) => {
    const clamped = Math.min(3.0, Math.max(0.5, Math.round(rate * 100) / 100));
    player.setPlaybackRate(clamped);
    void useSettings.getState().update({ podcastSpeed: clamped });
    const s = get();
    if (s.mediaKind === "podcast" && s.episode) void s.flushPodcastProgress(false);
    pushControlStatus();
  },
  flushPodcastProgress: async (completed = false) => {
    const s = get();
    if (!canFlushPodcast(s) || !s.episode || (podcastProgressSuppressed && !completed)) { await podcastProgressQueue; return; }
    await enqueuePodcastProgress(s.sessionId, s.episode.id, Math.max(0, Math.round(player.currentTimeSec() * 1000)), Math.max(0, Math.round(player.durationSec() * 1000)), completed, player.getPlaybackRate());
  },

  togglePlay: () => {
    restoreSeq++;
    const s = get();
    if (hasActiveLiveExitHandoff(s.mediaKind)) {
      if (liveExitIntent === "play" || liveExitIntent === "initial-play") return applyLiveExitIntent("pause", set);
      if (liveExitIntent === "pause" || liveExitIntent === "initial-pause") return applyLiveExitIntent("play", set);
    }
    if (s.playState === "connecting") return s.handleUICommand("stop");
    if (s.mediaKind === "podcast" && s.playState === "paused") podcastProgressSuppressed = false;
    if (s.playState === "idle" || s.playState === "failed" || s.playState === "ready") {
      if (s.mediaKind === "podcast" && s.episode) {
        if (s.podcastEphemeral && s.podcastTransientRequest) void s.playTransientPodcastEpisode(s.podcastTransientRequest, { usePendingSeek: true });
        else void s.playPodcastEpisode(s.episode.id, { queueMode: s.podcastQueueMode });
      } else if (s.station?.stationuuid) void s.playStation(s.station);
      else if (s.station?.url) void s.playURL(s.station.url).catch(() => {});
      else void s.playLastStation();
      return;
    }
    if (s.mediaKind === "podcast" && s.playState === "playing") void s.flushPodcastProgress(false);
    if (s.mediaKind === "radio" && (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active)) { void useLiveSubtitles.getState().togglePause(); return; }
    if (s.mediaKind === "radio" && s.playState === "paused" && player.state !== "paused") {
      if (s.station?.stationuuid) void s.playStation(s.station);
      else if (s.station?.url) void s.playURL(s.station.url).catch(() => {});
      return;
    }
    player.toggle();
  },

  toggleLiveSubtitles: async () => {
    const settings = useSettings.getState().value;
    const liveSt = useLiveSubtitles.getState().state;
    if (settings.liveSubtitleEnabled && isLiveAsrActive(liveSt) && !settings.subtitleShowBar) {
      await useSettings.getState().update({ subtitleShowBar: true }); return;
    }
    await get().setLiveSubtitleEnabled(!settings.liveSubtitleEnabled);
  },
  setLiveSubtitleEnabled: async (enabled: boolean) => {
    if (!enabled) return get().exitLiveSubtitles();
    const opSeq = ++liveModeOpSeq, myPlaySeq = playSeq, myKey = get().station ? get().station!.stationuuid || get().station!.url : "";
    await useSettings.getState().update({ liveSubtitleEnabled: true, subtitleShowBar: true });
    if (opSeq !== liveModeOpSeq || myPlaySeq !== playSeq || !useSettings.getState().value.liveSubtitleEnabled) return;
    const cur = get();
    if (cur.mediaKind !== "radio" || !cur.station || (cur.station.stationuuid || cur.station.url) !== myKey) return;
    const liveSt = useLiveSubtitles.getState().state;
    if (liveEngineOwnsRadio && liveSt.active && liveSt.sessionId === cur.sessionId && cur.sessionId > 0) {
      await useLiveSubtitles.getState().setASREnabled(true);
      return;
    }
    if (cur.playState === "playing" || cur.playState === "connecting") {
      if (cur.station.stationuuid) await get().playStation(cur.station); else if (cur.station.url) await get().playURL(cur.station.url);
    } else if (cur.playState === "paused") { liveEngineOwnsRadio = false; player.stop(); set({ playState: "paused" }); }
  },
  exitLiveSubtitles: async () => {
    const s = get(), opSeq = ++liveModeOpSeq, myPlaySeq = playSeq, myKey = s.station ? s.station.stationuuid || s.station.url : "";
    liveExitInFlightOpSeq = opSeq;
    liveExitIntent = s.playState === "playing" || s.playState === "connecting" ? "initial-play" : s.playState === "paused" ? "initial-pause" : "none";
    const stillValid = () => opSeq === liveModeOpSeq && myPlaySeq === playSeq && !useSettings.getState().value.liveSubtitleEnabled;
    try {
      await useSettings.getState().update({ liveSubtitleEnabled: false });
      if (!stillValid()) return;
      const after = get();
      if (after.mediaKind !== "radio" || !after.station || (after.station.stationuuid || after.station.url) !== myKey) return;
      if (liveExitIntent === "initial-play" && after.playState === "paused") liveExitIntent = "initial-pause";
      if (after.zenOpen) set({ zenOpen: false });
      const keepTimeshift = Boolean(useSettings.getState().value.timeshiftEnabled) || useRecording.getState().state.active;
      const liveSt = useLiveSubtitles.getState().state;
      if (keepTimeshift && liveEngineOwnsRadio && liveSt.active && liveSt.sessionId === after.sessionId && after.sessionId > 0) {
        await useLiveSubtitles.getState().setASREnabled(false);
        return;
      }
      liveEngineOwnsRadio = false;
      await useLiveSubtitles.getState().stop();
      if (!stillValid()) return;
      const cur = get();
      if (cur.mediaKind !== "radio" || !cur.station || (cur.station.stationuuid || cur.station.url) !== myKey) return;
      const intent = liveExitIntent as LiveExitIntent;
      if (intent === "play" || (intent === "initial-play" && cur.playState !== "paused")) {
        if (cur.station.stationuuid) await get().playStation(cur.station); else if (cur.station.url) await get().playURL(cur.station.url);
      } else if (intent === "pause" || intent === "initial-pause" || cur.playState === "paused") set({ playState: "paused", playbackError: "" });
    } finally { if (liveExitInFlightOpSeq === opSeq) { liveExitInFlightOpSeq = 0; liveExitIntent = "none"; } }
  },
  setTimeshiftEnabled: async (enabled: boolean) => {
    const s = get(), opSeq = ++liveModeOpSeq, myPlaySeq = playSeq, myKey = s.station ? s.station.stationuuid || s.station.url : "";
    if (!enabled) {
      liveExitInFlightOpSeq = opSeq;
      liveExitIntent = s.playState === "playing" || s.playState === "connecting" ? "initial-play" : s.playState === "paused" ? "initial-pause" : "none";
    }
    const stillValid = () => opSeq === liveModeOpSeq && myPlaySeq === playSeq && Boolean(useSettings.getState().value.timeshiftEnabled) === enabled;
    try {
      await useSettings.getState().update({ timeshiftEnabled: enabled });
      if (!stillValid()) return;
      const cur = get();
      if (cur.mediaKind !== "radio" || !cur.station || (cur.station.stationuuid || cur.station.url) !== myKey) return;
      if (enabled) {
        if (liveEngineOwnsRadio && useLiveSubtitles.getState().state.active) return;
        if (cur.playState === "playing" || cur.playState === "connecting") {
          if (cur.station.stationuuid) await get().playStation(cur.station); else if (cur.station.url) await get().playURL(cur.station.url);
        }
        return;
      }
      if (useSettings.getState().value.liveSubtitleEnabled || useRecording.getState().state.active) return;
      if (!liveEngineOwnsRadio && !useLiveSubtitles.getState().state.active) return;
      if (liveExitIntent === "initial-play" && cur.playState === "paused") liveExitIntent = "initial-pause";
      liveEngineOwnsRadio = false;
      await useLiveSubtitles.getState().stop();
      if (!stillValid()) return;
      const after = get();
      if (after.mediaKind !== "radio" || !after.station || (after.station.stationuuid || after.station.url) !== myKey) return;
      const intent = liveExitIntent as LiveExitIntent;
      if (intent === "play" || (intent === "initial-play" && after.playState !== "paused")) {
        if (after.station.stationuuid) await get().playStation(after.station); else if (after.station.url) await get().playURL(after.station.url);
      } else if (intent === "pause" || intent === "initial-pause" || after.playState === "paused") set({ playState: "paused", playbackError: "" });
    } finally { if (liveExitInFlightOpSeq === opSeq) { liveExitInFlightOpSeq = 0; liveExitIntent = "none"; } }
  },
  seekLiveByMs: async (deltaMs: number) => {
    const s = get();
    if (s.mediaKind !== "radio" || !useLiveSubtitles.getState().state.active) return;
    await useLiveSubtitles.getState().seekByMs(deltaMs);
  },
  jumpLiveToLive: async () => {
    const s = get();
    if (s.mediaKind !== "radio" || !useLiveSubtitles.getState().state.active) return;
    await useLiveSubtitles.getState().jumpToLive();
  },
  startRadioRecording: async (mode = "now", preRollSecs = 0) => {
    const s = get();
    if (s.mediaKind !== "radio" || !s.station || s.sessionId <= 0) return;
    const mySessionId = s.sessionId, myPlaySeq = playSeq, myTakeoverOp = ++takeoverOpSeq;
    const isCurrentTakeover = () => {
      const cur = get();
      return cur.sessionId === mySessionId && playSeq === myPlaySeq && cur.mediaKind === "radio" && takeoverOpSeq === myTakeoverOp;
    };
    const { volume, muted } = s;
    useLiveSubtitles.getState().setVolume(volume, muted);
    const st = await useRecording.getState().startRecording(mySessionId, mode, preRollSecs);
    if (!st) {
      // If a newer retry failed after an earlier superseded takeover already stopped WebView,
      // reconcile audio so the listener isn't left silent when Go has no active output.
      if (isCurrentTakeover() && liveEngineOwnsRadio && !useLiveSubtitles.getState().state.active) {
        const snap = await Service.getLiveSubtitleSnapshot?.().catch(() => null);
        if (isCurrentTakeover() && !snap?.state?.active) {
          const cur = get();
          liveEngineOwnsRadio = false;
          set({ sourceId: 0 });
          if (cur.playState !== "paused" && cur.station && lastLivePlayInfo?.sessionId === mySessionId) {
            player.play({ ...lastLivePlayInfo, station: cur.station });
          }
        }
      }
      return;
    }
    if (st.temporaryLive) {
      const takeoverRunId = st.takeoverRunId ?? 0;
      if (!isCurrentTakeover()) {
        if (takeoverRunId > 0) void Service.cancelPendingTakeoverRecording?.(mySessionId, takeoverRunId).catch(() => {});
        return;
      }
      // Read live paused state RIGHT BEFORE stopping WebView (may have changed during pre-warm wait).
      const wasPaused = get().playState === "paused";
      // Phase 2 of two-phase takeover: stop WebView FIRST (avoiding dual audio), then release Go hold
      // while preserving whether the user is currently paused or playing.
      liveEngineOwnsRadio = true;
      player.stop();
      set({ sourceId: 1 });
      try {
        const confirmed = await Service.confirmLiveTakeover?.(mySessionId, takeoverRunId, wasPaused);
        if (confirmed && isCurrentTakeover()) {
          useLiveSubtitles.getState().applyStateEvent(confirmed);
        }
      } catch (e) {
        // Re-verify session, playSeq, AND takeoverOpSeq before mutating playback ownership or WebView.
        if (!isCurrentTakeover()) {
          if (takeoverRunId > 0) void Service.cancelPendingTakeoverRecording?.(mySessionId, takeoverRunId).catch(() => {});
          return;
        }
        // Check if backend actually confirmed before IPC failed so we never cause dual audio.
        const snap = await Service.getLiveSubtitleSnapshot?.().catch(() => null);
        if (!isCurrentTakeover()) {
          if (takeoverRunId > 0) void Service.cancelPendingTakeoverRecording?.(mySessionId, takeoverRunId).catch(() => {});
          return;
        }
        if (snap?.state?.active && snap.state.sessionId === mySessionId && !snap.state.pendingTakeover) {
          useLiveSubtitles.getState().applySnapshot(snap);
          return;
        }
        // Only restore WebView after backend positively confirms Go is NOT outputting audio
        // AND no newer takeover request on this session has superseded this one.
        const cancelStatus = takeoverRunId > 0
          ? await Service.cancelPendingTakeoverRecording?.(mySessionId, takeoverRunId).catch(() => "unknown")
          : "gone";
        if (!isCurrentTakeover()) {
          return;
        }
        if (cancelStatus === "confirmed") {
          const latest = await Service.getLiveSubtitleSnapshot?.().catch(() => null);
          if (latest && isCurrentTakeover()) useLiveSubtitles.getState().applySnapshot(latest);
          return;
        }
        if (cancelStatus === "cancelled" || cancelStatus === "gone") {
          const afterCancel = get();
          liveEngineOwnsRadio = false;
          if (!wasPaused && afterCancel.station && lastLivePlayInfo?.sessionId === mySessionId) {
            set({ sourceId: 0 });
            player.play({ ...lastLivePlayInfo, station: afterCancel.station });
          } else {
            set({ sourceId: 0 });
          }
        }
        notifyError(e);
      }
    }
  },
  stopRadioRecording: async () => {
    await useRecording.getState().stopRecording();
  },
  saveRadioClip: async (durationSecs = 30) => {
    const s = get();
    if (s.mediaKind !== "radio" || !s.station || s.sessionId <= 0) return;
    await useRecording.getState().saveClip(s.sessionId, durationSecs);
  },

  setVolume: (volume) => {
    volumeTouched = true; mutedTouched = true; volumeDirty = true;
    volume = Math.min(100, Math.max(0, Math.round(volume)));
    if (volume > 0) lastNonZeroVolume = volume;
    set({ volume, muted: volume === 0 });
    player.setMuted(volume === 0); player.setVolume(volume);
    useLiveSubtitles.getState().setVolume(volume, volume === 0);
    try { localStorage.setItem(VOLUME_KEY, String(volume)); } catch { /* ignore */ }
    if (volumeTimer) clearTimeout(volumeTimer);
    volumeTimer = setTimeout(() => void get().flushVolume(), 500);
    scheduleControlStatusPush(CONTROL_VOLUME_PUSH_MS);
  },
  setMuted: (muted) => {
    mutedTouched = true;
    const s = get();
    if (muted) {
      if (s.volume > 0) lastNonZeroVolume = s.volume;
      set({ muted: true }); player.setMuted(true); useLiveSubtitles.getState().setVolume(s.volume, true);
    } else if (s.volume === 0) s.setVolume(lastNonZeroVolume > 0 ? lastNonZeroVolume : 80);
    else { set({ muted: false }); player.setMuted(false); useLiveSubtitles.getState().setVolume(s.volume, false); }
    pushControlStatus();
  },
  toggleMute: () => { const s = get(); s.setMuted(!(s.muted || s.volume === 0)); },
  flushVolume: async () => {
    if (volumeTimer === null && !volumeDirty) return;
    try { await persistVolumeStrict(); } catch (e) { notifyError(e, () => get().setVolume(get().volume)); }
  },
  toggleFavorite: async (station) => { if (station.stationuuid) await mutateFavorite(station.stationuuid, (cur) => !cur, { fallbackStation: station }); },
  removeHistory: async (station) => {
    try { await Service.removeHistory(station.stationuuid); if (get().source === "history") await get().refresh(); }
    catch (e) { notifyError(e, () => get().removeHistory(station)); }
  },
  removeCustomStation: async (station) => {
    try { await Service.removeCustomStation(station.stationuuid); await get().refresh(); }
    catch (e) { notifyError(e, () => get().removeCustomStation(station)); }
  },
  syncNow: () => {
    catalogRevision++;
    set((s) => ({ syncProgress: null, status: s.status ? { ...s.status, syncing: true } : s.status }));
    Service.syncNow().catch((e) => {
      set((s) => ({ status: s.status ? { ...s.status, syncing: false } : s.status }));
      console.error("sync failed", e); notifyError(e, () => get().syncNow());
    });
  },

  init: async () => {
    if (initialized) return;
    initialized = true;
    const restore = restoreSeq;
    usePodcast.getState().initListeners();
    useLiveSubtitles.getState().init();
    useRecording.getState().init();

    let prevLiveActive = false, prevLiveState = "", prevOverflowNotice = 0;
    useLiveSubtitles.subscribe((live) => {
      const st = live.state;
      if (st.pendingTakeover) return;
      if (live.overflowNoticeAt > 0 && live.overflowNoticeAt !== prevOverflowNotice) {
        prevOverflowNotice = live.overflowNoticeAt;
        if (!isLiveAsrActive(st) && st.active) {
          notifyInfo(m.timeshiftOverflowNotice());
          useLiveSubtitles.getState().dismissOverflowNotice();
        }
      }
      if (st.active === prevLiveActive && st.state === prevLiveState) return;
      const wasActive = prevLiveActive;
      prevLiveActive = st.active; prevLiveState = st.state;
      const s = get();
      if (s.mediaKind !== "radio") return;
      if (!st.active) {
        if (wasActive && liveEngineOwnsRadio) {
          liveEngineOwnsRadio = false;
          if (st.state === "failed" && st.error === "radio:timeshiftRequiresFfmpeg" && !useSettings.getState().value.liveSubtitleEnabled && lastLivePlayInfo && lastLivePlayInfo.sessionId === s.sessionId && s.station) {
            const fallbackInfo = lastLivePlayInfo;
            useLiveSubtitles.getState().clearLocal();
            set({ sourceId: 0, playbackError: "", playState: "connecting" });
            player.play({ ...fallbackInfo, station: s.station });
            notifyInfo(m.timeshiftFallbackFfmpeg());
            return;
          }
          set(st.state === "failed" ? { playState: "failed", playbackError: st.error || "radio:errorDisconnected" } : { playState: "idle", playbackError: "" });
        }
        return;
      }
      liveEngineOwnsRadio = true;
      const mapped: PlayState = st.state === "playing" ? "playing" : st.state === "paused" ? "paused" : st.state === "failed" ? "failed" : "connecting";
      if (hasActiveLiveExitHandoff(s.mediaKind) && (liveExitIntent === "initial-play" || liveExitIntent === "initial-pause")) {
        if (mapped === "paused") liveExitIntent = "initial-pause";
        else if (mapped === "playing" || mapped === "connecting") liveExitIntent = "initial-play";
      }
      set({ playState: mapped, playbackError: st.state === "failed" ? st.error || "radio:errorDisconnected" : "" });
    });

    player.onSource = (sessionId, sourceId, candidate, station) => {
      if (sessionId !== get().sessionId) return;
      const current = get().station;
      set({ sourceId, title: "", icyName: "", artworkUrl: "", station: current && !station.stationuuid ? { ...current, name: station.name } : current });
      reportPlayback(() => Service.reportPlaybackSource(sessionId, sourceId, candidate));
    };

    player.onSnapshot = (snap) => {
      const s = get();
      if (snap.mode === "vod") {
        if (snap.state === "playing") podcastProgressSuppressed = false;
        const nextEpisode = snap.episode && s.episode && snap.episode.id === s.episode.id ? preserveEpisodeFlags(snap.episode, s.episode, true) : (snap.episode ?? s.episode);
        set({ playState: snap.state, playbackError: snap.error, episode: nextEpisode });
      } else {
        if (s.mediaKind === "radio" && (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active)) return;
        const cur = s.station, id = snap.station?.stationuuid || snap.station?.url;
        const same = id && (id === (cur?.stationuuid || cur?.url) || (cur && !cur.stationuuid && cur.url === snap.station?.url));
        set({ playState: snap.state, playbackError: snap.error, station: same ? cur : snap.station ?? cur });
      }
      if (snap.state === "idle" || snap.state === "failed") stopProgressTimer();
      const sessionId = get().sessionId;
      reportPlayback(() => Service.reportPlaybackState(snap.state, sessionId));
    };

    player.onTime = (timeSnap) => usePlaybackTime.getState().setSnapshot(timeSnap);
    player.onVodCompletionThreshold = (ep, sessionId) => {
      if (sessionId <= 0 || sessionId !== get().sessionId) return;
      podcastSessionCompleted = true;
      set((st) => ({ episode: st.episode?.id === ep.id ? { ...st.episode, completed: true } : st.episode }));
      void enqueuePodcastProgress(sessionId, ep.id, Math.round(player.currentTimeSec() * 1000), Math.round(player.durationSec() * 1000), true, player.getPlaybackRate());
    };
    player.onVodEnded = (ep, sessionId) => {
      const s = get();
      if (sessionId <= 0 || sessionId !== s.sessionId) return;
      stopProgressTimer(); setPendingPodcastSeek(null);
      const endPlaySeq = playSeq, allowAutoNext = !pendingPlayback;
      podcastSessionCompleted = true; podcastSessionEnded = true;
      const durMs = Math.round(player.durationSec() * 1000) || ep.observedDurationMs || ep.durationMs || 0;
      set((st) => ({
        episode: st.episode?.id === ep.id ? { ...st.episode, completed: true, positionMs: durMs } : st.episode,
        sessionId: st.sessionId === sessionId ? 0 : st.sessionId,
      }));
      void enqueuePodcastProgress(sessionId, ep.id, durMs, durMs, true, player.getPlaybackRate());
      const fallbackSleep = s.sleepTimer.mode === "end";
      const consumeSleep = async () => {
        if (typeof Service.consumeSleepTimerEnd === "function") {
          try { const res = await Service.consumeSleepTimerEnd(sessionId); applySleepTimer(res.timer); return Boolean(res.consumed); }
          catch { return fallbackSleep || get().sleepTimer.mode === "end"; }
        }
        if (fallbackSleep) void Service.setSleepTimer(0).then(applySleepTimer).catch(() => {});
        return fallbackSleep;
      };
      if (s.podcastEphemeral) { void consumeSleep(); return; }
      void (async () => {
        const sleepAtEnd = await consumeSleep();
        let nextId = "";
        if (s.podcastQueueMode) { try { nextId = await Service.podcastQueueConsume(ep.id); } catch { nextId = ""; } }
        else if (s.podcastExplicitNextIds.length > 0) {
          try {
            const q = await Service.podcastListQueue(), idx = q.findIndex((it) => it.id === ep.id), cand = idx >= 0 ? q[idx + 1] : q[0];
            if (cand && cand.id !== ep.id && s.podcastExplicitNextIds.includes(cand.id)) nextId = cand.id;
          } catch { nextId = ""; }
        }
        if (allowAutoNext && !pendingPlayback && playSeq === endPlaySeq && !sleepAtEnd && useSettings.getState().value.podcastAutoNext && nextId) {
          await get().playPodcastEpisode(nextId, { queueMode: true });
        }
      })();
    };

    events.mediaCommand.on((a: string) => get().handleUICommand(a));
    events.mediaSeek.on((posMs: number) => { if (get().mediaKind === "podcast") get().seekPodcast(posMs / 1000); });
    events.uiCommand.on((a: string) => get().handleUICommand(a));
    events.controlRequest.on((req: ControlFrontendRequest) => {
      void handleControlRequest(req).then((r) => Service.respondControlRequest(r)).catch((e) => void Service.respondControlRequest(ctrlFail(req, "internal_error", String(e))).catch(() => {}));
    });
    controlFrontendReady = true;
    void Service.setControlFrontendReady(true).catch(() => {});
    if (typeof window !== "undefined") window.addEventListener("beforeunload", () => {
      controlFrontendReady = false;
      clearControlStatusPushTimer();
      void Service.setControlFrontendReady(false).catch(() => {});
    });
    events.playbackRecovery.on(() => player.recover());
    events.sleepTimerChanged.on(applySleepTimer);
    void Service.getSleepTimer().then(applySleepTimer).catch(() => {});
    events.podcastEpisodesMarked?.on((ev) => applyExplicitEpisodeMark(ev.episodeIds ?? [], Boolean(ev.played)));
    events.podcastChanged.on((reason: string) => {
      if (!["episodes", "queue", "queue_cleared", "feeds", "downloads"].includes(reason)) return;
      episodeEventGen++;
      const st = get();
      if (st.mediaKind === "podcast" && st.episode && !st.podcastEphemeral) refreshActiveEpisode(st.episode.id, st.sessionId);
    });
    events.icyMeta.on(applyMetadata);
    events.stationSourcesChanged?.on(() => { void get().loadStationSources(); if (get().source === "subscriptions") void get().refresh(true); });
    events.radioLibraryChanged?.on(({ kind, stationUuid }) => {
      if (kind === "removed" && stationUuid) {
        catalogRevision++;
        if (favoriteReads.has("playback")) removedDuringPlaybackRead.add(stationUuid);
        if (playbackRetry?.station.stationuuid === stationUuid) playbackRetry = null;
        set((s) => ({
          station: s.station?.stationuuid === stationUuid ? asTemporaryStream(s.station) : s.station,
          status: s.status?.lastStationUUID === stationUuid ? { ...s.status, lastStationUUID: "" } : s.status,
        }));
      }
      if (kind !== "history" || get().source === "history") void get().refresh(true);
    });
    events.syncStarted?.on(() => { catalogRevision++; set((s) => ({ syncProgress: null, status: s.status ? { ...s.status, syncing: true } : s.status })); });
    events.syncProgress.on((p: Progress) => set({ syncProgress: p }));
    events.syncDone.on((r: SyncResult) => {
      const revision = ++catalogRevision;
      if (r.error) notifyError(r.error, () => get().syncNow(), r.userRequested ? "action" : "background");
      set((s) => ({ syncProgress: null, lastSyncResult: r, status: s.status ? { ...s.status, syncing: r.phase === "bootstrap" } : s.status }));
      if (!r.error) { void get().refresh(true); void Service.getStatus().then((status) => { if (revision === catalogRevision) set({ status }); }).catch(() => {}); }
    });

    const drainDeepLinks = async () => {
      try {
        const links = await Service.takeDeepLinks();
        if (links.length > 0) { restoreSeq++; await get().openDeepLink(links[links.length - 1]!); return true; }
      } catch { /* ignore */ }
      return false;
    };
    events.deepLinkPending.on(() => void drainDeepLinks());

    try {
      await useSettings.getState().load();
      const resume = useSettings.getState().value.resume, revision = catalogRevision;
      let status = await Service.getStatus();
      if (revision !== catalogRevision) status = await Service.getStatus();
      if (!volumeTouched) {
        let volume = status.volume;
        try { const saved = localStorage.getItem(VOLUME_KEY); if (saved !== null && /^\d+$/.test(saved) && Number(saved) <= 100) volume = Number(saved); } catch { /* ignore */ }
        if (volume > 0) lastNonZeroVolume = volume;
        const nextMuted = mutedTouched ? get().muted : volume === 0;
        if (!nextMuted && volume === 0) {
          volume = lastNonZeroVolume > 0 ? lastNonZeroVolume : 80;
          try { localStorage.setItem(VOLUME_KEY, String(volume)); } catch { /* ignore */ }
        }
        set({ volume, muted: nextMuted, status });
        player.setMuted(nextMuted); player.setVolume(volume);
        if (volume !== status.volume) { volumeDirty = true; void persistVolumeStrict().catch(() => {}); }
      } else set({ status });

      if (resume !== "off" && restore === restoreSeq) {
        const src = status.lastSource as Source;
        if (VALID_SOURCES.includes(src)) set({ source: src });
        if (src === "subscriptions") void get().loadStationSources();
      }
      const hadColdDeepLink = await drainDeepLinks();
      if (!hadColdDeepLink && resume !== "off" && restore === restoreSeq) {
        if (status.lastMediaKind === "podcast" && status.lastEpisodeId) {
          try {
            const info = await Service.podcastGetPlayInfo(status.lastEpisodeId);
            if (restore === restoreSeq) {
              if (resume === "play") await get().playPodcastEpisode(info.episode.id);
              else {
                player.armVod(buildVodPlayInfo(info, 0));
                set({ mediaKind: "podcast", episode: info.episode, podcastShowSettings: info.showSettings, podcastOffline: info.offline, skipBack: info.skipBack || 15, skipForward: info.skipForward || 15, title: info.episode.title, icyName: info.episode.feedTitle, artworkUrl: info.episode.feedImage });
              }
            }
          } catch { /* vanished */ }
        } else if (status.lastStationUUID) {
          const favorites = trackFavoriteRead("playback");
          try {
            const info = await Service.getPlayInfo(status.lastStationUUID);
            if (info.candidates.length > 0 && restore === restoreSeq && !removedDuringPlaybackRead.has(info.station.stationuuid)) {
              const station = mergeFavorite(info.station, favorites);
              if (resume === "play") await get().playStation(station); else { player.arm(station, info.candidates); set({ station }); }
            }
          } catch { /* vanished */ } finally { finishFavoriteRead("playback", favorites); }
        }
      }
    } catch (e) { console.error("getStatus failed", e); notifyError(e); }

    const activeSource = get().source;
    if (activeSource === "recordings") void useRecording.getState().loadRecordings();
    else if (isPodcastSource(activeSource)) loadPodcastSource(activeSource, true);
    else void get().refresh();
  },
}));

setPodcastStoreHooks({
  onQueueNext: (episodeId, afterEpisodeId) => {
    const s = useRadio.getState();
    if (s.mediaKind === "podcast" && s.episode && s.episode.id !== episodeId && (!afterEpisodeId || afterEpisodeId === s.episode.id) && !s.podcastQueueMode) {
      useRadio.setState({ podcastExplicitNextIds: [episodeId, ...s.podcastExplicitNextIds.filter((id) => id !== episodeId)] });
    }
  },
  onQueueRemoved: (episodeId) => {
    const s = useRadio.getState();
    if (s.podcastExplicitNextIds.includes(episodeId)) useRadio.setState({ podcastExplicitNextIds: s.podcastExplicitNextIds.filter((id) => id !== episodeId) });
  },
  onQueueCleared: () => { if (useRadio.getState().podcastExplicitNextIds.length > 0) useRadio.setState({ podcastExplicitNextIds: [] }); },
  onEpisodeSaved: (episodeId, saved) => {
    const s = useRadio.getState();
    if (s.mediaKind === "podcast" && s.episode?.id === episodeId) useRadio.setState({ episode: { ...s.episode, saved } });
  },
  onLocalAudioInvalidated: (itemId, { removed, mediaChanged }) => {
    const s = useRadio.getState();
    if (s.mediaKind !== "podcast" || s.episode?.id !== itemId) return;
    podcastProgressSuppressed = true; podcastSessionEnded = true;
    stopProgressTimer(); setPendingPodcastSeek(null); restoreSeq++; playSeq++; pendingPlayback = false; activeControlRequestId = null;
    player.stop(); usePlaybackTime.getState().reset();
    useRadio.setState(
      removed
        ? { mediaKind: "radio", playState: "idle", zenOpen: false, nowPlayingOpen: false, ...CLEAR_PODCAST_META, ...CLEAR_SESSION_META }
        : { sessionId: 0, sourceId: 0, playState: "idle", playbackError: "", zenOpen: false, podcastSourceUrl: "", ...(mediaChanged ? { episode: { ...s.episode, durationMs: 0 } } : {}) },
    );
  },
});
