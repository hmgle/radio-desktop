import { useSettings } from "./settings";
import { create } from "zustand";
import { Service, events } from "./mygo";
import type {
  ControlFrontendRequest,
  ControlFrontendResponse,
  DeepLinkTarget,
  PlaybackMeta,
  PlaybackStatus,
  PlayInfo,
  PodcastEpisodeDetail,
  PodcastPlayInfo,
  PodcastShowSettings,
  PodcastTransientEpisode,
  Progress,
  Station,
  StationSource,
  Status,
  SyncResult,
  SleepTimer,
} from "./mygo";
import { player, type PlayState } from "./player";
import { notifyError, notifyInfo } from "./notifications";
import { messages as m } from "./locales";
import { formatTimeSec } from "./components/podcast/format";
import { callWithSignal, isAbortError } from "./cancellable";
import { useLiveSubtitles } from "./stores/liveSubtitles";
import { usePlaybackTime } from "./stores/playbackTime";
import { setPodcastStoreHooks, usePodcast } from "./stores/podcast";

export type RadioSource = "all" | "favorites" | "history" | "custom" | "subscriptions";
export type PodcastNavSource =
  | "podcast-subscriptions"
  | "podcast-discover"
  | "podcast-library"
  | "podcast-queue"
  | "podcast-downloads"
  | "podcast-local";
export type Source = RadioSource | PodcastNavSource;
export type SortKey = "popularity" | "votes" | "name" | "bitrate" | "random";
export type MediaKind = "radio" | "podcast";
export type NowPlayingTab = "notes" | "chapters" | "bookmarks" | "subtitles";

export function isPodcastSource(s: Source): s is PodcastNavSource {
  return s.startsWith("podcast-");
}

export function isMatchingPodcastEpisode(
  state: Pick<RadioState, "mediaKind" | "episode" | "podcastSourceUrl">,
  candidate: { url?: string; guid?: string; feedId?: string },
): boolean {
  if (state.mediaKind !== "podcast" || !state.episode) return false;
  if (candidate.url && (state.episode.url === candidate.url || state.podcastSourceUrl === candidate.url)) {
    return true;
  }
  if (
    candidate.guid &&
    state.episode.guid === candidate.guid &&
    candidate.feedId &&
    state.episode.feedId === candidate.feedId
  ) {
    return true;
  }
  return false;
}

const PAGE_SIZE = 50;
const VOLUME_KEY = "radio.volume";
const PROGRESS_COMMIT_MS = 5000;

interface RadioState {
  // navigation & station list
  source: Source;
  query: string;
  country: string;
  language: string;
  tag: string;
  minBitrate: number;
  sort: SortKey;
  items: Station[];
  total: number;
  loading: boolean;
  loadingMore: boolean;
  searchError: string;
  stationSources: StationSource[];
  selectedSourceId: string;
  stationSourcesLoading: boolean;
  refreshingSourceIds: Record<string, boolean>;

  // app status
  status: Status | null;
  syncProgress: Progress | null;
  lastSyncResult: SyncResult | null;
  dialog: "add" | "url" | "add-podcast" | "add-playlist" | null;
  pendingDeepLink: DeepLinkTarget | null;
  resolvedDeepLinkEpisode: PodcastTransientEpisode | null;
  deepLinkBusy: boolean;
  nowPlayingOpen: boolean;
  nowPlayingTab: NowPlayingTab;
  zenOpen: boolean;
  settingsOpen: boolean;
  openSettings: (open: boolean) => void;
  openZen: (open: boolean) => void;

  sleepTimer: SleepTimer;
  sleepError: string;
  setSleepTimer: (minutes: number) => Promise<void>;
  setSleepTimerEnd: () => Promise<void>;

  // unified playback (live radio + seekable podcast)
  mediaKind: MediaKind;
  playState: PlayState;
  playbackError: string;
  sessionId: number;
  sourceId: number;
  station: Station | null;
  episode: PodcastEpisodeDetail | null;
  podcastShowSettings: PodcastShowSettings | null;
  podcastOffline: boolean;
  podcastEphemeral: boolean;
  podcastSubscriptionUrl: string;
  podcastSourceUrl: string;
  podcastTransientRequest: PodcastTransientEpisode | null;
  podcastQueueMode: boolean;
  podcastExplicitNextIds: string[];
  skipBack: number;
  skipForward: number;
  title: string;
  icyName: string;
  artworkUrl: string;
  volume: number;
  muted: boolean;

  // actions
  openDialog: (d: "add" | "url" | "add-podcast" | "add-playlist" | null) => void;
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
  setFilter: (patch: Partial<Pick<RadioState, "country" | "language" | "tag" | "minBitrate" | "sort">>) => void;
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

let volumeTimer: ReturnType<typeof setTimeout> | null = null;
let searchTimer: ReturnType<typeof setTimeout> | null = null;
let progressTimer: ReturnType<typeof setInterval> | null = null;
let searchAbort: AbortController | null = null;
let searchSeq = 0;
let initialized = false;
let playSeq = 0;
let restoreSeq = 0;
let deepLinkSeq = 0;
let sourceSave = Promise.resolve();
let pendingPlayback = false;
let activeControlRequestId: string | null = null;
let liveEngineOwnsRadio = false;
let liveModeOpSeq = 0;
type LiveExitIntent = "none" | "initial-play" | "initial-pause" | "play" | "pause";
let liveExitInFlightOpSeq = 0;
let liveExitIntent: LiveExitIntent = "none";
function currentLiveExitIntent(): LiveExitIntent {
  return liveExitIntent;
}
function hasActiveLiveExitHandoff(mediaKind: MediaKind): boolean {
  return mediaKind === "radio" && liveExitInFlightOpSeq !== 0 && liveExitInFlightOpSeq === liveModeOpSeq;
}
function applyLiveExitIntent(desired: "play" | "pause", set: (patch: Partial<RadioState>) => void): void {
  liveExitIntent = desired;
  set({ playState: desired === "pause" ? "paused" : "connecting" });
  if (liveEngineOwnsRadio && useLiveSubtitles.getState().state.active) {
    void useLiveSubtitles.getState().togglePause().catch(() => {});
  }
}
let playbackQueue: Promise<unknown> | null = null;
let playbackReports = Promise.resolve();
let podcastProgressQueue: Promise<void> = Promise.resolve();
let podcastProgressPending = 0;
let podcastSessionCompleted = false;
let podcastSessionEnded = false;
type PendingPodcastSeek = { episodeId: string; positionMs: number };
let pendingPodcastSeek: PendingPodcastSeek | null = null;
let pendingPodcastSeekSeq = 0;
let lastNonZeroVolume = 80;
let volumeTouched = false;
let mutedTouched = false;
let volumeDirty = false;
let volumeSaveSeq = 0;
let volumeSaveQueue: Promise<void> = Promise.resolve();
let activeEpisodeRefreshSeq = 0;
let episodeEventGen = 0;
let podcastProgressEpoch = 0;
let podcastProgressSuppressed = false;
let loadingMarks: Map<string, boolean> | null = null;

function persistVolumeStrict(): Promise<void> {
  if (volumeTimer !== null) {
    clearTimeout(volumeTimer);
    volumeTimer = null;
  }
  const seq = ++volumeSaveSeq;
  const target = useRadio.getState().volume;
  const run = volumeSaveQueue
    .catch(() => {})
    .then(async () => {
      await Service.setVolume(target);
      if (seq === volumeSaveSeq) volumeDirty = false;
    });
  volumeSaveQueue = run;
  return run;
}

function refreshActiveEpisode(epId: string, startSessionId: number): void {
  if (typeof Service.podcastGetEpisode !== "function") return;
  const seq = ++activeEpisodeRefreshSeq;
  void Service.podcastGetEpisode(epId)
    .then((fresh) => {
      useRadio.setState((cur) => {
        if (
          seq !== activeEpisodeRefreshSeq ||
          cur.mediaKind !== "podcast" ||
          cur.episode?.id !== epId ||
          cur.sessionId !== startSessionId ||
          cur.podcastEphemeral
        ) {
          return cur;
        }
        if (
          cur.episode.saved === fresh.saved &&
          cur.episode.inInbox === fresh.inInbox &&
          cur.episode.queued === fresh.queued &&
          cur.episode.offlineAvailable === fresh.offlineAvailable &&
          cur.episode.downloadState === fresh.downloadState &&
          cur.episode.downloadBytes === fresh.downloadBytes &&
          cur.episode.downloadTotalBytes === fresh.downloadTotalBytes &&
          cur.episode.downloadSpeed === fresh.downloadSpeed &&
          cur.episode.downloadError === fresh.downloadError
        ) {
          return cur;
        }
        return {
          episode: {
            ...cur.episode,
            saved: fresh.saved,
            inInbox: fresh.inInbox,
            offlineAvailable: fresh.offlineAvailable,
            downloadState: fresh.downloadState,
            downloadBytes: fresh.downloadBytes,
            downloadTotalBytes: fresh.downloadTotalBytes,
            downloadSpeed: fresh.downloadSpeed,
            downloadError: fresh.downloadError,
            queued: fresh.queued,
          },
        };
      });
    })
    .catch(() => {});
}

function applyExplicitEpisodeMark(episodeIds: string[], played: boolean): void {
  if (loadingMarks) {
    for (const id of episodeIds) {
      loadingMarks.set(id, played);
    }
  }
  if (pendingPodcastSeek && episodeIds.includes(pendingPodcastSeek.episodeId)) {
    pendingPodcastSeek = null;
    pendingPodcastSeekSeq++;
  }
  const st = useRadio.getState();
  if (st.mediaKind !== "podcast" || !st.episode || st.podcastEphemeral) return;
  if (!episodeIds.includes(st.episode.id)) return;
  podcastProgressEpoch++;
  podcastSessionCompleted = played;
  if (!played && st.playState !== "playing") {
    podcastProgressSuppressed = true;
  }
  const activeEpId = st.episode.id;
  const durMs = st.episode.observedDurationMs || st.episode.durationMs || 0;
  const nextPosMs = played ? (durMs > 0 ? durMs : st.episode.positionMs) : 0;
  useRadio.setState((cur) => {
    if (cur.mediaKind !== "podcast" || !cur.episode || cur.episode.id !== activeEpId || cur.podcastEphemeral) {
      return cur;
    }
    return {
      episode: {
        ...cur.episode,
        completed: played,
        positionMs: nextPosMs,
      },
    };
  });
}
let catalogRevision = 0;
let playbackRetry: { station: Station } | null = null;

function reportPlayback(send: () => Promise<void>) {
  playbackReports = playbackReports.then(send).catch((e) => console.warn("playback report failed", e));
}

function canFlushPodcast(s: RadioState): boolean {
  return (
    s.mediaKind === "podcast" &&
    s.episode !== null &&
    s.sessionId > 0 &&
    !podcastSessionEnded &&
    (s.playState === "playing" || s.playState === "paused")
  );
}

function enqueuePodcastProgress(
  sessionId: number,
  episodeId: string,
  posMs: number,
  durMs: number,
  completed: boolean,
  rate: number,
): Promise<void> {
  if (sessionId <= 0 || !episodeId) return podcastProgressQueue;
  const effectiveCompleted = completed || podcastSessionCompleted;
  if (effectiveCompleted) podcastSessionCompleted = true;
  const epoch = podcastProgressEpoch;
  podcastProgressPending++;
  const next = podcastProgressQueue.then(async () => {
    try {
      if (epoch !== podcastProgressEpoch) return;
      await Service.podcastReportProgress(sessionId, episodeId, posMs, durMs, effectiveCompleted, rate);
    } catch {
      // Best-effort periodic persistence.
    } finally {
      podcastProgressPending--;
    }
  });
  podcastProgressQueue = next;
  return next;
}

function needsPodcastFlush(s: RadioState): boolean {
  return canFlushPodcast(s) || podcastProgressPending > 0;
}

function startProgressTimer() {
  stopProgressTimer();
  progressTimer = setInterval(() => {
    const s = useRadio.getState();
    if (s.mediaKind === "podcast" && s.episode && s.sessionId > 0 && !podcastSessionEnded && s.playState === "playing") {
      void s.flushPodcastProgress(false);
    }
  }, PROGRESS_COMMIT_MS);
}

function stopProgressTimer() {
  if (progressTimer !== null) {
    clearInterval(progressTimer);
    progressTimer = null;
  }
}

const favoriteSaves = new Map<string, { queue: Promise<void>; confirmed: boolean; desired: boolean; revision: number }>();
type FavoriteRead = "search" | "playback";
const favoriteReads = new Map<FavoriteRead, Map<string, boolean>>();

// Deletions can arrive before a pending play/restore response.
const removedDuringPlaybackRead = new Set<string>();
function asTemporaryStream(station: Station): Station {
  return { ...station, stationuuid: "", custom: false, favorite: false };
}

function trackFavoriteRead(read: FavoriteRead) {
  if (read === "playback") removedDuringPlaybackRead.clear();
  const favorites = new Map<string, boolean>();
  for (const [uuid, save] of favoriteSaves) favorites.set(uuid, save.desired);
  favoriteReads.set(read, favorites);
  return favorites;
}

function finishFavoriteRead(read: FavoriteRead, favorites: ReadonlyMap<string, boolean>) {
  if (favoriteReads.get(read) === favorites) favoriteReads.delete(read);
}

function mergeFavorite(station: Station, favorites: ReadonlyMap<string, boolean>) {
  if (favorites === favoriteReads.get("playback") && removedDuringPlaybackRead.has(station.stationuuid)) {
    return asTemporaryStream(station);
  }
  const favorite = favorites.get(station.stationuuid) ?? station.favorite;
  return station.favorite === favorite ? station : { ...station, favorite };
}

function findStation(state: RadioState, uuid: string) {
  return state.station?.stationuuid === uuid ? state.station : state.items.find((item) => item.stationuuid === uuid);
}

function isPendingSeekState(playState: PlayState): boolean {
  return playState === "ready" || playState === "idle" || playState === "failed";
}

function pendingPodcastSeekFor(episodeId: string): PendingPodcastSeek | null {
  return pendingPodcastSeek?.episodeId === episodeId ? pendingPodcastSeek : null;
}

function setPendingPodcastSeek(next: PendingPodcastSeek | null): void {
  pendingPodcastSeek = next;
  pendingPodcastSeekSeq++;
}

function takePendingPodcastSeek(): PendingPodcastSeek | null {
  const current = pendingPodcastSeek;
  pendingPodcastSeek = null;
  return current;
}

function runPodcastSeek(get: () => RadioState, op: () => void) {
  const s = get();
  if (s.mediaKind !== "podcast" || !s.episode) return;
  podcastProgressSuppressed = false;
  op();
  const targetMs = Math.max(0, Math.round(player.currentTimeSec() * 1000));
  if (!s.podcastEphemeral) {
    usePodcast.getState().followSubtitlePosition(s.episode.id, targetMs);
  }
  if (isPendingSeekState(s.playState)) {
    // After EOF (idle), only a seek away from the end overrides normal replay.
    // After Stop, player.stop() clears VOD duration to 0 so targetMs < 0 is false.
    setPendingPodcastSeek(
      s.playState !== "idle" || targetMs < Math.round(player.durationSec() * 1000)
        ? { episodeId: s.episode.id, positionMs: targetMs }
        : null,
    );
    return;
  }
  void s.flushPodcastProgress(false);
}

function applyFavoriteState(uuid: string, favorite: boolean, save: { desired: boolean }) {
  save.desired = favorite;
  for (const favorites of favoriteReads.values()) favorites.set(uuid, favorite);
  if (playbackRetry?.station.stationuuid === uuid) {
    playbackRetry.station = { ...playbackRetry.station, favorite };
  }
  useRadio.setState((cur) => ({
    items: cur.items.map((it) => (it.stationuuid === uuid ? { ...it, favorite } : it)),
    station: cur.station?.stationuuid === uuid ? { ...cur.station, favorite } : cur.station,
  }));
}

async function setStationFavoriteStrict(uuid: string, desired: boolean): Promise<void> {
  const st = useRadio.getState();
  const prevConfirmed = findStation(st, uuid)?.favorite ?? !desired;
  const save = favoriteSaves.get(uuid) ?? {
    queue: Promise.resolve(),
    confirmed: prevConfirmed,
    desired: prevConfirmed,
    revision: 0,
  };
  favoriteSaves.set(uuid, save);
  const revision = ++save.revision;
  applyFavoriteState(uuid, desired, save);
  let opErr: unknown = null;
  save.queue = save.queue.then(async () => {
    try {
      if (desired) await Service.addFavorite(uuid);
      else await Service.removeFavorite(uuid);
      save.confirmed = desired;
    } catch (e) {
      opErr = e;
      if (save.revision === revision) applyFavoriteState(uuid, save.confirmed, save);
    } finally {
      if (save.revision === revision) {
        favoriteSaves.delete(uuid);
        if (useRadio.getState().source === "favorites") void useRadio.getState().refresh();
      }
    }
  });
  await save.queue;
  if (opErr) throw opErr;
}

function applySleepTimer(timer: SleepTimer) {
  const s = useRadio.getState();
  if (timer.generation < s.sleepTimer.generation) return;
  // Once a generation has expired, never regress back to its stale non-expired reply.
  if (timer.generation === s.sleepTimer.generation && s.sleepTimer.expired && !timer.expired) return;
  const newlyExpired = timer.expired && !(s.sleepTimer.generation === timer.generation && s.sleepTimer.expired);
  useRadio.setState({ sleepTimer: timer });
  if (newlyExpired) s.handleUICommand("stop");
}

function applyMetadata(event: PlaybackMeta) {
  const s = useRadio.getState();
  if (
    s.mediaKind !== "radio" ||
    pendingPlayback ||
    event.sessionId !== s.sessionId ||
    !s.sessionId ||
    event.sourceId !== s.sourceId ||
    !s.sourceId ||
    s.playState === "idle" ||
    s.playState === "failed" ||
    s.playState === "paused" ||
    s.playState === "ready"
  ) {
    return;
  }
  const m = event.meta;
  useRadio.setState({
    title: m.title,
    icyName: m.name,
    artworkUrl: m.artworkUrl,
    station: s.station && !s.station.stationuuid && m.name ? { ...s.station, name: m.name } : s.station,
  });
}

async function startPlayback(load: () => Promise<PlayInfo>, failedStation?: Station) {
  restoreSeq++;
  liveModeOpSeq++;
  const seq = ++playSeq;
  pendingPlayback = true;
  const hadActiveLive =
    useRadio.getState().mediaKind === "radio" &&
    (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active);
  let handedOff = false;
  let takenSessionId = 0;
  const favorites = trackFavoriteRead("playback");
  try {
    // Commit current podcast progress (or wait for an in-flight stop/end commit)
    // before switching to live radio, after claiming playSeq so stop/newer plays win.
    if (needsPodcastFlush(useRadio.getState())) {
      await useRadio.getState().flushPodcastProgress(false);
      if (seq !== playSeq) return;
    }

    const loading = playbackQueue
      ? playbackQueue.catch(() => null).then(() => (seq === playSeq ? load() : null))
      : load();
    playbackQueue = loading;
    const clear = () => { if (playbackQueue === loading) playbackQueue = null; };
    void loading.then(clear, clear);
    const info = (await loading) as PlayInfo | null;
    if (!info) return;
    if (seq !== playSeq) {
      void Service.reportPlaybackState("idle", info.sessionId).catch(() => {});
      return;
    }
    handedOff = true;
    takenSessionId = info.sessionId;
    pendingPlayback = false;
    activeControlRequestId = null;
    stopProgressTimer();
    podcastSessionCompleted = false;
    podcastSessionEnded = false;
    setPendingPodcastSeek(null);
    const station = mergeFavorite(info.station, favorites);
    const liveEnabled = useSettings.getState().value.liveSubtitleEnabled;
    if (liveEnabled) {
      // Claim live-engine ownership and stop WebView audio before updating
      // sessionId so its idle snapshot cannot clear or overwrite the new session.
      liveEngineOwnsRadio = true;
      player.stop();
    } else {
      liveEngineOwnsRadio = false;
    }
    usePlaybackTime.getState().reset();
    useRadio.setState({
      mediaKind: "radio",
      zenOpen: false,
      station,
      episode: null,
      podcastShowSettings: null,
      podcastOffline: false,
      podcastEphemeral: false,
      podcastSubscriptionUrl: "",
      podcastSourceUrl: "",
      podcastTransientRequest: null,
      podcastQueueMode: false,
      podcastExplicitNextIds: [],
      sessionId: info.sessionId,
      sourceId: liveEnabled ? 1 : 0,
      title: "",
      icyName: "",
      artworkUrl: "",
      playbackError: "",
      ...(liveEnabled ? { playState: "connecting" as PlayState } : {}),
    });
    if (liveEnabled) {
      const { volume, muted } = useRadio.getState();
      useLiveSubtitles.getState().setVolume(volume, muted);
      await useLiveSubtitles.getState().startForSession(info.sessionId);
    } else {
      player.play({ ...info, station });
    }
  } catch (e) {
    if (seq !== playSeq) return;
    pendingPlayback = false;
    activeControlRequestId = null;
    // If selection failed BEFORE handoff while a live radio session was already
    // running on Go, preserve the active live session and let the caller notify.
    if (!handedOff && hadActiveLive && useLiveSubtitles.getState().state.active) {
      throw e;
    }
    liveEngineOwnsRadio = false;
    if (handedOff && takenSessionId > 0) {
      void Service.reportPlaybackState("idle", takenSessionId).catch(() => {});
    }
    if (failedStation) {
      stopProgressTimer();
      podcastSessionCompleted = false;
      podcastSessionEnded = false;
      player.stop();
      const current = findStation(useRadio.getState(), failedStation.stationuuid) ?? failedStation;
      const station = mergeFavorite(current, favorites);
      useRadio.setState({
        mediaKind: "radio",
        station,
        episode: null,
        playState: "failed",
        playbackError: String(e),
        sessionId: 0,
        sourceId: 0,
        title: "",
        icyName: "",
        artworkUrl: "",
      });
    } else if (handedOff) {
      // Ephemeral PlayURL path after handoff (e.g. startLiveSubtitlePlayback rejected):
      // fail out of connecting instead of stranding the UI in connecting.
      useRadio.setState({
        playState: "failed",
        playbackError: String(e),
        sessionId: 0,
        sourceId: 0,
      });
    }
    throw e;
  } finally {
    finishFavoriteRead("playback", favorites);
  }
}

async function startPodcastPlayback(
  load: () => Promise<PodcastPlayInfo>,
  queueMode: boolean,
  fromStart = false,
  transientReq: PodcastTransientEpisode | null = null,
  explicitStart = false,
  consumedSeek: PendingPodcastSeek | null = null,
) {
  restoreSeq++;
  liveModeOpSeq++;
  const seq = ++playSeq;
  pendingPlayback = true;
  pendingPodcastSeek = null;
  const seekSeqAtStart = pendingPodcastSeekSeq;
  let loadMarks: Map<string, boolean> | null = null;
  try {
    // Wait for active podcast flush (or in-flight stop/end commit) after claiming
    // playSeq so a concurrent stop or newer selection can never be hijacked.
    if (needsPodcastFlush(useRadio.getState())) {
      await useRadio.getState().flushPodcastProgress(false);
      if (seq !== playSeq) return;
    }

    const startEventGen = episodeEventGen;
    loadMarks = new Map<string, boolean>();
    loadingMarks = loadMarks;
    let info: PodcastPlayInfo | null;
    try {
      const loading = playbackQueue
        ? playbackQueue.catch(() => null).then(() => (seq === playSeq ? load() : null))
        : load();
      playbackQueue = loading;
      const clear = () => { if (playbackQueue === loading) playbackQueue = null; };
      void loading.then(clear, clear);
      info = (await loading) as PodcastPlayInfo | null;
    } finally {
      if (loadingMarks === loadMarks) loadingMarks = null;
    }
    if (!info) return;
    if (seq !== playSeq) {
      void Service.reportPlaybackState("idle", info.sessionId).catch(() => {});
      return;
    }
    const inFlightSeek = takePendingPodcastSeek();
    pendingPlayback = false;
    activeControlRequestId = null;
    const ephemeral = Boolean(info.ephemeral);
    const markedDuringLoad = !ephemeral ? loadMarks.get(info.episode.id) : undefined;
    const effectiveEpisode =
      markedDuringLoad !== undefined
        ? {
            ...info.episode,
            completed: markedDuringLoad,
            positionMs: markedDuringLoad
              ? (info.episode.observedDurationMs || info.episode.durationMs || info.episode.positionMs)
              : 0,
          }
        : info.episode;
    podcastSessionCompleted = Boolean(effectiveEpisode.completed);
    podcastSessionEnded = false;
    podcastProgressSuppressed = false;
    const startMs =
      !fromStart &&
      !explicitStart &&
      markedDuringLoad === undefined &&
      inFlightSeek &&
      inFlightSeek.episodeId === info.episode.id
        ? inFlightSeek.positionMs
        : info.startMs;
    const candidates = info.fallbackUrl ? [info.playUrl, info.fallbackUrl] : [info.playUrl];
    // Hand off from any active live radio session only AFTER podcast load
    // succeeds so a rejected PodcastPlayEpisode leaves live playback intact.
    if (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active) {
      liveEngineOwnsRadio = false;
      useLiveSubtitles.getState().clearLocal();
    }
    useRadio.setState({
      mediaKind: "podcast",
      station: null,
      episode: effectiveEpisode,
      podcastShowSettings: info.showSettings,
      podcastOffline: info.offline,
      podcastEphemeral: ephemeral,
      podcastSubscriptionUrl: info.subscriptionUrl ?? "",
      podcastSourceUrl: transientReq?.url ?? "",
      podcastTransientRequest: ephemeral ? transientReq : null,
      podcastQueueMode: ephemeral ? false : queueMode,
      podcastExplicitNextIds: [],
      skipBack: info.skipBack || 15,
      skipForward: info.skipForward || 15,
      sessionId: info.sessionId,
      sourceId: 0,
      title: info.episode.title,
      icyName: info.episode.feedTitle,
      artworkUrl: info.episode.feedImage,
      playbackError: "",
    });
    player.playVod({
      sessionId: info.sessionId,
      episode: info.episode,
      candidates,
      offline: info.offline,
      startMs,
      rate: info.rate,
      skipIntroSec: info.showSettings.skipIntro || 0,
      skipOutroSec: info.showSettings.skipOutro || 0,
      completionSec: info.showSettings.completionSeconds || 0,
    });
    startProgressTimer();
    if (!ephemeral && episodeEventGen !== startEventGen) {
      refreshActiveEpisode(info.episode.id, info.sessionId);
    }
    if (!ephemeral && useSettings.getState().value.subtitleShowBar) {
      void usePodcast.getState().loadTranscript(info.episode.id);
    }
    if (explicitStart && info.previousPositionMs && info.previousPositionMs > 0) {
      const prevMs = info.previousPositionMs;
      notifyInfo(
        m.deepLinkStartedAt(formatTimeSec(startMs / 1000)),
        () => useRadio.getState().seekPodcast(prevMs / 1000),
        m.deepLinkResumeFrom(formatTimeSec(prevMs / 1000)),
      );
    }
  } catch (e) {
    if (seq !== playSeq) return;
    pendingPlayback = false;
    activeControlRequestId = null;
    const cur = useRadio.getState();
    const marked = loadMarks?.has(consumedSeek?.episodeId ?? "") ?? false;
    if (
      consumedSeek &&
      pendingPodcastSeekSeq === seekSeqAtStart &&
      !marked &&
      cur.mediaKind === "podcast" &&
      cur.episode?.id === consumedSeek.episodeId &&
      isPendingSeekState(cur.playState)
    ) {
      pendingPodcastSeek = consumedSeek;
    }
    throw e;
  }
}

export function samplePlaybackStatus(): PlaybackStatus {
  const s = useRadio.getState();
  const effectiveState = pendingPlayback ? "connecting" : s.playState;
  const isPodcast = s.mediaKind === "podcast" && s.episode !== null;
  const isRadio = s.mediaKind === "radio" && s.station !== null;
  const activeSessionId = !pendingPlayback && s.sessionId > 0 && effectiveState !== "idle" ? s.sessionId : null;

  let mediaKind: string | null = null;
  let stationUuid: string | null = null;
  let episodeId: string | null = null;
  let title: string | null = null;
  let showTitle: string | null = null;
  let positionMs: number | null = null;
  let durationMs: number | null = null;
  let rate: number | null = null;

  if (isPodcast && s.episode) {
    mediaKind = "podcast";
    episodeId = s.episode.id;
    title = s.episode.title || s.title || null;
    showTitle = s.episode.feedTitle || s.icyName || null;
    positionMs = Math.max(0, Math.round(player.currentTimeSec() * 1000));
    const durSec = player.durationSec();
    durationMs = durSec > 0 ? Math.round(durSec * 1000) : null;
    rate = player.getPlaybackRate();
  } else if (isRadio && s.station) {
    mediaKind = "radio";
    stationUuid = s.station.stationuuid || null;
    title = s.title || s.station.name || null;
    showTitle = s.station.name || null;
  }

  return {
    mediaKind,
    stationUuid,
    episodeId,
    title,
    showTitle,
    state: effectiveState,
    positionMs,
    durationMs,
    rate,
    volume: s.volume,
    muted: s.muted,
    capabilities: {
      canPlay: effectiveState !== "playing" && effectiveState !== "connecting",
      canPause: effectiveState === "playing" || effectiveState === "connecting",
      canStop: effectiveState !== "idle",
      canSeek: isPodcast,
      canSetRate: isPodcast,
    },
    sessionId: activeSessionId,
    requestId: activeControlRequestId ?? undefined,
    sampledAt: new Date().toISOString(),
    source: "frontend",
  };
}

function checkPlaybackGuards(req: ControlFrontendRequest): ControlFrontendResponse | null {
  const s = useRadio.getState();
  if (req.expectedSessionId !== undefined) {
    const currentSession = pendingPlayback ? 0 : s.sessionId;
    if (currentSession !== req.expectedSessionId) {
      return {
        requestId: req.requestId,
        ok: false,
        errorCode: "stale_session",
        errorMessage: `session mismatch: expected ${req.expectedSessionId}, current ${currentSession}`,
      };
    }
  }

  const isBusy = pendingPlayback || s.playState === "playing" || s.playState === "connecting";
  if (req.ifIdle && isBusy) {
    return {
      requestId: req.requestId,
      ok: false,
      errorCode: "busy_playing",
      errorMessage: "playback is already active",
    };
  }
  return null;
}

export async function handleControlRequest(req: ControlFrontendRequest): Promise<ControlFrontendResponse> {
  const s = useRadio.getState();

  if (req.method === "status") {
    return {
      requestId: req.requestId,
      ok: true,
      status: samplePlaybackStatus(),
    };
  }

  const guardErr = checkPlaybackGuards(req);
  if (guardErr) return guardErr;

  const isBusy = pendingPlayback || s.playState === "playing" || s.playState === "connecting";

  switch (req.method) {
    case "playback.play": {
      if (isBusy) {
        return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
      }
      if (s.playState === "paused") {
        s.togglePlay();
        return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
      }
      activeControlRequestId = req.requestId;
      s.togglePlay();
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.pause": {
      if (isBusy) {
        s.handleUICommand("pause");
      }
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.stop": {
      activeControlRequestId = null;
      s.handleUICommand("stop");
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.toggle": {
      if (!isBusy && s.playState !== "paused") {
        activeControlRequestId = req.requestId;
      }
      s.togglePlay();
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.seek": {
      if (s.mediaKind !== "podcast" || !s.episode) {
        return {
          requestId: req.requestId,
          ok: false,
          errorCode: "unsupported",
          errorMessage: "relative seek is only supported for podcasts",
        };
      }
      const deltaMs = req.deltaMs ?? 0;
      s.skipPodcast(deltaMs / 1000);
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.seek_to": {
      if (s.mediaKind !== "podcast" || !s.episode) {
        return {
          requestId: req.requestId,
          ok: false,
          errorCode: "unsupported",
          errorMessage: "absolute seek is only supported for podcasts",
        };
      }
      const posMs = Math.max(0, req.positionMs ?? 0);
      s.seekPodcast(posMs / 1000);
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.rate": {
      if (s.mediaKind !== "podcast" || !s.episode) {
        return {
          requestId: req.requestId,
          ok: false,
          errorCode: "unsupported",
          errorMessage: "playback rate is only supported for podcasts",
        };
      }
      const rate = req.rate;
      if (rate === undefined || !Number.isFinite(rate) || rate < 0.5 || rate > 3.0) {
        return {
          requestId: req.requestId,
          ok: false,
          errorCode: "invalid_argument",
          errorMessage: "rate must be between 0.5 and 3.0",
        };
      }
      s.setPodcastRate(rate);
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.volume": {
      const vol = req.volume;
      if (vol === undefined || !Number.isInteger(vol) || vol < 0 || vol > 100) {
        return {
          requestId: req.requestId,
          ok: false,
          errorCode: "invalid_argument",
          errorMessage: "volume must be an integer between 0 and 100",
        };
      }
      s.setVolume(vol);
      try {
        await persistVolumeStrict();
      } catch (e) {
        return { requestId: req.requestId, ok: false, errorCode: "internal_error", errorMessage: String(e) };
      }
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "playback.mute": {
      const muted = req.muted;
      if (typeof muted !== "boolean") {
        return {
          requestId: req.requestId,
          ok: false,
          errorCode: "invalid_argument",
          errorMessage: "muted boolean is required",
        };
      }
      s.setMuted(muted);
      if (volumeDirty || volumeTimer !== null) {
        try {
          await persistVolumeStrict();
        } catch (e) {
          return { requestId: req.requestId, ok: false, errorCode: "internal_error", errorMessage: String(e) };
        }
      }
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "stations.play_url": {
      if (!req.url) {
        return { requestId: req.requestId, ok: false, errorCode: "invalid_argument", errorMessage: "Stream URL required" };
      }
      activeControlRequestId = req.requestId;
      void s.playURL(req.url).catch(() => {});
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "episodes.play_transient": {
      const episode = req.transient;
      if (!episode?.url || (episode.startAtMs !== undefined && (!Number.isSafeInteger(episode.startAtMs) || episode.startAtMs < 0))) {
        return { requestId: req.requestId, ok: false, errorCode: "invalid_argument", errorMessage: "Invalid episode or start position" };
      }
      activeControlRequestId = req.requestId;
      void s.playTransientPodcastEpisode(episode);
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "episodes.play": {
      const id = req.episodeId?.trim();
      if (!id || (req.startAtMs !== undefined && (req.fromStart || !Number.isSafeInteger(req.startAtMs) || req.startAtMs < 0))) {
        return { requestId: req.requestId, ok: false, errorCode: "invalid_argument", errorMessage: "Invalid episode or start position" };
      }
      activeControlRequestId = req.requestId;
      void s.playPodcastEpisode(id, { fromStart: req.fromStart, startAtMs: req.startAtMs });
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "stations.play": {
      const uuid = (req.stationUuid ?? "").trim();
      if (!uuid) {
        return { requestId: req.requestId, ok: false, errorCode: "invalid_argument", errorMessage: "stationUuid is required" };
      }
      const startPlaySeq = playSeq;
      let station = findStation(s, uuid);
      if (!station) {
        try {
          station = await Service.getStation(uuid);
        } catch (e) {
          return { requestId: req.requestId, ok: false, errorCode: "not_found", errorMessage: String(e) };
        }
        // Re-validate guards and playSeq against live state after awaiting getStation
        // so concurrent manual playback or stop cannot be hijacked.
        const postGuardErr = checkPlaybackGuards(req);
        if (postGuardErr) return postGuardErr;
        if (playSeq !== startPlaySeq) {
          return {
            requestId: req.requestId,
            ok: false,
            errorCode: "stale_session",
            errorMessage: "playback changed or stopped while resolving station",
          };
        }
      }
      activeControlRequestId = req.requestId;
      // Trigger playStation (synchronously claims playSeq + pendingPlayback) and
      // return accepted immediately without waiting on remote stream buffering.
      void useRadio.getState().playStation(station).catch(() => {});
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "favorites.add":
    case "favorites.remove": {
      const uuid = (req.stationUuid ?? "").trim();
      if (!uuid) {
        return { requestId: req.requestId, ok: false, errorCode: "invalid_argument", errorMessage: "stationUuid is required" };
      }
      const desired = req.method === "favorites.add";
      try {
        await setStationFavoriteStrict(uuid, desired);
      } catch (e) {
        return { requestId: req.requestId, ok: false, errorCode: "internal_error", errorMessage: String(e) };
      }
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    case "queue.add":
    case "queue.play_next":
    case "queue.move":
    case "queue.remove": {
      const epId = (req.episodeId ?? "").trim();
      if (!epId) {
        return { requestId: req.requestId, ok: false, errorCode: "invalid_argument", errorMessage: "episodeId is required" };
      }
      const action = req.method.slice("queue.".length) as "add" | "play_next" | "move" | "remove";
      const afterEpisodeId = s.mediaKind === "podcast" && s.episode ? s.episode.id : "";
      try {
        await usePodcast.getState().mutateQueueStrict(action, epId, {
          afterEpisodeId,
          toIndex: req.toIndex,
        });
      } catch (e) {
        return { requestId: req.requestId, ok: false, errorCode: "internal_error", errorMessage: String(e) };
      }
      return { requestId: req.requestId, ok: true, accepted: true, status: samplePlaybackStatus() };
    }
    default:
      return {
        requestId: req.requestId,
        ok: false,
        errorCode: "unsupported",
        errorMessage: `unsupported frontend control method: ${req.method}`,
      };
  }
}

export const useRadio = create<RadioState>((set, get) => ({
  source: "all",
  query: "",
  country: "",
  language: "",
  tag: "",
  minBitrate: 0,
  sort: "popularity",
  items: [],
  total: 0,
  loading: false,
  loadingMore: false,
  searchError: "",
  stationSources: [],
  selectedSourceId: "",
  stationSourcesLoading: false,
  refreshingSourceIds: {},

  status: null,
  syncProgress: null,
  lastSyncResult: null,
  dialog: null,
  pendingDeepLink: null,
  resolvedDeepLinkEpisode: null,
  deepLinkBusy: false,
  nowPlayingOpen: false,
  nowPlayingTab: "notes",
  zenOpen: false,
  settingsOpen: false,
  openSettings: (settingsOpen) => set({ settingsOpen, nowPlayingOpen: false, zenOpen: false, dialog: null }),
  openZen: (zenOpen) =>
    set((s) => ({
      zenOpen:
        zenOpen &&
        ((s.mediaKind === "podcast" && s.episode !== null) ||
          (s.mediaKind === "radio" && s.station !== null && useLiveSubtitles.getState().state.active)),
      nowPlayingOpen: zenOpen ? false : s.nowPlayingOpen,
      settingsOpen: zenOpen ? false : s.settingsOpen,
    })),

  sleepTimer: { deadline: 0, mode: "", generation: 0, expired: false },
  sleepError: "",
  setSleepTimer: async (minutes) => {
    set({ sleepError: "" });
    try { applySleepTimer(await Service.setSleepTimer(minutes)); }
    catch (e) { set({ sleepError: String(e) }); notifyError(e, () => get().setSleepTimer(minutes)); }
  },
  setSleepTimerEnd: async () => {
    set({ sleepError: "" });
    try { applySleepTimer(await Service.setSleepTimerEnd()); }
    catch (e) { set({ sleepError: String(e) }); notifyError(e, () => get().setSleepTimerEnd()); }
  },

  mediaKind: "radio",
  playState: "idle",
  playbackError: "",
  sessionId: 0,
  sourceId: 0,
  station: null,
  episode: null,
  podcastShowSettings: null,
  podcastOffline: false,
  podcastEphemeral: false,
  podcastSubscriptionUrl: "",
  podcastSourceUrl: "",
  podcastTransientRequest: null,
  podcastQueueMode: false,
  podcastExplicitNextIds: [],
  skipBack: 15,
  skipForward: 15,
  title: "",
  icyName: "",
  artworkUrl: "",
  volume: 80,
  muted: false,

  openDialog: (dialog) => set((s) => ({ dialog, nowPlayingOpen: dialog ? false : s.nowPlayingOpen })),

  openNowPlaying: (nowPlayingOpen, tab) =>
    set((s) => ({
      nowPlayingOpen,
      nowPlayingTab: tab ?? s.nowPlayingTab,
    })),

  setNowPlayingTab: (nowPlayingTab) => set({ nowPlayingTab }),

  handleUICommand: (action) => {
    const s = get();
    if (
      ["settings", "add", "playURL"].includes(action) &&
      (s.dialog || (typeof document !== "undefined" && document.querySelector('[role="dialog"][aria-modal="true"]')))
    ) {
      return;
    }
    switch (action) {
      case "settings":
        get().openSettings(true);
        break;
      case "zen":
        if (s.mediaKind === "podcast" && s.episode) {
          get().openZen(!s.zenOpen);
        }
        break;
      case "openSubtitles":
        if (s.mediaKind === "podcast" && s.episode) {
          get().openZen(false);
          get().openNowPlaying(true, "subtitles");
        }
        break;
      case "toggle":
        s.togglePlay();
        break;
      case "play":
        if (hasActiveLiveExitHandoff(s.mediaKind)) {
          const intent = currentLiveExitIntent();
          if (intent === "pause" || intent === "initial-pause") {
            applyLiveExitIntent("play", set);
            break;
          }
          if (intent === "play" || intent === "initial-play") break;
        }
        if (s.playState !== "playing" && s.playState !== "connecting" && !pendingPlayback) s.togglePlay();
        break;
      case "pause":
        if (pendingPlayback) s.handleUICommand("stop");
        else if (hasActiveLiveExitHandoff(s.mediaKind)) {
          const intent = currentLiveExitIntent();
          if (intent === "play" || intent === "initial-play") {
            applyLiveExitIntent("pause", set);
          }
        } else if (s.playState === "playing" || s.playState === "connecting") s.togglePlay();
        break;
      case "next":
        if (s.mediaKind === "podcast" && s.episode) {
          s.skipPodcast(s.skipForward);
        }
        break;
      case "previous":
        if (s.mediaKind === "podcast" && s.episode) {
          s.skipPodcast(-s.skipBack);
        }
        break;
      case "random": {
        const request = ++restoreSeq;
        void Service.search({
          query: "",
          country: "",
          language: "",
          tag: "",
          minBitrate: 0,
          sort: "random",
          source: "all",
          limit: 2,
          offset: 0,
        })
          .then((res) => {
            if (request !== restoreSeq) return;
            const station = res.items.find((item) => item.stationuuid !== get().station?.stationuuid);
            if (station) return get().playStation(station);
          })
          .catch((e) => notifyError(e, () => get().handleUICommand("random")));
        break;
      }
      case "favorite":
        if (s.mediaKind === "radio" && s.station) void s.toggleFavorite(s.station);
        else if (s.mediaKind === "podcast" && s.episode && !s.podcastEphemeral) {
          void usePodcast.getState().toggleSaveEpisode(s.episode);
        }
        break;
      case "stop": {
        if (canFlushPodcast(s) && s.episode && !podcastProgressSuppressed) {
          const posMs = Math.max(0, Math.round(player.currentTimeSec() * 1000));
          const durMs = Math.max(0, Math.round(player.durationSec() * 1000));
          const rate = player.getPlaybackRate();
          const completed = podcastSessionCompleted;
          podcastSessionEnded = true;
          void enqueuePodcastProgress(s.sessionId, s.episode.id, posMs, durMs, completed, rate);
        } else {
          podcastSessionEnded = true;
        }
        stopProgressTimer();
        setPendingPodcastSeek(null);
        restoreSeq++;
        liveModeOpSeq++;
        playSeq++;
        pendingPlayback = false;
        activeControlRequestId = null;
        const wasLiveOwned = liveEngineOwnsRadio || useLiveSubtitles.getState().state.active;
        const prevSessionId = s.sessionId;
        liveEngineOwnsRadio = false;
        player.stop();
        const liveStopId =
          useLiveSubtitles.getState().state.sessionId ||
          useLiveSubtitles.getState().expectedSessionId ||
          (wasLiveOwned ? prevSessionId : 0);
        if (liveStopId > 0 || useLiveSubtitles.getState().state.active) {
          void useLiveSubtitles.getState().stop(liveStopId);
        }
        if (wasLiveOwned && prevSessionId > 0) {
          reportPlayback(() => Service.reportPlaybackState("idle", prevSessionId));
        }
        usePlaybackTime.getState().reset();
        void usePodcast.getState().cancelTranslation("");
        set({
          playState: "idle",
          sessionId: 0,
          sourceId: 0,
          title: "",
          icyName: "",
          artworkUrl: "",
          playbackError: "",
          zenOpen: false,
          podcastQueueMode: false,
          podcastExplicitNextIds: [],
          podcastSourceUrl: "",
        });
        break;
      }
      case "add":
        s.openDialog("add");
        break;
      case "playURL":
        s.openDialog("url");
        break;
    }
  },

  setSource: (source) => {
    restoreSeq++;
    sourceSave = sourceSave
      .then(() => Service.setLastSource(source))
      .catch((e) => notifyError(e, () => get().setSource(get().source)));
    if (isPodcastSource(source)) {
      if (searchTimer !== null) clearTimeout(searchTimer);
      searchTimer = null;
      searchSeq++;
      searchAbort?.abort();
      searchAbort = null;
      set({ source, settingsOpen: false, loading: false, loadingMore: false });
      const pod = usePodcast.getState();
      if (source === "podcast-subscriptions") void pod.loadFeeds();
      else if (source === "podcast-discover") {
        void pod.loadCategories();
        if (pod.discoverMode !== "search" && !pod.discoverLoading && pod.discoverItems.length === 0) {
          void pod.loadCharts({ random: pod.discoverMode === "random" });
        }
      } else if (source === "podcast-library") void pod.loadLibrary(true);
      else if (source === "podcast-queue") void pod.loadQueue();
      else if (source === "podcast-downloads") void pod.loadDownloads();
      return;
    }
    set({ source, settingsOpen: false });
    if (source === "subscriptions") {
      void get().loadStationSources();
    }
    void get().refresh();
  },

  loadStationSources: async () => {
    set({ stationSourcesLoading: true });
    try {
      const list = await Service.listStationSources();
      set((s) => ({
        stationSources: list,
        stationSourcesLoading: false,
        selectedSourceId:
          s.selectedSourceId && !list.some((item) => item.id === s.selectedSourceId)
            ? ""
            : s.selectedSourceId,
      }));
    } catch (e) {
      set({ stationSourcesLoading: false });
      notifyError(e, () => get().loadStationSources());
    }
  },

  selectStationSource: (selectedSourceId) => {
    restoreSeq++;
    set({ selectedSourceId, settingsOpen: false });
    if (get().source !== "subscriptions") {
      get().setSource("subscriptions");
      return;
    }
    void get().refresh();
  },

  refreshStationSource: async (sourceId) => {
    set((s) => ({ refreshingSourceIds: { ...s.refreshingSourceIds, [sourceId]: true } }));
    try {
      const updated = await Service.refreshStationSource(sourceId);
      set((s) => ({
        stationSources: s.stationSources.map((src) => (src.id === updated.id ? updated : src)),
      }));
      if (get().source === "subscriptions") void get().refresh(true);
    } catch (e) {
      notifyError(e, () => get().refreshStationSource(sourceId));
      void get().loadStationSources();
    } finally {
      set((s) => {
        const next = { ...s.refreshingSourceIds };
        delete next[sourceId];
        return { refreshingSourceIds: next };
      });
    }
  },

  setStationSourceAutoRefresh: async (sourceId, enabled) => {
    try {
      const updated = await Service.setStationSourceAutoRefresh(sourceId, enabled);
      set((s) => ({
        stationSources: s.stationSources.map((src) => (src.id === updated.id ? updated : src)),
      }));
    } catch (e) {
      notifyError(e);
    }
  },

  unsubscribeStationSource: async (sourceId) => {
    try {
      await Service.unsubscribeStationSource(sourceId);
      set((s) => ({
        stationSources: s.stationSources.filter((src) => src.id !== sourceId),
        selectedSourceId: s.selectedSourceId === sourceId ? "" : s.selectedSourceId,
      }));
      if (get().source === "subscriptions" || get().source === "favorites" || get().source === "history") {
        void get().refresh(true);
      }
    } catch (e) {
      notifyError(e);
    }
  },

  setQuery: (query) => {
    restoreSeq++;
    searchSeq++;
    searchAbort?.abort();
    searchAbort = null;
    set({ query, loading: true, loadingMore: false });
    if (searchTimer) clearTimeout(searchTimer);
    searchTimer = setTimeout(() => void get().refresh(), 200);
  },

  setFilter: (patch) => {
    restoreSeq++;
    set(patch);
    void get().refresh();
  },

  clearSearch: () => {
    restoreSeq++;
    if (searchTimer) clearTimeout(searchTimer);
    set({ query: "", country: "", language: "", tag: "", minBitrate: 0 });
    void get().refresh();
  },

  refresh: async (silent = false) => {
    const s = get();
    if (isPodcastSource(s.source)) return;
    if (searchTimer !== null) clearTimeout(searchTimer);
    searchTimer = null;
    searchAbort?.abort();
    const controller = new AbortController();
    searchAbort = controller;
    const seq = ++searchSeq;
    const favorites = trackFavoriteRead("search");
    if (!silent) {
      set({ loading: true, loadingMore: false, searchError: "", items: [], total: 0 });
    } else if (s.loadingMore) {
      set({ loadingMore: false });
    }
    try {
      const isSub = s.source === "subscriptions";
      const res = await callWithSignal(Service.search, controller.signal, {
        query: s.query,
        country: isSub ? "" : s.country,
        language: isSub ? "" : s.language,
        tag: isSub ? "" : s.tag,
        minBitrate: isSub ? 0 : s.minBitrate,
        sort: isSub ? "" : s.sort,
        source: s.source,
        sourceId: isSub ? s.selectedSourceId : "",
        limit: PAGE_SIZE,
        offset: 0,
      });
      if (seq === searchSeq) {
        set({ items: res.items.map((item) => mergeFavorite(item, favorites)), total: res.total, loading: false, loadingMore: false, searchError: "" });
      }
    } catch (e) {
      if (controller.signal.aborted || isAbortError(e)) return;
      if (seq === searchSeq) {
        if (!silent) {
          set({ loading: false, loadingMore: false, searchError: String(e) });
          notifyError(e, () => get().refresh());
        } else {
          set({ loadingMore: false });
        }
      }
      console.error("search failed", e);
    } finally {
      if (searchAbort === controller) searchAbort = null;
      finishFavoriteRead("search", favorites);
    }
  },

  loadMore: async () => {
    const s = get();
    if (
      isPodcastSource(s.source) ||
      s.loading ||
      s.loadingMore ||
      s.items.length >= s.total ||
      (s.sort === "random" && s.source !== "history" && s.source !== "subscriptions")
    ) {
      return;
    }
    searchAbort?.abort();
    const controller = new AbortController();
    searchAbort = controller;
    const seq = searchSeq;
    const favorites = trackFavoriteRead("search");
    set({ loadingMore: true, searchError: "" });
    try {
      const isSub = s.source === "subscriptions";
      const res = await callWithSignal(Service.search, controller.signal, {
        query: s.query,
        country: isSub ? "" : s.country,
        language: isSub ? "" : s.language,
        tag: isSub ? "" : s.tag,
        minBitrate: isSub ? 0 : s.minBitrate,
        sort: isSub ? "" : s.sort,
        source: s.source,
        sourceId: isSub ? s.selectedSourceId : "",
        limit: PAGE_SIZE,
        offset: s.items.length,
      });
      if (seq === searchSeq) {
        set((st) => ({
          items: [...st.items, ...res.items.map((item) => mergeFavorite(item, favorites))],
          loadingMore: false,
        }));
      }
    } catch (e) {
      if (controller.signal.aborted || isAbortError(e)) {
        if (seq === searchSeq) set({ loadingMore: false });
        return;
      }
      if (seq === searchSeq) set({ loadingMore: false, searchError: String(e) });
      if (seq === searchSeq) notifyError(e, () => get().loadMore());
      console.error("loadMore failed", e);
    } finally {
      if (searchAbort === controller) searchAbort = null;
      finishFavoriteRead("search", favorites);
    }
  },

  playStation: async (station) => {
    const uuid = station.stationuuid;
    const current = findStation(get(), uuid) ?? station;
    try {
      await startPlayback(() => Service.playStation(uuid), current);
    } catch (e) {
      console.error("playStation failed", e);
      const retry = { station: findStation(get(), uuid) ?? current };
      playbackRetry = retry;
      notifyError(e, () => {
        if (playbackRetry === retry) playbackRetry = null;
        return get().playStation(retry.station);
      });
    }
  },

  playLastStation: async () => {
    const status = get().status;
    if (status?.lastMediaKind === "podcast" && status.lastEpisodeId) {
      await get().playPodcastEpisode(status.lastEpisodeId);
      return;
    }
    const uuid = status?.lastStationUUID;
    if (!uuid) return;
    try {
      await startPlayback(() => Service.playStation(uuid));
    } catch (e) {
      console.error("resume failed", e);
      notifyError(e, () => get().playLastStation());
    }
  },

  playURL: async (url) => {
    try {
      await startPlayback(() => Service.playURL(url));
    } catch (e) {
      console.error("playURL failed", e);
      notifyError(e, () => get().playURL(url));
      throw e;
    }
  },

  playPodcastEpisode: async (episodeId, opts) => {
    const fromStart = Boolean(opts?.fromStart);
    const queueMode = Boolean(opts?.queueMode);
    const hasStartAt = opts?.startAtMs !== undefined && Number.isFinite(opts.startAtMs);
    const consumedSeek =
      !hasStartAt && !fromStart && isPendingSeekState(get().playState)
        ? pendingPodcastSeekFor(episodeId)
        : null;
    const startAtMs = hasStartAt
      ? Math.max(0, Math.round(opts!.startAtMs!))
      : consumedSeek?.positionMs;
    try {
      await startPodcastPlayback(
        () =>
          startAtMs !== undefined
            ? Service.podcastPlayEpisodeAt(episodeId, startAtMs)
            : Service.podcastPlayEpisode(episodeId, fromStart),
        queueMode,
        fromStart,
        null,
        hasStartAt,
        consumedSeek,
      );
    } catch (e) {
      console.error("playPodcastEpisode failed", e);
      notifyError(e, () => get().playPodcastEpisode(episodeId, opts));
    }
  },

  playTransientPodcastEpisode: async (req, opts) => {
    void usePodcast.getState().cancelTranslation("");
    usePodcast.getState().clearEpisodeTranscriptState();
    const s = get();
    const consumedSeek =
      opts?.usePendingSeek &&
      s.mediaKind === "podcast" &&
      s.podcastEphemeral &&
      s.episode &&
      isPendingSeekState(s.playState)
        ? pendingPodcastSeekFor(s.episode.id)
        : null;
    const explicitStart = consumedSeek === null && req.startAtMs !== undefined;
    try {
      await startPodcastPlayback(
        () =>
          Service.podcastPlayTransient(
            consumedSeek === null ? req : { ...req, startAtMs: consumedSeek.positionMs },
          ),
        false,
        false,
        req,
        explicitStart,
        consumedSeek,
      );
    } catch (e) {
      console.error("playTransientPodcastEpisode failed", e);
      notifyError(e, () => get().playTransientPodcastEpisode(req, opts));
    }
  },

  openDeepLink: async (raw) => {
    const seq = ++deepLinkSeq;
    set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
    try {
      const target = await Service.resolveDeepLink(raw);
      if (seq !== deepLinkSeq) return;
      switch (target.kind) {
        case "station":
          if (target.station) {
            set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false, settingsOpen: false });
            await get().playStation(target.station);
          }
          break;
        case "station_delisted":
          notifyError(m.deepLinkStationDelisted());
          break;
        case "podcast_show":
          if (target.feedId) {
            set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false, settingsOpen: false });
            get().setSource("podcast-subscriptions");
            await usePodcast.getState().openShow(target.feedId);
          }
          break;
        case "podcast_episode":
          if (target.episodeId) {
            set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false, settingsOpen: false });
            get().setSource("podcast-subscriptions");
            if (target.feedId) void usePodcast.getState().openShow(target.feedId);
            await get().playPodcastEpisode(target.episodeId, { startAtMs: target.startAtMs });
          }
          break;
        case "custom_station_confirm":
        case "podcast_show_confirm":
        case "podcast_episode_confirm":
          set({ pendingDeepLink: target, resolvedDeepLinkEpisode: null, deepLinkBusy: false, settingsOpen: false });
          break;
      }
    } catch (e) {
      if (seq !== deepLinkSeq) return;
      notifyError(e);
    }
  },

  confirmDeepLink: async (mode = "play") => {
    const target = get().pendingDeepLink;
    if (!target || get().deepLinkBusy) return;
    const seq = deepLinkSeq;
    set({ deepLinkBusy: true });
    try {
      if (target.kind === "custom_station_confirm" && target.customUrl) {
        if (mode === "save") {
          const saved = await Service.addCustomStation(
            target.customName || target.host || "Custom Station",
            target.customUrl,
            target.customHomepage || "",
          );
          if (seq !== deepLinkSeq || get().pendingDeepLink !== target) return;
          set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
          await get().playStation(saved);
        } else {
          deepLinkSeq++;
          set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
          await get().playURL(target.customUrl);
        }
        return;
      }
      if (target.kind === "podcast_show_confirm") {
        const primary = target.feedUrl || target.fallbackUrl || "";
        const fallback = target.feedUrl ? target.fallbackUrl || "" : "";
        deepLinkSeq++;
        set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
        get().setSource("podcast-discover");
        await usePodcast.getState().openBrowseShow(primary, fallback);
        return;
      }
      if (target.kind === "podcast_episode_confirm") {
        const ep = await Service.resolveConfirmedPodcastEpisode(
          target.feedUrl || "",
          target.fallbackUrl || "",
          target.guid || "",
          target.enclosure || "",
          target.startAtMs ?? null,
        );
        if (seq !== deepLinkSeq || get().pendingDeepLink !== target) return;
        // Show preview with explicit Play button rather than auto-playing an external feed.
        set({ resolvedDeepLinkEpisode: ep, deepLinkBusy: false });
        return;
      }
      set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
    } catch (e) {
      if (seq !== deepLinkSeq || get().pendingDeepLink !== target) return;
      set({ deepLinkBusy: false });
      notifyError(e);
    }
  },

  playResolvedDeepLinkEpisode: async () => {
    const ep = get().resolvedDeepLinkEpisode;
    if (!ep) return;
    deepLinkSeq++;
    set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
    await get().playTransientPodcastEpisode(ep);
  },

  dismissDeepLink: () => {
    deepLinkSeq++;
    set({ pendingDeepLink: null, resolvedDeepLinkEpisode: null, deepLinkBusy: false });
  },

  seekPodcast: (seconds) => runPodcastSeek(get, () => player.seek(seconds)),
  skipPodcast: (deltaSeconds) => runPodcastSeek(get, () => player.skipBy(deltaSeconds)),

  setPodcastRate: (rate) => {
    const clamped = Math.min(3.0, Math.max(0.5, Math.round(rate * 100) / 100));
    player.setPlaybackRate(clamped);
    void useSettings.getState().update({ podcastSpeed: clamped });
    const s = get();
    if (s.mediaKind === "podcast" && s.episode) {
      void s.flushPodcastProgress(false);
    }
  },

  flushPodcastProgress: async (completed = false) => {
    const s = get();
    if (!canFlushPodcast(s) || !s.episode || (podcastProgressSuppressed && !completed)) {
      await podcastProgressQueue;
      return;
    }
    const posMs = Math.max(0, Math.round(player.currentTimeSec() * 1000));
    const durMs = Math.max(0, Math.round(player.durationSec() * 1000));
    const rate = player.getPlaybackRate();
    await enqueuePodcastProgress(s.sessionId, s.episode.id, posMs, durMs, completed, rate);
  },

  togglePlay: () => {
    restoreSeq++;
    const s = get();
    // Capture pause/resume intent arriving anywhere during exitLiveSubtitles
    // (both updateSettings and Go stop()) so the handoff never loses a user
    // pause and auto-plays WebView.
    if (hasActiveLiveExitHandoff(s.mediaKind)) {
      const intent = currentLiveExitIntent();
      if (intent === "play" || intent === "initial-play") {
        applyLiveExitIntent("pause", set);
        return;
      }
      if (intent === "pause" || intent === "initial-pause") {
        applyLiveExitIntent("play", set);
        return;
      }
    }
    if (s.playState === "connecting") {
      s.handleUICommand("stop");
      return;
    }
    if (s.mediaKind === "podcast" && s.playState === "paused") {
      podcastProgressSuppressed = false;
    }
    if (s.playState === "idle" || s.playState === "failed" || s.playState === "ready") {
      if (s.mediaKind === "podcast" && s.episode) {
        if (s.podcastEphemeral && s.podcastTransientRequest) {
          void s.playTransientPodcastEpisode(s.podcastTransientRequest, { usePendingSeek: true });
        } else {
          void s.playPodcastEpisode(s.episode.id, { queueMode: s.podcastQueueMode });
        }
        return;
      }
      if (s.station?.stationuuid) void s.playStation(s.station);
      else if (s.station?.url) void s.playURL(s.station.url).catch(() => {});
      else void s.playLastStation();
      return;
    }
    if (s.mediaKind === "podcast" && s.playState === "playing") {
      void s.flushPodcastProgress(false);
    }
    if (s.mediaKind === "radio" && (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active)) {
      void useLiveSubtitles.getState().togglePause();
      return;
    }
    // If radio is paused after exiting delayed playback, WebView's <audio> was
    // never loaded for this station: start fresh playback instead of toggling
    // an empty audio element.
    if (s.mediaKind === "radio" && s.playState === "paused" && player.state !== "paused") {
      if (s.station?.stationuuid) void s.playStation(s.station);
      else if (s.station?.url) void s.playURL(s.station.url).catch(() => {});
      return;
    }
    player.toggle();
  },

  toggleLiveSubtitles: async () => {
    const settings = useSettings.getState().value;
    const live = useLiveSubtitles.getState();

    // Distinguish hiding the caption bar from exiting delayed playback:
    // if delayed playback is already active with the bar hidden, reveal the bar first.
    if (settings.liveSubtitleEnabled && live.state.active && !settings.subtitleShowBar) {
      await useSettings.getState().update({ subtitleShowBar: true });
      return;
    }
    await get().setLiveSubtitleEnabled(!settings.liveSubtitleEnabled);
  },

  setLiveSubtitleEnabled: async (enabled: boolean) => {
    const s = get();
    if (!enabled) {
      await get().exitLiveSubtitles();
      return;
    }
    const opSeq = ++liveModeOpSeq;
    const myPlaySeq = playSeq;
    const myStationKey = s.station ? s.station.stationuuid || s.station.url : "";

    await useSettings.getState().update({ liveSubtitleEnabled: true, subtitleShowBar: true });
    if (opSeq !== liveModeOpSeq || myPlaySeq !== playSeq) return;
    if (!useSettings.getState().value.liveSubtitleEnabled) return;

    const cur = get();
    const curStationKey = cur.station ? cur.station.stationuuid || cur.station.url : "";
    if (cur.mediaKind !== "radio" || !cur.station || curStationKey !== myStationKey) return;
    if (cur.playState === "playing" || cur.playState === "connecting") {
      if (cur.station.stationuuid) {
        await get().playStation(cur.station);
      } else if (cur.station.url) {
        await get().playURL(cur.station.url);
      }
    } else if (cur.playState === "paused") {
      // Keep paused intent: stay paused until user resumes, at which point
      // togglePlay will start delayed live playback cleanly.
      liveEngineOwnsRadio = false;
      player.stop();
      set({ playState: "paused" });
    }
  },

  exitLiveSubtitles: async () => {
    const s = get();
    const opSeq = ++liveModeOpSeq;
    const myPlaySeq = playSeq;
    const myStationKey = s.station ? s.station.stationuuid || s.station.url : "";

    liveExitInFlightOpSeq = opSeq;
    liveExitIntent =
      s.playState === "playing" || s.playState === "connecting"
        ? "initial-play"
        : s.playState === "paused"
          ? "initial-pause"
          : "none";
    try {
      await useSettings.getState().update({ liveSubtitleEnabled: false });
      if (opSeq !== liveModeOpSeq || myPlaySeq !== playSeq) return;
      if (useSettings.getState().value.liveSubtitleEnabled) return;

      const afterSettings = get();
      const afterKey = afterSettings.station ? afterSettings.station.stationuuid || afterSettings.station.url : "";
      if (afterSettings.mediaKind !== "radio" || !afterSettings.station || afterKey !== myStationKey) return;

      // Respect a Go-side pause (e.g. OS media key) that arrived while saving
      // settings only if the user has not issued an explicit play/pause command.
      if (currentLiveExitIntent() === "initial-play" && afterSettings.playState === "paused") {
        liveExitIntent = "initial-pause";
      }
      if (afterSettings.zenOpen) {
        set({ zenOpen: false });
      }
      liveEngineOwnsRadio = false;
      await useLiveSubtitles.getState().stop();
      if (opSeq !== liveModeOpSeq || myPlaySeq !== playSeq) return;
      if (useSettings.getState().value.liveSubtitleEnabled) return;

      const cur = get();
      const curKey = cur.station ? cur.station.stationuuid || cur.station.url : "";
      if (cur.mediaKind !== "radio" || !cur.station || curKey !== myStationKey) return;

      const intent = currentLiveExitIntent();
      const shouldPlay =
        intent === "play" ||
        (intent === "initial-play" && cur.playState !== "paused");
      if (shouldPlay) {
        if (cur.station.stationuuid) {
          await get().playStation(cur.station);
        } else if (cur.station.url) {
          await get().playURL(cur.station.url);
        }
      } else if (intent === "pause" || intent === "initial-pause" || cur.playState === "paused") {
        // Preserve paused UI state without starting audio; togglePlay() will
        // start WebView playback cleanly when the user presses Play.
        set({ playState: "paused", playbackError: "" });
      }
    } finally {
      if (liveExitInFlightOpSeq === opSeq) {
        liveExitInFlightOpSeq = 0;
        liveExitIntent = "none";
      }
    }
  },

  setVolume: (volume) => {
    volumeTouched = true;
    mutedTouched = true;
    volumeDirty = true;
    volume = Math.min(100, Math.max(0, Math.round(volume)));
    if (volume > 0) lastNonZeroVolume = volume;
    set({ volume, muted: volume === 0 });
    player.setMuted(volume === 0);
    player.setVolume(volume);
    useLiveSubtitles.getState().setVolume(volume, volume === 0);
    try { localStorage.setItem(VOLUME_KEY, String(volume)); } catch { /* storage may be unavailable */ }
    if (volumeTimer) clearTimeout(volumeTimer);
    volumeTimer = setTimeout(() => void get().flushVolume(), 500);
  },

  setMuted: (muted) => {
    mutedTouched = true;
    const s = get();
    if (muted) {
      if (s.volume > 0) lastNonZeroVolume = s.volume;
      set({ muted: true });
      player.setMuted(true);
      useLiveSubtitles.getState().setVolume(s.volume, true);
      return;
    }
    if (s.volume === 0) {
      s.setVolume(lastNonZeroVolume > 0 ? lastNonZeroVolume : 80);
    } else {
      set({ muted: false });
      player.setMuted(false);
      useLiveSubtitles.getState().setVolume(s.volume, false);
    }
  },

  toggleMute: () => {
    const s = get();
    s.setMuted(!(s.muted || s.volume === 0));
  },

  flushVolume: async () => {
    if (volumeTimer === null && !volumeDirty) return;
    try { await persistVolumeStrict(); } catch (e) { notifyError(e, () => get().setVolume(get().volume)); }
  },

  toggleFavorite: async (station) => {
    if (!station.stationuuid) return;
    const uuid = station.stationuuid;
    const current = findStation(get(), uuid) ?? station;
    const save = favoriteSaves.get(uuid) ?? {
      queue: Promise.resolve(), confirmed: current.favorite, desired: current.favorite, revision: 0,
    };
    const optimistic = !save.desired;
    favoriteSaves.set(uuid, save);
    const revision = ++save.revision;
    applyFavoriteState(uuid, optimistic, save);
    save.queue = save.queue.then(async () => {
      try {
        if (optimistic) await Service.addFavorite(uuid);
        else await Service.removeFavorite(uuid);
        save.confirmed = optimistic;
      } catch (e) {
        console.error("favorite failed", e);
        if (save.revision === revision) {
          applyFavoriteState(uuid, save.confirmed, save);
          notifyError(e, () => {
            const s = get();
            const cur = findStation(s, uuid) ?? { ...station, favorite: save.confirmed };
            if (cur.favorite !== optimistic) return s.toggleFavorite(cur);
          });
        }
      } finally {
        if (save.revision === revision) {
          favoriteSaves.delete(uuid);
          if (get().source === "favorites") void get().refresh();
        }
      }
    });
    await save.queue;
  },

  removeHistory: async (station) => {
    try {
      await Service.removeHistory(station.stationuuid);
      if (get().source === "history") await get().refresh();
    } catch (e) { notifyError(e, () => get().removeHistory(station)); }
  },

  removeCustomStation: async (station) => {
    try {
      await Service.removeCustomStation(station.stationuuid);
      await get().refresh();
    } catch (e) { notifyError(e, () => get().removeCustomStation(station)); }
  },

  syncNow: () => {
    catalogRevision++;
    set((s) => ({ syncProgress: null, status: s.status ? { ...s.status, syncing: true } : s.status }));
    Service.syncNow().catch((e) => {
      set((s) => ({ status: s.status ? { ...s.status, syncing: false } : s.status }));
      console.error("sync failed", e);
      notifyError(e, () => get().syncNow());
    });
  },

  init: async () => {
    if (initialized) return;
    initialized = true;
    const restore = restoreSeq;
    usePodcast.getState().initListeners();
    useLiveSubtitles.getState().init();

    let prevLiveActive = false;
    let prevLiveState = "";
    useLiveSubtitles.subscribe((live) => {
      const st = live.state;
      if (st.active === prevLiveActive && st.state === prevLiveState) return;
      const wasActive = prevLiveActive;
      prevLiveActive = st.active;
      prevLiveState = st.state;
      const s = get();
      if (s.mediaKind !== "radio") return;
      if (!st.active) {
        if (wasActive && liveEngineOwnsRadio) {
          liveEngineOwnsRadio = false;
          if (st.state === "failed") {
            set({
              playState: "failed",
              playbackError: st.error || "radio:errorDisconnected",
            });
          } else {
            set({ playState: "idle", playbackError: "" });
          }
        }
        return;
      }
      liveEngineOwnsRadio = true;
      const mapped: PlayState =
        st.state === "playing"
          ? "playing"
          : st.state === "paused"
            ? "paused"
            : st.state === "failed"
              ? "failed"
              : "connecting";
      // While exitLiveSubtitles is in flight and the user has not issued an
      // explicit handoff command yet, keep initial intent aligned with backend
      // state transitions (e.g. a pause initiated right before exitLiveSubtitles).
      if (hasActiveLiveExitHandoff(s.mediaKind)) {
        const intent = currentLiveExitIntent();
        if (intent === "initial-play" || intent === "initial-pause") {
          if (mapped === "paused") liveExitIntent = "initial-pause";
          else if (mapped === "playing" || mapped === "connecting") liveExitIntent = "initial-play";
        }
      }
      set({
        playState: mapped,
        playbackError: st.state === "failed" ? st.error || "radio:errorDisconnected" : "",
      });
    });

    player.onSource = (sessionId, sourceId, candidate, station) => {
      if (sessionId !== get().sessionId) return;
      const current = get().station;
      set({
        sourceId,
        title: "",
        icyName: "",
        artworkUrl: "",
        station: current && !station.stationuuid ? { ...current, name: station.name } : current,
      });
      reportPlayback(() => Service.reportPlaybackSource(sessionId, sourceId, candidate));
    };

    player.onSnapshot = (snap) => {
      const s = get();
      if (snap.mode === "vod") {
        if (snap.state === "playing") {
          podcastProgressSuppressed = false;
        }
        const nextEpisode =
          snap.episode && s.episode && snap.episode.id === s.episode.id
            ? {
                ...snap.episode,
                saved: s.episode.saved,
                completed: s.episode.completed,
                positionMs: s.episode.positionMs,
                queued: s.episode.queued,
                offlineAvailable: s.episode.offlineAvailable,
                downloadState: s.episode.downloadState,
                downloadBytes: s.episode.downloadBytes,
                downloadTotalBytes: s.episode.downloadTotalBytes,
                downloadSpeed: s.episode.downloadSpeed,
                downloadError: s.episode.downloadError,
                inInbox: s.episode.inInbox,
              }
            : (snap.episode ?? s.episode);
        set({
          playState: snap.state,
          playbackError: snap.error,
          episode: nextEpisode,
        });
      } else {
        // Ignore WebView player snapshots while the Go delayed live engine owns radio playback.
        if (s.mediaKind === "radio" && (liveEngineOwnsRadio || useLiveSubtitles.getState().state.active)) {
          return;
        }
        const current = s.station;
        const identity = snap.station?.stationuuid || snap.station?.url;
        const sameStation = identity && (identity === (current?.stationuuid || current?.url)
          || (current && !current.stationuuid && current.url === snap.station?.url));
        set({
          playState: snap.state,
          playbackError: snap.error,
          station: sameStation ? current : snap.station ?? current,
        });
      }
      if (snap.state === "idle" || snap.state === "failed") {
        stopProgressTimer();
      }
      const sessionId = get().sessionId;
      reportPlayback(() => Service.reportPlaybackState(snap.state, sessionId));
    };

    player.onTime = (timeSnap) => {
      usePlaybackTime.getState().setSnapshot(timeSnap);
    };

    player.onVodCompletionThreshold = (ep, sessionId) => {
      const s = get();
      if (sessionId <= 0 || sessionId !== s.sessionId) return;
      podcastSessionCompleted = true;
      set((st) => ({
        episode: st.episode?.id === ep.id ? { ...st.episode, completed: true } : st.episode,
      }));
      const durMs = Math.round(player.durationSec() * 1000);
      const posMs = Math.round(player.currentTimeSec() * 1000);
      void enqueuePodcastProgress(sessionId, ep.id, posMs, durMs, true, player.getPlaybackRate());
    };

    player.onVodEnded = (ep, sessionId) => {
      const s = get();
      if (sessionId <= 0 || sessionId !== s.sessionId) return;
      stopProgressTimer();
      setPendingPodcastSeek(null);
      const endPlaySeq = playSeq;
      const allowAutoNext = !pendingPlayback;
      podcastSessionCompleted = true;
      podcastSessionEnded = true;
      const durMs = Math.round(player.durationSec() * 1000) || ep.observedDurationMs || ep.durationMs || 0;
      const rate = player.getPlaybackRate();
      set((st) => ({
        episode: st.episode?.id === ep.id ? { ...st.episode, completed: true, positionMs: durMs } : st.episode,
        sessionId: st.sessionId === sessionId ? 0 : st.sessionId,
      }));
      void enqueuePodcastProgress(sessionId, ep.id, durMs, durMs, true, rate);

      const fallbackSleepAtEnd = s.sleepTimer.mode === "end";
      const consumeSleepEnd = async (): Promise<boolean> => {
        if (typeof Service.consumeSleepTimerEnd === "function") {
          try {
            const res = await Service.consumeSleepTimerEnd(sessionId);
            applySleepTimer(res.timer);
            return Boolean(res.consumed);
          } catch {
            return fallbackSleepAtEnd || get().sleepTimer.mode === "end";
          }
        }
        if (fallbackSleepAtEnd) {
          void Service.setSleepTimer(0).then(applySleepTimer).catch(() => {});
        }
        return fallbackSleepAtEnd;
      };
      if (s.podcastEphemeral) {
        void consumeSleepEnd();
        return;
      }

      const consumeAndAdvance = async () => {
        const sleepAtEnd = await consumeSleepEnd();
        let nextId = "";
        if (s.podcastQueueMode) {
          try {
            nextId = await Service.podcastQueueConsume(ep.id);
          } catch {
            nextId = "";
          }
        } else if (s.podcastExplicitNextIds.length > 0) {
          try {
            const q = await Service.podcastListQueue();
            const curIdx = q.findIndex((item) => item.id === ep.id);
            const candidate = curIdx >= 0 ? q[curIdx + 1] : q[0];
            if (candidate && candidate.id !== ep.id && s.podcastExplicitNextIds.includes(candidate.id)) {
              nextId = candidate.id;
            }
          } catch {
            nextId = "";
          }
        }
        if (!allowAutoNext || pendingPlayback || playSeq !== endPlaySeq) return;
        const autoNext = useSettings.getState().value.podcastAutoNext;
        if (!sleepAtEnd && autoNext && nextId) {
          await get().playPodcastEpisode(nextId, { queueMode: true });
        }
      };
      void consumeAndAdvance();
    };

    events.mediaCommand.on((action: string) => get().handleUICommand(action));
    events.mediaSeek.on((posMs: number) => {
      if (get().mediaKind === "podcast") get().seekPodcast(posMs / 1000);
    });
    events.uiCommand.on((action: string) => get().handleUICommand(action));
    events.controlRequest.on((req: ControlFrontendRequest) => {
      void handleControlRequest(req)
        .then((resp) => Service.respondControlRequest(resp))
        .catch((err) => {
          void Service.respondControlRequest({
            requestId: req.requestId,
            ok: false,
            errorCode: "internal_error",
            errorMessage: String(err),
          }).catch(() => {});
        });
    });
    void Service.setControlFrontendReady(true).catch(() => {});
    if (typeof window !== "undefined") {
      window.addEventListener("beforeunload", () => {
        void Service.setControlFrontendReady(false).catch(() => {});
      });
    }
    events.playbackRecovery.on(() => player.recover());
    events.sleepTimerChanged.on(applySleepTimer);
    void Service.getSleepTimer().then(applySleepTimer).catch(() => {});
    events.podcastEpisodesMarked?.on((ev) => {
      applyExplicitEpisodeMark(ev.episodeIds ?? [], Boolean(ev.played));
    });
    events.podcastChanged.on((reason: string) => {
      if (reason !== "episodes" && reason !== "queue" && reason !== "queue_cleared" && reason !== "feeds" && reason !== "downloads") {
        return;
      }
      episodeEventGen++;
      const st = get();
      if (st.mediaKind !== "podcast" || !st.episode || st.podcastEphemeral) return;
      refreshActiveEpisode(st.episode.id, st.sessionId);
    });

    events.icyMeta.on(applyMetadata);
    events.stationSourcesChanged?.on(() => {
      void get().loadStationSources();
      if (get().source === "subscriptions") void get().refresh(true);
    });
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
    events.syncStarted?.on(() => {
      catalogRevision++;
      set((s) => ({ syncProgress: null, status: s.status ? { ...s.status, syncing: true } : s.status }));
    });
    events.syncProgress.on((p: Progress) => set({ syncProgress: p }));
    events.syncDone.on((r: SyncResult) => {
      const revision = ++catalogRevision;
      if (r.error) notifyError(r.error, () => get().syncNow(), r.userRequested ? "action" : "background");
      set((s) => ({
        syncProgress: null,
        lastSyncResult: r,
        status: s.status ? { ...s.status, syncing: r.phase === "bootstrap" } : s.status,
      }));
      if (!r.error) {
        // Silent background refresh avoids wiping the current list mid-scroll.
        void get().refresh(true);
        void Service.getStatus().then((status) => {
          if (revision === catalogRevision) set({ status });
        }).catch(() => {});
      }
    });

    const drainDeepLinks = async () => {
      try {
        const links = await Service.takeDeepLinks();
        if (links.length > 0) {
          restoreSeq++;
          await get().openDeepLink(links[links.length - 1]!);
          return true;
        }
      } catch {
        // Ignore queue drain errors.
      }
      return false;
    };
    events.deepLinkPending.on(() => {
      void drainDeepLinks();
    });

    try {
      await useSettings.getState().load();
      const resume = useSettings.getState().value.resume;
      const revision = catalogRevision;
      let status = await Service.getStatus();
      if (revision !== catalogRevision) status = await Service.getStatus();
      if (!volumeTouched) {
        let volume = status.volume;
        try {
          const saved = localStorage.getItem(VOLUME_KEY);
          if (saved !== null && /^\d+$/.test(saved) && Number(saved) <= 100) volume = Number(saved);
        } catch { /* storage may be unavailable */ }
        if (volume > 0) lastNonZeroVolume = volume;
        const nextMuted = mutedTouched ? get().muted : volume === 0;
        if (!nextMuted && volume === 0) {
          volume = lastNonZeroVolume > 0 ? lastNonZeroVolume : 80;
          try { localStorage.setItem(VOLUME_KEY, String(volume)); } catch { /* storage may be unavailable */ }
        }
        set({ volume, muted: nextMuted, status });
        player.setMuted(nextMuted);
        player.setVolume(volume);
        if (volume !== status.volume) {
          volumeDirty = true;
          void persistVolumeStrict().catch(() => {});
        }
      } else {
        set({ status });
      }

      const validSources: Source[] = [
        "all", "favorites", "history", "custom", "subscriptions",
        "podcast-subscriptions", "podcast-discover", "podcast-library", "podcast-queue", "podcast-downloads", "podcast-local",
      ];
      if (resume !== "off" && restore === restoreSeq) {
        const source = status.lastSource as Source;
        if (validSources.includes(source)) set({ source });
        if (source === "subscriptions") void get().loadStationSources();
      }
      // Drain cold-start deep links BEFORE auto-resume so a launched link wins
      // without the last station blipping on first.
      const hadColdDeepLink = await drainDeepLinks();
      if (!hadColdDeepLink && resume !== "off" && restore === restoreSeq) {
        if (status.lastMediaKind === "podcast" && status.lastEpisodeId) {
          try {
            const info = await Service.podcastGetPlayInfo(status.lastEpisodeId);
            if (restore === restoreSeq) {
              if (resume === "play") {
                await get().playPodcastEpisode(info.episode.id);
              } else {
                const candidates = info.fallbackUrl ? [info.playUrl, info.fallbackUrl] : [info.playUrl];
                player.armVod({
                  sessionId: 0,
                  episode: info.episode,
                  candidates,
                  offline: info.offline,
                  startMs: info.startMs,
                  rate: info.rate,
                  skipIntroSec: info.showSettings.skipIntro || 0,
                  skipOutroSec: info.showSettings.skipOutro || 0,
                  completionSec: info.showSettings.completionSeconds || 0,
                });
                set({
                  mediaKind: "podcast",
                  episode: info.episode,
                  podcastShowSettings: info.showSettings,
                  podcastOffline: info.offline,
                  skipBack: info.skipBack || 15,
                  skipForward: info.skipForward || 15,
                  title: info.episode.title,
                  icyName: info.episode.feedTitle,
                  artworkUrl: info.episode.feedImage,
                });
              }
            }
          } catch {
            // Last episode vanished; start idle.
          }
        } else if (status.lastStationUUID) {
          const favorites = trackFavoriteRead("playback");
          try {
            const info = await Service.getPlayInfo(status.lastStationUUID);
            if (info.candidates.length > 0 && restore === restoreSeq && !removedDuringPlaybackRead.has(info.station.stationuuid)) {
              const station = mergeFavorite(info.station, favorites);
              if (resume === "play") await get().playStation(station);
              else {
                player.arm(station, info.candidates);
                set({ station });
              }
            }
          } catch {
            // Last station vanished from the catalog; start idle.
          } finally {
            finishFavoriteRead("playback", favorites);
          }
        }
      }
    } catch (e) {
      console.error("getStatus failed", e);
      notifyError(e);
    }

    const activeSource = get().source;
    if (isPodcastSource(activeSource)) {
      const pod = usePodcast.getState();
      if (activeSource === "podcast-subscriptions") void pod.loadFeeds();
      else if (activeSource === "podcast-discover") {
        void pod.loadCategories();
        void pod.loadCharts();
      } else if (activeSource === "podcast-library") void pod.loadLibrary(true);
      else if (activeSource === "podcast-queue") void pod.loadQueue();
      else if (activeSource === "podcast-downloads") void pod.loadDownloads();
      else if (activeSource === "podcast-local") void pod.loadLocalAudio();
    } else {
      void get().refresh();
    }
  },
}));

setPodcastStoreHooks({
  onQueueNext: (episodeId, afterEpisodeId) => {
    const s = useRadio.getState();
    if (
      s.mediaKind === "podcast" &&
      s.episode &&
      s.episode.id !== episodeId &&
      (!afterEpisodeId || afterEpisodeId === s.episode.id)
    ) {
      if (!s.podcastQueueMode) {
        useRadio.setState({
          podcastExplicitNextIds: [episodeId, ...s.podcastExplicitNextIds.filter((id) => id !== episodeId)],
        });
      }
    }
  },
  onQueueRemoved: (episodeId) => {
    const s = useRadio.getState();
    if (s.podcastExplicitNextIds.includes(episodeId)) {
      useRadio.setState({
        podcastExplicitNextIds: s.podcastExplicitNextIds.filter((id) => id !== episodeId),
      });
    }
  },
  onQueueCleared: () => {
    if (useRadio.getState().podcastExplicitNextIds.length > 0) {
      useRadio.setState({ podcastExplicitNextIds: [] });
    }
  },
  onEpisodeSaved: (episodeId, saved) => {
    const s = useRadio.getState();
    if (s.mediaKind === "podcast" && s.episode?.id === episodeId) {
      useRadio.setState({ episode: { ...s.episode, saved } });
    }
  },
  onLocalAudioInvalidated: (itemId, { removed, mediaChanged }) => {
    const s = useRadio.getState();
    if (s.mediaKind !== "podcast" || s.episode?.id !== itemId) {
      return;
    }
    // Suppress late progress writes, stop buffered WebView audio, and clear invalidated session state.
    podcastProgressSuppressed = true;
    podcastSessionEnded = true;
    stopProgressTimer();
    setPendingPodcastSeek(null);
    restoreSeq++;
    playSeq++;
    pendingPlayback = false;
    activeControlRequestId = null;
    player.stop();
    usePlaybackTime.getState().reset();
    if (removed) {
      useRadio.setState({
        mediaKind: "radio",
        episode: null,
        sessionId: 0,
        sourceId: 0,
        playState: "idle",
        title: "",
        icyName: "",
        artworkUrl: "",
        playbackError: "",
        zenOpen: false,
        nowPlayingOpen: false,
        podcastOffline: false,
        podcastEphemeral: false,
        podcastSourceUrl: "",
        podcastQueueMode: false,
        podcastExplicitNextIds: [],
      });
    } else {
      useRadio.setState({
        sessionId: 0,
        sourceId: 0,
        playState: "idle",
        playbackError: "",
        zenOpen: false,
        podcastSourceUrl: "",
        ...(mediaChanged ? { episode: { ...s.episode, durationMs: 0 } } : {}),
      });
    }
  },
});
