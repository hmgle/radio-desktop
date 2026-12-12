import { useSettings } from "./settings";
import { create } from "zustand";
import { Service, events } from "./mygo";
import type { PlaybackMeta, PlayInfo, Progress, Station, Status, SyncResult, SleepTimer } from "./mygo";
import { player, type PlayState } from "./player";
import { notifyError } from "./notifications";
import { callWithSignal, isAbortError } from "./cancellable";

export type Source = "all" | "favorites" | "history" | "custom";
export type SortKey = "popularity" | "votes" | "name" | "bitrate" | "random";

const PAGE_SIZE = 50;
const VOLUME_KEY = "radio.volume";

interface RadioState {
  // station list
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

  // app status
  status: Status | null;
  syncProgress: Progress | null;
  lastSyncResult: SyncResult | null;
  dialog: "add" | "url" | null;
  nowPlayingOpen: boolean;
  settingsOpen: boolean;
  openSettings: (open: boolean) => void;

  sleepTimer: SleepTimer;
  sleepError: string;
  setSleepTimer: (minutes: number) => Promise<void>;

  // playback
  playState: PlayState;
  playbackError: string;
  sessionId: number;
  sourceId: number;
  station: Station | null;
  title: string;
  icyName: string;
  artworkUrl: string;
  volume: number;

  // actions
  openDialog: (d: "add" | "url" | null) => void;
  openNowPlaying: (v: boolean) => void;
  handleUICommand: (action: string) => void;
  setSource: (s: Source) => void;
  setQuery: (q: string) => void;
  clearSearch: () => void;
  setFilter: (patch: Partial<Pick<RadioState, "country" | "language" | "tag" | "minBitrate" | "sort">>) => void;
  refresh: () => Promise<void>;
  loadMore: () => Promise<void>;
  playStation: (station: Station) => Promise<void>;
  playLastStation: () => Promise<void>;
  playURL: (url: string) => Promise<void>;
  togglePlay: () => void;
  setVolume: (v: number) => void;
  flushVolume: () => Promise<void>;
  toggleFavorite: (station: Station) => Promise<void>;
  removeHistory: (station: Station) => Promise<void>;
  removeCustomStation: (station: Station) => Promise<void>;
  syncNow: () => void;
  init: () => Promise<void>;
}

let volumeTimer: ReturnType<typeof setTimeout> | null = null;
let searchTimer: ReturnType<typeof setTimeout> | null = null;
let searchAbort: AbortController | null = null;
let searchSeq = 0;
let initialized = false;
let playSeq = 0;
let restoreSeq = 0;
let sourceSave = Promise.resolve();
let pendingPlayback = false;
let playbackQueue: Promise<PlayInfo | null> | null = null;
let playbackReports = Promise.resolve();
let playbackRetry: { station: Station } | null = null;
function reportPlayback(send: () => Promise<void>) {
  playbackReports = playbackReports.then(send).catch((e) => console.warn("playback report failed", e));
}
const favoriteSaves = new Map<string, { queue: Promise<void>; confirmed: boolean; desired: boolean; revision: number }>();
type FavoriteRead = "search" | "playback";
const favoriteReads = new Map<FavoriteRead, Map<string, boolean>>();

function trackFavoriteRead(read: FavoriteRead) {
  const favorites = new Map<string, boolean>();
  for (const [uuid, save] of favoriteSaves) favorites.set(uuid, save.desired);
  // Keep changes through the response, even when the write settles first.
  favoriteReads.set(read, favorites);
  return favorites;
}

function finishFavoriteRead(read: FavoriteRead, favorites: ReadonlyMap<string, boolean>) {
  if (favoriteReads.get(read) === favorites) favoriteReads.delete(read);
}

function mergeFavorite(station: Station, favorites: ReadonlyMap<string, boolean>) {
  const favorite = favorites.get(station.stationuuid) ?? station.favorite;
  return station.favorite === favorite ? station : { ...station, favorite };
}

function findStation(state: RadioState, uuid: string) {
  return state.station?.stationuuid === uuid ? state.station : state.items.find((item) => item.stationuuid === uuid);
}

function applySleepTimer(timer: SleepTimer) {
  const s = useRadio.getState();
  if (timer.generation < s.sleepTimer.generation) return;
  const newlyExpired = timer.expired && !(s.sleepTimer.generation === timer.generation && s.sleepTimer.expired);
  useRadio.setState({ sleepTimer: timer });
  if (newlyExpired) s.handleUICommand("stop");
}

function applyMetadata(event: PlaybackMeta) {
  const s = useRadio.getState();
  if (pendingPlayback || event.sessionId !== s.sessionId || !s.sessionId || event.sourceId !== s.sourceId || !s.sourceId || s.playState === "idle" || s.playState === "failed" || s.playState === "paused" || s.playState === "ready") return;
  const m = event.meta;
  useRadio.setState({ title: m.title, icyName: m.name, artworkUrl: m.artworkUrl,
    station: s.station && !s.station.stationuuid && m.name ? { ...s.station, name: m.name } : s.station });
}

async function startPlayback(load: () => Promise<PlayInfo>, failedStation?: Station) {
  restoreSeq++;
  const seq = ++playSeq;
  pendingPlayback = true;
  const favorites = trackFavoriteRead("playback");
  try {
    // The backend selects a session while handling each call. Send choices
    // in order so an older call cannot select its station after a newer one.
    const loading = playbackQueue
      ? playbackQueue.catch(() => null).then(() => seq === playSeq ? load() : null)
      : load();
    playbackQueue = loading;
    const clear = () => { if (playbackQueue === loading) playbackQueue = null; };
    void loading.then(clear, clear);
    const info = await loading;
    if (!info) return;
    if (seq !== playSeq) {
      void Service.reportPlaybackState("idle", info.sessionId).catch(() => {});
      return;
    }
    pendingPlayback = false;
    const station = mergeFavorite(info.station, favorites);
    useRadio.setState({ station, sessionId: info.sessionId, sourceId: 0, title: "", icyName: "", artworkUrl: "", playbackError: "" });
    player.play({ ...info, station });
  } catch (e) {
    if (seq !== playSeq) return;
    pendingPlayback = false;
    if (failedStation) {
      player.stop();
      const current = findStation(useRadio.getState(), failedStation.stationuuid) ?? failedStation;
      const station = mergeFavorite(current, favorites);
      useRadio.setState({ station, playState: "failed", playbackError: String(e), sessionId: 0, title: "", icyName: "", artworkUrl: "" });
    }
    throw e;
  } finally {
    finishFavoriteRead("playback", favorites);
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

  status: null,
  syncProgress: null,
  lastSyncResult: null,
  dialog: null,
  nowPlayingOpen: false,
  settingsOpen: false,
  openSettings: (settingsOpen) => set({ settingsOpen, nowPlayingOpen: false, dialog: null }),

  sleepTimer: { deadline: 0, generation: 0, expired: false },
  sleepError: "",
  setSleepTimer: async (minutes) => {
    set({ sleepError: "" });
    try { applySleepTimer(await Service.setSleepTimer(minutes)); }
    catch (e) { set({ sleepError: String(e) }); notifyError(e, () => get().setSleepTimer(minutes)); }
  },

  playState: "idle",
  playbackError: "",
  sessionId: 0,
  sourceId: 0,
  station: null,
  title: "",
  icyName: "",
  artworkUrl: "",
  volume: 80,

  openDialog: (dialog) => set((s) => ({ dialog, nowPlayingOpen: dialog ? false : s.nowPlayingOpen })),

  openNowPlaying: (nowPlayingOpen) => set({ nowPlayingOpen }),

  handleUICommand: (action) => {
    const s = get();
    // Native menu accelerators can arrive without a DOM keydown event.
    if (["settings", "add", "playURL"].includes(action) &&
        (s.dialog || (typeof document !== "undefined" && document.querySelector('[role="dialog"][aria-modal="true"]')))) return;
    switch (action) {
      case "settings":
        get().openSettings(true);
        break;
      case "toggle":
        s.togglePlay();
        break;
      case "play":
        if (s.playState !== "playing" && s.playState !== "connecting" && !pendingPlayback) s.togglePlay();
        break;
      case "pause":
        if (pendingPlayback) s.handleUICommand("stop");
        else if (s.playState === "playing" || s.playState === "connecting") s.togglePlay();
        break;
      case "random": {
        const request = ++restoreSeq;
        // A random station over the whole catalog, ignoring filters.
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
        if (s.station) void s.toggleFavorite(s.station);
        break;
      case "stop":
        restoreSeq++;
        playSeq++;
        pendingPlayback = false;
        player.stop();
        set({ sessionId: 0 });
        break;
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
    sourceSave = sourceSave.then(() => Service.setLastSource(source)).catch((e) => notifyError(e, () => get().setSource(get().source)));
    set({ source, settingsOpen: false });
    void get().refresh();
  },

  setQuery: (query) => {
    restoreSeq++;
    searchSeq++;
    searchAbort?.abort();
    searchAbort = null;
    set({ query, loading: true, loadingMore: false });
    // 200ms debounce, like radio-cli's TUI search.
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

  refresh: async () => {
    if (searchTimer !== null) clearTimeout(searchTimer);
    searchTimer = null;
    searchAbort?.abort();
    const controller = new AbortController();
    searchAbort = controller;
    const seq = ++searchSeq;
    const s = get();
    const favorites = trackFavoriteRead("search");
    set({ loading: true, loadingMore: false, searchError: "", items: [], total: 0 });
    try {
      const res = await callWithSignal(Service.search, controller.signal, {
        query: s.query,
        country: s.country,
        language: s.language,
        tag: s.tag,
        minBitrate: s.minBitrate,
        sort: s.sort,
        source: s.source,
        limit: PAGE_SIZE,
        offset: 0,
      });
      if (seq === searchSeq) set({ items: res.items.map((item) => mergeFavorite(item, favorites)), total: res.total, loading: false });
    } catch (e) {
      if (controller.signal.aborted || isAbortError(e)) return;
      if (seq === searchSeq) set({ loading: false, searchError: String(e) });
      if (seq === searchSeq) notifyError(e, () => get().refresh());
      console.error("search failed", e);
    } finally {
      if (searchAbort === controller) searchAbort = null;
      finishFavoriteRead("search", favorites);
    }
  },

  loadMore: async () => {
    const s = get();
    if (s.loading || s.loadingMore || s.items.length >= s.total || (s.sort === "random" && s.source !== "history")) return;
    const controller = new AbortController();
    searchAbort = controller;
    const seq = searchSeq;
    const favorites = trackFavoriteRead("search");
    set({ loadingMore: true, searchError: "" });
    try {
      const res = await callWithSignal(Service.search, controller.signal, {
        query: s.query,
        country: s.country,
        language: s.language,
        tag: s.tag,
        minBitrate: s.minBitrate,
        sort: s.sort,
        source: s.source,
        limit: PAGE_SIZE,
        offset: s.items.length,
      });
      if (seq === searchSeq) set((st) => ({ items: [...st.items, ...res.items.map((item) => mergeFavorite(item, favorites))], loadingMore: false }));
    } catch (e) {
      if (controller.signal.aborted || isAbortError(e)) return;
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
      // Keep the failed station available if the user changes the list or player.
      const retry = { station: findStation(get(), uuid) ?? current };
      playbackRetry = retry;
      notifyError(e, () => {
        if (playbackRetry === retry) playbackRetry = null;
        return get().playStation(retry.station);
      });
    }
  },

  playLastStation: async () => {
    const uuid = get().status?.lastStationUUID;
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

  togglePlay: () => {
    restoreSeq++;
    const s = get();
    if (s.playState === "idle" || s.playState === "failed" || s.playState === "ready") {
      if (s.station?.stationuuid) void s.playStation(s.station);
      else if (s.station?.url) void s.playURL(s.station.url).catch(() => {});
      else void s.playLastStation();
      return;
    }
    player.toggle();
  },

  setVolume: (volume) => {
    volume = Math.min(100, Math.max(0, Math.round(volume)));
    set({ volume });
    player.setVolume(volume);
    try { localStorage.setItem(VOLUME_KEY, String(volume)); } catch { /* storage may be unavailable */ }
    if (volumeTimer) clearTimeout(volumeTimer);
    volumeTimer = setTimeout(() => void get().flushVolume(), 500);
  },

  flushVolume: async () => {
    if (volumeTimer === null) return;
    clearTimeout(volumeTimer);
    volumeTimer = null;
    try { await Service.setVolume(get().volume); } catch (e) { notifyError(e, () => get().setVolume(get().volume)); }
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
    const apply = (favorite: boolean) => {
      save.desired = favorite;
      for (const favorites of favoriteReads.values()) favorites.set(uuid, favorite);
      if (playbackRetry?.station.stationuuid === uuid) {
        playbackRetry.station = { ...playbackRetry.station, favorite };
      }
      set((st) => ({
        items: st.items.map((it) =>
          it.stationuuid === uuid ? { ...it, favorite } : it,
        ),
        station: st.station?.stationuuid === uuid ? { ...st.station, favorite } : st.station,
      }));
    };
    apply(optimistic);
    save.queue = save.queue.then(async () => {
      try {
        if (optimistic) await Service.addFavorite(uuid);
        else await Service.removeFavorite(uuid);
        save.confirmed = optimistic;
      } catch (e) {
        console.error("favorite failed", e);
        if (save.revision === revision) {
          apply(save.confirmed);
          notifyError(e, () => {
            const s = get();
            const current = findStation(s, uuid) ?? { ...station, favorite: save.confirmed };
            if (current.favorite !== optimistic) return s.toggleFavorite(current);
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
    // Player snapshots flow into the store, and their state into the
    // system's media controls (Now Playing, media keys).
    player.onSource = (sessionId, sourceId, candidate, station) => {
      if (sessionId !== get().sessionId) return;
      const current = get().station;
      set({ sourceId, title: "", icyName: "", artworkUrl: "",
        station: current && !station.stationuuid ? { ...current, name: station.name } : current });
      reportPlayback(() => Service.reportPlaybackSource(sessionId, sourceId, candidate));
    };
    player.onSnapshot = (snap) => {
      const current = get().station;
      const identity = snap.station?.stationuuid || snap.station?.url;
      const sameStation = identity && identity === (current?.stationuuid || current?.url);
      set({ playState: snap.state, playbackError: snap.error,
        station: sameStation ? current : snap.station ?? current });
      const sessionId = get().sessionId;
      reportPlayback(() => Service.reportPlaybackState(snap.state, sessionId));
    };

    // Preserve explicit media commands, including repeated Play/Pause.
    events.mediaCommand.on((action: string) => get().handleUICommand(action));

    // Menu-bar and tray actions arrive here too.
    events.uiCommand.on((action: string) => get().handleUICommand(action));

    events.playbackRecovery.on(() => player.recover());

    events.sleepTimerChanged.on(applySleepTimer);
    void Service.getSleepTimer().then(applySleepTimer).catch(() => {});

    events.icyMeta.on(applyMetadata);
    events.syncProgress.on((p: Progress) => set({ syncProgress: p }));
    events.syncDone.on((r: SyncResult) => {
      if (r.error) notifyError(r.error, () => get().syncNow(), r.userRequested ? "action" : "background");
      set((s) => ({ syncProgress: null, lastSyncResult: r, status: s.status ? { ...s.status, syncing: r.phase === "bootstrap" } : s.status }));
      if (!r.error) {
        void get().refresh();
        void Service.getStatus().then((status) => set({ status })).catch(() => {});
      }
    });

    try {
      await useSettings.getState().load();
      const resume = useSettings.getState().value.resume;
      const status = await Service.getStatus();
      let volume = status.volume;
      try {
        const saved = localStorage.getItem(VOLUME_KEY);
        if (saved !== null && /^\d+$/.test(saved) && Number(saved) <= 100) volume = Number(saved);
      } catch { /* storage may be unavailable */ }
      set({ volume, status });
      player.setVolume(volume);
      if (volume !== status.volume) void Service.setVolume(volume).catch(() => {});
      if (resume !== "off" && restore === restoreSeq) {
        const source = status.lastSource;
        if (["all", "favorites", "history", "custom"].includes(source)) set({ source: source as Source });
      }
      if (resume !== "off" && restore === restoreSeq && status.lastStationUUID) {
        const favorites = trackFavoriteRead("playback");
        try {
          const info = await Service.getPlayInfo(status.lastStationUUID);
          if (info.candidates.length > 0 && restore === restoreSeq) {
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
    } catch (e) {
      console.error("getStatus failed", e);
      notifyError(e);
    }
    void get().refresh();
  },
}));
