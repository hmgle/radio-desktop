import { create } from "zustand";
import {
  Service,
  events,
  type DoctorReport,
  type DownloadProgressEvent,
  type LocalAudioChangeEvent,
  type LocalAudioImportReport,
  type LocalAudioItem,
  type ModelInfo,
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
  type PodcastShowSettingsPatch,
  type PodcastSubscribeSeed,
  type PodcastSubtitleCuesEvent,
  type PodcastSubtitleState,
  type PodcastTranscriptCue,
  type PodcastTranslationState,
  type PodcastTranslationUpdateEvent,
  type StorageCleanupResult,
  type StorageSummary,
  type TaskProgress,
  type TranslateDoctorReport,
  type TranslateModelInfo,
  type TranslateTaskProgress,
} from "../mygo";
import { useSettings } from "../settings";
import { notifyError } from "../notifications";
import { callWithSignal, isAbortError } from "../cancellable";
import { isSpeechSetupError, mergeSortedCues, normalizeTranslationMode } from "../utils/subtitles";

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

async function runWithError(fn: () => Promise<void>) {
  try {
    await fn();
  } catch (e) {
    notifyError(e);
  }
}

async function runDownloadOp(fn: () => Promise<unknown>, get: () => PodcastState) {
  try {
    await fn();
    void get().loadDownloads();
  } catch (e) {
    notifyError(e);
  }
}

// Task completion and removal events refresh every window, regardless of
// which client initiated the change. Verification is a read and has no event.
function refreshSpeechResources(st: PodcastState) {
  void st.refreshSpeechStatus();
  if (st.storageSummary !== null || st.storageLoading || storageInFlight !== null) {
    void st.loadStorageSummary({ force: true });
  }
}

async function runSpeechOp(fn: () => Promise<unknown>): Promise<boolean> {
  try {
    await fn();
    return true;
  } catch (e) {
    if (!String(e).includes("context canceled")) notifyError(e);
    return false;
  }
}

export const PODCAST_CHART_LIMIT = 200;
export const PODCAST_CHART_BATCH_SIZE = 24;
export const PODCAST_RANDOM_BATCH_SIZE = 12;

interface PodcastState {
  // Subscriptions & show detail
  feeds: PodcastFeed[];
  feedsQuery: string;
  feedsLoading: boolean;
  feedsLoaded: boolean;
  subscribedByUrlKey: Record<string, string>;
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
  discoverViewSeq: number;
  discoverChartVisibleCount: number;
  discoverChartScrollTop: number;
  discoverChartScrollViewSeq: number;
  discoverChartAnchorId: string;
  discoverChartAnchorWidth: number;
  discoverChartFocusAnchor: boolean;
  discoverChartHideSubscribed: boolean;
  discoverLoading: boolean;
  discoverError: string;
  activeChannel: PodcastDirectoryChannel | null;
  activeChannelShows: PodcastDirectoryItem[];
  activeChannelLoading: boolean;
  activeChannelError: string;

  // Inline unsubscribed show detail inside Discover
  browseShowUrl: string;
  browseShowFallbackUrl: string;
  browseShowData: PodcastPreview | null;
  browseShowLoading: boolean;
  browseShowLoadingAll: boolean;
  browseShowError: string;
  browseShowSubscribing: boolean;
  subscribingUrls: Record<string, boolean>;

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
  storageSummary: StorageSummary | null;
  storageLoading: boolean;
  storageCleanupBusy: string;

  // Active episode detail extras (NowPlayingLayer)
  chaptersEpisodeId: string;
  chapters: PodcastChapter[];
  chaptersLoading: boolean;
  bookmarksEpisodeId: string;
  bookmarks: PodcastBookmark[];
  bookmarksLoading: boolean;
  transcriptEpisodeId: string;
  transcript: PodcastTranscriptCue[];
  transcriptVersion: number;
  transcriptSource: string;
  transcriptComplete: boolean;
  transcriptLoading: boolean;
  transcriptError: string;
  subtitleJob: PodcastSubtitleState | null;

  // Speech runtime & models management (Settings)
  speechDoctor: DoctorReport | null;
  speechDoctorLoading: boolean;
  speechModels: ModelInfo[];
  speechTask: TaskProgress | null;

  // Offline subtitle translation state & model management
  translationEpisodeId: string;
  translationPackId: string;
  translationGen: number;
  translationUpdateRev: number;
  translationEntries: Record<string, string>;
  translationJob: PodcastTranslationState | null;
  translateDoctor: TranslateDoctorReport | null;
  translateDoctorLoading: boolean;
  translateModels: TranslateModelInfo[];
  translateTask: TranslateTaskProgress | null;

  // User-imported local audio files
  localAudioItems: LocalAudioItem[];
  localAudioLoading: boolean;
  localAudioQuery: string;
  localAudioStatus: PodcastStatusFilter;
  localAudioSort: "newest" | "oldest" | "title" | "recent";

  // OPML import summary
  opmlImporting: boolean;
  lastOpmlReport: PodcastOPMLImportReport | null;

  // Actions
  initListeners: () => void;
  loadFeeds: (opts?: string | { query?: string; syncDiscover?: boolean }) => Promise<void>;
  setFeedsQuery: (q: string) => void;
  openShow: (feedId: string | null) => Promise<void>;
  loadShowEpisodes: (mode?: boolean | "preserve") => Promise<void>;
  setShowFilter: (patch: Partial<Pick<PodcastState, "showQuery" | "showStatus" | "showSort" | "showDownloadedOnly">>) => void;
  refreshFeeds: (feedId?: string) => Promise<PodcastRefreshResult[]>;
  unsubscribeFeed: (feedId: string) => Promise<void>;

  openShowSettings: (feedId: string | null) => Promise<void>;
  saveShowSettings: (feedId: string, cfg: PodcastShowSettingsPatch) => Promise<void>;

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
  loadMoreDiscoverCharts: (step?: number) => void;
  ensureDiscoverChartVisible: (minCount: number) => void;
  setDiscoverChartHideSubscribed: (hide: boolean) => void;
  saveDiscoverChartScroll: (snapshot: {
    viewSeq: number;
    scrollTop: number;
    anchorId?: string;
    containerWidth?: number;
    focusAnchor?: boolean;
  }) => void;
  clearDiscoverChartFocusAnchor: () => void;
  searchDirectory: (query: string, country?: string) => Promise<void>;
  openChannel: (channel: PodcastDirectoryChannel | null) => Promise<void>;
  openBrowseShow: (rawURL: string | null, fallbackURL?: string) => Promise<void>;
  loadAllBrowseEpisodes: () => Promise<void>;
  subscribeBrowseShow: () => Promise<PodcastFeed | null>;
  subscribeShowByUrl: (
    rawURL: string,
    fallbackURL?: string,
    seedMeta?: Omit<PodcastSubscribeSeed, "url" | "fallbackUrl">,
  ) => Promise<PodcastFeed | null>;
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
  mutateQueueStrict: (
    action: "add" | "play_next" | "remove" | "move" | "clear",
    episodeId: string,
    opts?: { afterEpisodeId?: string; toIndex?: number },
  ) => Promise<void>;
  queueClear: () => Promise<void>;

  loadDownloads: () => Promise<void>;
  downloadEnqueue: (episodeId: string) => Promise<void>;
  downloadPause: (episodeId: string) => Promise<void>;
  downloadResume: (episodeId: string) => Promise<void>;
  downloadCancel: (episodeId: string) => Promise<void>;
  downloadRemove: (episodeId: string) => Promise<void>;
  loadStorageSummary: (opts?: { force?: boolean }) => Promise<void>;
  cleanupStorage: (rule: string) => Promise<StorageCleanupResult | null>;

  loadChapters: (episodeId: string) => Promise<void>;
  loadBookmarks: (episodeId: string) => Promise<void>;
  addBookmark: (episodeId: string, positionMs: number, note: string) => Promise<void>;
  editBookmark: (bookmarkId: string, note: string) => Promise<void>;
  deleteBookmark: (bookmarkId: string) => Promise<void>;
  loadTranscript: (episodeId: string, opts?: { preferFeed?: boolean }) => Promise<void>;
  importTranscriptDialog: (episodeId: string) => Promise<void>;
  exportTranscriptDialog: (episodeId: string) => Promise<string>;
  exportTranscriptWithModeDialog: (episodeId: string, mode: "original" | "bilingual" | "translated", directionOverride?: string) => Promise<string>;
  startTranscription: (episodeId: string, startPositionMs?: number) => Promise<boolean>;
  cancelTranscription: (episodeId?: string) => Promise<void>;
  followSubtitlePosition: (episodeId: string, positionMs: number) => void;

  loadTranslations: (episodeId: string, directionOverride?: string) => Promise<void>;
  startTranslation: (episodeId: string, positionMs?: number, directionOverride?: string) => Promise<void>;
  syncTranslation: (episodeId: string, positionMs?: number, opts?: { force?: boolean }) => Promise<void>;
  cancelTranslation: (episodeId?: string) => Promise<void>;
  clearEpisodeTranscriptState: (onlyEpisodeId?: string) => void;
  refreshTranslateStatus: () => Promise<void>;
  installTranslateModel: (packId: string) => Promise<boolean>;
  verifyTranslateModel: (packId: string) => Promise<boolean>;
  removeTranslateModel: (packId: string) => Promise<boolean>;
  cancelTranslateTask: () => void;

  loadLocalAudio: () => Promise<void>;
  setLocalAudioFilter: (patch: Partial<Pick<PodcastState, "localAudioQuery" | "localAudioStatus" | "localAudioSort">>) => void;
  importLocalAudioDialog: () => Promise<LocalAudioImportReport | null>;
  importLocalAudioPaths: (paths: string[]) => Promise<LocalAudioImportReport | null>;
  relocateLocalAudioDialog: (itemId: string) => Promise<LocalAudioItem | null>;
  removeLocalAudio: (itemId: string) => Promise<void>;
  markLocalAudio: (itemId: string, played: boolean) => Promise<void>;

  refreshSpeechStatus: () => Promise<void>;
  prepareSpeech: (modelId?: string) => Promise<boolean>;
  setupSpeechRuntime: () => Promise<boolean>;
  installSpeechModel: (modelId: string) => Promise<boolean>;
  verifySpeechModel: (modelId: string) => Promise<boolean>;
  removeSpeechModel: (modelId: string) => Promise<boolean>;
  cancelSpeechTask: () => void;

  importOPML: () => Promise<PodcastOPMLImportReport | null>;
  exportOPML: () => Promise<number>;
}

let listenersWired = false;
let discoverAbort: AbortController | null = null;
let channelAbort: AbortController | null = null;
let browseAbort: AbortController | null = null;
let libraryAbort: AbortController | null = null;
let showAbort: AbortController | null = null;
let previewAbort: AbortController | null = null;
let transcriptAbort: AbortController | null = null;
let previewSeq = 0;
let browseSeq = 0;
let feedsLoadSeq = 0;
let pendingDiscoverSyncSeq = 0;
let appliedDiscoverSyncSeq = 0;
let feedsCommitSeq = 0;
let feedsCommitMutationSeq = 0;
let showSettingsSeq = 0;
let showSettingsReadSeq = 0;
let chaptersSeq = 0;
let bookmarksSeq = 0;
let transcriptSeq = 0;
let translationReqSeq = 0;
let lastTranslationSyncKey = "";
let speechDoctorSeq = 0;
let speechModelsSeq = 0;
let speechTaskSeq = 0;
let queueSeq = 0;
let queueClearGen = 0;
let downloadsSeq = 0;
let localAudioLoadSeq = 0;
let localAudioSearchTimer: ReturnType<typeof setTimeout> | null = null;
let storageSeq = 0;
let storageInFlight: Promise<void> | null = null;
let storageFollowUp = false;
let pendingIncremental: { seq: number; episodeId: string; cues: PodcastTranscriptCue[]; complete: boolean } | null = null;

interface SubscriptionMutation {
  seq: number;
  kind: "subscribe" | "unsubscribe";
  feedId: string;
  urls: string[];
}
let subMutationSeq = 0;
const subMutations: SubscriptionMutation[] = [];

const subscribingRefCounts = new Map<string, number>();

export function canonicalPodcastUrlKey(raw?: string): string {
  const trimmed = (raw ?? "").trim();
  if (!trimmed) return "";
  try {
    const u = new URL(trimmed);
    const host = u.hostname.toLowerCase();
    if (host === "podcasts.apple.com" || host === "itunes.apple.com") {
      let id = "";
      for (const seg of u.pathname.split("/").filter(Boolean)) {
        if (/^id\d+$/.test(seg)) {
          id = seg.slice(2);
        }
      }
      if (!id) {
        const qid = u.searchParams.get("id") ?? "";
        if (/^\d+$/.test(qid)) id = qid;
      }
      if (id) return `apple-id:${id}`;
    }
    u.hash = "";
    return u.toString();
  } catch {
    return trimmed;
  }
}

export function expandPodcastUrlKeys(urls: Iterable<string | undefined>): string[] {
  const out = new Set<string>();
  for (const raw of urls) {
    const trimmed = (raw ?? "").trim();
    if (!trimmed) continue;
    out.add(trimmed);
    const canon = canonicalPodcastUrlKey(trimmed);
    if (canon) out.add(canon);
  }
  return Array.from(out);
}

export function isAnyUrlSubscribing(
  subscribingUrls: Record<string, boolean>,
  urls: Iterable<string | undefined>,
): boolean {
  for (const k of expandPodcastUrlKeys(urls)) {
    if (subscribingUrls[k]) return true;
  }
  return false;
}

export function findSubscribedFeedId(
  state: Pick<PodcastState, "feeds" | "subscribedByUrlKey">,
  urls: Iterable<string | undefined>,
): string {
  const keys = expandPodcastUrlKeys(urls);
  if (keys.length === 0) return "";
  for (const k of keys) {
    const id = state.subscribedByUrlKey[k];
    if (id) return id;
  }
  const keySet = new Set(keys);
  for (const f of state.feeds) {
    if (!f.subscribed) continue;
    if (expandPodcastUrlKeys([f.url, ...(f.aliasUrls ?? [])]).some((k) => keySet.has(k))) {
      return f.id;
    }
  }
  return "";
}

function filterUnsubscribedFeeds(feeds: PodcastFeed[], startSeq: number): PodcastFeed[] {
  const latestByFeedId = new Map<string, "subscribe" | "unsubscribe">();
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    latestByFeedId.set(m.feedId, m.kind);
  }
  if (latestByFeedId.size === 0) return feeds;
  return feeds.filter((f) => latestByFeedId.get(f.id) !== "unsubscribe");
}

function buildSubscribedByUrlKey(feeds: PodcastFeed[], startSeq: number): Record<string, string> {
  const map: Record<string, string> = {};
  for (const f of feeds) {
    if (!f.subscribed) continue;
    for (const k of expandPodcastUrlKeys([f.url, ...(f.aliasUrls ?? [])])) {
      map[k] = f.id;
    }
  }
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    if (m.kind === "subscribe") {
      for (const k of expandPodcastUrlKeys(m.urls)) {
        map[k] = m.feedId;
      }
    } else {
      const removedKeys = new Set(expandPodcastUrlKeys(m.urls));
      for (const [k, v] of Object.entries(map)) {
        if (v === m.feedId || removedKeys.has(k)) {
          delete map[k];
        }
      }
    }
  }
  return map;
}

function applySubscribeToUrlMap(
  current: Record<string, string>,
  feedId: string,
  urls: Iterable<string | undefined>,
): Record<string, string> {
  const next = { ...current };
  for (const k of expandPodcastUrlKeys(urls)) {
    next[k] = feedId;
  }
  return next;
}

function removeFeedFromUrlMap(
  current: Record<string, string>,
  feedId: string,
  urls: Iterable<string | undefined>,
): Record<string, string> {
  const removedKeys = new Set(expandPodcastUrlKeys(urls));
  const next: Record<string, string> = {};
  for (const [k, v] of Object.entries(current)) {
    if (v !== feedId && !removedKeys.has(k)) {
      next[k] = v;
    }
  }
  return next;
}

function collectKnownFeedIdsFromDiscover(
  s: Pick<PodcastState, "discoverItems" | "activeChannelShows" | "activeChannel" | "discoverSearch" | "browseShowData">,
): Set<string> {
  const ids = new Set<string>();
  const add = (id?: string) => {
    if (id) ids.add(id);
  };
  s.discoverItems.forEach((it) => add(it.localFeedId));
  s.activeChannelShows.forEach((it) => add(it.localFeedId));
  s.activeChannel?.shows?.forEach((it) => add(it.localFeedId));
  if (s.discoverSearch) {
    s.discoverSearch.shows.forEach((it) => add(it.localFeedId));
    s.discoverSearch.episodes.forEach((it) => add(it.localFeedId));
    s.discoverSearch.channels.forEach((ch) => ch.shows?.forEach((it) => add(it.localFeedId)));
    s.discoverSearch.topResults.forEach((tr) => {
      add(tr.show?.localFeedId);
      add(tr.episode?.localFeedId);
      tr.channel?.shows?.forEach((it) => add(it.localFeedId));
    });
  }
  if (s.browseShowData?.feed.subscribed && s.browseShowData.feed.id) {
    add(s.browseShowData.feed.id);
  }
  return ids;
}

function reconcileItemWithFeeds<T extends { feedUrl?: string; collectionViewUrl?: string; localFeedId?: string }>(
  it: T,
  subscribedByUrlKey: Record<string, string>,
  activeFeedIds: Set<string>,
  allowClear: boolean,
): T {
  let matchedId = "";
  for (const k of expandPodcastUrlKeys([it.feedUrl, it.collectionViewUrl])) {
    if (subscribedByUrlKey[k]) {
      matchedId = subscribedByUrlKey[k]!;
      break;
    }
  }
  if (matchedId) {
    return it.localFeedId === matchedId ? it : { ...it, localFeedId: matchedId };
  }
  if (allowClear && it.localFeedId && !activeFeedIds.has(it.localFeedId)) {
    return { ...it, localFeedId: undefined };
  }
  return it;
}

function reconcileShowListWithFeeds(
  items: PodcastDirectoryItem[],
  subscribedByUrlKey: Record<string, string>,
  activeFeedIds: Set<string>,
  allowClear: boolean,
): PodcastDirectoryItem[] {
  let changed = false;
  const next = items.map((it) => {
    const updated = reconcileItemWithFeeds(it, subscribedByUrlKey, activeFeedIds, allowClear);
    if (updated !== it) changed = true;
    return updated;
  });
  return changed ? next : items;
}

function browseShowUrlKeys(s: {
  browseShowUrl: string;
  browseShowFallbackUrl: string;
  browseShowData: PodcastPreview | null;
}): string[] {
  return expandPodcastUrlKeys([
    s.browseShowUrl,
    s.browseShowFallbackUrl,
    s.browseShowData?.subscriptionUrl,
    s.browseShowData?.feed.url,
  ]);
}

function isBrowseShowSubscribing(s: {
  browseShowUrl: string;
  browseShowFallbackUrl: string;
  browseShowData: PodcastPreview | null;
  subscribingUrls: Record<string, boolean>;
}): boolean {
  if (!s.browseShowUrl) return false;
  return isAnyUrlSubscribing(s.subscribingUrls, browseShowUrlKeys(s));
}

function recordSubMutation(kind: "subscribe" | "unsubscribe", feedId: string, urls: Iterable<string>) {
  const unique = expandPodcastUrlKeys(urls);
  subMutations.push({ seq: ++subMutationSeq, kind, feedId, urls: unique });
  if (subMutations.length > 200) {
    subMutations.splice(0, subMutations.length - 200);
  }
}

function collectMatchingURLs(
  state: PodcastState,
  predicate: (item: { feedUrl?: string; collectionViewUrl?: string; localFeedId?: string }) => boolean,
): string[] {
  const urls: string[] = [];
  const collect = (item?: { feedUrl?: string; collectionViewUrl?: string; localFeedId?: string }) => {
    if (!item || !predicate(item)) return;
    if (item.feedUrl) urls.push(item.feedUrl);
    if (item.collectionViewUrl) urls.push(item.collectionViewUrl);
  };
  state.discoverItems.forEach(collect);
  state.activeChannelShows.forEach(collect);
  state.activeChannel?.shows?.forEach(collect);
  if (state.discoverSearch) {
    state.discoverSearch.shows.forEach(collect);
    state.discoverSearch.episodes.forEach(collect);
    state.discoverSearch.channels.forEach((ch) => ch.shows?.forEach(collect));
    state.discoverSearch.topResults.forEach((tr) => {
      collect(tr.show);
      collect(tr.episode);
      tr.channel?.shows?.forEach(collect);
    });
  }
  return urls;
}

interface PodcastStoreHooks {
  onQueueNext?: (episodeId: string, afterEpisodeId: string) => void;
  onQueueRemoved?: (episodeId: string) => void;
  onQueueCleared?: () => void;
  onEpisodeSaved?: (episodeId: string, saved: boolean) => void;
  onLocalAudioInvalidated?: (itemId: string, opts: { removed: boolean; mediaChanged: boolean }) => void;
}
let storeHooks: PodcastStoreHooks = {};

/** Registers playback-store sync hooks without introducing a circular import. */
export function setPodcastStoreHooks(hooks: PodcastStoreHooks) {
  storeHooks = hooks;
}

function matchesAnyURL(
  item: { feedUrl?: string; collectionViewUrl?: string },
  urls: string[],
): boolean {
  if (urls.length === 0) return false;
  const keySet = new Set(expandPodcastUrlKeys(urls));
  return expandPodcastUrlKeys([item.feedUrl, item.collectionViewUrl]).some((k) => keySet.has(k));
}

function anyUrlKeyOverlap(a: Iterable<string | undefined>, b: Iterable<string | undefined>): boolean {
  const setA = new Set(expandPodcastUrlKeys(a));
  if (setA.size === 0) return false;
  for (const k of expandPodcastUrlKeys(b)) {
    if (setA.has(k)) return true;
  }
  return false;
}

function replaySubMutationsOnPreview(
  preview: PodcastPreview,
  startSeq: number,
  extraUrls: Iterable<string | undefined>,
): PodcastPreview {
  const keys = expandPodcastUrlKeys([preview.subscriptionUrl, preview.feed.url, ...extraUrls]);
  let feedId = preview.feed.id;
  let subscribed = preview.feed.subscribed;
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    if (m.kind === "subscribe") {
      if (anyUrlKeyOverlap(keys, m.urls)) {
        feedId = m.feedId;
        subscribed = true;
      }
    } else if ((feedId && feedId === m.feedId) || anyUrlKeyOverlap(keys, m.urls)) {
      feedId = "";
      subscribed = false;
    }
  }
  if (feedId === preview.feed.id && subscribed === preview.feed.subscribed) {
    return preview;
  }
  return {
    ...preview,
    feed: {
      ...preview.feed,
      id: feedId,
      subscribed,
    },
  };
}

interface CompiledSubMutations {
  byKey: Map<string, SubscriptionMutation>;
  unsubscribedAt: Map<string, number>;
}

function compileSubMutations(startSeq: number): CompiledSubMutations | null {
  if (startSeq === subMutationSeq) return null;
  const byKey = new Map<string, SubscriptionMutation>();
  const unsubscribedAt = new Map<string, number>();
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    for (const key of m.urls) byKey.set(key, m);
    if (m.kind === "unsubscribe") unsubscribedAt.set(m.feedId, m.seq);
  }
  return { byKey, unsubscribedAt };
}

function applyCompiledSubMutations<T extends { feedUrl?: string; collectionViewUrl?: string; localFeedId?: string }>(
  item: T,
  compiled: CompiledSubMutations,
): T {
  // The last URL match replaces all earlier state. Only a later unsubscribe
  // by ID can still clear it (or the initial ID if no URL matched).
  let latest: SubscriptionMutation | undefined;
  for (const key of expandPodcastUrlKeys([item.feedUrl, item.collectionViewUrl])) {
    const match = compiled.byKey.get(key);
    if (match && (!latest || match.seq > latest.seq)) latest = match;
  }
  let localFeedId = latest ? (latest.kind === "subscribe" ? latest.feedId : undefined) : item.localFeedId;
  if (localFeedId && (compiled.unsubscribedAt.get(localFeedId) ?? 0) > (latest?.seq ?? 0)) {
    localFeedId = undefined;
  }
  return localFeedId === item.localFeedId ? item : { ...item, localFeedId };
}

function replaySubMutationsOnShows(items: PodcastDirectoryItem[], startSeq: number): PodcastDirectoryItem[] {
  const compiled = compileSubMutations(startSeq);
  if (!compiled) return items;
  return items.map((it) => applyCompiledSubMutations(it, compiled));
}

const EMPTY_BROWSE_STATE = {
  browseShowUrl: "",
  browseShowFallbackUrl: "",
  browseShowData: null,
  browseShowLoading: false,
  browseShowLoadingAll: false,
  browseShowError: "",
  browseShowSubscribing: false,
} as const;

const EMPTY_CHANNEL_AND_BROWSE_STATE = {
  activeChannel: null,
  activeChannelShows: [] as PodcastDirectoryItem[],
  activeChannelLoading: false,
  activeChannelError: "",
  ...EMPTY_BROWSE_STATE,
};

function clearDiscoverBrowse() {
  channelAbort?.abort();
  channelAbort = null;
  browseAbort?.abort();
  browseAbort = null;
  browseSeq++;
}

function replaySubMutationsOnSearch(search: PodcastSearchResult, startSeq: number): PodcastSearchResult {
  const compiled = compileSubMutations(startSeq);
  if (!compiled) return search;
  return mapDiscoverSearch(search, (it) => applyCompiledSubMutations(it, compiled))!;
}

function showIdentityKeys(item: PodcastDirectoryItem): string[] {
  const keys: string[] = [];
  if (item.collectionId) keys.push(`cid:${item.collectionId}`);
  if (item.feedUrl) keys.push(`feed:${item.feedUrl}`);
  if (item.collectionViewUrl) keys.push(`view:${item.collectionViewUrl}`);
  if (keys.length === 0 && item.collectionName.trim()) {
    keys.push(`name:${item.collectionName.trim().toLowerCase()}`);
  }
  return keys;
}

function mergeChannelShows(
  existing: PodcastDirectoryItem[],
  fetched: PodcastDirectoryItem[],
): PodcastDirectoryItem[] {
  const merged: PodcastDirectoryItem[] = [];
  const indexByKey = new Map<string, number>();

  const registerKeys = (item: PodcastDirectoryItem, idx: number) => {
    for (const k of showIdentityKeys(item)) {
      if (!indexByKey.has(k)) indexByKey.set(k, idx);
    }
  };

  for (const item of existing) {
    const keys = showIdentityKeys(item);
    if (keys.some((k) => indexByKey.has(k))) continue;
    const idx = merged.length;
    merged.push(item);
    registerKeys(item, idx);
  }

  for (const item of fetched) {
    const keys = showIdentityKeys(item);
    let existingIdx: number | undefined;
    for (const k of keys) {
      const idx = indexByKey.get(k);
      if (idx !== undefined) {
        existingIdx = idx;
        break;
      }
    }
    if (existingIdx !== undefined) {
      const prev = merged[existingIdx]!;
      const combined: PodcastDirectoryItem = {
        ...item,
        ...prev,
        collectionId: prev.collectionId || item.collectionId,
        collectionName: prev.collectionName || item.collectionName,
        artistId: prev.artistId || item.artistId,
        artistName: prev.artistName || item.artistName,
        artistViewUrl: prev.artistViewUrl || item.artistViewUrl,
        feedUrl: prev.feedUrl || item.feedUrl,
        collectionViewUrl: prev.collectionViewUrl || item.collectionViewUrl,
        artworkUrl: prev.artworkUrl || item.artworkUrl,
        description: prev.description || item.description,
        primaryGenreName: prev.primaryGenreName || item.primaryGenreName,
        localFeedId: prev.localFeedId ?? item.localFeedId,
      };
      merged[existingIdx] = combined;
      registerKeys(combined, existingIdx);
    } else {
      const idx = merged.length;
      merged.push(item);
      registerKeys(item, idx);
    }
  }
  return merged;
}

function findSeedMetadata(
  s: Pick<PodcastState, "browseShowUrl" | "browseShowFallbackUrl" | "browseShowData" | "previewData" | "discoverItems" | "discoverSearch" | "activeChannel" | "activeChannelShows">,
  urls: string[],
): Omit<PodcastSubscribeSeed, "url" | "fallbackUrl"> {
  if (s.browseShowData && anyUrlKeyOverlap(browseShowUrlKeys(s), urls)) {
    const f = s.browseShowData.feed;
    return {
      title: f.title || undefined,
      author: f.author || undefined,
      image: f.image || undefined,
      website: f.website || undefined,
      description: f.description || undefined,
    };
  }
  if (
    s.previewData &&
    anyUrlKeyOverlap([s.previewData.subscriptionUrl, s.previewData.feed.url], urls)
  ) {
    const f = s.previewData.feed;
    return {
      title: f.title || undefined,
      author: f.author || undefined,
      image: f.image || undefined,
      website: f.website || undefined,
      description: f.description || undefined,
    };
  }
  const showLists: PodcastDirectoryItem[][] = [s.discoverItems, s.activeChannelShows];
  if (s.discoverSearch) {
    showLists.push(s.discoverSearch.shows);
    for (const ch of s.discoverSearch.channels) {
      if (ch.shows) showLists.push(ch.shows);
    }
    for (const tr of s.discoverSearch.topResults) {
      if (tr.show) showLists.push([tr.show]);
      if (tr.channel?.shows) showLists.push(tr.channel.shows);
    }
  }
  if (s.activeChannel?.shows) showLists.push(s.activeChannel.shows);
  for (const list of showLists) {
    for (const item of list) {
      if (matchesAnyURL(item, urls)) {
        return {
          title: item.collectionName || undefined,
          author: item.artistName || undefined,
          image: item.artworkUrl || undefined,
          website: item.collectionViewUrl || undefined,
          description: item.description || undefined,
        };
      }
    }
  }
  return {};
}

function mapDiscoverSearch(
  search: PodcastSearchResult | null,
  mapItem: <T extends { feedUrl?: string; collectionViewUrl?: string; localFeedId?: string }>(item: T) => T,
): PodcastSearchResult | null {
  if (!search) return null;
  const mapCh = (ch: PodcastDirectoryChannel): PodcastDirectoryChannel =>
    !ch.shows || ch.shows.length === 0 ? ch : { ...ch, shows: ch.shows.map(mapItem) };
  return {
    ...search,
    shows: search.shows.map(mapItem),
    channels: search.channels.map(mapCh),
    episodes: search.episodes.map(mapItem),
    topResults: search.topResults.map((tr) => ({
      ...tr,
      show: tr.show ? mapItem(tr.show) : tr.show,
      channel: tr.channel ? mapCh(tr.channel) : tr.channel,
      episode: tr.episode ? mapItem(tr.episode) : tr.episode,
    })),
  };
}

function annotateShowList(items: PodcastDirectoryItem[], urls: string[], feedId: string): PodcastDirectoryItem[] {
  return items.map((it) => (matchesAnyURL(it, urls) ? { ...it, localFeedId: feedId } : it));
}

function clearShowListFeed(items: PodcastDirectoryItem[], feedId: string): PodcastDirectoryItem[] {
  return items.map((it) => (it.localFeedId === feedId ? { ...it, localFeedId: undefined } : it));
}

function annotateChannel(ch: PodcastDirectoryChannel, urls: string[], feedId: string): PodcastDirectoryChannel {
  return !ch.shows || ch.shows.length === 0 ? ch : { ...ch, shows: annotateShowList(ch.shows, urls, feedId) };
}

function clearChannelFeed(ch: PodcastDirectoryChannel, feedId: string): PodcastDirectoryChannel {
  return !ch.shows || ch.shows.length === 0 ? ch : { ...ch, shows: clearShowListFeed(ch.shows, feedId) };
}

function annotateDiscoverSearch(search: PodcastSearchResult | null, urls: string[], feedId: string): PodcastSearchResult | null {
  return mapDiscoverSearch(search, (it) => (matchesAnyURL(it, urls) ? { ...it, localFeedId: feedId } : it));
}

function clearDiscoverSearchFeed(search: PodcastSearchResult | null, feedId: string): PodcastSearchResult | null {
  return mapDiscoverSearch(search, (it) => (it.localFeedId === feedId ? { ...it, localFeedId: undefined } : it));
}

const JOB_STATUS_RANK: Record<string, number> = {
  idle: 0,
  loading: 1,
  generating: 2,
  done: 3,
  failed: 3,
  cancelled: 3,
};

function mergeSubtitleJob(
  current: PodcastSubtitleState | null,
  incoming: PodcastSubtitleState | null,
): PodcastSubtitleState | null {
  if (!incoming || incoming.status === "idle") return current;
  if (!current) return incoming;
  const curRev = current.revision ?? 0;
  const incRev = incoming.revision ?? 0;
  if (curRev > 0 || incRev > 0) {
    return incRev > curRev ? incoming : current;
  }
  if (current.episodeId === incoming.episodeId) {
    const curRank = JOB_STATUS_RANK[current.status] ?? 0;
    const incRank = JOB_STATUS_RANK[incoming.status] ?? 0;
    if (incRank < curRank) return current;
  }
  return incoming;
}

function mergeSpeechTask(
  current: TaskProgress | null,
  incoming: TaskProgress | null,
): TaskProgress | null {
  if (!incoming || (!incoming.running && !incoming.stage && !(incoming.revision ?? 0))) {
    return current;
  }
  if (!current) return incoming;
  const curRev = current.revision ?? 0;
  const incRev = incoming.revision ?? 0;
  if (curRev > 0 || incRev > 0) {
    return incRev >= curRev ? incoming : current;
  }
  if (current.running && !incoming.running && !incoming.stage) {
    return current;
  }
  return incoming;
}

function patchEpisodeDownload(items: PodcastEpisodeDetail[], ev: DownloadProgressEvent): PodcastEpisodeDetail[] {
  const idx = items.findIndex((ep) => ep.id === ev.episodeId);
  if (idx < 0) return items;
  const next = items.slice();
  const removed = ev.state === "removed";
  for (let i = idx; i < next.length; i++) {
    const ep = next[i]!;
    if (ep.id !== ev.episodeId) continue;
    next[i] = {
      ...ep,
      downloadState: removed ? undefined : ev.state,
      downloadBytes: removed ? 0 : ev.bytes,
      downloadTotalBytes: removed ? 0 : ev.totalBytes,
      downloadSpeed: removed ? 0 : ev.bytesPerSecond,
      downloadError: removed ? "" : (ev.error ?? ""),
      offlineAvailable: ev.state === "complete",
    };
  }
  return next;
}

function applyUnsubscribe(feedId: string) {
  const before = usePodcast.getState();
  if (before.selectedFeedId === feedId) showAbort?.abort();
  if (before.showSettingsFeedId === feedId) void before.openShowSettings(null);
  const removedFeed = before.feeds.find((f) => f.id === feedId);
  const removedURLs = collectMatchingURLs(before, (it) => it.localFeedId === feedId);
  if (removedFeed?.url) removedURLs.push(removedFeed.url);
  if (removedFeed?.aliasUrls) removedURLs.push(...removedFeed.aliasUrls);
  if (before.browseShowData?.feed.id === feedId) {
    removedURLs.push(...browseShowUrlKeys(before));
  }
  recordSubMutation("unsubscribe", feedId, removedURLs);
  usePodcast.setState((s) => ({
    feeds: s.feeds.filter((f) => f.id !== feedId),
    subscribedByUrlKey: removeFeedFromUrlMap(s.subscribedByUrlKey, feedId, removedURLs),
    selectedFeedId: s.selectedFeedId === feedId ? null : s.selectedFeedId,
    showEpisodes: s.selectedFeedId === feedId ? [] : s.showEpisodes,
    showLoading: s.selectedFeedId === feedId ? false : s.showLoading,
    showLoadingMore: s.selectedFeedId === feedId ? false : s.showLoadingMore,
    showTotal: s.selectedFeedId === feedId ? 0 : s.showTotal,
    selectedEpisodeIds: s.selectedFeedId === feedId && s.selectionScope === "show" ? [] : s.selectedEpisodeIds,
    selectionScope: s.selectedFeedId === feedId && s.selectionScope === "show" ? null : s.selectionScope,
    libraryFeedId: s.libraryFeedId === feedId ? "" : s.libraryFeedId,
    discoverItems: clearShowListFeed(s.discoverItems, feedId),
    discoverSearch: clearDiscoverSearchFeed(s.discoverSearch, feedId),
    activeChannel: s.activeChannel ? clearChannelFeed(s.activeChannel, feedId) : null,
    activeChannelShows: clearShowListFeed(s.activeChannelShows, feedId),
    browseShowData:
      s.browseShowData && s.browseShowData.feed.id === feedId
        ? { ...s.browseShowData, feed: { ...s.browseShowData.feed, id: "", subscribed: false } }
        : s.browseShowData,
  }));
}

export const usePodcast = create<PodcastState>((set, get) => ({
  feeds: [],
  feedsQuery: "",
  feedsLoading: false,
  feedsLoaded: false,
  subscribedByUrlKey: {},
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
  discoverViewSeq: 0,
  discoverChartVisibleCount: PODCAST_CHART_BATCH_SIZE,
  discoverChartScrollTop: 0,
  discoverChartScrollViewSeq: -1,
  discoverChartAnchorId: "",
  discoverChartAnchorWidth: 0,
  discoverChartFocusAnchor: false,
  discoverChartHideSubscribed: false,
  discoverLoading: false,
  discoverError: "",
  activeChannel: null,
  activeChannelShows: [],
  activeChannelLoading: false,
  activeChannelError: "",

  browseShowUrl: "",
  browseShowFallbackUrl: "",
  browseShowData: null,
  browseShowLoading: false,
  browseShowLoadingAll: false,
  browseShowError: "",
  browseShowSubscribing: false,
  subscribingUrls: {},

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
  storageSummary: null,
  storageLoading: false,
  storageCleanupBusy: "",

  chaptersEpisodeId: "",
  chapters: [],
  chaptersLoading: false,
  bookmarksEpisodeId: "",
  bookmarks: [],
  bookmarksLoading: false,
  transcriptEpisodeId: "",
  transcript: [],
  transcriptVersion: 0,
  transcriptSource: "",
  transcriptComplete: false,
  transcriptLoading: false,
  transcriptError: "",
  subtitleJob: null,

  speechDoctor: null,
  speechDoctorLoading: false,
  speechModels: [],
  speechTask: null,

  translationEpisodeId: "",
  translationPackId: "",
  translationGen: 0,
  translationUpdateRev: 0,
  translationEntries: {},
  translationJob: null,
  translateDoctor: null,
  translateDoctorLoading: false,
  translateModels: [],
  translateTask: null,

  localAudioItems: [],
  localAudioLoading: false,
  localAudioQuery: "",
  localAudioStatus: "all",
  localAudioSort: "newest",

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
    // GUI writes and external clients share the same post-commit notification.
    events.podcastBookmarksChanged.on(({ episodeId }) => {
      if (get().bookmarksEpisodeId === episodeId) void get().loadBookmarks(episodeId);
    });
    events.podcastUnsubscribed?.on(applyUnsubscribe);
    const settingsReads = new Map<string, symbol>();
    events.podcastShowSettingsChanged?.on(async (feedId) => {
      const s = get();
      if (s.selectedFeedId !== feedId && s.showSettingsFeedId !== feedId) return;
      const token = Symbol();
      settingsReads.set(feedId, token);
      const dialog = s.showSettingsFeedId === feedId ? ++showSettingsReadSeq : null;
      try {
        const cfg = await Service.podcastGetShowSettings(feedId);
        if (settingsReads.get(feedId) !== token) return;
        if (dialog === showSettingsReadSeq && get().showSettingsFeedId === feedId) set({ showSettings: cfg });
        if (get().selectedFeedId === feedId) {
          const sort = cfg.sort === "oldest" || cfg.sort === "title" ? cfg.sort : "newest";
          if (sort !== get().showSort) get().setShowFilter({ showSort: sort });
        }
      } catch (e) {
        notifyError(e);
      } finally {
        if (settingsReads.get(feedId) === token) settingsReads.delete(feedId);
      }
    });
    events.podcastChanged.on((reason: string) => {
      const s = get();
      if (reason === "speech") {
        refreshSpeechResources(s);
        return;
      }
      if (reason === "translation") {
        void s.refreshTranslateStatus();
        if (s.storageSummary !== null || s.storageLoading || storageInFlight !== null) {
          void s.loadStorageSummary({ force: true });
        }
        return;
      }
      const isQueueChange = reason === "queue" || reason === "queue_cleared";
      if (reason === "queue_cleared") {
        queueClearGen++;
        storeHooks.onQueueCleared?.();
      }
      const reloadFeeds = reason === "feeds" || reason === "settings" || reason === "episodes";
      const reloadShow =
        Boolean(s.selectedFeedId) &&
        (reason === "feeds" || reason === "settings" || reason === "episodes" || isQueueChange || reason === "downloads");
      const reloadLibrary = reason === "episodes" || reason === "feeds" || isQueueChange || reason === "downloads";
      if (reloadFeeds) void s.loadFeeds({ syncDiscover: reason === "feeds" });
      if (reloadShow) void s.loadShowEpisodes("preserve");
      if (reloadLibrary) void s.loadLibrary("preserve");
      if (isQueueChange || reason === "episodes" || reason === "downloads" || reason === "feeds") void s.loadQueue();
      if (reason === "downloads" || reason === "storage") void s.loadDownloads();
      if (
        (reason === "downloads" || reason === "episodes" || reason === "storage" || isQueueChange) &&
        (s.storageSummary !== null || s.storageLoading || storageInFlight !== null)
      ) {
        void s.loadStorageSummary({ force: true });
      }
    });
    events.podcastSubtitleCues?.on((ev: PodcastSubtitleCuesEvent) => {
      set((s) => {
        if (s.transcriptEpisodeId !== ev.episodeId) return s;
        if (ev.reset) {
          transcriptAbort?.abort();
          transcriptAbort = null;
          transcriptSeq++;
          pendingIncremental = null;
          return {
            transcript: [...(ev.cues ?? [])],
            transcriptVersion: s.transcriptVersion + 1,
            transcriptSource: ev.source ?? "",
            transcriptComplete: Boolean(ev.complete),
            transcriptLoading: false,
            transcriptError: "",
          };
        }
        const incoming = ev.cues ?? [];
        if (pendingIncremental && pendingIncremental.episodeId === ev.episodeId) {
          pendingIncremental.cues = mergeSortedCues(pendingIncremental.cues, incoming);
          if (ev.complete) pendingIncremental.complete = true;
        }
        return {
          transcript: mergeSortedCues(s.transcript, incoming),
          transcriptSource: ev.source || s.transcriptSource,
          transcriptComplete: Boolean(ev.complete),
          transcriptError: "",
        };
      });
    });
    events.podcastSubtitleState?.on((st: PodcastSubtitleState) => {
      let accepted = false;
      set((s) => {
        const nextJob = mergeSubtitleJob(s.subtitleJob, st);
        if (nextJob === s.subtitleJob && nextJob !== st) {
          return s;
        }
        accepted = true;
        return {
          subtitleJob: nextJob,
          transcriptError:
            st.status === "failed" && st.error && s.transcriptEpisodeId === st.episodeId
              ? st.error
              : st.status === "generating" || st.status === "loading" || st.status === "done" || st.status === "cancelled"
                ? s.transcriptEpisodeId === st.episodeId
                  ? ""
                  : s.transcriptError
                : s.transcriptError,
        };
      });
      if (accepted && st.status === "failed" && st.error) {
        notifyError(st.error, undefined, "background");
      }
    });
    events.speechTaskProgress?.on((progress: TaskProgress) => {
      const current = get().speechTask;
      if (mergeSpeechTask(current, progress) !== progress) return;
      speechTaskSeq++;
      set({ speechTask: progress });
      if (!progress.running && ["done", "failed", "cancelled"].includes(progress.stage ?? "")) {
        refreshSpeechResources(get());
      }
    });
    events.podcastTranslationUpdate?.on((ev: PodcastTranslationUpdateEvent) => {
      set((s) => {
        if (s.transcriptEpisodeId && s.transcriptEpisodeId !== ev.episodeId) return s;
        const evGen = ev.generation ?? 0;
        const evRev = ev.revision ?? 0;
        if (evGen > 0 && s.translationGen > 0 && evGen < s.translationGen) return s;
        if (evGen > 0 && evGen === s.translationGen && evRev > 0 && evRev < s.translationUpdateRev) return s;

        const nextGen = Math.max(s.translationGen, evGen);
        const nextRev = evGen > s.translationGen ? evRev : Math.max(s.translationUpdateRev, evRev);
        if (ev.reset || (evGen > 0 && evGen > s.translationGen)) {
          return {
            translationEpisodeId: ev.episodeId,
            translationPackId: ev.packId ?? "",
            translationGen: nextGen,
            translationUpdateRev: nextRev,
            translationEntries: { ...(ev.entries ?? {}) },
          };
        }
        const sameTarget = s.translationEpisodeId === ev.episodeId && (!ev.packId || s.translationPackId === ev.packId);
        return {
          translationEpisodeId: ev.episodeId,
          translationPackId: ev.packId || s.translationPackId,
          translationGen: nextGen,
          translationUpdateRev: nextRev,
          translationEntries: sameTarget ? { ...s.translationEntries, ...(ev.entries ?? {}) } : { ...(ev.entries ?? {}) },
        };
      });
    });
    events.podcastTranslationState?.on((st: PodcastTranslationState) => {
      set((s) => {
        const nextGen = st.generation ?? 0;
        const nextRev = st.revision ?? 0;
        if (nextGen > 0 && s.translationGen > 0 && nextGen < s.translationGen) {
          return s;
        }
        const curGen = s.translationJob?.generation ?? 0;
        const curRev = s.translationJob?.revision ?? 0;
        if (nextGen > 0 && curGen > 0) {
          if (nextGen < curGen || (nextGen === curGen && nextRev > 0 && nextRev < curRev)) {
            return s;
          }
        } else if (curRev > 0 && nextRev > 0 && nextRev < curRev) {
          return s;
        }
        return {
          translationGen: Math.max(s.translationGen, nextGen),
          translationJob: st,
        };
      });
    });
    events.translateTaskProgress?.on((progress: TranslateTaskProgress) => {
      set((s) => {
        if (s.translateTask && (progress.revision ?? 0) > 0 && (s.translateTask.revision ?? 0) > (progress.revision ?? 0)) {
          return s;
        }
        return { translateTask: progress };
      });
      if (!progress.running && ["done", "failed", "cancelled"].includes(progress.stage ?? "")) {
        void get().refreshTranslateStatus();
        const st = get();
        if (st.storageSummary !== null || st.storageLoading || storageInFlight !== null) {
          void st.loadStorageSummary({ force: true });
        }
        if (progress.stage === "done" && normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) !== "off") {
          const epId = st.transcriptEpisodeId;
          if (epId && !epId.startsWith("ephemeral:") && st.transcript.length > 0) {
            void st.syncTranslation(epId, -1, { force: true });
          }
        }
      }
    });
    events.localAudioChanged?.on((ev: LocalAudioChangeEvent | string) => {
      const action = typeof ev === "string" ? ev : ev?.action;
      const itemId = typeof ev === "string" ? "" : (ev?.itemId ?? "");
      const mediaChanged = typeof ev === "string" ? false : Boolean(ev?.mediaChanged);
      if (itemId && (action === "removed" || action === "modified" || action === "relocated")) {
        const removed = action === "removed";
        storeHooks.onLocalAudioInvalidated?.(itemId, { removed, mediaChanged: removed || mediaChanged });
        if (removed || mediaChanged) {
          get().clearEpisodeTranscriptState(itemId);
        }
      }
      void get().loadLocalAudio();
    });
    void Service.podcastGetTranslationState?.()
      .then((st) => {
        if (st && st.status && st.status !== "idle") {
          set((s) => {
            const nextGen = st.generation ?? 0;
            if (nextGen > 0 && s.translationGen > 0 && nextGen < s.translationGen) return s;
            return {
              translationGen: Math.max(s.translationGen, nextGen),
              translationJob: st,
            };
          });
        }
      })
      .catch(() => {});
    void Service.podcastGetSubtitleState?.()
      .then((st) => {
        if (st && st.status && st.status !== "idle") {
          set((s) => ({ subtitleJob: mergeSubtitleJob(s.subtitleJob, st) }));
        }
      })
      .catch(() => {});
  },

  loadFeeds: async (opts) => {
    const syncDiscover = typeof opts === "object" && opts !== null && Boolean(opts.syncDiscover);
    const seq = ++feedsLoadSeq;
    if (syncDiscover) {
      pendingDiscoverSyncSeq = seq;
    }
    const startSeq = subMutationSeq;
    set({ feedsLoading: true });
    try {
      const rawFeeds = await Service.podcastListFeeds("");
      if (seq !== feedsLoadSeq) return;
      const feeds = filterUnsubscribedFeeds(rawFeeds, startSeq);
      const subscribedByUrlKey = buildSubscribedByUrlKey(feeds, startSeq);
      const activeFeedIds = new Set(feeds.filter((f) => f.subscribed).map((f) => f.id));
      const shouldSyncDiscover = pendingDiscoverSyncSeq > appliedDiscoverSyncSeq;
      set((s) => {
        if (!shouldSyncDiscover) {
          feedsCommitSeq++;
          feedsCommitMutationSeq = subMutationSeq;
          return {
            feeds,
            feedsLoading: false,
            feedsLoaded: true,
            subscribedByUrlKey,
          };
        }
        appliedDiscoverSyncSeq = seq;
        const mutationStartSeq = subMutationSeq;
        const prevFeedIds = new Set(s.feeds.filter((f) => f.subscribed).map((f) => f.id));
        for (const f of feeds) {
          if (!f.subscribed) continue;
          const urls = [f.url, ...(f.aliasUrls ?? [])].filter(Boolean);
          const keys = expandPodcastUrlKeys(urls);
          if (!prevFeedIds.has(f.id) || keys.some((k) => s.subscribedByUrlKey[k] !== f.id)) {
            recordSubMutation("subscribe", f.id, urls);
          }
        }
        for (const prev of s.feeds) {
          if (prev.subscribed && !activeFeedIds.has(prev.id)) {
            recordSubMutation("unsubscribe", prev.id, [prev.url, ...(prev.aliasUrls ?? [])].filter(Boolean));
          }
        }
        for (const knownId of collectKnownFeedIdsFromDiscover(s)) {
          if (!activeFeedIds.has(knownId)) {
            recordSubMutation("unsubscribe", knownId, []);
          }
        }
        feedsCommitSeq++;
        feedsCommitMutationSeq = subMutationSeq;

        const discoverItems = replaySubMutationsOnShows(s.discoverItems, mutationStartSeq);
        const discoverSearch = s.discoverSearch
          ? replaySubMutationsOnSearch(s.discoverSearch, mutationStartSeq)
          : null;
        const activeChannelShows = replaySubMutationsOnShows(s.activeChannelShows, mutationStartSeq);
        const activeChannel =
          s.activeChannel && s.activeChannel.shows
            ? (() => {
                const syncedShows = replaySubMutationsOnShows(s.activeChannel.shows, mutationStartSeq);
                return syncedShows === s.activeChannel.shows
                  ? s.activeChannel
                  : { ...s.activeChannel, shows: syncedShows };
              })()
            : s.activeChannel;
        const browseShowData = s.browseShowData
          ? replaySubMutationsOnPreview(s.browseShowData, mutationStartSeq, [
              s.browseShowUrl,
              s.browseShowFallbackUrl,
            ])
          : null;

        return {
          feeds,
          feedsLoading: false,
          feedsLoaded: true,
          subscribedByUrlKey,
          discoverItems,
          discoverSearch,
          activeChannel,
          activeChannelShows,
          browseShowData,
        };
      });
    } catch (e) {
      if (seq !== feedsLoadSeq) return;
      set({ feedsLoading: false });
      notifyError(e, () => get().loadFeeds(opts));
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
      applyUnsubscribe(feedId);
      await get().loadFeeds();
      void get().loadLibrary(true);
    } catch (e) {
      notifyError(e, () => get().unsubscribeFeed(feedId));
    }
  },

  openShowSettings: async (feedId) => {
    showSettingsSeq++;
    const seq = ++showSettingsReadSeq;
    if (!feedId) {
      set({ showSettingsFeedId: null, showSettings: null });
      return;
    }
    // Clear previous show's settings immediately so the form never initializes
    // from another show's cached values while the new show is loading.
    set({ showSettingsFeedId: feedId, showSettings: null });
    try {
      const cfg = await Service.podcastGetShowSettings(feedId);
      if (seq !== showSettingsReadSeq) return;
      set({ showSettings: cfg });
    } catch (e) {
      if (seq !== showSettingsReadSeq) return;
      set({ showSettingsFeedId: null, showSettings: null });
      notifyError(e);
    }
  },

  saveShowSettings: async (feedId, cfg) => {
    const seq = showSettingsSeq;
    try {
      // Let the event refresh the sort from storage. This response may
      // already have been superseded by a newer patch.
      await Service.podcastPatchShowSettings(feedId, cfg);
      if (seq === showSettingsSeq) {
        showSettingsSeq++;
        set({ showSettings: null, showSettingsFeedId: null });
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
    clearDiscoverBrowse();
    const ctrl = new AbortController();
    discoverAbort = ctrl;
    const startSeq = subMutationSeq;
    const startFeedsCommitSeq = feedsCommitSeq;
    const s = get();
    const country = opts?.country !== undefined ? opts.country : s.discoverCountry;
    const category = opts?.category !== undefined ? opts.category : s.discoverCategory;
    const random = opts?.random ?? false;
    const viewSeq = s.discoverViewSeq + 1;
    const initialVisible = random ? PODCAST_RANDOM_BATCH_SIZE : PODCAST_CHART_BATCH_SIZE;
    set({
      discoverCountry: country,
      discoverCategory: category,
      discoverMode: random ? "random" : "charts",
      discoverItems: [],
      discoverSearch: null,
      discoverViewSeq: viewSeq,
      discoverChartVisibleCount: initialVisible,
      discoverChartScrollTop: 0,
      discoverChartScrollViewSeq: -1,
      discoverChartAnchorId: "",
      discoverChartAnchorWidth: 0,
      discoverChartFocusAnchor: false,
      discoverLoading: true,
      discoverError: "",
      ...EMPTY_CHANNEL_AND_BROWSE_STATE,
    });
    try {
      const res = await callWithSignal(
        Service.podcastCharts,
        ctrl.signal,
        country,
        category,
        PODCAST_CHART_LIMIT,
        random,
      );
      if (ctrl.signal.aborted) return;
      set((cur) => {
        let nextItems = replaySubMutationsOnShows(res.items, startSeq);
        if (feedsCommitSeq > startFeedsCommitSeq && appliedDiscoverSyncSeq > 0) {
          const activeFeedIds = new Set(cur.feeds.filter((f) => f.subscribed).map((f) => f.id));
          nextItems = reconcileShowListWithFeeds(nextItems, cur.subscribedByUrlKey, activeFeedIds, true);
          nextItems = replaySubMutationsOnShows(nextItems, feedsCommitMutationSeq);
        }
        return {
          discoverItems: nextItems,
          discoverLoading: false,
        };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ discoverItems: [], discoverSearch: null, discoverLoading: false, discoverError: String(e) });
      notifyError(e, () => {
        if (discoverAbort !== ctrl || get().discoverViewSeq !== viewSeq) return;
        return get().loadCharts({ country, category, random });
      });
    }
  },

  loadMoreDiscoverCharts: (step) => {
    set((s) => {
      if (s.discoverMode === "search") return s;
      const available = s.discoverChartHideSubscribed
        ? s.discoverItems.filter((it) => !it.localFeedId).length
        : s.discoverItems.length;
      if (s.discoverChartVisibleCount >= available) return s;
      const batch = step ?? (s.discoverMode === "random" ? PODCAST_RANDOM_BATCH_SIZE : PODCAST_CHART_BATCH_SIZE);
      return {
        discoverChartVisibleCount: Math.min(available, s.discoverChartVisibleCount + Math.max(1, batch)),
      };
    });
  },

  ensureDiscoverChartVisible: (minCount) => {
    set((s) => {
      if (s.discoverMode === "search") return s;
      const available = s.discoverChartHideSubscribed
        ? s.discoverItems.filter((it) => !it.localFeedId).length
        : s.discoverItems.length;
      const target = Math.min(available, Math.max(s.discoverChartVisibleCount, minCount));
      if (target <= s.discoverChartVisibleCount) return s;
      return { discoverChartVisibleCount: target };
    });
  },

  setDiscoverChartHideSubscribed: (hide) => {
    set((s) => {
      const batch = s.discoverMode === "random" ? PODCAST_RANDOM_BATCH_SIZE : PODCAST_CHART_BATCH_SIZE;
      const available = hide ? s.discoverItems.filter((it) => !it.localFeedId).length : s.discoverItems.length;
      return {
        discoverChartHideSubscribed: hide,
        discoverChartVisibleCount: Math.max(batch, Math.min(Math.max(available, batch), s.discoverChartVisibleCount)),
      };
    });
  },

  saveDiscoverChartScroll: ({ viewSeq, scrollTop, anchorId = "", containerWidth = 0, focusAnchor = false }) => {
    set((s) => {
      if (s.discoverViewSeq !== viewSeq || s.discoverMode === "search") return s;
      const nextScrollTop = Math.max(0, scrollTop);
      const nextAnchorId = anchorId;
      const nextWidth = containerWidth;
      const nextFocusAnchor = Boolean(focusAnchor && nextAnchorId);
      if (
        s.discoverChartScrollViewSeq === viewSeq &&
        s.discoverChartScrollTop === nextScrollTop &&
        s.discoverChartAnchorId === nextAnchorId &&
        s.discoverChartAnchorWidth === nextWidth &&
        s.discoverChartFocusAnchor === nextFocusAnchor
      ) {
        return s;
      }
      return {
        discoverChartScrollViewSeq: viewSeq,
        discoverChartScrollTop: nextScrollTop,
        discoverChartAnchorId: nextAnchorId,
        discoverChartAnchorWidth: nextWidth,
        discoverChartFocusAnchor: nextFocusAnchor,
      };
    });
  },

  clearDiscoverChartFocusAnchor: () => {
    set((s) => (s.discoverChartFocusAnchor ? { discoverChartFocusAnchor: false } : s));
  },

  searchDirectory: async (query, country) => {
    const trimmed = query.trim();
    if (!trimmed) {
      set({ discoverQuery: "", discoverSearch: null });
      await get().loadCharts({ country, random: false });
      return;
    }
    discoverAbort?.abort();
    clearDiscoverBrowse();
    const ctrl = new AbortController();
    discoverAbort = ctrl;
    const startSeq = subMutationSeq;
    const startFeedsCommitSeq = feedsCommitSeq;
    const s = get();
    const cc = country !== undefined ? country : s.discoverCountry;
    const viewSeq = s.discoverViewSeq + 1;
    set({
      discoverCountry: cc,
      discoverQuery: trimmed,
      discoverMode: "search",
      discoverItems: [],
      discoverSearch: null,
      discoverViewSeq: viewSeq,
      discoverChartScrollTop: 0,
      discoverChartScrollViewSeq: -1,
      discoverChartAnchorId: "",
      discoverChartAnchorWidth: 0,
      discoverChartFocusAnchor: false,
      discoverLoading: true,
      discoverError: "",
      ...EMPTY_CHANNEL_AND_BROWSE_STATE,
    });
    try {
      const res = await callWithSignal(Service.podcastSearchGrouped, ctrl.signal, trimmed, cc, 25);
      if (ctrl.signal.aborted) return;
      set((cur) => {
        let synced = replaySubMutationsOnSearch(res, startSeq);
        if (feedsCommitSeq > startFeedsCommitSeq && appliedDiscoverSyncSeq > 0) {
          const activeFeedIds = new Set(cur.feeds.filter((f) => f.subscribed).map((f) => f.id));
          synced =
            mapDiscoverSearch(synced, (it) =>
              reconcileItemWithFeeds(it, cur.subscribedByUrlKey, activeFeedIds, true),
            ) ?? synced;
          synced = replaySubMutationsOnSearch(synced, feedsCommitMutationSeq);
        }
        return {
          discoverSearch: synced,
          discoverItems: synced.shows,
          discoverLoading: false,
        };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ discoverSearch: null, discoverItems: [], discoverLoading: false, discoverError: String(e) });
      notifyError(e, () => {
        if (discoverAbort !== ctrl || get().discoverViewSeq !== viewSeq) return;
        return get().searchDirectory(trimmed, cc);
      });
    }
  },

  openChannel: async (channel) => {
    clearDiscoverBrowse();
    if (!channel) {
      set(EMPTY_CHANNEL_AND_BROWSE_STATE);
      return;
    }
    const startSeq = subMutationSeq;
    const cur = get();
    const initialShows =
      cur.activeChannel?.id === channel.id && cur.activeChannelShows.length > 0
        ? cur.activeChannelShows
        : (channel.shows ?? []);
    set({
      activeChannel: channel,
      activeChannelShows: initialShows,
      activeChannelLoading: Boolean(channel.artistId),
      activeChannelError: "",
      browseShowUrl: "",
      browseShowFallbackUrl: "",
      browseShowData: null,
      browseShowLoading: false,
      browseShowLoadingAll: false,
      browseShowError: "",
      browseShowSubscribing: false,
    });
    if (!channel.artistId) return;
    const ctrl = new AbortController();
    channelAbort = ctrl;
    try {
      const cc = get().discoverSearch?.country || get().discoverCountry;
      const shows = await callWithSignal(Service.podcastChannelShows, ctrl.signal, channel.artistId, cc, 50);
      if (ctrl.signal.aborted) return;
      set((cur) => {
        const merged = mergeChannelShows(cur.activeChannelShows, shows);
        return {
          activeChannelShows: replaySubMutationsOnShows(merged, startSeq),
          activeChannelLoading: false,
        };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({
        activeChannelLoading: false,
        activeChannelError: String(e),
      });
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

  openBrowseShow: async (rawURL, fallbackURL = "") => {
    browseAbort?.abort();
    browseAbort = null;
    const seq = ++browseSeq;
    if (!rawURL || !rawURL.trim()) {
      set({
        browseShowUrl: "",
        browseShowFallbackUrl: "",
        browseShowData: null,
        browseShowLoading: false,
        browseShowLoadingAll: false,
        browseShowError: "",
        browseShowSubscribing: false,
      });
      return;
    }
    const trimmed = rawURL.trim();
    const trimmedFallback = fallbackURL.trim();
    const startSubSeq = subMutationSeq;
    const ctrl = new AbortController();
    browseAbort = ctrl;
    set((s) => ({
      browseShowUrl: trimmed,
      browseShowFallbackUrl: trimmedFallback,
      browseShowData: null,
      browseShowLoading: true,
      browseShowLoadingAll: false,
      browseShowError: "",
      browseShowSubscribing: isAnyUrlSubscribing(s.subscribingUrls, [trimmed, trimmedFallback]),
    }));
    try {
      const data = await callWithSignal(Service.podcastBrowseShow, ctrl.signal, trimmed, trimmedFallback, 50);
      if (seq !== browseSeq || ctrl.signal.aborted) return;
      const synced = replaySubMutationsOnPreview(data, startSubSeq, [trimmed, trimmedFallback]);
      set((s) => ({
        browseShowData: synced,
        browseShowLoading: false,
        browseShowSubscribing: isBrowseShowSubscribing({
          browseShowUrl: s.browseShowUrl,
          browseShowFallbackUrl: s.browseShowFallbackUrl,
          browseShowData: synced,
          subscribingUrls: s.subscribingUrls,
        }),
      }));
    } catch (e) {
      if (seq !== browseSeq || ctrl.signal.aborted || isAbortError(e)) return;
      set({ browseShowLoading: false, browseShowError: String(e) });
    }
  },

  loadAllBrowseEpisodes: async () => {
    const s = get();
    const targetUrl = s.browseShowData?.subscriptionUrl || s.browseShowData?.feed.url || s.browseShowUrl;
    if (!targetUrl || s.browseShowLoading || s.browseShowLoadingAll) return;
    browseAbort?.abort();
    const ctrl = new AbortController();
    browseAbort = ctrl;
    const seq = ++browseSeq;
    const startSubSeq = subMutationSeq;
    const extraUrls = browseShowUrlKeys(s);
    set({ browseShowLoadingAll: true, browseShowError: "" });
    try {
      const data = await callWithSignal(
        Service.podcastBrowseShow,
        ctrl.signal,
        targetUrl,
        s.browseShowFallbackUrl,
        0,
      );
      if (seq !== browseSeq || ctrl.signal.aborted) return;
      const synced = replaySubMutationsOnPreview(data, startSubSeq, extraUrls);
      set((cur) => ({
        browseShowData: synced,
        browseShowLoadingAll: false,
        browseShowSubscribing: isBrowseShowSubscribing({
          browseShowUrl: cur.browseShowUrl,
          browseShowFallbackUrl: cur.browseShowFallbackUrl,
          browseShowData: synced,
          subscribingUrls: cur.subscribingUrls,
        }),
      }));
    } catch (e) {
      if (seq !== browseSeq || ctrl.signal.aborted || isAbortError(e)) return;
      set({ browseShowLoadingAll: false, browseShowError: String(e) });
      notifyError(e, () => get().loadAllBrowseEpisodes());
    }
  },

  subscribeBrowseShow: async () => {
    const s = get();
    if (s.browseShowData?.candidateUrls && s.browseShowData.candidateUrls.length > 0) return null;
    const targetUrl = s.browseShowData?.subscriptionUrl || s.browseShowData?.feed.url || s.browseShowUrl;
    if (!targetUrl || s.browseShowSubscribing || isBrowseShowSubscribing(s)) return null;
    const fallback =
      s.browseShowFallbackUrl ||
      (s.browseShowUrl && s.browseShowUrl !== targetUrl ? s.browseShowUrl : "");
    set({ browseShowError: "" });
    return get().subscribeShowByUrl(targetUrl, fallback);
  },

  subscribeShowByUrl: async (rawURL, fallbackURL = "", seedMeta) => {
    const trimmed = rawURL.trim();
    const trimmedFallback = fallbackURL.trim();
    if (!trimmed) return null;

    const beforeStart = get();
    const seedURLs = [trimmed, trimmedFallback].filter(Boolean);
    const matchedBefore = collectMatchingURLs(beforeStart, (it) => matchesAnyURL(it, seedURLs));
    const browseKeysBefore =
      beforeStart.browseShowUrl && anyUrlKeyOverlap(browseShowUrlKeys(beforeStart), [...seedURLs, ...matchedBefore])
        ? browseShowUrlKeys(beforeStart)
        : [];
    const lockKeys = expandPodcastUrlKeys([...seedURLs, ...matchedBefore, ...browseKeysBefore]);
    if (lockKeys.some((k) => Boolean(beforeStart.subscribingUrls[k]))) {
      return null;
    }

    const inferredMeta = findSeedMetadata(beforeStart, [...seedURLs, ...matchedBefore, ...browseKeysBefore]);
    const resolvedSeed: PodcastSubscribeSeed = {
      url: trimmed,
      fallbackUrl: trimmedFallback || undefined,
      title: seedMeta?.title || inferredMeta.title,
      author: seedMeta?.author || inferredMeta.author,
      image: seedMeta?.image || inferredMeta.image,
      website: seedMeta?.website || inferredMeta.website,
      description: seedMeta?.description || inferredMeta.description,
    };

    for (const k of lockKeys) {
      subscribingRefCounts.set(k, (subscribingRefCounts.get(k) ?? 0) + 1);
    }
    set((s) => {
      const nextSub = { ...s.subscribingUrls };
      for (const k of lockKeys) nextSub[k] = true;
      return {
        subscribingUrls: nextSub,
        browseShowSubscribing: isBrowseShowSubscribing({ ...s, subscribingUrls: nextSub }),
      };
    });

    try {
      let feed: PodcastFeed;
      if (typeof Service.podcastSubscribeWithSeed === "function") {
        feed = await Service.podcastSubscribeWithSeed(resolvedSeed);
      } else if (trimmedFallback && typeof Service.podcastSubscribeWithFallback === "function") {
        feed = await Service.podcastSubscribeWithFallback(trimmed, trimmedFallback);
      } else {
        try {
          feed = await Service.podcastSubscribe(trimmed);
        } catch (primaryErr) {
          if (trimmedFallback && trimmedFallback !== trimmed) {
            feed = await Service.podcastSubscribe(trimmedFallback);
          } else {
            throw primaryErr;
          }
        }
      }
      const before = get();
      const baseURLs = [trimmed, trimmedFallback, feed.url, ...(feed.aliasUrls ?? []), ...lockKeys].filter(Boolean);
      const matchedURLs = collectMatchingURLs(before, (it) => matchesAnyURL(it, baseURLs));
      const browseMatch =
        before.browseShowUrl !== "" && anyUrlKeyOverlap(browseShowUrlKeys(before), [...baseURLs, ...matchedURLs]);
      const extraBrowseURLs = browseMatch ? browseShowUrlKeys(before) : [];
      const urls = expandPodcastUrlKeys([...baseURLs, ...matchedURLs, ...extraBrowseURLs]);
      recordSubMutation("subscribe", feed.id, urls);
      set((s) => ({
        subscribedByUrlKey: applySubscribeToUrlMap(s.subscribedByUrlKey, feed.id, urls),
        discoverItems: annotateShowList(s.discoverItems, urls, feed.id),
        discoverSearch: annotateDiscoverSearch(s.discoverSearch, urls, feed.id),
        activeChannel: s.activeChannel ? annotateChannel(s.activeChannel, urls, feed.id) : null,
        activeChannelShows: annotateShowList(s.activeChannelShows, urls, feed.id),
        browseShowData:
          s.browseShowData && anyUrlKeyOverlap(browseShowUrlKeys(s), urls)
            ? { ...s.browseShowData, feed: { ...s.browseShowData.feed, id: feed.id, subscribed: true } }
            : s.browseShowData,
      }));
      await get().loadFeeds();
      return feed;
    } catch (e) {
      notifyError(e);
      return null;
    } finally {
      set((s) => {
        const nextSub = { ...s.subscribingUrls };
        for (const k of lockKeys) {
          const remaining = (subscribingRefCounts.get(k) ?? 1) - 1;
          if (remaining <= 0) {
            subscribingRefCounts.delete(k);
            delete nextSub[k];
          } else {
            subscribingRefCounts.set(k, remaining);
          }
        }
        return {
          subscribingUrls: nextSub,
          browseShowSubscribing: isBrowseShowSubscribing({ ...s, subscribingUrls: nextSub }),
        };
      });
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
    const previewFeed = get().previewData?.feed;
    set({ previewSubscribing: true, previewError: "" });
    try {
      const feed =
        typeof Service.podcastSubscribeWithSeed === "function"
          ? await Service.podcastSubscribeWithSeed({
              url: rawURL,
              title: previewFeed?.title || undefined,
              author: previewFeed?.author || undefined,
              image: previewFeed?.image || undefined,
              website: previewFeed?.website || undefined,
              description: previewFeed?.description || undefined,
            })
          : await Service.podcastSubscribe(rawURL);
      let navSeq: number | null = null;
      if (seq === previewSeq) {
        navSeq = ++previewSeq;
        previewAbort?.abort();
        previewAbort = null;
        set({ previewSubscribing: false, previewOpen: false, previewData: null });
      }
      // Annotate any matching item in discover state and refresh subscriptions even
      // if the user already closed this preview or opened another show's preview.
      const before = get();
      const baseURLs = [rawURL, feed.url, ...(feed.aliasUrls ?? [])].filter(Boolean);
      const matchedURLs = collectMatchingURLs(before, (it) => matchesAnyURL(it, baseURLs));
      const urls = expandPodcastUrlKeys([...baseURLs, ...matchedURLs]);
      recordSubMutation("subscribe", feed.id, urls);
      set((s) => ({
        subscribedByUrlKey: applySubscribeToUrlMap(s.subscribedByUrlKey, feed.id, urls),
        discoverItems: annotateShowList(s.discoverItems, urls, feed.id),
        discoverSearch: annotateDiscoverSearch(s.discoverSearch, urls, feed.id),
        activeChannel: s.activeChannel ? annotateChannel(s.activeChannel, urls, feed.id) : null,
        activeChannelShows: annotateShowList(s.activeChannelShows, urls, feed.id),
        browseShowData:
          s.browseShowData && anyUrlKeyOverlap(browseShowUrlKeys(s), urls)
            ? { ...s.browseShowData, feed: { ...s.browseShowData.feed, id: feed.id, subscribed: true } }
            : s.browseShowData,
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
    const seq = ++queueSeq;
    set({ queueLoading: true });
    try {
      const queue = await Service.podcastListQueue();
      if (seq === queueSeq) {
        set({ queue, queueLoading: false });
      }
    } catch (e) {
      if (seq === queueSeq) {
        set({ queueLoading: false });
        notifyError(e, () => get().loadQueue());
      }
    }
  },

  mutateQueueStrict: async (action, episodeId, opts) => {
    switch (action) {
      case "add":
        await Service.podcastQueueAdd(episodeId);
        break;
      case "play_next": {
        const afterId = opts?.afterEpisodeId ?? "";
        const clearGen = queueClearGen;
        await Service.podcastQueueNext(episodeId, afterId);
        if (clearGen === queueClearGen) {
          storeHooks.onQueueNext?.(episodeId, afterId);
        }
        break;
      }
      case "remove":
        await Service.podcastQueueRemove(episodeId);
        storeHooks.onQueueRemoved?.(episodeId);
        break;
      case "move":
        await Service.podcastQueueMove(episodeId, opts?.toIndex ?? 0);
        break;
      case "clear": {
        const seq = ++queueSeq;
        try {
          await Service.podcastQueueClear();
        } catch (err) {
          if (seq === queueSeq) set({ queueLoading: false });
          throw err;
        }
        queueClearGen++;
        if (seq === queueSeq) {
          storeHooks.onQueueCleared?.();
          set({ queue: [], queueLoading: false });
        }
        return;
      }
    }
    await get().loadQueue();
  },

  queueAdd: async (episodeId) => {
    await runWithError(() => get().mutateQueueStrict("add", episodeId));
  },

  queueNext: async (episodeId, afterEpisodeId = "") => {
    await runWithError(() => get().mutateQueueStrict("play_next", episodeId, { afterEpisodeId }));
  },

  queueRemove: async (episodeId) => {
    await runWithError(() => get().mutateQueueStrict("remove", episodeId));
  },

  queueMove: async (episodeId, toIndex) => {
    await runWithError(() => get().mutateQueueStrict("move", episodeId, { toIndex }));
  },

  queueClear: async () => {
    await runWithError(() => get().mutateQueueStrict("clear", ""));
  },

  loadDownloads: async () => {
    const seq = ++downloadsSeq;
    set({ downloadsLoading: true });
    try {
      const [downloads, downloadStats] = await Promise.all([
        Service.podcastListDownloads(),
        Service.podcastDownloadStats().catch(() => null),
      ]);
      if (seq === downloadsSeq) {
        set({ downloads, downloadStats, downloadsLoading: false });
      }
    } catch (e) {
      if (seq === downloadsSeq) {
        set({ downloadsLoading: false });
        notifyError(e, () => get().loadDownloads());
      }
    }
  },

  loadStorageSummary: (opts = {}) => {
    if (typeof Service.storageGetSummary !== "function") return Promise.resolve();
    if (storageInFlight) {
      if (opts.force) {
        storageFollowUp = true;
      }
      return storageInFlight;
    }
    const run = async () => {
      do {
        storageFollowUp = false;
        const seq = ++storageSeq;
        set({ storageLoading: true });
        try {
          const storageSummary = await Service.storageGetSummary();
          if (seq === storageSeq) {
            set({ storageSummary, storageLoading: storageFollowUp });
          }
        } catch (e) {
          if (seq === storageSeq) {
            set({ storageLoading: storageFollowUp });
            notifyError(e, () => get().loadStorageSummary({ force: true }));
          }
        }
      } while (storageFollowUp);
    };
    const promise = run().finally(() => {
      if (storageInFlight === promise) {
        storageInFlight = null;
      }
    });
    storageInFlight = promise;
    return promise;
  },

  cleanupStorage: async (rule) => {
    if (typeof Service.storageCleanup !== "function") return null;
    set({ storageCleanupBusy: rule });
    try {
      const res = await Service.storageCleanup(rule);
      await Promise.all([get().loadStorageSummary({ force: true }), get().loadDownloads()]);
      return res;
    } catch (e) {
      notifyError(e);
      return null;
    } finally {
      set({ storageCleanupBusy: "" });
    }
  },

  downloadEnqueue: (episodeId) => runDownloadOp(() => Service.podcastDownloadEnqueue(episodeId), get),
  downloadPause: (episodeId) => runDownloadOp(() => Service.podcastDownloadPause(episodeId), get),
  downloadResume: (episodeId) => runDownloadOp(() => Service.podcastDownloadResume(episodeId), get),
  downloadCancel: (episodeId) => runDownloadOp(() => Service.podcastDownloadCancel(episodeId), get),
  downloadRemove: (episodeId) => runDownloadOp(() => Service.podcastDownloadRemove(episodeId), get),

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
      if (!listenersWired && get().bookmarksEpisodeId === episodeId) {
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
      if (!listenersWired && epId && get().bookmarksEpisodeId === epId) {
        await get().loadBookmarks(epId);
      }
    } catch (e) {
      notifyError(e);
    }
  },

  deleteBookmark: async (bookmarkId) => {
    try {
      await Service.podcastDeleteBookmark(bookmarkId);
      if (!listenersWired) set((s) => ({ bookmarks: s.bookmarks.filter((b) => b.id !== bookmarkId) }));
    } catch (e) {
      notifyError(e);
    }
  },

  loadTranscript: async (episodeId, opts) => {
    const preferFeed = Boolean(opts?.preferFeed);
    transcriptAbort?.abort();
    const ctrl = new AbortController();
    transcriptAbort = ctrl;
    const seq = ++transcriptSeq;
    pendingIncremental = { seq, episodeId, cues: [], complete: false };
    set((s) => ({
      transcriptEpisodeId: episodeId,
      transcriptLoading: true,
      transcriptError: "",
      transcript: s.transcriptEpisodeId === episodeId ? s.transcript : [],
      transcriptSource: s.transcriptEpisodeId === episodeId ? s.transcriptSource : "",
      transcriptComplete: s.transcriptEpisodeId === episodeId ? s.transcriptComplete : false,
    }));
    try {
      const loader =
        preferFeed && typeof Service.podcastLoadFeedTranscript === "function"
          ? Service.podcastLoadFeedTranscript
          : typeof Service.podcastLoadTranscriptDetailed === "function"
            ? Service.podcastLoadTranscriptDetailed
            : null;
      if (loader) {
        const snap = await callWithSignal(loader, ctrl.signal, episodeId);
        if (ctrl.signal.aborted || seq !== transcriptSeq || get().transcriptEpisodeId !== episodeId) return;
        const inc = pendingIncremental && pendingIncremental.seq === seq ? pendingIncremental : null;
        const extras = inc ? inc.cues : [];
        const incComplete = inc ? inc.complete : false;
        pendingIncremental = null;
        const baseCues = snap.cues ?? [];
        const mergedCues = extras.length > 0 ? mergeSortedCues(baseCues, extras) : baseCues;
        set((s) => ({
          transcript: mergedCues,
          transcriptVersion: s.transcriptVersion + 1,
          transcriptSource: snap.source ?? "",
          transcriptComplete: Boolean(incComplete || (snap.complete && extras.length === 0)),
          transcriptLoading: false,
          transcriptError: "",
          subtitleJob: mergeSubtitleJob(s.subtitleJob, snap.job ?? null),
        }));
        if (mergedCues.length > 0 && normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) !== "off") {
          void get().syncTranslation(episodeId, -1);
        } else {
          void get().loadTranslations(episodeId);
        }
      } else {
        const transcript = await callWithSignal(Service.podcastLoadTranscript, ctrl.signal, episodeId);
        if (ctrl.signal.aborted || seq !== transcriptSeq || get().transcriptEpisodeId !== episodeId) return;
        const inc = pendingIncremental && pendingIncremental.seq === seq ? pendingIncremental : null;
        const extras = inc ? inc.cues : [];
        const incComplete = inc ? inc.complete : false;
        pendingIncremental = null;
        set({
          transcript: extras.length > 0 ? mergeSortedCues(transcript, extras) : transcript,
          transcriptSource: transcript.length > 0 ? "feed" : "",
          transcriptComplete: Boolean(incComplete || (transcript.length > 0 && extras.length === 0)),
          transcriptLoading: false,
        });
      }
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      if (seq === transcriptSeq && get().transcriptEpisodeId === episodeId) {
        pendingIncremental = null;
        set((s) => {
          // Existing same-episode captions (or live incremental cues) stay intact
          // on load failure; episode switches already cleared them at load start.
          // Do not flash a stale load error over an actively running ASR job for
          // this episode, while still reporting real errors otherwise.
          const jobActive =
            s.subtitleJob?.episodeId === episodeId &&
            (s.subtitleJob.status === "loading" || s.subtitleJob.status === "generating");
          return {
            transcriptLoading: false,
            transcriptError: jobActive ? s.transcriptError : String(e),
          };
        });
      }
    } finally {
      if (transcriptAbort === ctrl) transcriptAbort = null;
      if (pendingIncremental?.seq === seq) pendingIncremental = null;
    }
  },

  importTranscriptDialog: async (episodeId) => {
    try {
      const cues = await Service.podcastImportTranscriptDialog(episodeId);
      if (cues && cues.length > 0 && get().transcriptEpisodeId === episodeId) {
        transcriptAbort?.abort();
        transcriptAbort = null;
        pendingIncremental = null;
        transcriptSeq++;
        set((s) => ({
          transcript: cues,
          transcriptVersion: s.transcriptVersion + 1,
          transcriptSource: "import",
          transcriptComplete: true,
          transcriptLoading: false,
          transcriptError: "",
        }));
        if (normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) !== "off") {
          void get().syncTranslation(episodeId, -1, { force: true });
        }
      }
    } catch (e) {
      notifyError(e);
    }
  },

  exportTranscriptDialog: async (episodeId) => {
    try {
      return await Service.podcastExportTranscriptDialog(episodeId);
    } catch (e) {
      notifyError(e);
      return "";
    }
  },

  exportTranscriptWithModeDialog: async (episodeId, mode, directionOverride = "") => {
    try {
      return await Service.podcastExportTranscriptWithModeDialog(episodeId, mode, directionOverride);
    } catch (e) {
      notifyError(e);
      return "";
    }
  },

  startTranscription: async (episodeId, startPositionMs = 0) => {
    const seqAtStart = transcriptSeq;
    // Preserve existing cues, source, and complete flag until preflight succeeds.
    set((s) => ({
      transcriptEpisodeId: s.transcriptEpisodeId || episodeId,
      transcriptError: s.transcriptEpisodeId === episodeId || !s.transcriptEpisodeId ? "" : s.transcriptError,
    }));
    try {
      const st = await Service.podcastStartTranscription(episodeId, Math.max(0, Math.round(startPositionMs)));
      set((s) => {
        const nextJob = mergeSubtitleJob(s.subtitleJob, st);
        const sameJobState =
          nextJob === st ||
          (s.subtitleJob !== null &&
            (st.revision ?? 0) > 0 &&
            s.subtitleJob.revision === st.revision &&
            s.subtitleJob.status === st.status &&
            s.subtitleJob.episodeId === st.episodeId);
        // If a newer event (e.g. failed/done/generating) already superseded st,
        // do not clear its error or interrupt a newer load.
        if (!sameJobState) {
          return s;
        }
        const viewingTarget = s.transcriptEpisodeId === episodeId;
        const jobStarting = st.status === "loading" || st.status === "generating";
        const shouldAbortStaleLoad =
          viewingTarget && s.transcriptLoading && (seqAtStart === transcriptSeq || jobStarting);
        if (shouldAbortStaleLoad) {
          transcriptAbort?.abort();
          transcriptAbort = null;
          pendingIncremental = null;
          transcriptSeq++;
        }
        return {
          subtitleJob: nextJob,
          transcriptLoading: shouldAbortStaleLoad ? false : s.transcriptLoading,
          transcriptError: viewingTarget && nextJob === st ? "" : s.transcriptError,
        };
      });
      return true;
    } catch (e) {
      const errStr = String(e);
      if (get().transcriptEpisodeId === episodeId) {
        set({ transcriptError: errStr });
      }
      notifyError(e);
      return false;
    }
  },

  cancelTranscription: async (episodeId = "") => {
    try {
      await Service.podcastCancelTranscription(episodeId);
    } catch (e) {
      notifyError(e);
    }
  },

  followSubtitlePosition: (episodeId, positionMs) => {
    const asrJob = get().subtitleJob;
    const asrActive =
      Boolean(asrJob && asrJob.episodeId === episodeId && (asrJob.status === "loading" || asrJob.status === "generating"));
    const trJob = get().translationJob;
    const trActive =
      Boolean(trJob && trJob.episodeId === episodeId && (trJob.status === "loading" || trJob.status === "translating"));
    if (!asrActive && !trActive) {
      return;
    }
    void Service.podcastSubtitleFollow?.(episodeId, Math.max(0, Math.round(positionMs))).catch(() => {});
  },

  loadTranslations: async (episodeId, directionOverride = "") => {
    if (!episodeId || typeof Service.podcastLoadTranslationSnapshot !== "function") return;
    const reqSeq = ++translationReqSeq;
    try {
      const snap = await Service.podcastLoadTranslationSnapshot(episodeId, directionOverride);
      if (reqSeq !== translationReqSeq) return;
      const curEp = get().transcriptEpisodeId;
      if (curEp && curEp !== episodeId) return;
      set((s) => {
        const snapGen = snap.generation ?? snap.job?.generation ?? 0;
        if (snapGen > 0 && s.translationGen > 0 && snapGen < s.translationGen) return s;
        return {
          translationEpisodeId: snap.episodeId || episodeId,
          translationPackId: snap.packId ?? "",
          translationGen: Math.max(s.translationGen, snapGen),
          translationUpdateRev: snapGen > s.translationGen ? 0 : s.translationUpdateRev,
          translationEntries: { ...(snap.entries ?? {}) },
          translationJob: snap.job ?? s.translationJob,
        };
      });
    } catch {
      // Fall back silently to original captions.
    }
  },

  startTranslation: async (episodeId, positionMs = -1, directionOverride = "") => {
    if (!episodeId || episodeId.startsWith("ephemeral:") || typeof Service.podcastStartTranslation !== "function") return;
    const reqSeq = ++translationReqSeq;
    try {
      const st = await Service.podcastStartTranslation(episodeId, Math.round(positionMs), directionOverride);
      if (reqSeq !== translationReqSeq) return;
      if (normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) === "off") return;
      const curEp = get().transcriptEpisodeId;
      if (curEp && curEp !== episodeId) return;
      set((s) => {
        const nextGen = st.generation ?? 0;
        const nextRev = st.revision ?? 0;
        if (nextGen > 0 && s.translationGen > 0 && nextGen < s.translationGen) return s;
        const curGen = s.translationJob?.generation ?? 0;
        const curRev = s.translationJob?.revision ?? 0;
        if (nextGen > 0 && curGen > 0) {
          if (nextGen < curGen || (nextGen === curGen && nextRev > 0 && nextRev < curRev)) {
            return s;
          }
        } else if (curRev > 0 && nextRev > 0 && nextRev < curRev) {
          return s;
        }
        return {
          translationGen: Math.max(s.translationGen, nextGen),
          translationJob: st,
        };
      });
    } catch (e) {
      if (reqSeq === translationReqSeq) {
        lastTranslationSyncKey = "";
      }
      if (!String(e).includes("context canceled")) notifyError(e);
    }
  },

  syncTranslation: async (episodeId, positionMs = -1, opts) => {
    const mode = normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode);
    const direction = useSettings.getState().value.subtitleTranslationDirection || "auto";
    if (!episodeId || episodeId.startsWith("ephemeral:")) {
      lastTranslationSyncKey = "";
      await get().cancelTranslation("");
      return;
    }
    if (mode === "off") {
      lastTranslationSyncKey = "";
      const job = get().translationJob;
      if (job && job.episodeId === episodeId && (job.status === "loading" || job.status === "translating")) {
        await get().cancelTranslation(episodeId);
      }
      return;
    }
    const st = get();
    const hasCues = st.transcriptEpisodeId === episodeId && st.transcript.length > 0;
    const asrActive =
      st.subtitleJob?.episodeId === episodeId &&
      (st.subtitleJob.status === "loading" || st.subtitleJob.status === "generating");
    if (!hasCues && !asrActive) {
      return;
    }
    const syncKey = `${episodeId}|${mode}|${direction}|${st.transcriptVersion}`;
    const job = st.translationJob;
    const jobHealthy =
      job?.episodeId === episodeId &&
      (job.status === "loading" || job.status === "translating" || job.status === "done");
    if (!opts?.force && lastTranslationSyncKey === syncKey && (jobHealthy || !job)) {
      return;
    }
    lastTranslationSyncKey = syncKey;
    await get().startTranslation(episodeId, positionMs, direction);
  },

  cancelTranslation: async (episodeId = "") => {
    translationReqSeq++;
    lastTranslationSyncKey = "";
    try {
      await Service.podcastCancelTranslation?.(episodeId);
    } catch {
      // Ignore cancel errors.
    }
  },

  clearEpisodeTranscriptState: (onlyEpisodeId) => {
    const s = get();
    if (onlyEpisodeId) {
      const matchTranscript = s.transcriptEpisodeId === onlyEpisodeId;
      const matchTranslation = s.translationEpisodeId === onlyEpisodeId || s.translationJob?.episodeId === onlyEpisodeId;
      const matchSubJob = s.subtitleJob?.episodeId === onlyEpisodeId;
      const matchBookmarks = s.bookmarksEpisodeId === onlyEpisodeId;
      const matchChapters = s.chaptersEpisodeId === onlyEpisodeId;
      if (!matchTranscript && !matchTranslation && !matchSubJob && !matchBookmarks && !matchChapters) {
        return;
      }
      if (matchTranscript) {
        transcriptAbort?.abort();
        transcriptAbort = null;
        pendingIncremental = null;
        transcriptSeq++;
      }
      if (matchTranslation) {
        translationReqSeq++;
        lastTranslationSyncKey = "";
      }
      set((cur) => ({
        transcriptEpisodeId: cur.transcriptEpisodeId === onlyEpisodeId ? "" : cur.transcriptEpisodeId,
        transcript: cur.transcriptEpisodeId === onlyEpisodeId ? [] : cur.transcript,
        transcriptVersion: cur.transcriptEpisodeId === onlyEpisodeId ? cur.transcriptVersion + 1 : cur.transcriptVersion,
        transcriptSource: cur.transcriptEpisodeId === onlyEpisodeId ? "" : cur.transcriptSource,
        transcriptComplete: cur.transcriptEpisodeId === onlyEpisodeId ? false : cur.transcriptComplete,
        transcriptLoading: cur.transcriptEpisodeId === onlyEpisodeId ? false : cur.transcriptLoading,
        transcriptError: cur.transcriptEpisodeId === onlyEpisodeId ? "" : cur.transcriptError,
        subtitleJob: cur.subtitleJob?.episodeId === onlyEpisodeId ? null : cur.subtitleJob,
        translationEpisodeId: cur.translationEpisodeId === onlyEpisodeId ? "" : cur.translationEpisodeId,
        translationPackId: cur.translationEpisodeId === onlyEpisodeId ? "" : cur.translationPackId,
        translationEntries: cur.translationEpisodeId === onlyEpisodeId ? {} : cur.translationEntries,
        translationJob: cur.translationJob?.episodeId === onlyEpisodeId ? null : cur.translationJob,
        bookmarksEpisodeId: cur.bookmarksEpisodeId === onlyEpisodeId ? "" : cur.bookmarksEpisodeId,
        bookmarks: cur.bookmarksEpisodeId === onlyEpisodeId ? [] : cur.bookmarks,
        chaptersEpisodeId: cur.chaptersEpisodeId === onlyEpisodeId ? "" : cur.chaptersEpisodeId,
        chapters: cur.chaptersEpisodeId === onlyEpisodeId ? [] : cur.chapters,
      }));
      return;
    }
    transcriptAbort?.abort();
    transcriptAbort = null;
    pendingIncremental = null;
    transcriptSeq++;
    translationReqSeq++;
    lastTranslationSyncKey = "";
    set((cur) => ({
      transcriptEpisodeId: "",
      transcript: [],
      transcriptVersion: cur.transcriptVersion + 1,
      transcriptSource: "",
      transcriptComplete: false,
      transcriptLoading: false,
      transcriptError: "",
      translationEpisodeId: "",
      translationPackId: "",
      translationEntries: {},
      translationJob: null,
    }));
  },

  refreshTranslateStatus: async () => {
    set({ translateDoctorLoading: true });
    try {
      const [doc, models, task] = await Promise.all([
        Service.translateDoctor?.().catch(() => null),
        Service.translateListModels?.().catch(() => null),
        Service.translateGetTaskProgress?.().catch(() => null),
      ]);
      set((s) => ({
        translateDoctor: doc ?? s.translateDoctor,
        translateModels: models ?? s.translateModels,
        translateTask: task ?? s.translateTask,
        translateDoctorLoading: false,
      }));
    } catch {
      set({ translateDoctorLoading: false });
    }
  },

  installTranslateModel: async (packId) => {
    try {
      await Service.translateInstallModel(packId);
      await get().refreshTranslateStatus();
      return true;
    } catch (e) {
      if (!String(e).includes("context canceled")) notifyError(e);
      return false;
    }
  },

  verifyTranslateModel: async (packId) => {
    try {
      await Service.translateVerifyModel(packId);
      return true;
    } catch (e) {
      notifyError(e);
      return false;
    }
  },

  removeTranslateModel: async (packId) => {
    try {
      await Service.translateRemoveModel(packId);
      await get().refreshTranslateStatus();
      return true;
    } catch (e) {
      notifyError(e);
      return false;
    }
  },

  cancelTranslateTask: () => {
    void Service.translateCancelTask?.().catch(() => {});
  },

  loadLocalAudio: async () => {
    if (typeof Service.localAudioList !== "function") return;
    if (localAudioSearchTimer !== null) {
      clearTimeout(localAudioSearchTimer);
      localAudioSearchTimer = null;
    }
    const seq = ++localAudioLoadSeq;
    const { localAudioQuery, localAudioStatus, localAudioSort } = get();
    set({ localAudioLoading: true });
    try {
      const items = await Service.localAudioList(localAudioQuery, localAudioStatus, localAudioSort);
      if (seq !== localAudioLoadSeq) return;
      set({ localAudioItems: items ?? [], localAudioLoading: false });
    } catch (e) {
      if (seq !== localAudioLoadSeq) return;
      set({ localAudioLoading: false });
      notifyError(e);
    }
  },

  setLocalAudioFilter: (patch) => {
    set(patch);
    if (localAudioSearchTimer !== null) {
      clearTimeout(localAudioSearchTimer);
      localAudioSearchTimer = null;
    }
    const queryOnly =
      patch.localAudioQuery !== undefined &&
      patch.localAudioStatus === undefined &&
      patch.localAudioSort === undefined;
    if (queryOnly) {
      localAudioSearchTimer = setTimeout(() => {
        localAudioSearchTimer = null;
        void get().loadLocalAudio();
      }, 180);
      return;
    }
    void get().loadLocalAudio();
  },

  importLocalAudioDialog: async () => {
    try {
      const rep = await Service.localAudioImportDialog();
      await get().loadLocalAudio();
      return rep;
    } catch (e) {
      notifyError(e);
      return null;
    }
  },

  importLocalAudioPaths: async (paths) => {
    if (!paths.length) return null;
    try {
      const rep = await Service.localAudioImportPaths(paths);
      await get().loadLocalAudio();
      return rep;
    } catch (e) {
      notifyError(e);
      return null;
    }
  },

  relocateLocalAudioDialog: async (itemId) => {
    try {
      const item = await Service.localAudioRelocateDialog(itemId);
      await get().loadLocalAudio();
      return item?.id ? item : null;
    } catch (e) {
      notifyError(e);
      return null;
    }
  },

  removeLocalAudio: async (itemId) => {
    try {
      // Stop any buffered playback & suppress late progress flushes immediately.
      storeHooks.onLocalAudioInvalidated?.(itemId, { removed: true, mediaChanged: true });
      get().clearEpisodeTranscriptState(itemId);
      await Service.localAudioRemove(itemId);
      await get().loadLocalAudio();
    } catch (e) {
      notifyError(e);
    }
  },

  markLocalAudio: async (itemId, played) => {
    try {
      await Service.localAudioMark(itemId, played);
      await get().loadLocalAudio();
    } catch (e) {
      notifyError(e);
    }
  },

  refreshSpeechStatus: async () => {
    const dSeq = ++speechDoctorSeq;
    const mSeq = ++speechModelsSeq;
    const tSeq = ++speechTaskSeq;
    set({ speechDoctorLoading: true });

    const callRpc = <T,>(fn: (() => Promise<T>) | undefined): Promise<T> | null => {
      if (typeof fn !== "function") return null;
      try {
        return Promise.resolve(fn());
      } catch (err) {
        return Promise.reject(err);
      }
    };

    const taskP =
      callRpc(Service.speechGetTaskProgress)
        ?.then((task) => {
          if (tSeq !== speechTaskSeq) return;
          set((s) => ({ speechTask: mergeSpeechTask(s.speechTask, task ?? null) }));
        })
        .catch(() => {}) ?? Promise.resolve();

    const modelsP =
      callRpc(Service.speechListModels)
        ?.then((models) => {
          if (mSeq !== speechModelsSeq) return;
          set({ speechModels: models ?? [] });
        })
        .catch((e) => {
          if (mSeq === speechModelsSeq) notifyError(e);
        }) ?? Promise.resolve();

    const doctorCall = callRpc(Service.speechDoctor);
    const doctorP =
      doctorCall
        ?.then((doctor) => {
          if (dSeq !== speechDoctorSeq) return;
          set((s) => ({
            speechDoctor: doctor,
            speechDoctorLoading: false,
            transcriptError:
              doctor?.ready && isSpeechSetupError(s.transcriptError) ? "" : s.transcriptError,
          }));
        })
        .catch((e) => {
          if (dSeq === speechDoctorSeq) {
            set({ speechDoctorLoading: false });
            notifyError(e);
          }
        }) ??
      Promise.resolve().then(() => {
        if (dSeq === speechDoctorSeq) set({ speechDoctorLoading: false });
      });

    await Promise.allSettled([taskP, modelsP, doctorP]);
  },

  prepareSpeech: (modelId = "") => runSpeechOp(() => Service.speechPrepare(modelId)),
  setupSpeechRuntime: () => runSpeechOp(() => Service.speechSetupRuntime()),
  installSpeechModel: (modelId) => runSpeechOp(() => Service.speechInstallModel(modelId)),
  verifySpeechModel: async (modelId) => {
    const verified = await runSpeechOp(() => Service.speechVerifyModel(modelId));
    await get().refreshSpeechStatus();
    return verified;
  },
  removeSpeechModel: (modelId) => runSpeechOp(() => Service.speechRemoveModel(modelId)),

  cancelSpeechTask: () => {
    void Service.speechCancelTask().catch(() => {});
  },

  importOPML: async () => {
    set({ opmlImporting: true, lastOpmlReport: null });
    const beforeFeedIds = new Set(get().feeds.map((f) => f.id));
    try {
      const report = await Service.podcastImportOPMLDialog();
      set({ opmlImporting: false, lastOpmlReport: report.total > 0 ? report : null });
      if (report.imported > 0) {
        await get().loadFeeds();
        const afterFeeds = get().feeds;
        const feedsById = new Map(afterFeeds.map((f) => [f.id, f]));
        const imported = new Map<string, Set<string>>();
        for (const r of report.results ?? []) {
          if (!r.ok || !r.feedId) continue;
          const setURLs = imported.get(r.feedId) ?? new Set<string>();
          if (r.url) setURLs.add(r.url);
          const feed = feedsById.get(r.feedId);
          if (feed?.url) setURLs.add(feed.url);
          if (setURLs.size > 0) imported.set(r.feedId, setURLs);
        }
        for (const feed of afterFeeds) {
          if (feed.subscribed && feed.url && !beforeFeedIds.has(feed.id)) {
            const setURLs = imported.get(feed.id) ?? new Set<string>();
            setURLs.add(feed.url);
            imported.set(feed.id, setURLs);
          }
        }
        if (imported.size > 0) {
          const cur = get();
          let discoverItems = cur.discoverItems;
          let discoverSearch = cur.discoverSearch;
          let activeChannel = cur.activeChannel;
          let activeChannelShows = cur.activeChannelShows;
          for (const [feedId, urlSet] of imported) {
            const baseURLs = Array.from(urlSet);
            const matched = collectMatchingURLs(cur, (it) => matchesAnyURL(it, baseURLs));
            const urls = Array.from(new Set([...baseURLs, ...matched]));
            recordSubMutation("subscribe", feedId, urls);
            discoverItems = annotateShowList(discoverItems, urls, feedId);
            discoverSearch = annotateDiscoverSearch(discoverSearch, urls, feedId);
            activeChannel = activeChannel ? annotateChannel(activeChannel, urls, feedId) : null;
            activeChannelShows = annotateShowList(activeChannelShows, urls, feedId);
          }
          set({ discoverItems, discoverSearch, activeChannel, activeChannelShows });
        }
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
