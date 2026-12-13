import { create } from "zustand";
import {
  Service,
  events,
  type DownloadProgressEvent,
  type PodcastBookmark,
  type PodcastCategory,
  type PodcastChapter,
  type PodcastDirectoryChannel,
  type PodcastDirectoryItem,
  type PodcastDownloadStats,
  type PodcastEpisodeDetail,
  type PodcastFeed,
  type PodcastOPMLImportReport,
  type PodcastPreview,
  type PodcastRefreshResult,
  type PodcastSearchResult,
  type PodcastShowSettings,
  type PodcastTranscriptCue,
} from "../mygo";
import { notifyError } from "../notifications";
import { callWithSignal, isAbortError } from "../cancellable";

export type PodcastLibraryView = "inbox" | "continue" | "saved" | "history" | "all";
export type PodcastStatusFilter = "all" | "unplayed" | "progress" | "played";
export type PodcastSortKey = "newest" | "oldest" | "title";

const PAGE_SIZE = 100;
const MAX_BACKEND_PAGE = 500;

async function fetchLibraryRange(
  signal: AbortSignal,
  base: {
    view: string;
    feedId: string;
    query: string;
    status: string;
    sort: string;
    downloadedOnly: boolean;
  },
  offset: number,
  targetCount: number,
) {
  const items: PodcastEpisodeDetail[] = [];
  let total = 0;
  let cursor = offset;
  let remaining = Math.max(PAGE_SIZE, targetCount);
  while (remaining > 0) {
    const chunk = Math.min(remaining, MAX_BACKEND_PAGE);
    const page = await callWithSignal(Service.podcastLibrary, signal, {
      ...base,
      limit: chunk,
      offset: cursor,
    });
    if (signal.aborted) return null;
    total = page.total;
    items.push(...page.items);
    if (page.items.length < chunk || cursor + page.items.length >= page.total) break;
    cursor += page.items.length;
    remaining -= page.items.length;
  }
  return { items, total };
}

interface PodcastState {
  // Subscriptions & show detail
  feeds: PodcastFeed[];
  feedsQuery: string;
  feedsLoading: boolean;
  refreshingFeeds: boolean;
  selectedFeedId: string | null;
  showEpisodes: PodcastEpisodeDetail[];
  showTotal: number;
  showLoading: boolean;
  showLoadingMore: boolean;
  showQuery: string;
  showStatus: PodcastStatusFilter;
  showSort: PodcastSortKey;
  showDownloadedOnly: boolean;
  showSettings: PodcastShowSettings | null;
  showSettingsFeedId: string | null;

  // Library views
  libraryView: PodcastLibraryView;
  libraryFeedId: string;
  libraryQuery: string;
  libraryStatus: PodcastStatusFilter;
  librarySort: PodcastSortKey;
  libraryDownloadedOnly: boolean;
  libraryItems: PodcastEpisodeDetail[];
  libraryTotal: number;
  libraryLoading: boolean;
  libraryLoadingMore: boolean;

  // Multi-select batch marking
  selectedEpisodeIds: string[];
  selectionScope: "show" | "library" | null;

  // Discover / Charts / Search (preserved in-session)
  categories: PodcastCategory[];
  discoverCountry: string;
  discoverCategory: string;
  discoverQuery: string;
  discoverMode: "charts" | "random" | "search";
  discoverItems: PodcastDirectoryItem[];
  discoverSearch: PodcastSearchResult | null;
  discoverLoading: boolean;
  discoverError: string;
  activeChannel: PodcastDirectoryChannel | null;
  activeChannelShows: PodcastDirectoryItem[];
  activeChannelLoading: boolean;
  activeChannelError: string;

  // Preview modal
  previewOpen: boolean;
  previewLoading: boolean;
  previewError: string;
  previewData: PodcastPreview | null;
  previewSubscribing: boolean;

  // Queue & Downloads
  queue: PodcastEpisodeDetail[];
  queueLoading: boolean;
  downloads: PodcastEpisodeDetail[];
  downloadStats: PodcastDownloadStats | null;
  downloadsLoading: boolean;

  // Active episode detail extras (NowPlayingLayer)
  chaptersEpisodeId: string;
  chapters: PodcastChapter[];
  chaptersLoading: boolean;
  bookmarksEpisodeId: string;
  bookmarks: PodcastBookmark[];
  bookmarksLoading: boolean;
  transcriptEpisodeId: string;
  transcript: PodcastTranscriptCue[];
  transcriptLoading: boolean;
  transcriptError: string;

  // OPML import summary
  opmlImporting: boolean;
  lastOpmlReport: PodcastOPMLImportReport | null;

  // Actions
  initListeners: () => void;
  loadFeeds: (query?: string) => Promise<void>;
  setFeedsQuery: (q: string) => void;
  openShow: (feedId: string | null) => Promise<void>;
  loadShowEpisodes: (mode?: boolean | "preserve") => Promise<void>;
  setShowFilter: (patch: Partial<Pick<PodcastState, "showQuery" | "showStatus" | "showSort" | "showDownloadedOnly">>) => void;
  refreshFeeds: (feedId?: string) => Promise<PodcastRefreshResult[]>;
  unsubscribeFeed: (feedId: string) => Promise<void>;

  openShowSettings: (feedId: string | null) => Promise<void>;
  saveShowSettings: (feedId: string, cfg: PodcastShowSettings) => Promise<void>;

  setLibraryView: (view: PodcastLibraryView) => void;
  setLibraryFilter: (patch: Partial<Pick<PodcastState, "libraryFeedId" | "libraryQuery" | "libraryStatus" | "librarySort" | "libraryDownloadedOnly">>) => void;
  loadLibrary: (mode?: boolean | "preserve") => Promise<void>;

  toggleEpisodeSelected: (id: string, scope?: "show" | "library") => void;
  clearSelectedEpisodes: (scope?: "show" | "library") => void;
  markEpisodes: (ids: string[], played: boolean) => Promise<void>;
  toggleSaveEpisode: (ep: PodcastEpisodeDetail) => Promise<void>;
  dismissInbox: (episodeId: string) => Promise<void>;

  loadCategories: () => Promise<void>;
  loadCharts: (opts?: { country?: string; category?: string; random?: boolean }) => Promise<void>;
  searchDirectory: (query: string, country?: string) => Promise<void>;
  openChannel: (channel: PodcastDirectoryChannel | null) => Promise<void>;
  setDiscoverCountry: (country: string) => void;
  setDiscoverQuery: (query: string) => void;

  openPreview: (rawURL: string) => Promise<void>;
  closePreview: () => void;
  confirmSubscribe: (rawURL: string) => Promise<PodcastFeed | null>;

  loadQueue: () => Promise<void>;
  queueAdd: (episodeId: string) => Promise<void>;
  queueNext: (episodeId: string, afterEpisodeId?: string) => Promise<void>;
  queueRemove: (episodeId: string) => Promise<void>;
  queueMove: (episodeId: string, toIndex: number) => Promise<void>;
  queueClear: () => Promise<void>;

  loadDownloads: () => Promise<void>;
  downloadEnqueue: (episodeId: string) => Promise<void>;
  downloadPause: (episodeId: string) => Promise<void>;
  downloadResume: (episodeId: string) => Promise<void>;
  downloadCancel: (episodeId: string) => Promise<void>;
  downloadRemove: (episodeId: string) => Promise<void>;

  loadChapters: (episodeId: string) => Promise<void>;
  loadBookmarks: (episodeId: string) => Promise<void>;
  addBookmark: (episodeId: string, positionMs: number, note: string) => Promise<void>;
  editBookmark: (bookmarkId: string, note: string) => Promise<void>;
  deleteBookmark: (bookmarkId: string) => Promise<void>;
  loadTranscript: (episodeId: string) => Promise<void>;
  importTranscriptDialog: (episodeId: string) => Promise<void>;

  importOPML: () => Promise<PodcastOPMLImportReport | null>;
  exportOPML: () => Promise<number>;
}

let listenersWired = false;
let discoverAbort: AbortController | null = null;
let channelAbort: AbortController | null = null;
let libraryAbort: AbortController | null = null;
let showAbort: AbortController | null = null;
let previewAbort: AbortController | null = null;
let previewSeq = 0;
let showSettingsSeq = 0;
let chaptersSeq = 0;
let bookmarksSeq = 0;
let transcriptSeq = 0;

interface PodcastStoreHooks {
  onQueueNext?: (episodeId: string, afterEpisodeId: string) => void;
  onQueueRemoved?: (episodeId: string) => void;
  onQueueCleared?: () => void;
  onEpisodeSaved?: (episodeId: string, saved: boolean) => void;
}
let storeHooks: PodcastStoreHooks = {};

/** Registers playback-store sync hooks without introducing a circular import. */
export function setPodcastStoreHooks(hooks: PodcastStoreHooks) {
  storeHooks = hooks;
}

function matchesSubscribedTarget(
  item: { feedUrl?: string; collectionViewUrl?: string },
  rawURL: string,
  feedURL: string,
): boolean {
  return (
    (Boolean(item.feedUrl) && (item.feedUrl === rawURL || item.feedUrl === feedURL)) ||
    (Boolean(item.collectionViewUrl) && item.collectionViewUrl === rawURL)
  );
}

function annotateShowList(
  items: PodcastDirectoryItem[],
  rawURL: string,
  feed: PodcastFeed,
): PodcastDirectoryItem[] {
  return items.map((it) =>
    matchesSubscribedTarget(it, rawURL, feed.url) ? { ...it, localFeedId: feed.id } : it,
  );
}

function clearShowListFeed(items: PodcastDirectoryItem[], feedId: string): PodcastDirectoryItem[] {
  return items.map((it) => (it.localFeedId === feedId ? { ...it, localFeedId: undefined } : it));
}

function annotateChannel(
  ch: PodcastDirectoryChannel,
  rawURL: string,
  feed: PodcastFeed,
): PodcastDirectoryChannel {
  if (!ch.shows || ch.shows.length === 0) return ch;
  return { ...ch, shows: annotateShowList(ch.shows, rawURL, feed) };
}

function clearChannelFeed(ch: PodcastDirectoryChannel, feedId: string): PodcastDirectoryChannel {
  if (!ch.shows || ch.shows.length === 0) return ch;
  return { ...ch, shows: clearShowListFeed(ch.shows, feedId) };
}

function annotateDiscoverSearch(
  search: PodcastSearchResult | null,
  rawURL: string,
  feed: PodcastFeed,
): PodcastSearchResult | null {
  if (!search) return null;
  return {
    ...search,
    shows: annotateShowList(search.shows, rawURL, feed),
    channels: search.channels.map((ch) => annotateChannel(ch, rawURL, feed)),
    episodes: search.episodes.map((ep) =>
      matchesSubscribedTarget(ep, rawURL, feed.url) ? { ...ep, localFeedId: feed.id } : ep,
    ),
    topResults: search.topResults.map((tr) => ({
      ...tr,
      show: tr.show && matchesSubscribedTarget(tr.show, rawURL, feed.url)
        ? { ...tr.show, localFeedId: feed.id }
        : tr.show,
      channel: tr.channel ? annotateChannel(tr.channel, rawURL, feed) : tr.channel,
      episode: tr.episode && matchesSubscribedTarget(tr.episode, rawURL, feed.url)
        ? { ...tr.episode, localFeedId: feed.id }
        : tr.episode,
    })),
  };
}

function clearDiscoverSearchFeed(
  search: PodcastSearchResult | null,
  feedId: string,
): PodcastSearchResult | null {
  if (!search) return null;
  return {
    ...search,
    shows: clearShowListFeed(search.shows, feedId),
    channels: search.channels.map((ch) => clearChannelFeed(ch, feedId)),
    episodes: search.episodes.map((ep) =>
      ep.localFeedId === feedId ? { ...ep, localFeedId: undefined } : ep,
    ),
    topResults: search.topResults.map((tr) => ({
      ...tr,
      show: tr.show?.localFeedId === feedId ? { ...tr.show, localFeedId: undefined } : tr.show,
      channel: tr.channel ? clearChannelFeed(tr.channel, feedId) : tr.channel,
      episode: tr.episode?.localFeedId === feedId ? { ...tr.episode, localFeedId: undefined } : tr.episode,
    })),
  };
}

function patchEpisodeDownload(items: PodcastEpisodeDetail[], ev: DownloadProgressEvent): PodcastEpisodeDetail[] {
  let changed = false;
  const next = items.map((ep) => {
    if (ep.id !== ev.episodeId) return ep;
    changed = true;
    const removed = ev.state === "removed";
    return {
      ...ep,
      downloadState: removed ? undefined : ev.state,
      downloadBytes: removed ? 0 : ev.bytes,
      downloadTotalBytes: removed ? 0 : ev.totalBytes,
      downloadSpeed: removed ? 0 : ev.bytesPerSecond,
      downloadError: removed ? "" : (ev.error ?? ""),
      offlineAvailable: ev.state === "complete",
    };
  });
  return changed ? next : items;
}

export const usePodcast = create<PodcastState>((set, get) => ({
  feeds: [],
  feedsQuery: "",
  feedsLoading: false,
  refreshingFeeds: false,
  selectedFeedId: null,
  showEpisodes: [],
  showTotal: 0,
  showLoading: false,
  showLoadingMore: false,
  showQuery: "",
  showStatus: "all",
  showSort: "newest",
  showDownloadedOnly: false,
  showSettings: null,
  showSettingsFeedId: null,

  libraryView: "inbox",
  libraryFeedId: "",
  libraryQuery: "",
  libraryStatus: "all",
  librarySort: "newest",
  libraryDownloadedOnly: false,
  libraryItems: [],
  libraryTotal: 0,
  libraryLoading: false,
  libraryLoadingMore: false,

  selectedEpisodeIds: [],
  selectionScope: null,

  categories: [],
  discoverCountry: "",
  discoverCategory: "",
  discoverQuery: "",
  discoverMode: "charts",
  discoverItems: [],
  discoverSearch: null,
  discoverLoading: false,
  discoverError: "",
  activeChannel: null,
  activeChannelShows: [],
  activeChannelLoading: false,
  activeChannelError: "",

  previewOpen: false,
  previewLoading: false,
  previewError: "",
  previewData: null,
  previewSubscribing: false,

  queue: [],
  queueLoading: false,
  downloads: [],
  downloadStats: null,
  downloadsLoading: false,

  chaptersEpisodeId: "",
  chapters: [],
  chaptersLoading: false,
  bookmarksEpisodeId: "",
  bookmarks: [],
  bookmarksLoading: false,
  transcriptEpisodeId: "",
  transcript: [],
  transcriptLoading: false,
  transcriptError: "",

  opmlImporting: false,
  lastOpmlReport: null,

  initListeners: () => {
    if (listenersWired) return;
    listenersWired = true;
    events.podcastDownloadProgress.on((ev: DownloadProgressEvent) => {
      set((s) => ({
        downloads: patchEpisodeDownload(s.downloads, ev),
        showEpisodes: patchEpisodeDownload(s.showEpisodes, ev),
        libraryItems: patchEpisodeDownload(s.libraryItems, ev),
        queue: patchEpisodeDownload(s.queue, ev),
      }));
    });
    events.podcastChanged.on((reason: string) => {
      const s = get();
      if (reason === "feeds" || reason === "settings") {
        void s.loadFeeds();
        if (s.selectedFeedId) void s.loadShowEpisodes("preserve");
      }
      if (reason === "episodes" || reason === "feeds") {
        void s.loadLibrary("preserve");
        if (s.selectedFeedId) void s.loadShowEpisodes("preserve");
        void s.loadFeeds();
      }
      if (reason === "queue") {
        void s.loadQueue();
        if (s.selectedFeedId) void s.loadShowEpisodes("preserve");
        void s.loadLibrary("preserve");
      }
      if (reason === "downloads") {
        void s.loadDownloads();
        if (s.selectedFeedId) void s.loadShowEpisodes("preserve");
        void s.loadLibrary("preserve");
      }
    });
  },

  loadFeeds: async () => {
    set({ feedsLoading: true });
    try {
      const feeds = await Service.podcastListFeeds("");
      set({ feeds, feedsLoading: false });
    } catch (e) {
      set({ feedsLoading: false });
      notifyError(e, () => get().loadFeeds());
    }
  },

  setFeedsQuery: (feedsQuery) => {
    set({ feedsQuery });
  },

  openShow: async (feedId) => {
    if (!feedId) {
      set((s) => ({
        selectedFeedId: null,
        showEpisodes: [],
        showTotal: 0,
        selectedEpisodeIds: s.selectionScope === "show" ? [] : s.selectedEpisodeIds,
        selectionScope: s.selectionScope === "show" ? null : s.selectionScope,
      }));
      return;
    }
    const feed = get().feeds.find((f) => f.id === feedId);
    const sort = (feed?.sort === "oldest" || feed?.sort === "title" ? feed.sort : "newest") as PodcastSortKey;
    set({
      selectedFeedId: feedId,
      showQuery: "",
      showStatus: "all",
      showSort: sort,
      showDownloadedOnly: false,
      selectedEpisodeIds: [],
      selectionScope: null,
    });
    await get().loadShowEpisodes(true);
  },

  loadShowEpisodes: async (mode: boolean | "preserve" = true) => {
    const s = get();
    if (!s.selectedFeedId) return;
    const isNextPage = mode === false;
    const preserve = mode === "preserve";
    if (isNextPage && (s.showLoading || s.showLoadingMore || s.showEpisodes.length >= s.showTotal)) return;
    showAbort?.abort();
    const ctrl = new AbortController();
    showAbort = ctrl;
    const offset = isNextPage ? s.showEpisodes.length : 0;
    const limit = preserve ? Math.max(PAGE_SIZE, s.showEpisodes.length) : PAGE_SIZE;
    if (isNextPage) set({ showLoadingMore: true });
    else if (!preserve) set({ showLoading: true, showLoadingMore: false });
    try {
      const result = await fetchLibraryRange(
        ctrl.signal,
        {
          view: "all",
          feedId: s.selectedFeedId,
          query: s.showQuery,
          status: s.showStatus,
          sort: s.showSort,
          downloadedOnly: s.showDownloadedOnly,
        },
        offset,
        limit,
      );
      if (!result || ctrl.signal.aborted) return;
      set((st) => {
        const nextItems = isNextPage ? [...st.showEpisodes, ...result.items] : result.items;
        const visibleIds = new Set(nextItems.map((ep) => ep.id));
        const nextSelected =
          st.selectionScope === "show"
            ? st.selectedEpisodeIds.filter((id) => visibleIds.has(id))
            : st.selectedEpisodeIds;
        return {
          showEpisodes: nextItems,
          showTotal: result.total,
          showLoading: false,
          showLoadingMore: false,
          selectedEpisodeIds: nextSelected,
          selectionScope: nextSelected.length > 0 ? st.selectionScope : null,
        };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ showLoading: false, showLoadingMore: false });
      notifyError(e, () => get().loadShowEpisodes(mode));
    }
  },

  setShowFilter: (patch) => {
    set((s) => ({
      ...patch,
      selectedEpisodeIds: s.selectionScope === "show" ? [] : s.selectedEpisodeIds,
      selectionScope: s.selectionScope === "show" ? null : s.selectionScope,
    }));
    void get().loadShowEpisodes(true);
  },

  refreshFeeds: async (feedId = "") => {
    set({ refreshingFeeds: true });
    try {
      const results = await Service.podcastRefresh(feedId);
      set({ refreshingFeeds: false });
      await get().loadFeeds();
      if (get().selectedFeedId) void get().loadShowEpisodes("preserve");
      void get().loadLibrary("preserve");
      return results;
    } catch (e) {
      set({ refreshingFeeds: false });
      notifyError(e, () => get().refreshFeeds(feedId));
      return [];
    }
  },

  unsubscribeFeed: async (feedId) => {
    try {
      await Service.podcastUnsubscribe(feedId);
      set((s) => ({
        selectedFeedId: s.selectedFeedId === feedId ? null : s.selectedFeedId,
        showEpisodes: s.selectedFeedId === feedId ? [] : s.showEpisodes,
        showTotal: s.selectedFeedId === feedId ? 0 : s.showTotal,
        selectedEpisodeIds: s.selectedFeedId === feedId && s.selectionScope === "show" ? [] : s.selectedEpisodeIds,
        selectionScope: s.selectedFeedId === feedId && s.selectionScope === "show" ? null : s.selectionScope,
        libraryFeedId: s.libraryFeedId === feedId ? "" : s.libraryFeedId,
        discoverItems: clearShowListFeed(s.discoverItems, feedId),
        discoverSearch: clearDiscoverSearchFeed(s.discoverSearch, feedId),
        activeChannel: s.activeChannel ? clearChannelFeed(s.activeChannel, feedId) : null,
        activeChannelShows: clearShowListFeed(s.activeChannelShows, feedId),
      }));
      await get().loadFeeds();
      void get().loadLibrary(true);
    } catch (e) {
      notifyError(e, () => get().unsubscribeFeed(feedId));
    }
  },

  openShowSettings: async (feedId) => {
    const seq = ++showSettingsSeq;
    if (!feedId) {
      set({ showSettingsFeedId: null, showSettings: null });
      return;
    }
    // Clear previous show's settings immediately so the form never initializes
    // from another show's cached values while the new show is loading.
    set({ showSettingsFeedId: feedId, showSettings: null });
    try {
      const cfg = await Service.podcastGetShowSettings(feedId);
      if (seq !== showSettingsSeq) return;
      set({ showSettings: cfg });
    } catch (e) {
      if (seq !== showSettingsSeq) return;
      set({ showSettingsFeedId: null, showSettings: null });
      notifyError(e);
    }
  },

  saveShowSettings: async (feedId, cfg) => {
    const seq = showSettingsSeq;
    try {
      const saved = await Service.podcastUpdateShowSettings(feedId, cfg);
      if (seq === showSettingsSeq) {
        showSettingsSeq++;
        set({ showSettings: null, showSettingsFeedId: null });
      }
      await get().loadFeeds();
      if (get().selectedFeedId === feedId) {
        const sort = (saved.sort === "oldest" || saved.sort === "title" ? saved.sort : "newest") as PodcastSortKey;
        set({ showSort: sort });
        void get().loadShowEpisodes("preserve");
      }
    } catch (e) {
      notifyError(e);
      throw e;
    }
  },

  setLibraryView: (libraryView) => {
    set((s) => ({
      libraryView,
      selectedEpisodeIds: s.selectionScope === "library" ? [] : s.selectedEpisodeIds,
      selectionScope: s.selectionScope === "library" ? null : s.selectionScope,
    }));
    void get().loadLibrary(true);
  },

  setLibraryFilter: (patch) => {
    set((s) => ({
      ...patch,
      selectedEpisodeIds: s.selectionScope === "library" ? [] : s.selectedEpisodeIds,
      selectionScope: s.selectionScope === "library" ? null : s.selectionScope,
    }));
    void get().loadLibrary(true);
  },

  loadLibrary: async (mode: boolean | "preserve" = true) => {
    const s = get();
    const isNextPage = mode === false;
    const preserve = mode === "preserve";
    if (isNextPage && (s.libraryLoading || s.libraryLoadingMore || s.libraryItems.length >= s.libraryTotal)) return;
    libraryAbort?.abort();
    const ctrl = new AbortController();
    libraryAbort = ctrl;
    const offset = isNextPage ? s.libraryItems.length : 0;
    const limit = preserve ? Math.max(PAGE_SIZE, s.libraryItems.length) : PAGE_SIZE;
    if (isNextPage) set({ libraryLoadingMore: true });
    else if (!preserve) set({ libraryLoading: true, libraryLoadingMore: false });
    try {
      const result = await fetchLibraryRange(
        ctrl.signal,
        {
          view: s.libraryView,
          feedId: s.libraryFeedId,
          query: s.libraryQuery,
          status: s.libraryStatus,
          sort: s.librarySort,
          downloadedOnly: s.libraryDownloadedOnly,
        },
        offset,
        limit,
      );
      if (!result || ctrl.signal.aborted) return;
      set((st) => {
        const nextItems = isNextPage ? [...st.libraryItems, ...result.items] : result.items;
        const visibleIds = new Set(nextItems.map((ep) => ep.id));
        const nextSelected =
          st.selectionScope === "library"
            ? st.selectedEpisodeIds.filter((id) => visibleIds.has(id))
            : st.selectedEpisodeIds;
        return {
          libraryItems: nextItems,
          libraryTotal: result.total,
          libraryLoading: false,
          libraryLoadingMore: false,
          selectedEpisodeIds: nextSelected,
          selectionScope: nextSelected.length > 0 ? st.selectionScope : null,
        };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ libraryLoading: false, libraryLoadingMore: false });
      notifyError(e, () => get().loadLibrary(mode));
    }
  },

  toggleEpisodeSelected: (id, scope) => {
    set((s) => {
      const targetScope = scope ?? s.selectionScope ?? "library";
      const base = s.selectionScope === targetScope ? s.selectedEpisodeIds : [];
      const next = base.includes(id) ? base.filter((x) => x !== id) : [...base, id];
      return {
        selectedEpisodeIds: next,
        selectionScope: next.length > 0 ? targetScope : null,
      };
    });
  },

  clearSelectedEpisodes: (scope) =>
    set((s) => {
      if (scope && s.selectionScope !== scope) return s;
      return { selectedEpisodeIds: [], selectionScope: null };
    }),

  markEpisodes: async (ids, played) => {
    if (ids.length === 0) return;
    try {
      await Service.podcastMarkEpisodes(ids, played);
      set({ selectedEpisodeIds: [], selectionScope: null });
      if (get().selectedFeedId) void get().loadShowEpisodes("preserve");
      void get().loadLibrary("preserve");
      void get().loadFeeds();
    } catch (e) {
      notifyError(e, () => get().markEpisodes(ids, played));
    }
  },

  toggleSaveEpisode: async (ep) => {
    const nextSaved = !ep.saved;
    try {
      await Service.podcastSaveEpisode(ep.id, nextSaved);
      storeHooks.onEpisodeSaved?.(ep.id, nextSaved);
      if (get().selectedFeedId) void get().loadShowEpisodes("preserve");
      void get().loadLibrary("preserve");
      void get().loadQueue();
    } catch (e) {
      notifyError(e, () => get().toggleSaveEpisode(ep));
    }
  },

  dismissInbox: async (episodeId) => {
    try {
      await Service.podcastDismissInbox(episodeId);
      set((s) => ({
        libraryItems: s.libraryView === "inbox" ? s.libraryItems.filter((ep) => ep.id !== episodeId) : s.libraryItems,
        libraryTotal: s.libraryView === "inbox" ? Math.max(0, s.libraryTotal - 1) : s.libraryTotal,
        selectedEpisodeIds: s.selectedEpisodeIds.filter((id) => id !== episodeId),
      }));
    } catch (e) {
      notifyError(e, () => get().dismissInbox(episodeId));
    }
  },

  loadCategories: async () => {
    if (get().categories.length > 0) return;
    try {
      const categories = await Service.podcastCategories();
      set({ categories });
    } catch {
      // Categories are static in backend.
    }
  },

  loadCharts: async (opts) => {
    discoverAbort?.abort();
    channelAbort?.abort();
    channelAbort = null;
    const ctrl = new AbortController();
    discoverAbort = ctrl;
    const s = get();
    const country = opts?.country !== undefined ? opts.country : s.discoverCountry;
    const category = opts?.category !== undefined ? opts.category : s.discoverCategory;
    const random = opts?.random ?? false;
    set({
      discoverCountry: country,
      discoverCategory: category,
      discoverMode: random ? "random" : "charts",
      discoverLoading: true,
      discoverError: "",
      activeChannel: null,
      activeChannelShows: [],
      activeChannelLoading: false,
      activeChannelError: "",
    });
    try {
      const res = await callWithSignal(Service.podcastCharts, ctrl.signal, country, category, random ? 12 : 50, random);
      if (ctrl.signal.aborted) return;
      set({
        discoverCountry: res.country,
        discoverItems: res.items,
        discoverLoading: false,
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ discoverLoading: false, discoverError: String(e) });
      notifyError(e, () => get().loadCharts(opts));
    }
  },

  searchDirectory: async (query, country) => {
    const trimmed = query.trim();
    if (!trimmed) {
      set({ discoverQuery: "", discoverSearch: null });
      await get().loadCharts({ country, random: false });
      return;
    }
    discoverAbort?.abort();
    channelAbort?.abort();
    channelAbort = null;
    const ctrl = new AbortController();
    discoverAbort = ctrl;
    const cc = country ?? get().discoverCountry;
    set({
      discoverQuery: trimmed,
      discoverMode: "search",
      discoverLoading: true,
      discoverError: "",
      activeChannel: null,
      activeChannelShows: [],
      activeChannelLoading: false,
      activeChannelError: "",
    });
    try {
      const res = await callWithSignal(Service.podcastSearchGrouped, ctrl.signal, trimmed, cc, 25);
      if (ctrl.signal.aborted) return;
      set({
        discoverCountry: res.country,
        discoverSearch: res,
        discoverItems: res.shows,
        discoverLoading: false,
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ discoverLoading: false, discoverError: String(e) });
      notifyError(e, () => get().searchDirectory(trimmed, cc));
    }
  },

  openChannel: async (channel) => {
    channelAbort?.abort();
    channelAbort = null;
    if (!channel) {
      set({
        activeChannel: null,
        activeChannelShows: [],
        activeChannelLoading: false,
        activeChannelError: "",
      });
      return;
    }
    const initialShows = channel.shows ?? [];
    set({
      activeChannel: channel,
      activeChannelShows: initialShows,
      activeChannelLoading: Boolean(channel.artistId),
      activeChannelError: "",
    });
    if (!channel.artistId) return;
    const ctrl = new AbortController();
    channelAbort = ctrl;
    try {
      const cc = get().discoverCountry;
      const shows = await callWithSignal(Service.podcastChannelShows, ctrl.signal, channel.artistId, cc, 50);
      if (ctrl.signal.aborted) return;
      set({
        activeChannelShows: shows.length > 0 ? shows : initialShows,
        activeChannelLoading: false,
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({
        activeChannelLoading: false,
        activeChannelError: initialShows.length === 0 ? String(e) : "",
      });
      if (initialShows.length === 0) {
        notifyError(e, () => get().openChannel(channel));
      }
    }
  },

  setDiscoverCountry: (discoverCountry) => {
    set({ discoverCountry });
    const s = get();
    if (s.discoverMode === "search" && s.discoverQuery.trim()) {
      void s.searchDirectory(s.discoverQuery, discoverCountry);
    } else {
      void s.loadCharts({ country: discoverCountry, random: s.discoverMode === "random" });
    }
  },

  setDiscoverQuery: (discoverQuery) => set({ discoverQuery }),

  openPreview: async (rawURL) => {
    previewAbort?.abort();
    const ctrl = new AbortController();
    previewAbort = ctrl;
    const seq = ++previewSeq;
    set({ previewOpen: true, previewLoading: true, previewSubscribing: false, previewError: "", previewData: null });
    try {
      const data = await callWithSignal(Service.podcastPreview, ctrl.signal, rawURL);
      if (seq !== previewSeq || ctrl.signal.aborted) return;
      set({ previewData: data, previewLoading: false });
    } catch (e) {
      if (seq !== previewSeq || ctrl.signal.aborted || isAbortError(e)) return;
      set({ previewLoading: false, previewError: String(e) });
    }
  },

  closePreview: () => {
    previewSeq++;
    previewAbort?.abort();
    previewAbort = null;
    set({ previewOpen: false, previewLoading: false, previewSubscribing: false, previewError: "", previewData: null });
  },

  confirmSubscribe: async (rawURL) => {
    const seq = previewSeq;
    set({ previewSubscribing: true, previewError: "" });
    try {
      const feed = await Service.podcastSubscribe(rawURL);
      let navSeq: number | null = null;
      if (seq === previewSeq) {
        navSeq = ++previewSeq;
        previewAbort?.abort();
        previewAbort = null;
        set({ previewSubscribing: false, previewOpen: false, previewData: null });
      }
      // Annotate any matching item in discover state and refresh subscriptions even
      // if the user already closed this preview or opened another show's preview.
      set((s) => ({
        discoverItems: annotateShowList(s.discoverItems, rawURL, feed),
        discoverSearch: annotateDiscoverSearch(s.discoverSearch, rawURL, feed),
        activeChannel: s.activeChannel ? annotateChannel(s.activeChannel, rawURL, feed) : null,
        activeChannelShows: annotateShowList(s.activeChannelShows, rawURL, feed),
      }));
      await get().loadFeeds();
      return navSeq !== null && previewSeq === navSeq ? feed : null;
    } catch (e) {
      if (seq === previewSeq) {
        set({ previewSubscribing: false, previewError: String(e) });
      } else {
        notifyError(e);
      }
      return null;
    }
  },

  loadQueue: async () => {
    set({ queueLoading: true });
    try {
      const queue = await Service.podcastListQueue();
      set({ queue, queueLoading: false });
    } catch (e) {
      set({ queueLoading: false });
      notifyError(e, () => get().loadQueue());
    }
  },

  queueAdd: async (episodeId) => {
    try {
      await Service.podcastQueueAdd(episodeId);
      await get().loadQueue();
    } catch (e) {
      notifyError(e);
    }
  },

  queueNext: async (episodeId, afterEpisodeId = "") => {
    try {
      await Service.podcastQueueNext(episodeId, afterEpisodeId);
      storeHooks.onQueueNext?.(episodeId, afterEpisodeId);
      await get().loadQueue();
    } catch (e) {
      notifyError(e);
    }
  },

  queueRemove: async (episodeId) => {
    try {
      await Service.podcastQueueRemove(episodeId);
      storeHooks.onQueueRemoved?.(episodeId);
      await get().loadQueue();
    } catch (e) {
      notifyError(e);
    }
  },

  queueMove: async (episodeId, toIndex) => {
    try {
      await Service.podcastQueueMove(episodeId, toIndex);
      await get().loadQueue();
    } catch (e) {
      notifyError(e);
    }
  },

  queueClear: async () => {
    try {
      await Service.podcastQueueClear();
      storeHooks.onQueueCleared?.();
      set({ queue: [] });
    } catch (e) {
      notifyError(e);
    }
  },

  loadDownloads: async () => {
    set({ downloadsLoading: true });
    try {
      const [downloads, downloadStats] = await Promise.all([
        Service.podcastListDownloads(),
        Service.podcastDownloadStats().catch(() => null),
      ]);
      set({ downloads, downloadStats, downloadsLoading: false });
    } catch (e) {
      set({ downloadsLoading: false });
      notifyError(e, () => get().loadDownloads());
    }
  },

  downloadEnqueue: async (episodeId) => {
    try {
      await Service.podcastDownloadEnqueue(episodeId);
      void get().loadDownloads();
    } catch (e) {
      notifyError(e);
    }
  },

  downloadPause: async (episodeId) => {
    try {
      await Service.podcastDownloadPause(episodeId);
      void get().loadDownloads();
    } catch (e) {
      notifyError(e);
    }
  },

  downloadResume: async (episodeId) => {
    try {
      await Service.podcastDownloadResume(episodeId);
      void get().loadDownloads();
    } catch (e) {
      notifyError(e);
    }
  },

  downloadCancel: async (episodeId) => {
    try {
      await Service.podcastDownloadCancel(episodeId);
      void get().loadDownloads();
    } catch (e) {
      notifyError(e);
    }
  },

  downloadRemove: async (episodeId) => {
    try {
      await Service.podcastDownloadRemove(episodeId);
      void get().loadDownloads();
    } catch (e) {
      notifyError(e);
    }
  },

  loadChapters: async (episodeId) => {
    const seq = ++chaptersSeq;
    set((s) => ({
      chaptersEpisodeId: episodeId,
      chaptersLoading: true,
      chapters: s.chaptersEpisodeId === episodeId ? s.chapters : [],
    }));
    try {
      const chapters = await Service.podcastChapters(episodeId);
      if (seq === chaptersSeq && get().chaptersEpisodeId === episodeId) {
        set({ chapters, chaptersLoading: false });
      }
    } catch {
      if (seq === chaptersSeq && get().chaptersEpisodeId === episodeId) {
        set({ chapters: [], chaptersLoading: false });
      }
    }
  },

  loadBookmarks: async (episodeId) => {
    const seq = ++bookmarksSeq;
    set((s) => ({
      bookmarksEpisodeId: episodeId,
      bookmarksLoading: true,
      bookmarks: s.bookmarksEpisodeId === episodeId ? s.bookmarks : [],
    }));
    try {
      const bookmarks = await Service.podcastListBookmarks(episodeId);
      if (seq === bookmarksSeq && get().bookmarksEpisodeId === episodeId) {
        set({ bookmarks, bookmarksLoading: false });
      }
    } catch {
      if (seq === bookmarksSeq && get().bookmarksEpisodeId === episodeId) {
        set({ bookmarks: [], bookmarksLoading: false });
      }
    }
  },

  addBookmark: async (episodeId, positionMs, note) => {
    try {
      await Service.podcastAddBookmark(episodeId, Math.round(positionMs), note);
      if (get().bookmarksEpisodeId === episodeId) {
        await get().loadBookmarks(episodeId);
      }
    } catch (e) {
      notifyError(e);
    }
  },

  editBookmark: async (bookmarkId, note) => {
    const epId = get().bookmarksEpisodeId;
    try {
      await Service.podcastEditBookmark(bookmarkId, note);
      if (epId && get().bookmarksEpisodeId === epId) {
        await get().loadBookmarks(epId);
      }
    } catch (e) {
      notifyError(e);
    }
  },

  deleteBookmark: async (bookmarkId) => {
    try {
      await Service.podcastDeleteBookmark(bookmarkId);
      set((s) => ({ bookmarks: s.bookmarks.filter((b) => b.id !== bookmarkId) }));
    } catch (e) {
      notifyError(e);
    }
  },

  loadTranscript: async (episodeId) => {
    const seq = ++transcriptSeq;
    set((s) => ({
      transcriptEpisodeId: episodeId,
      transcriptLoading: true,
      transcriptError: "",
      transcript: s.transcriptEpisodeId === episodeId ? s.transcript : [],
    }));
    try {
      const transcript = await Service.podcastLoadTranscript(episodeId);
      if (seq === transcriptSeq && get().transcriptEpisodeId === episodeId) {
        set({ transcript, transcriptLoading: false });
      }
    } catch (e) {
      if (seq === transcriptSeq && get().transcriptEpisodeId === episodeId) {
        set({ transcript: [], transcriptLoading: false, transcriptError: String(e) });
      }
    }
  },

  importTranscriptDialog: async (episodeId) => {
    try {
      const cues = await Service.podcastImportTranscriptDialog(episodeId);
      if (cues && cues.length > 0 && get().transcriptEpisodeId === episodeId) {
        transcriptSeq++;
        set({ transcript: cues, transcriptError: "" });
      }
    } catch (e) {
      notifyError(e);
    }
  },

  importOPML: async () => {
    set({ opmlImporting: true, lastOpmlReport: null });
    try {
      const report = await Service.podcastImportOPMLDialog();
      set({ opmlImporting: false, lastOpmlReport: report.total > 0 ? report : null });
      if (report.imported > 0) {
        await get().loadFeeds();
      }
      return report;
    } catch (e) {
      set({ opmlImporting: false });
      notifyError(e);
      return null;
    }
  },

  exportOPML: async () => {
    try {
      return await Service.podcastExportOPMLDialog();
    } catch (e) {
      notifyError(e);
      return 0;
    }
  },
}));
