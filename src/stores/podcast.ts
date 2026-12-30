import { create } from "zustand";
import {
  Service, events, type DoctorReport, type DownloadProgressEvent, type LocalAudioChangeEvent,
  type LocalAudioImportReport, type LocalAudioItem, type ModelInfo, type PodcastBookmark,
  type PodcastCategory, type PodcastChapter, type PodcastDirectoryChannel, type PodcastDirectoryItem,
  type PodcastDownloadStats, type PodcastEpisodeDetail, type PodcastFeed, type PodcastOPMLImportReport,
  type PodcastPreview, type PodcastRefreshResult, type PodcastSearchResult, type PodcastShowSettings,
  type PodcastShowSettingsPatch, type PodcastSubscribeSeed, type PodcastSubtitleCuesEvent,
  type PodcastSubtitleState, type PodcastTranscriptCue, type PodcastTranslationState,
  type PodcastTranslationUpdateEvent, type StorageCleanupResult, type StorageSummary, type TaskProgress,
  type TranslateDoctorReport, type TranslateModelInfo, type TranslateTaskProgress,
} from "../mygo";
import { useSettings } from "../settings";
import { notifyError } from "../notifications";
import { callWithSignal, isAbortError } from "../cancellable";
import { isSpeechSetupError, mergeSortedCues, normalizeTranslationMode } from "../utils/subtitles";

export type PodcastLibraryView = "inbox" | "continue" | "saved" | "history" | "all";
export type PodcastStatusFilter = "all" | "unplayed" | "progress" | "played";
export type PodcastSortKey = "newest" | "oldest" | "title";

export const PODCAST_CHART_LIMIT = 200;
export const PODCAST_CHART_BATCH_SIZE = 24;
export const PODCAST_RANDOM_BATCH_SIZE = 12;

const PAGE_SIZE = 100;
const MAX_BACKEND_PAGE = 500;
const TERMINAL_STAGES = new Set(["done", "failed", "cancelled"]);
const JOB_RANK: Record<string, number> = { idle: 0, loading: 1, generating: 2, done: 3, failed: 3, cancelled: 3 };

type UrlItem = { feedUrl?: string; collectionViewUrl?: string; localFeedId?: string };
type SubMutation = { seq: number; kind: "subscribe" | "unsubscribe"; feedId: string; urls: string[] };
type CompiledSubs = { byKey: Map<string, SubMutation>; unsubscribedAt: Map<string, number> };

interface PodcastStoreHooks {
  onQueueNext?: (episodeId: string, afterEpisodeId: string) => void;
  onQueueRemoved?: (episodeId: string) => void;
  onQueueCleared?: () => void;
  onEpisodeSaved?: (episodeId: string, saved: boolean) => void;
  onLocalAudioInvalidated?: (itemId: string, opts: { removed: boolean; mediaChanged: boolean }) => void;
}

const EMPTY_BROWSE = {
  browseShowUrl: "", browseShowFallbackUrl: "", browseShowData: null as PodcastPreview | null,
  browseShowLoading: false, browseShowLoadingAll: false, browseShowError: "", browseShowSubscribing: false,
};
const EMPTY_CHANNEL_AND_BROWSE = {
  activeChannel: null as PodcastDirectoryChannel | null, activeChannelShows: [] as PodcastDirectoryItem[],
  activeChannelLoading: false, activeChannelError: "", ...EMPTY_BROWSE,
};
const EMPTY_SCROLL = {
  discoverChartScrollTop: 0, discoverChartScrollViewSeq: -1,
  discoverChartAnchorId: "", discoverChartAnchorWidth: 0, discoverChartFocusAnchor: false,
};
const EMPTY_TRANSCRIPT = {
  transcriptEpisodeId: "", transcript: [] as PodcastTranscriptCue[],
  transcriptSource: "", transcriptComplete: false, transcriptLoading: false, transcriptError: "",
};
const EMPTY_TRANSLATION = {
  translationEpisodeId: "", translationPackId: "", translationEntries: {} as Record<string, string>,
};

const INITIAL_STATE = {
  feeds: [] as PodcastFeed[], feedsQuery: "", feedsLoading: false, feedsLoaded: false,
  subscribedByUrlKey: {} as Record<string, string>, refreshingFeeds: false,
  selectedFeedId: null as string | null, showEpisodes: [] as PodcastEpisodeDetail[], showTotal: 0,
  showLoading: false, showLoadingMore: false, showQuery: "", showStatus: "all" as PodcastStatusFilter,
  showSort: "newest" as PodcastSortKey, showDownloadedOnly: false,
  showSettings: null as PodcastShowSettings | null, showSettingsFeedId: null as string | null,
  libraryView: "inbox" as PodcastLibraryView, libraryFeedId: "", libraryQuery: "",
  libraryStatus: "all" as PodcastStatusFilter, librarySort: "newest" as PodcastSortKey,
  libraryDownloadedOnly: false, libraryItems: [] as PodcastEpisodeDetail[], libraryTotal: 0,
  libraryLoading: false, libraryLoadingMore: false,
  selectedEpisodeIds: [] as string[], selectionScope: null as "show" | "library" | null,
  categories: [] as PodcastCategory[], discoverCountry: "", discoverCategory: "", discoverQuery: "",
  discoverMode: "charts" as "charts" | "random" | "search",
  discoverItems: [] as PodcastDirectoryItem[], discoverSearch: null as PodcastSearchResult | null,
  discoverViewSeq: 0, discoverChartVisibleCount: PODCAST_CHART_BATCH_SIZE, discoverChartHideSubscribed: false,
  ...EMPTY_SCROLL, discoverLoading: false, discoverError: "", ...EMPTY_CHANNEL_AND_BROWSE,
  subscribingUrls: {} as Record<string, boolean>,
  previewOpen: false, previewLoading: false, previewError: "",
  previewData: null as PodcastPreview | null, previewSubscribing: false,
  queue: [] as PodcastEpisodeDetail[], queueLoading: false,
  downloads: [] as PodcastEpisodeDetail[], downloadProgressById: {} as Record<string, DownloadProgressEvent>,
  downloadStats: null as PodcastDownloadStats | null, downloadsLoading: false,
  storageSummary: null as StorageSummary | null, storageLoading: false, storageCleanupBusy: "",
  chaptersEpisodeId: "", chapters: [] as PodcastChapter[], chaptersLoading: false,
  bookmarksEpisodeId: "", bookmarks: [] as PodcastBookmark[], bookmarksLoading: false,
  ...EMPTY_TRANSCRIPT, transcriptVersion: 0, subtitleJob: null as PodcastSubtitleState | null,
  speechDoctor: null as DoctorReport | null, speechDoctorLoading: false,
  speechModels: [] as ModelInfo[], speechTask: null as TaskProgress | null,
  ...EMPTY_TRANSLATION, translationGen: 0, translationUpdateRev: 0,
  translationJob: null as PodcastTranslationState | null,
  translateDoctor: null as TranslateDoctorReport | null, translateDoctorLoading: false,
  translateModels: [] as TranslateModelInfo[], translateTask: null as TranslateTaskProgress | null,
  localAudioItems: [] as LocalAudioItem[], localAudioLoading: false, localAudioQuery: "",
  localAudioStatus: "all" as PodcastStatusFilter, localAudioSort: "newest" as "newest" | "oldest" | "title" | "recent",
  opmlImporting: false, lastOpmlReport: null as PodcastOPMLImportReport | null,
};

type PodcastData = typeof INITIAL_STATE;
type SeedMeta = Omit<PodcastSubscribeSeed, "url" | "fallbackUrl">;
type QueueAction = "add" | "play_next" | "remove" | "move" | "clear";

interface PodcastState extends PodcastData {
  initListeners: () => void;
  loadFeeds: (opts?: string | { query?: string; syncDiscover?: boolean }) => Promise<void>;
  setFeedsQuery: (q: string) => void;
  openShow: (feedId: string | null) => Promise<void>;
  loadShowEpisodes: (mode?: boolean | "preserve") => Promise<void>;
  setShowFilter: (patch: Partial<Pick<PodcastData, "showQuery" | "showStatus" | "showSort" | "showDownloadedOnly">>) => void;
  refreshFeeds: (feedId?: string) => Promise<PodcastRefreshResult[]>;
  unsubscribeFeed: (feedId: string) => Promise<void>;
  openShowSettings: (feedId: string | null) => Promise<void>;
  saveShowSettings: (feedId: string, cfg: PodcastShowSettingsPatch) => Promise<void>;
  setLibraryView: (view: PodcastLibraryView) => void;
  setLibraryFilter: (patch: Partial<Pick<PodcastData, "libraryFeedId" | "libraryQuery" | "libraryStatus" | "librarySort" | "libraryDownloadedOnly">>) => void;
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
  saveDiscoverChartScroll: (snapshot: { viewSeq: number; scrollTop: number; anchorId?: string; containerWidth?: number; focusAnchor?: boolean }) => void;
  clearDiscoverChartFocusAnchor: () => void;
  searchDirectory: (query: string, country?: string) => Promise<void>;
  openChannel: (channel: PodcastDirectoryChannel | null) => Promise<void>;
  openBrowseShow: (rawURL: string | null, fallbackURL?: string) => Promise<void>;
  loadAllBrowseEpisodes: () => Promise<void>;
  subscribeBrowseShow: () => Promise<PodcastFeed | null>;
  subscribeShowByUrl: (rawURL: string, fallbackURL?: string, seedMeta?: SeedMeta) => Promise<PodcastFeed | null>;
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
  mutateQueueStrict: (action: QueueAction, episodeId: string, opts?: { afterEpisodeId?: string; toIndex?: number }) => Promise<void>;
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
  setLocalAudioFilter: (patch: Partial<Pick<PodcastData, "localAudioQuery" | "localAudioStatus" | "localAudioSort">>) => void;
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

const aborts = new Map<string, AbortController>();
const seqs = new Map<string, number>();
const getSeq = (k: string) => seqs.get(k) ?? 0;
const nextSeq = (k: string) => { const n = getSeq(k) + 1; seqs.set(k, n); return n; };
const isSeq = (k: string, n: number) => getSeq(k) === n;
const abortSlot = (k: string) => { aborts.get(k)?.abort(); aborts.delete(k); };
const startAbort = (k: string) => { abortSlot(k); const c = new AbortController(); aborts.set(k, c); return c; };

let listenersWired = false;
let pendingDiscoverSyncSeq = 0;
let appliedDiscoverSyncSeq = 0;
let feedsCommitSeq = 0;
let feedsCommitMutationSeq = 0;
let queueClearGen = 0;
let lastTranslationSyncKey = "";
let localAudioSearchTimer: ReturnType<typeof setTimeout> | null = null;
let storageInFlight: Promise<void> | null = null;
let storageFollowUp = false;
let pendingIncremental: { seq: number; episodeId: string; cues: PodcastTranscriptCue[]; complete: boolean } | null = null;
let subMutationSeq = 0;
const subMutations: SubMutation[] = [];
const subscribingRefCounts = new Map<string, number>();
let storeHooks: PodcastStoreHooks = {};

export function setPodcastStoreHooks(hooks: PodcastStoreHooks) { storeHooks = hooks; }

function clearDiscoverBrowse() { abortSlot("channel"); abortSlot("browse"); nextSeq("browse"); }

async function runOp<T>(fn: () => Promise<T>, opts?: { retry?: () => Promise<unknown>; ignoreCancel?: boolean; fallback?: T }): Promise<T> {
  try { return await fn(); } catch (e) {
    if (!opts?.ignoreCancel || !String(e).includes("context canceled")) notifyError(e, opts?.retry);
    return opts?.fallback as T;
  }
}

async function runBoolOp(fn: () => Promise<unknown>, ignoreCancel = false, after?: () => Promise<unknown>): Promise<boolean> {
  try { await fn(); if (after) await after(); return true; } catch (e) {
    if (!ignoreCancel || !String(e).includes("context canceled")) notifyError(e);
    return false;
  }
}

function refreshStorageIfLoaded(st: PodcastState) {
  if (st.storageSummary !== null || st.storageLoading || storageInFlight !== null) void st.loadStorageSummary({ force: true });
}

export function canonicalPodcastUrlKey(raw?: string): string {
  const trimmed = (raw ?? "").trim();
  if (!trimmed) return "";
  try {
    const u = new URL(trimmed);
    const host = u.hostname.toLowerCase();
    if (host === "podcasts.apple.com" || host === "itunes.apple.com") {
      let id = "";
      for (const seg of u.pathname.split("/").filter(Boolean)) if (/^id\d+$/.test(seg)) id = seg.slice(2);
      if (!id) { const qid = u.searchParams.get("id") ?? ""; if (/^\d+$/.test(qid)) id = qid; }
      if (id) return `apple-id:${id}`;
    }
    u.hash = "";
    return u.toString();
  } catch { return trimmed; }
}

export function expandPodcastUrlKeys(urls: Iterable<string | undefined>): string[] {
  const out = new Set<string>();
  for (const raw of urls) {
    const t = (raw ?? "").trim();
    if (!t) continue;
    out.add(t);
    const canon = canonicalPodcastUrlKey(t);
    if (canon) out.add(canon);
  }
  return Array.from(out);
}

const hasAnyKey = (obj: Record<string, unknown>) => { for (const _ in obj) return true; return false; };

export function isAnyKeySubscribing(subscribingUrls: Record<string, boolean>, keys: readonly string[]): boolean {
  return keys.length > 0 && hasAnyKey(subscribingUrls) && keys.some((k) => Boolean(subscribingUrls[k]));
}

export function isAnyUrlSubscribing(subscribingUrls: Record<string, boolean>, urls: Iterable<string | undefined>): boolean {
  return hasAnyKey(subscribingUrls) && expandPodcastUrlKeys(urls).some((k) => Boolean(subscribingUrls[k]));
}

export function findSubscribedFeedId(state: Pick<PodcastState, "feeds" | "subscribedByUrlKey">, urls: Iterable<string | undefined>): string {
  const keys = expandPodcastUrlKeys(urls);
  for (const k of keys) if (state.subscribedByUrlKey[k]) return state.subscribedByUrlKey[k]!;
  if (!keys.length) return "";
  const keySet = new Set(keys);
  return state.feeds.find((f) => f.subscribed && expandPodcastUrlKeys([f.url, ...(f.aliasUrls ?? [])]).some((k) => keySet.has(k)))?.id ?? "";
}

function matchesUrlKeySet(item: { feedUrl?: string; collectionViewUrl?: string }, keySet: ReadonlySet<string>): boolean {
  if (!keySet.size) return false;
  for (const raw of [item.feedUrl, item.collectionViewUrl]) {
    const t = raw?.trim();
    if (t && (keySet.has(t) || keySet.has(canonicalPodcastUrlKey(t)))) return true;
  }
  return false;
}

function anyUrlKeyOverlap(a: Iterable<string | undefined>, b: Iterable<string | undefined>): boolean {
  const setA = new Set(expandPodcastUrlKeys(a));
  return setA.size > 0 && expandPodcastUrlKeys(b).some((k) => setA.has(k));
}

function browseShowUrlKeys(s: Pick<PodcastData, "browseShowUrl" | "browseShowFallbackUrl" | "browseShowData">): string[] {
  return expandPodcastUrlKeys([s.browseShowUrl, s.browseShowFallbackUrl, s.browseShowData?.subscriptionUrl, s.browseShowData?.feed.url]);
}

function isBrowseShowSubscribing(s: Pick<PodcastData, "browseShowUrl" | "browseShowFallbackUrl" | "browseShowData" | "subscribingUrls">): boolean {
  return Boolean(s.browseShowUrl) && isAnyUrlSubscribing(s.subscribingUrls, browseShowUrlKeys(s));
}

function recordSubMutation(kind: "subscribe" | "unsubscribe", feedId: string, urls: Iterable<string | undefined>) {
  subMutations.push({ seq: ++subMutationSeq, kind, feedId, urls: expandPodcastUrlKeys(urls) });
  if (subMutations.length > 200) subMutations.splice(0, subMutations.length - 200);
}

function mapList<T>(items: T[], fn: (item: T) => T): T[] {
  let changed = false;
  const next = items.map((it) => { const u = fn(it); if (u !== it) changed = true; return u; });
  return changed ? next : items;
}

function mapDiscoverSearch(search: PodcastSearchResult | null, fn: <T extends UrlItem>(it: T) => T): PodcastSearchResult | null {
  if (!search) return null;
  const mapCh = (ch: PodcastDirectoryChannel): PodcastDirectoryChannel => {
    if (!ch.shows?.length) return ch;
    const shows = mapList(ch.shows, fn);
    return shows === ch.shows ? ch : { ...ch, shows };
  };
  return {
    ...search,
    shows: mapList(search.shows, fn),
    channels: search.channels.map(mapCh),
    episodes: mapList(search.episodes, fn),
    topResults: search.topResults.map((tr) => ({
      ...tr,
      show: tr.show ? fn(tr.show) : tr.show,
      channel: tr.channel ? mapCh(tr.channel) : tr.channel,
      episode: tr.episode ? fn(tr.episode) : tr.episode,
    })),
  };
}

function mapDiscoverState(
  s: Pick<PodcastData, "discoverItems" | "discoverSearch" | "activeChannel" | "activeChannelShows">,
  fn: <T extends UrlItem>(it: T) => T,
) {
  const chShows = s.activeChannel?.shows?.length ? mapList(s.activeChannel.shows, fn) : s.activeChannel?.shows;
  return {
    discoverItems: mapList(s.discoverItems, fn),
    discoverSearch: mapDiscoverSearch(s.discoverSearch, fn),
    activeChannel: s.activeChannel && chShows !== s.activeChannel.shows ? { ...s.activeChannel, shows: chShows } : s.activeChannel,
    activeChannelShows: mapList(s.activeChannelShows, fn),
  };
}

function visitDiscoverItems(s: Pick<PodcastData, "discoverItems" | "activeChannelShows" | "activeChannel" | "discoverSearch">, visit: (it: UrlItem) => void) {
  s.discoverItems.forEach(visit);
  s.activeChannelShows.forEach(visit);
  s.activeChannel?.shows?.forEach(visit);
  if (!s.discoverSearch) return;
  s.discoverSearch.shows.forEach(visit);
  s.discoverSearch.episodes.forEach(visit);
  s.discoverSearch.channels.forEach((ch) => ch.shows?.forEach(visit));
  s.discoverSearch.topResults.forEach((tr) => {
    if (tr.show) visit(tr.show);
    if (tr.episode) visit(tr.episode);
    tr.channel?.shows?.forEach(visit);
  });
}

function collectMatchingURLs(state: PodcastData, pred: (it: UrlItem) => boolean): string[] {
  const urls: string[] = [];
  visitDiscoverItems(state, (it) => { if (pred(it)) { if (it.feedUrl) urls.push(it.feedUrl); if (it.collectionViewUrl) urls.push(it.collectionViewUrl); } });
  return urls;
}

function buildSubscribedByUrlKey(feeds: PodcastFeed[], startSeq: number): Record<string, string> {
  const map: Record<string, string> = {};
  for (const f of feeds) if (f.subscribed) for (const k of expandPodcastUrlKeys([f.url, ...(f.aliasUrls ?? [])])) map[k] = f.id;
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    if (m.kind === "subscribe") for (const k of m.urls) map[k] = m.feedId;
    else {
      const removed = new Set(m.urls);
      for (const [k, v] of Object.entries(map)) if (v === m.feedId || removed.has(k)) delete map[k];
    }
  }
  return map;
}

function compileSubMutations(startSeq: number): CompiledSubs | null {
  if (startSeq === subMutationSeq) return null;
  const byKey = new Map<string, SubMutation>();
  const unsubscribedAt = new Map<string, number>();
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    for (const key of m.urls) byKey.set(key, m);
    if (m.kind === "unsubscribe") unsubscribedAt.set(m.feedId, m.seq);
  }
  return { byKey, unsubscribedAt };
}

function applyCompiledSubMutations<T extends UrlItem>(item: T, compiled: CompiledSubs): T {
  let latest: SubMutation | undefined;
  for (const key of expandPodcastUrlKeys([item.feedUrl, item.collectionViewUrl])) {
    const match = compiled.byKey.get(key);
    if (match && (!latest || match.seq > latest.seq)) latest = match;
  }
  let localFeedId = latest ? (latest.kind === "subscribe" ? latest.feedId : undefined) : item.localFeedId;
  if (localFeedId && (compiled.unsubscribedAt.get(localFeedId) ?? 0) > (latest?.seq ?? 0)) localFeedId = undefined;
  return localFeedId === item.localFeedId ? item : { ...item, localFeedId };
}

function replaySubMutationsOnPreview(preview: PodcastPreview, startSeq: number, extraUrls: Iterable<string | undefined>): PodcastPreview {
  const keys = expandPodcastUrlKeys([preview.subscriptionUrl, preview.feed.url, ...extraUrls]);
  let { id: feedId, subscribed } = preview.feed;
  for (const m of subMutations) {
    if (m.seq <= startSeq) continue;
    if (m.kind === "subscribe") { if (anyUrlKeyOverlap(keys, m.urls)) { feedId = m.feedId; subscribed = true; } }
    else if ((feedId && feedId === m.feedId) || anyUrlKeyOverlap(keys, m.urls)) { feedId = ""; subscribed = false; }
  }
  return feedId === preview.feed.id && subscribed === preview.feed.subscribed
    ? preview
    : { ...preview, feed: { ...preview.feed, id: feedId, subscribed } };
}

function replayAndReconcileItem<T extends UrlItem>(
  item: T, startSeq: number, startFeedsCommitSeq: number, cur: PodcastData, activeFeedIds?: Set<string>,
): T {
  const c1 = compileSubMutations(startSeq);
  let next = c1 ? applyCompiledSubMutations(item, c1) : item;
  if (feedsCommitSeq > startFeedsCommitSeq && appliedDiscoverSyncSeq > 0 && activeFeedIds) {
    let matchedId = "";
    for (const raw of [next.feedUrl, next.collectionViewUrl]) {
      const t = raw?.trim();
      if (t) matchedId = cur.subscribedByUrlKey[t] || cur.subscribedByUrlKey[canonicalPodcastUrlKey(t)] || "";
      if (matchedId) break;
    }
    if (matchedId) next = next.localFeedId === matchedId ? next : { ...next, localFeedId: matchedId };
    else if (next.localFeedId && !activeFeedIds.has(next.localFeedId)) next = { ...next, localFeedId: undefined };
    const c2 = compileSubMutations(feedsCommitMutationSeq);
    if (c2) next = applyCompiledSubMutations(next, c2);
  }
  return next;
}

function showIdentityKeys(item: PodcastDirectoryItem): string[] {
  const keys: string[] = [];
  if (item.collectionId) keys.push(`cid:${item.collectionId}`);
  if (item.feedUrl) keys.push(`feed:${item.feedUrl}`);
  if (item.collectionViewUrl) keys.push(`view:${item.collectionViewUrl}`);
  if (!keys.length && item.collectionName.trim()) keys.push(`name:${item.collectionName.trim().toLowerCase()}`);
  return keys;
}

function mergeChannelShows(existing: PodcastDirectoryItem[], fetched: PodcastDirectoryItem[]): PodcastDirectoryItem[] {
  const merged: PodcastDirectoryItem[] = [];
  const byKey = new Map<string, number>();
  const reg = (it: PodcastDirectoryItem, idx: number) => { for (const k of showIdentityKeys(it)) if (!byKey.has(k)) byKey.set(k, idx); };
  for (const it of existing) if (!showIdentityKeys(it).some((k) => byKey.has(k))) reg(it, merged.push(it) - 1);
  for (const it of fetched) {
    const idx = showIdentityKeys(it).map((k) => byKey.get(k)).find((i) => i !== undefined);
    if (idx === undefined) { reg(it, merged.push(it) - 1); continue; }
    const p = merged[idx]!;
    const combined: PodcastDirectoryItem = {
      ...it, ...p,
      collectionId: p.collectionId || it.collectionId, collectionName: p.collectionName || it.collectionName,
      artistId: p.artistId || it.artistId, artistName: p.artistName || it.artistName,
      artistViewUrl: p.artistViewUrl || it.artistViewUrl, feedUrl: p.feedUrl || it.feedUrl,
      collectionViewUrl: p.collectionViewUrl || it.collectionViewUrl, artworkUrl: p.artworkUrl || it.artworkUrl,
      description: p.description || it.description, primaryGenreName: p.primaryGenreName || it.primaryGenreName,
      localFeedId: p.localFeedId ?? it.localFeedId,
    };
    merged[idx] = combined;
    reg(combined, idx);
  }
  return merged;
}

const feedToSeed = (f: PodcastPreview["feed"]): SeedMeta => ({
  title: f.title || undefined, author: f.author || undefined, image: f.image || undefined,
  website: f.website || undefined, description: f.description || undefined,
});

function findSeedMetadata(s: PodcastData, urls: string[]): SeedMeta {
  if (s.browseShowData && anyUrlKeyOverlap(browseShowUrlKeys(s), urls)) return feedToSeed(s.browseShowData.feed);
  if (s.previewData && anyUrlKeyOverlap([s.previewData.subscriptionUrl, s.previewData.feed.url], urls)) return feedToSeed(s.previewData.feed);
  const urlKeySet = new Set(expandPodcastUrlKeys(urls));
  if (!urlKeySet.size) return {};
  let found: SeedMeta | null = null;
  visitDiscoverItems(s, (raw) => {
    if (found || !("collectionName" in raw)) return;
    const it = raw as PodcastDirectoryItem;
    if (matchesUrlKeySet(it, urlKeySet)) {
      found = { title: it.collectionName || undefined, author: it.artistName || undefined, image: it.artworkUrl || undefined, website: it.collectionViewUrl || undefined, description: it.description || undefined };
    }
  });
  return found ?? {};
}

function commitSubscribedFeed(
  feedId: string, baseURLs: string[],
  set: (fn: (s: PodcastState) => Partial<PodcastState>) => void,
  get: () => PodcastState, includeBrowse = true,
) {
  const before = get();
  const baseKeySet = new Set(expandPodcastUrlKeys(baseURLs));
  const matched = collectMatchingURLs(before, (it) => matchesUrlKeySet(it, baseKeySet));
  const extraBrowse = includeBrowse && before.browseShowUrl && anyUrlKeyOverlap(browseShowUrlKeys(before), [...baseURLs, ...matched]) ? browseShowUrlKeys(before) : [];
  const urls = expandPodcastUrlKeys([...baseURLs, ...matched, ...extraBrowse]);
  const urlKeySet = new Set(urls);
  recordSubMutation("subscribe", feedId, urls);
  set((s) => {
    const subscribedByUrlKey = { ...s.subscribedByUrlKey };
    for (const k of urls) subscribedByUrlKey[k] = feedId;
    return {
      subscribedByUrlKey,
      ...mapDiscoverState(s, (it) => (matchesUrlKeySet(it, urlKeySet) && it.localFeedId !== feedId ? { ...it, localFeedId: feedId } : it)),
      browseShowData: s.browseShowData && anyUrlKeyOverlap(browseShowUrlKeys(s), urls)
        ? { ...s.browseShowData, feed: { ...s.browseShowData.feed, id: feedId, subscribed: true } }
        : s.browseShowData,
    };
  });
}

function mergeSubtitleJob(cur: PodcastSubtitleState | null, inc: PodcastSubtitleState | null): PodcastSubtitleState | null {
  if (!inc || inc.status === "idle") return cur;
  if (!cur) return inc;
  const cRev = cur.revision ?? 0, iRev = inc.revision ?? 0;
  if (cRev > 0 || iRev > 0) return iRev > cRev ? inc : cur;
  if (cur.episodeId === inc.episodeId && (JOB_RANK[inc.status] ?? 0) < (JOB_RANK[cur.status] ?? 0)) return cur;
  return inc;
}

function mergeSpeechTask(cur: TaskProgress | null, inc: TaskProgress | null): TaskProgress | null {
  if (!inc || (!inc.running && !inc.stage && !(inc.revision ?? 0))) return cur;
  if (!cur) return inc;
  const cRev = cur.revision ?? 0, iRev = inc.revision ?? 0;
  if (cRev > 0 || iRev > 0) return iRev >= cRev ? inc : cur;
  return cur.running && !inc.running && !inc.stage ? cur : inc;
}

function mergeTranslationJob(s: Pick<PodcastData, "translationGen" | "translationJob">, st: PodcastTranslationState) {
  const nGen = st.generation ?? 0, nRev = st.revision ?? 0;
  if (nGen > 0 && s.translationGen > 0 && nGen < s.translationGen) return null;
  const cGen = s.translationJob?.generation ?? 0, cRev = s.translationJob?.revision ?? 0;
  if (nGen > 0 && cGen > 0 ? nGen < cGen || (nGen === cGen && nRev > 0 && nRev < cRev) : cRev > 0 && nRev > 0 && nRev < cRev) return null;
  return { translationGen: Math.max(s.translationGen, nGen), translationJob: st };
}

function shouldPatchEpisodeDownload(ep: PodcastEpisodeDetail, ev: DownloadProgressEvent): boolean {
  const removed = ev.state === "removed";
  if (ep.downloadState !== (removed ? undefined : ev.state) || Boolean(ep.offlineAvailable) !== (ev.state === "complete") || (ep.downloadError ?? "") !== (removed ? "" : (ev.error ?? ""))) return true;
  if (removed) return (ep.downloadBytes ?? 0) !== 0 || (ep.downloadTotalBytes ?? 0) !== 0;
  if (ev.state !== "downloading") return (ep.downloadBytes ?? 0) !== ev.bytes || (ep.downloadTotalBytes ?? 0) !== ev.totalBytes;
  if ((ep.downloadTotalBytes ?? 0) !== ev.totalBytes) return true;
  return ev.totalBytes > 0
    ? Math.round(((ep.downloadBytes ?? 0) / ev.totalBytes) * 100) !== Math.round((ev.bytes / ev.totalBytes) * 100)
    : Math.abs(ev.bytes - (ep.downloadBytes ?? 0)) >= 65536;
}

function patchEpisodeDownload(items: PodcastEpisodeDetail[], ev: DownloadProgressEvent): PodcastEpisodeDetail[] {
  const idx = items.findIndex((ep) => ep.id === ev.episodeId);
  if (idx < 0 || !items.slice(idx).some((ep) => ep.id === ev.episodeId && shouldPatchEpisodeDownload(ep, ev))) return items;
  const removed = ev.state === "removed";
  return items.map((ep, i) => i >= idx && ep.id === ev.episodeId ? {
    ...ep, downloadState: removed ? undefined : ev.state, downloadBytes: removed ? 0 : ev.bytes,
    downloadTotalBytes: removed ? 0 : ev.totalBytes, downloadSpeed: removed ? 0 : ev.bytesPerSecond,
    downloadError: removed ? "" : (ev.error ?? ""), offlineAvailable: ev.state === "complete",
  } : ep);
}

async function fetchLibraryRange(
  signal: AbortSignal,
  base: { view: string; feedId: string; query: string; status: string; sort: string; downloadedOnly: boolean },
  offset: number, targetCount: number,
) {
  const items: PodcastEpisodeDetail[] = [];
  let total = 0, cursor = offset, remaining = Math.max(PAGE_SIZE, targetCount);
  while (remaining > 0) {
    const chunk = Math.min(remaining, MAX_BACKEND_PAGE);
    const page = await callWithSignal(Service.podcastLibrary, signal, { ...base, limit: chunk, offset: cursor });
    if (signal.aborted) return null;
    total = page.total;
    items.push(...page.items);
    if (page.items.length < chunk || cursor + page.items.length >= page.total) break;
    cursor += page.items.length;
    remaining -= page.items.length;
  }
  return { items, total };
}

function applyUnsubscribe(feedId: string) {
  const before = usePodcast.getState();
  if (before.selectedFeedId === feedId) abortSlot("show");
  if (before.showSettingsFeedId === feedId) void before.openShowSettings(null);
  const removedFeed = before.feeds.find((f) => f.id === feedId);
  const removedURLs = collectMatchingURLs(before, (it) => it.localFeedId === feedId);
  if (removedFeed?.url) removedURLs.push(removedFeed.url);
  if (removedFeed?.aliasUrls) removedURLs.push(...removedFeed.aliasUrls);
  if (before.browseShowData?.feed.id === feedId) removedURLs.push(...browseShowUrlKeys(before));
  recordSubMutation("unsubscribe", feedId, removedURLs);
  const removedSet = new Set(expandPodcastUrlKeys(removedURLs));
  usePodcast.setState((s) => {
    const clearShow = s.selectedFeedId === feedId;
    const subscribedByUrlKey: Record<string, string> = {};
    for (const [k, v] of Object.entries(s.subscribedByUrlKey)) if (v !== feedId && !removedSet.has(k)) subscribedByUrlKey[k] = v;
    return {
      feeds: s.feeds.filter((f) => f.id !== feedId), subscribedByUrlKey,
      ...(clearShow ? { selectedFeedId: null, showEpisodes: [], showLoading: false, showLoadingMore: false, showTotal: 0 } : {}),
      ...(clearShow && s.selectionScope === "show" ? { selectedEpisodeIds: [], selectionScope: null } : {}),
      ...(s.libraryFeedId === feedId ? { libraryFeedId: "" } : {}),
      ...mapDiscoverState(s, (it) => (it.localFeedId === feedId ? { ...it, localFeedId: undefined } : it)),
      browseShowData: s.browseShowData?.feed.id === feedId
        ? { ...s.browseShowData, feed: { ...s.browseShowData.feed, id: "", subscribed: false } }
        : s.browseShowData,
    };
  });
}

const clearSelIfScope = (s: PodcastData, scope: "show" | "library") =>
  s.selectionScope === scope ? { selectedEpisodeIds: [] as string[], selectionScope: null } : {};
const countChartAvail = (s: Pick<PodcastData, "discoverItems">, hide: boolean) =>
  hide ? s.discoverItems.filter((it) => !it.localFeedId).length : s.discoverItems.length;

export const usePodcast = create<PodcastState>((set, get) => {
  const runDownloadOp = (fn: () => Promise<unknown>) => runOp(async () => { await fn(); void get().loadDownloads(); });

  const loadEpisodeList = async (scope: "show" | "library", mode: boolean | "preserve" = true) => {
    const s = get(), isShow = scope === "show";
    if (isShow && !s.selectedFeedId) return;
    const isNext = mode === false, preserve = mode === "preserve";
    const items = isShow ? s.showEpisodes : s.libraryItems;
    if (isNext && ((isShow ? s.showLoading || s.showLoadingMore : s.libraryLoading || s.libraryLoadingMore) || items.length >= (isShow ? s.showTotal : s.libraryTotal))) return;
    const ctrl = startAbort(scope);
    const loadPatch = (loading: boolean, more: boolean) => isShow ? { showLoading: loading, showLoadingMore: more } : { libraryLoading: loading, libraryLoadingMore: more };
    if (isNext) set(isShow ? { showLoadingMore: true } : { libraryLoadingMore: true });
    else if (!preserve) set(loadPatch(true, false));
    try {
      const result = await fetchLibraryRange(
        ctrl.signal,
        isShow
          ? { view: "all", feedId: s.selectedFeedId!, query: s.showQuery, status: s.showStatus, sort: s.showSort, downloadedOnly: s.showDownloadedOnly }
          : { view: s.libraryView, feedId: s.libraryFeedId, query: s.libraryQuery, status: s.libraryStatus, sort: s.librarySort, downloadedOnly: s.libraryDownloadedOnly },
        isNext ? items.length : 0,
        preserve ? Math.max(PAGE_SIZE, items.length) : PAGE_SIZE,
      );
      if (!result || ctrl.signal.aborted) return;
      set((st) => {
        const nextItems = isNext ? [...(isShow ? st.showEpisodes : st.libraryItems), ...result.items] : result.items;
        const visibleIds = new Set(nextItems.map((ep) => ep.id));
        const nextSel = st.selectionScope === scope ? st.selectedEpisodeIds.filter((id) => visibleIds.has(id)) : st.selectedEpisodeIds;
        return {
          ...(isShow ? { showEpisodes: nextItems, showTotal: result.total } : { libraryItems: nextItems, libraryTotal: result.total }),
          ...loadPatch(false, false),
          selectedEpisodeIds: nextSel, selectionScope: nextSel.length ? st.selectionScope : null,
        };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set(loadPatch(false, false));
      notifyError(e, () => loadEpisodeList(scope, mode));
    }
  };

  const runDiscover = async <T,>(
    resetPatch: Partial<PodcastData>,
    fetcher: (signal: AbortSignal) => Promise<T>,
    onResult: (res: T, cur: PodcastData, sync: <U extends UrlItem>(it: U) => U) => Partial<PodcastData>,
    onRetry: () => Promise<void>,
  ) => {
    const ctrl = startAbort("discover");
    clearDiscoverBrowse();
    const startSeq = subMutationSeq, startFeedsCommitSeq = feedsCommitSeq;
    const viewSeq = get().discoverViewSeq + 1;
    set({
      discoverItems: [], discoverSearch: null, discoverViewSeq: viewSeq, ...EMPTY_SCROLL,
      discoverLoading: true, discoverError: "", ...EMPTY_CHANNEL_AND_BROWSE, ...resetPatch,
    });
    try {
      const res = await fetcher(ctrl.signal);
      if (ctrl.signal.aborted) return;
      set((cur) => {
        const activeIds = feedsCommitSeq > startFeedsCommitSeq && appliedDiscoverSyncSeq > 0
          ? new Set(cur.feeds.filter((f) => f.subscribed).map((f) => f.id))
          : undefined;
        return { ...onResult(res, cur, (it) => replayAndReconcileItem(it, startSeq, startFeedsCommitSeq, cur, activeIds)), discoverLoading: false };
      });
    } catch (e) {
      if (ctrl.signal.aborted || isAbortError(e)) return;
      set({ discoverItems: [], discoverSearch: null, discoverLoading: false, discoverError: String(e) });
      notifyError(e, () => { if (aborts.get("discover") === ctrl && get().discoverViewSeq === viewSeq) return onRetry(); });
    }
  };

  const fetchBrowseShow = async (targetUrl: string, fallbackUrl: string, limit: number, isLoadAll: boolean) => {
    const ctrl = startAbort("browse"), seq = nextSeq("browse"), startSubSeq = subMutationSeq;
    const extraUrls = isLoadAll ? browseShowUrlKeys(get()) : [targetUrl, fallbackUrl];
    if (isLoadAll) set({ browseShowLoadingAll: true, browseShowError: "" });
    else set((s) => ({ ...EMPTY_BROWSE, browseShowUrl: targetUrl, browseShowFallbackUrl: fallbackUrl, browseShowLoading: true, browseShowSubscribing: isAnyUrlSubscribing(s.subscribingUrls, [targetUrl, fallbackUrl]) }));
    try {
      const data = await callWithSignal(Service.podcastBrowseShow, ctrl.signal, targetUrl, fallbackUrl, limit);
      if (!isSeq("browse", seq) || ctrl.signal.aborted) return;
      const synced = replaySubMutationsOnPreview(data, startSubSeq, extraUrls);
      set((s) => ({
        browseShowData: synced, ...(isLoadAll ? { browseShowLoadingAll: false } : { browseShowLoading: false }),
        browseShowSubscribing: isBrowseShowSubscribing({ ...s, browseShowData: synced }),
      }));
    } catch (e) {
      if (!isSeq("browse", seq) || ctrl.signal.aborted || isAbortError(e)) return;
      set(isLoadAll ? { browseShowLoadingAll: false, browseShowError: String(e) } : { browseShowLoading: false, browseShowError: String(e) });
      if (isLoadAll) notifyError(e, () => get().loadAllBrowseEpisodes());
    }
  };

  const loadEpisodeMeta = async <K extends "chapters" | "bookmarks">(
    kind: K, episodeId: string, fetcher: (id: string) => Promise<PodcastData[K]>,
  ) => {
    const seq = nextSeq(kind);
    const idKey = `${kind}EpisodeId` as `${K}EpisodeId`, loadKey = `${kind}Loading` as `${K}Loading`;
    set((s) => ({ [idKey]: episodeId, [loadKey]: true, [kind]: s[idKey] === episodeId ? s[kind] : [] }) as Partial<PodcastState>);
    try {
      const items = await fetcher(episodeId);
      if (isSeq(kind, seq) && get()[idKey] === episodeId) set({ [kind]: items, [loadKey]: false } as Partial<PodcastState>);
    } catch {
      if (isSeq(kind, seq) && get()[idKey] === episodeId) set({ [kind]: [], [loadKey]: false } as Partial<PodcastState>);
    }
  };

  return {
    ...INITIAL_STATE,

    initListeners: () => {
      if (listenersWired) return;
      listenersWired = true;
      events.podcastDownloadProgress.on((ev: DownloadProgressEvent) => {
        set((s) => {
          const downloads = patchEpisodeDownload(s.downloads, ev);
          const showEpisodes = patchEpisodeDownload(s.showEpisodes, ev);
          const libraryItems = patchEpisodeDownload(s.libraryItems, ev);
          const queue = patchEpisodeDownload(s.queue, ev);
          let downloadProgressById = s.downloadProgressById;
          if (ev.state === "downloading" || ev.state === "queued") {
            downloadProgressById = { ...s.downloadProgressById, [ev.episodeId]: ev };
          } else if (ev.episodeId in s.downloadProgressById) {
            downloadProgressById = { ...s.downloadProgressById };
            delete downloadProgressById[ev.episodeId];
          }
          if (downloads === s.downloads && showEpisodes === s.showEpisodes && libraryItems === s.libraryItems && queue === s.queue && downloadProgressById === s.downloadProgressById) return s;
          return { downloads, showEpisodes, libraryItems, queue, downloadProgressById };
        });
      });

      events.podcastBookmarksChanged.on(({ episodeId }) => { if (get().bookmarksEpisodeId === episodeId) void get().loadBookmarks(episodeId); });
      events.podcastUnsubscribed?.on(applyUnsubscribe);

      const settingsReads = new Map<string, symbol>();
      events.podcastShowSettingsChanged?.on(async (feedId) => {
        const s = get();
        if (s.selectedFeedId !== feedId && s.showSettingsFeedId !== feedId) return;
        const token = Symbol(), dialog = s.showSettingsFeedId === feedId ? nextSeq("showSettingsRead") : null;
        settingsReads.set(feedId, token);
        try {
          const cfg = await Service.podcastGetShowSettings(feedId);
          if (settingsReads.get(feedId) !== token) return;
          if (dialog !== null && isSeq("showSettingsRead", dialog) && get().showSettingsFeedId === feedId) set({ showSettings: cfg });
          if (get().selectedFeedId === feedId) {
            const sort: PodcastSortKey = cfg.sort === "oldest" || cfg.sort === "title" ? cfg.sort : "newest";
            if (sort !== get().showSort) get().setShowFilter({ showSort: sort });
          }
        } catch (e) { notifyError(e); } finally { if (settingsReads.get(feedId) === token) settingsReads.delete(feedId); }
      });

      events.podcastChanged.on((reason: string) => {
        const s = get();
        if (reason === "speech") { void s.refreshSpeechStatus(); return refreshStorageIfLoaded(s); }
        if (reason === "translation") { void s.refreshTranslateStatus(); return refreshStorageIfLoaded(s); }
        const isQ = reason === "queue" || reason === "queue_cleared", isFE = reason === "feeds" || reason === "episodes";
        if (reason === "queue_cleared") { queueClearGen++; storeHooks.onQueueCleared?.(); }
        if (isFE || reason === "settings") void s.loadFeeds({ syncDiscover: reason === "feeds" });
        if (s.selectedFeedId && (isFE || reason === "settings" || isQ || reason === "downloads")) void s.loadShowEpisodes("preserve");
        if (isFE || isQ || reason === "downloads") { void s.loadLibrary("preserve"); void s.loadQueue(); }
        if (reason === "downloads" || reason === "storage") void s.loadDownloads();
        if (reason === "downloads" || reason === "episodes" || reason === "storage" || isQ) refreshStorageIfLoaded(s);
      });

      events.podcastSubtitleCues?.on((ev: PodcastSubtitleCuesEvent) => {
        set((s) => {
          if (s.transcriptEpisodeId !== ev.episodeId) return s;
          if (ev.reset) {
            abortSlot("transcript"); nextSeq("transcript"); pendingIncremental = null;
            return { transcript: [...(ev.cues ?? [])], transcriptVersion: s.transcriptVersion + 1, transcriptSource: ev.source ?? "", transcriptComplete: Boolean(ev.complete), transcriptLoading: false, transcriptError: "" };
          }
          const incoming = ev.cues ?? [];
          if (pendingIncremental?.episodeId === ev.episodeId) {
            pendingIncremental.cues = mergeSortedCues(pendingIncremental.cues, incoming);
            if (ev.complete) pendingIncremental.complete = true;
          }
          return { transcript: mergeSortedCues(s.transcript, incoming), transcriptSource: ev.source || s.transcriptSource, transcriptComplete: Boolean(ev.complete), transcriptError: "" };
        });
      });

      events.podcastSubtitleState?.on((st: PodcastSubtitleState) => {
        let accepted = false;
        set((s) => {
          const nextJob = mergeSubtitleJob(s.subtitleJob, st);
          if (nextJob === s.subtitleJob && nextJob !== st) return s;
          accepted = true;
          const sameEp = s.transcriptEpisodeId === st.episodeId;
          return {
            subtitleJob: nextJob,
            transcriptError: st.status === "failed" && st.error && sameEp ? st.error : sameEp && st.status !== "idle" && st.status !== "failed" ? "" : s.transcriptError,
          };
        });
        if (accepted && st.status === "failed" && st.error) notifyError(st.error, undefined, "background");
      });

      events.speechTaskProgress?.on((progress: TaskProgress) => {
        if (mergeSpeechTask(get().speechTask, progress) !== progress) return;
        nextSeq("speechTask");
        set({ speechTask: progress });
        if (!progress.running && TERMINAL_STAGES.has(progress.stage ?? "")) { void get().refreshSpeechStatus(); refreshStorageIfLoaded(get()); }
      });

      events.podcastTranslationUpdate?.on((ev: PodcastTranslationUpdateEvent) => {
        set((s) => {
          if (s.transcriptEpisodeId && s.transcriptEpisodeId !== ev.episodeId) return s;
          const evGen = ev.generation ?? 0, evRev = ev.revision ?? 0;
          if ((evGen > 0 && s.translationGen > 0 && evGen < s.translationGen) || (evGen > 0 && evGen === s.translationGen && evRev > 0 && evRev < s.translationUpdateRev)) return s;
          const resetEntries = ev.reset || (evGen > 0 && evGen > s.translationGen);
          const sameTarget = !resetEntries && s.translationEpisodeId === ev.episodeId && (!ev.packId || s.translationPackId === ev.packId);
          return {
            translationEpisodeId: ev.episodeId,
            translationPackId: resetEntries ? (ev.packId ?? "") : ev.packId || s.translationPackId,
            translationGen: Math.max(s.translationGen, evGen),
            translationUpdateRev: evGen > s.translationGen ? evRev : Math.max(s.translationUpdateRev, evRev),
            translationEntries: sameTarget ? { ...s.translationEntries, ...(ev.entries ?? {}) } : { ...(ev.entries ?? {}) },
          };
        });
      });

      events.podcastTranslationState?.on((st: PodcastTranslationState) => set((s) => mergeTranslationJob(s, st) ?? s));

      events.translateTaskProgress?.on((progress: TranslateTaskProgress) => {
        set((s) => (s.translateTask && (progress.revision ?? 0) > 0 && (s.translateTask.revision ?? 0) > (progress.revision ?? 0) ? s : { translateTask: progress }));
        if (!progress.running && TERMINAL_STAGES.has(progress.stage ?? "")) {
          const st = get();
          void st.refreshTranslateStatus();
          refreshStorageIfLoaded(st);
          if (progress.stage === "done" && normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) !== "off" && st.transcriptEpisodeId && !st.transcriptEpisodeId.startsWith("ephemeral:") && st.transcript.length > 0) {
            void st.syncTranslation(st.transcriptEpisodeId, -1, { force: true });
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
          if (removed || mediaChanged) get().clearEpisodeTranscriptState(itemId);
        }
        void get().loadLocalAudio();
      });

      void Service.podcastGetTranslationState?.().then((st) => { if (st?.status && st.status !== "idle") set((s) => mergeTranslationJob(s, st) ?? s); }).catch(() => {});
      void Service.podcastGetSubtitleState?.().then((st) => { if (st?.status && st.status !== "idle") set((s) => ({ subtitleJob: mergeSubtitleJob(s.subtitleJob, st) })); }).catch(() => {});
    },

    loadFeeds: async (opts) => {
      const seq = nextSeq("feedsLoad"), startSeq = subMutationSeq;
      if (typeof opts === "object" && opts?.syncDiscover) pendingDiscoverSyncSeq = seq;
      set({ feedsLoading: true });
      try {
        const rawFeeds = await Service.podcastListFeeds("");
        if (!isSeq("feedsLoad", seq)) return;
        const latestKind = new Map<string, "subscribe" | "unsubscribe">();
        for (const m of subMutations) if (m.seq > startSeq) latestKind.set(m.feedId, m.kind);
        const feeds = latestKind.size ? rawFeeds.filter((f) => latestKind.get(f.id) !== "unsubscribe") : rawFeeds;
        const subscribedByUrlKey = buildSubscribedByUrlKey(feeds, startSeq);
        const activeFeedIds = new Set(feeds.filter((f) => f.subscribed).map((f) => f.id));
        const shouldSyncDiscover = pendingDiscoverSyncSeq > appliedDiscoverSyncSeq;
        set((s) => {
          if (!shouldSyncDiscover) {
            feedsCommitSeq++; feedsCommitMutationSeq = subMutationSeq;
            return { feeds, feedsLoading: false, feedsLoaded: true, subscribedByUrlKey };
          }
          appliedDiscoverSyncSeq = seq;
          const mutationStartSeq = subMutationSeq;
          const prevIds = new Set(s.feeds.filter((f) => f.subscribed).map((f) => f.id));
          for (const f of feeds) {
            if (!f.subscribed) continue;
            const urls = [f.url, ...(f.aliasUrls ?? [])].filter(Boolean);
            if (!prevIds.has(f.id) || expandPodcastUrlKeys(urls).some((k) => s.subscribedByUrlKey[k] !== f.id)) recordSubMutation("subscribe", f.id, urls);
          }
          for (const p of s.feeds) if (p.subscribed && !activeFeedIds.has(p.id)) recordSubMutation("unsubscribe", p.id, [p.url, ...(p.aliasUrls ?? [])]);
          const knownIds = new Set<string>();
          visitDiscoverItems(s, (it) => { if (it.localFeedId) knownIds.add(it.localFeedId); });
          if (s.browseShowData?.feed.subscribed && s.browseShowData.feed.id) knownIds.add(s.browseShowData.feed.id);
          for (const id of knownIds) if (!activeFeedIds.has(id)) recordSubMutation("unsubscribe", id, []);
          feedsCommitSeq++; feedsCommitMutationSeq = subMutationSeq;
          const compiled = compileSubMutations(mutationStartSeq);
          return {
            feeds, feedsLoading: false, feedsLoaded: true, subscribedByUrlKey,
            ...(compiled ? mapDiscoverState(s, (it) => applyCompiledSubMutations(it, compiled)) : {}),
            browseShowData: s.browseShowData ? replaySubMutationsOnPreview(s.browseShowData, mutationStartSeq, [s.browseShowUrl, s.browseShowFallbackUrl]) : null,
          };
        });
      } catch (e) {
        if (!isSeq("feedsLoad", seq)) return;
        set({ feedsLoading: false });
        notifyError(e, () => get().loadFeeds(opts));
      }
    },

    setFeedsQuery: (feedsQuery) => set({ feedsQuery }),

    openShow: async (feedId) => {
      if (!feedId) return set((s) => ({ selectedFeedId: null, showEpisodes: [], showTotal: 0, ...clearSelIfScope(s, "show") }));
      const feed = get().feeds.find((f) => f.id === feedId);
      set({
        selectedFeedId: feedId, showQuery: "", showStatus: "all",
        showSort: feed?.sort === "oldest" || feed?.sort === "title" ? feed.sort : "newest",
        showDownloadedOnly: false, selectedEpisodeIds: [], selectionScope: null,
      });
      await loadEpisodeList("show", true);
    },

    loadShowEpisodes: (mode = true) => loadEpisodeList("show", mode),
    setShowFilter: (patch) => { set((s) => ({ ...patch, ...clearSelIfScope(s, "show") })); void loadEpisodeList("show", true); },

    refreshFeeds: async (feedId = "") => {
      set({ refreshingFeeds: true });
      try {
        const results = await Service.podcastRefresh(feedId);
        set({ refreshingFeeds: false });
        await get().loadFeeds();
        if (get().selectedFeedId) void loadEpisodeList("show", "preserve");
        void loadEpisodeList("library", "preserve");
        return results;
      } catch (e) {
        set({ refreshingFeeds: false });
        notifyError(e, () => get().refreshFeeds(feedId));
        return [];
      }
    },

    unsubscribeFeed: (feedId) => runOp(async () => {
      await Service.podcastUnsubscribe(feedId);
      applyUnsubscribe(feedId);
      await get().loadFeeds();
      void loadEpisodeList("library", true);
    }, { retry: () => get().unsubscribeFeed(feedId) }),

    openShowSettings: async (feedId) => {
      nextSeq("showSettings");
      const seq = nextSeq("showSettingsRead");
      if (!feedId) return set({ showSettingsFeedId: null, showSettings: null });
      set({ showSettingsFeedId: feedId, showSettings: null });
      try {
        const cfg = await Service.podcastGetShowSettings(feedId);
        if (isSeq("showSettingsRead", seq)) set({ showSettings: cfg });
      } catch (e) {
        if (isSeq("showSettingsRead", seq)) { set({ showSettingsFeedId: null, showSettings: null }); notifyError(e); }
      }
    },

    saveShowSettings: async (feedId, cfg) => {
      const seq = getSeq("showSettings");
      try {
        await Service.podcastPatchShowSettings(feedId, cfg);
        if (isSeq("showSettings", seq)) { nextSeq("showSettings"); set({ showSettings: null, showSettingsFeedId: null }); }
      } catch (e) { notifyError(e); throw e; }
    },

    setLibraryView: (libraryView) => { set((s) => ({ libraryView, ...clearSelIfScope(s, "library") })); void loadEpisodeList("library", true); },
    setLibraryFilter: (patch) => { set((s) => ({ ...patch, ...clearSelIfScope(s, "library") })); void loadEpisodeList("library", true); },
    loadLibrary: (mode = true) => loadEpisodeList("library", mode),

    toggleEpisodeSelected: (id, scope) => set((s) => {
      const target = scope ?? s.selectionScope ?? "library";
      const base = s.selectionScope === target ? s.selectedEpisodeIds : [];
      const next = base.includes(id) ? base.filter((x) => x !== id) : [...base, id];
      return { selectedEpisodeIds: next, selectionScope: next.length ? target : null };
    }),
    clearSelectedEpisodes: (scope) => set((s) => (scope && s.selectionScope !== scope ? s : { selectedEpisodeIds: [], selectionScope: null })),

    markEpisodes: async (ids, played) => {
      if (!ids.length) return;
      await runOp(async () => {
        await Service.podcastMarkEpisodes(ids, played);
        set({ selectedEpisodeIds: [], selectionScope: null });
        if (get().selectedFeedId) void loadEpisodeList("show", "preserve");
        void loadEpisodeList("library", "preserve");
        void get().loadFeeds();
      }, { retry: () => get().markEpisodes(ids, played) });
    },

    toggleSaveEpisode: (ep) => runOp(async () => {
      const nextSaved = !ep.saved;
      await Service.podcastSaveEpisode(ep.id, nextSaved);
      storeHooks.onEpisodeSaved?.(ep.id, nextSaved);
      if (get().selectedFeedId) void loadEpisodeList("show", "preserve");
      void loadEpisodeList("library", "preserve");
      void get().loadQueue();
    }, { retry: () => get().toggleSaveEpisode(ep) }),

    dismissInbox: (episodeId) => runOp(async () => {
      await Service.podcastDismissInbox(episodeId);
      set((s) => ({
        libraryItems: s.libraryView === "inbox" ? s.libraryItems.filter((ep) => ep.id !== episodeId) : s.libraryItems,
        libraryTotal: s.libraryView === "inbox" ? Math.max(0, s.libraryTotal - 1) : s.libraryTotal,
        selectedEpisodeIds: s.selectedEpisodeIds.filter((id) => id !== episodeId),
      }));
    }, { retry: () => get().dismissInbox(episodeId) }),

    loadCategories: async () => {
      if (get().categories.length) return;
      try { set({ categories: await Service.podcastCategories() }); } catch { /* static */ }
    },

    loadCharts: async (opts) => {
      const s = get(), country = opts?.country ?? s.discoverCountry, category = opts?.category ?? s.discoverCategory, random = opts?.random ?? false;
      await runDiscover(
        { discoverCountry: country, discoverCategory: category, discoverMode: random ? "random" : "charts", discoverChartVisibleCount: random ? PODCAST_RANDOM_BATCH_SIZE : PODCAST_CHART_BATCH_SIZE },
        (sig) => callWithSignal(Service.podcastCharts, sig, country, category, PODCAST_CHART_LIMIT, random),
        (res, _cur, sync) => ({ discoverItems: mapList(res.items, sync) }),
        () => get().loadCharts({ country, category, random }),
      );
    },

    loadMoreDiscoverCharts: (step) => set((s) => {
      if (s.discoverMode === "search") return s;
      const avail = countChartAvail(s, s.discoverChartHideSubscribed);
      if (s.discoverChartVisibleCount >= avail) return s;
      const batch = step ?? (s.discoverMode === "random" ? PODCAST_RANDOM_BATCH_SIZE : PODCAST_CHART_BATCH_SIZE);
      return { discoverChartVisibleCount: Math.min(avail, s.discoverChartVisibleCount + Math.max(1, batch)) };
    }),

    ensureDiscoverChartVisible: (minCount) => set((s) => {
      if (s.discoverMode === "search") return s;
      const target = Math.min(countChartAvail(s, s.discoverChartHideSubscribed), Math.max(s.discoverChartVisibleCount, minCount));
      return target <= s.discoverChartVisibleCount ? s : { discoverChartVisibleCount: target };
    }),

    setDiscoverChartHideSubscribed: (hide) => set((s) => {
      const batch = s.discoverMode === "random" ? PODCAST_RANDOM_BATCH_SIZE : PODCAST_CHART_BATCH_SIZE;
      const avail = countChartAvail(s, hide);
      return { discoverChartHideSubscribed: hide, discoverChartVisibleCount: Math.max(batch, Math.min(Math.max(avail, batch), s.discoverChartVisibleCount)) };
    }),

    saveDiscoverChartScroll: ({ viewSeq, scrollTop, anchorId = "", containerWidth = 0, focusAnchor = false }) => set((s) => {
      if (s.discoverViewSeq !== viewSeq || s.discoverMode === "search") return s;
      const top = Math.max(0, scrollTop), focus = Boolean(focusAnchor && anchorId);
      if (s.discoverChartScrollViewSeq === viewSeq && s.discoverChartScrollTop === top && s.discoverChartAnchorId === anchorId && s.discoverChartAnchorWidth === containerWidth && s.discoverChartFocusAnchor === focus) return s;
      return { discoverChartScrollViewSeq: viewSeq, discoverChartScrollTop: top, discoverChartAnchorId: anchorId, discoverChartAnchorWidth: containerWidth, discoverChartFocusAnchor: focus };
    }),

    clearDiscoverChartFocusAnchor: () => set((s) => (s.discoverChartFocusAnchor ? { discoverChartFocusAnchor: false } : s)),

    searchDirectory: async (query, country) => {
      const trimmed = query.trim();
      if (!trimmed) { set({ discoverQuery: "", discoverSearch: null }); return get().loadCharts({ country, random: false }); }
      const cc = country ?? get().discoverCountry;
      await runDiscover(
        { discoverCountry: cc, discoverQuery: trimmed, discoverMode: "search" },
        (sig) => callWithSignal(Service.podcastSearchGrouped, sig, trimmed, cc, 25),
        (res, _cur, sync) => { const synced = mapDiscoverSearch(res, sync) ?? res; return { discoverSearch: synced, discoverItems: synced.shows }; },
        () => get().searchDirectory(trimmed, cc),
      );
    },

    openChannel: async (channel) => {
      clearDiscoverBrowse();
      if (!channel) return set(EMPTY_CHANNEL_AND_BROWSE);
      const startSeq = subMutationSeq, cur = get();
      const initialShows = cur.activeChannel?.id === channel.id && cur.activeChannelShows.length ? cur.activeChannelShows : (channel.shows ?? []);
      set({ activeChannel: channel, activeChannelShows: initialShows, activeChannelLoading: Boolean(channel.artistId), activeChannelError: "", ...EMPTY_BROWSE });
      if (!channel.artistId) return;
      const ctrl = startAbort("channel");
      try {
        const shows = await callWithSignal(Service.podcastChannelShows, ctrl.signal, channel.artistId, get().discoverSearch?.country || get().discoverCountry, 50);
        if (ctrl.signal.aborted) return;
        set((st) => {
          const merged = mergeChannelShows(st.activeChannelShows, shows);
          const compiled = compileSubMutations(startSeq);
          return { activeChannelShows: compiled ? mapList(merged, (it) => applyCompiledSubMutations(it, compiled)) : merged, activeChannelLoading: false };
        });
      } catch (e) {
        if (!ctrl.signal.aborted && !isAbortError(e)) set({ activeChannelLoading: false, activeChannelError: String(e) });
      }
    },

    setDiscoverCountry: (discoverCountry) => {
      set({ discoverCountry });
      const s = get();
      if (s.discoverMode === "search" && s.discoverQuery.trim()) void s.searchDirectory(s.discoverQuery, discoverCountry);
      else void s.loadCharts({ country: discoverCountry, random: s.discoverMode === "random" });
    },

    openBrowseShow: async (rawURL, fallbackURL = "") => {
      abortSlot("browse");
      if (!rawURL?.trim()) { nextSeq("browse"); return set(EMPTY_BROWSE); }
      await fetchBrowseShow(rawURL.trim(), fallbackURL.trim(), 50, false);
    },

    loadAllBrowseEpisodes: async () => {
      const s = get(), target = s.browseShowData?.subscriptionUrl || s.browseShowData?.feed.url || s.browseShowUrl;
      if (target && !s.browseShowLoading && !s.browseShowLoadingAll) await fetchBrowseShow(target, s.browseShowFallbackUrl, 0, true);
    },

    subscribeBrowseShow: async () => {
      const s = get();
      if (s.browseShowData?.candidateUrls?.length) return null;
      const target = s.browseShowData?.subscriptionUrl || s.browseShowData?.feed.url || s.browseShowUrl;
      if (!target || s.browseShowSubscribing || isBrowseShowSubscribing(s)) return null;
      set({ browseShowError: "" });
      return get().subscribeShowByUrl(target, s.browseShowFallbackUrl || (s.browseShowUrl !== target ? s.browseShowUrl : ""));
    },

    subscribeShowByUrl: async (rawURL, fallbackURL = "", seedMeta) => {
      const trimmed = rawURL.trim(), trimmedFallback = fallbackURL.trim();
      if (!trimmed) return null;
      const before = get();
      const seedURLs = [trimmed, trimmedFallback].filter(Boolean);
      const matched = collectMatchingURLs(before, (it) => matchesUrlKeySet(it, new Set(expandPodcastUrlKeys(seedURLs))));
      const browseKeys = before.browseShowUrl && anyUrlKeyOverlap(browseShowUrlKeys(before), [...seedURLs, ...matched]) ? browseShowUrlKeys(before) : [];
      const lockKeys = expandPodcastUrlKeys([...seedURLs, ...matched, ...browseKeys]);
      if (lockKeys.some((k) => Boolean(before.subscribingUrls[k]))) return null;

      const inferred = findSeedMetadata(before, [...seedURLs, ...matched, ...browseKeys]);
      const seed: PodcastSubscribeSeed = {
        url: trimmed, fallbackUrl: trimmedFallback || undefined,
        title: seedMeta?.title || inferred.title, author: seedMeta?.author || inferred.author,
        image: seedMeta?.image || inferred.image, website: seedMeta?.website || inferred.website,
        description: seedMeta?.description || inferred.description,
      };
      for (const k of lockKeys) subscribingRefCounts.set(k, (subscribingRefCounts.get(k) ?? 0) + 1);
      set((s) => {
        const subscribingUrls = { ...s.subscribingUrls };
        for (const k of lockKeys) subscribingUrls[k] = true;
        return { subscribingUrls, browseShowSubscribing: isBrowseShowSubscribing({ ...s, subscribingUrls }) };
      });
      try {
        let feed: PodcastFeed;
        if (typeof Service.podcastSubscribeWithSeed === "function") feed = await Service.podcastSubscribeWithSeed(seed);
        else if (trimmedFallback && typeof Service.podcastSubscribeWithFallback === "function") feed = await Service.podcastSubscribeWithFallback(trimmed, trimmedFallback);
        else {
          try { feed = await Service.podcastSubscribe(trimmed); }
          catch (err) { if (trimmedFallback && trimmedFallback !== trimmed) feed = await Service.podcastSubscribe(trimmedFallback); else throw err; }
        }
        commitSubscribedFeed(feed.id, [trimmed, trimmedFallback, feed.url, ...(feed.aliasUrls ?? []), ...lockKeys].filter(Boolean), set, get);
        await get().loadFeeds();
        return feed;
      } catch (e) { notifyError(e); return null; } finally {
        set((s) => {
          const subscribingUrls = { ...s.subscribingUrls };
          for (const k of lockKeys) {
            const rem = (subscribingRefCounts.get(k) ?? 1) - 1;
            if (rem <= 0) { subscribingRefCounts.delete(k); delete subscribingUrls[k]; } else subscribingRefCounts.set(k, rem);
          }
          return { subscribingUrls, browseShowSubscribing: isBrowseShowSubscribing({ ...s, subscribingUrls }) };
        });
      }
    },

    setDiscoverQuery: (discoverQuery) => set({ discoverQuery }),

    openPreview: async (rawURL) => {
      const ctrl = startAbort("preview"), seq = nextSeq("preview");
      set({ previewOpen: true, previewLoading: true, previewSubscribing: false, previewError: "", previewData: null });
      try {
        const previewData = await callWithSignal(Service.podcastPreview, ctrl.signal, rawURL);
        if (isSeq("preview", seq) && !ctrl.signal.aborted) set({ previewData, previewLoading: false });
      } catch (e) {
        if (isSeq("preview", seq) && !ctrl.signal.aborted && !isAbortError(e)) set({ previewLoading: false, previewError: String(e) });
      }
    },

    closePreview: () => {
      nextSeq("preview"); abortSlot("preview");
      set({ previewOpen: false, previewLoading: false, previewSubscribing: false, previewError: "", previewData: null });
    },

    confirmSubscribe: async (rawURL) => {
      const seq = getSeq("preview"), previewFeed = get().previewData?.feed;
      set({ previewSubscribing: true, previewError: "" });
      try {
        const feed = typeof Service.podcastSubscribeWithSeed === "function"
          ? await Service.podcastSubscribeWithSeed({ url: rawURL, ...(previewFeed ? feedToSeed(previewFeed) : {}) })
          : await Service.podcastSubscribe(rawURL);
        let navSeq: number | null = null;
        if (isSeq("preview", seq)) {
          navSeq = nextSeq("preview"); abortSlot("preview");
          set({ previewSubscribing: false, previewOpen: false, previewData: null });
        }
        commitSubscribedFeed(feed.id, [rawURL, feed.url, ...(feed.aliasUrls ?? [])].filter(Boolean), set, get, false);
        await get().loadFeeds();
        return navSeq !== null && isSeq("preview", navSeq) ? feed : null;
      } catch (e) {
        if (isSeq("preview", seq)) set({ previewSubscribing: false, previewError: String(e) });
        else notifyError(e);
        return null;
      }
    },

    loadQueue: async () => {
      const seq = nextSeq("queue");
      set({ queueLoading: true });
      try {
        const queue = await Service.podcastListQueue();
        if (isSeq("queue", seq)) set({ queue, queueLoading: false });
      } catch (e) {
        if (isSeq("queue", seq)) { set({ queueLoading: false }); notifyError(e, () => get().loadQueue()); }
      }
    },

    mutateQueueStrict: async (action, episodeId, opts) => {
      if (action === "clear") {
        const seq = nextSeq("queue");
        try { await Service.podcastQueueClear(); } catch (err) { if (isSeq("queue", seq)) set({ queueLoading: false }); throw err; }
        queueClearGen++;
        if (isSeq("queue", seq)) { storeHooks.onQueueCleared?.(); set({ queue: [], queueLoading: false }); }
        return;
      }
      if (action === "add") await Service.podcastQueueAdd(episodeId);
      else if (action === "play_next") {
        const afterId = opts?.afterEpisodeId ?? "", gen = queueClearGen;
        await Service.podcastQueueNext(episodeId, afterId);
        if (gen === queueClearGen) storeHooks.onQueueNext?.(episodeId, afterId);
      } else if (action === "remove") {
        await Service.podcastQueueRemove(episodeId);
        storeHooks.onQueueRemoved?.(episodeId);
      } else if (action === "move") {
        await Service.podcastQueueMove(episodeId, opts?.toIndex ?? 0);
      }
      await get().loadQueue();
    },

    queueAdd: (id) => runOp(() => get().mutateQueueStrict("add", id)),
    queueNext: (id, afterEpisodeId = "") => runOp(() => get().mutateQueueStrict("play_next", id, { afterEpisodeId })),
    queueRemove: (id) => runOp(() => get().mutateQueueStrict("remove", id)),
    queueMove: (id, toIndex) => runOp(() => get().mutateQueueStrict("move", id, { toIndex })),
    queueClear: () => runOp(() => get().mutateQueueStrict("clear", "")),

    loadDownloads: async () => {
      const seq = nextSeq("downloads");
      set({ downloadsLoading: true });
      try {
        const [downloads, downloadStats] = await Promise.all([Service.podcastListDownloads(), Service.podcastDownloadStats().catch(() => null)]);
        if (!isSeq("downloads", seq)) return;
        set((s) => {
          const activeIds = new Set(downloads.filter((d) => d.downloadState === "downloading" || d.downloadState === "queued").map((d) => d.id));
          let downloadProgressById = s.downloadProgressById;
          for (const id of Object.keys(s.downloadProgressById)) {
            if (!activeIds.has(id)) {
              if (downloadProgressById === s.downloadProgressById) downloadProgressById = { ...s.downloadProgressById };
              delete downloadProgressById[id];
            }
          }
          return { downloads, downloadStats, downloadsLoading: false, downloadProgressById };
        });
      } catch (e) {
        if (isSeq("downloads", seq)) { set({ downloadsLoading: false }); notifyError(e, () => get().loadDownloads()); }
      }
    },

    loadStorageSummary: (opts = {}) => {
      if (typeof Service.storageGetSummary !== "function") return Promise.resolve();
      if (storageInFlight) { if (opts.force) storageFollowUp = true; return storageInFlight; }
      const p = (async () => {
        do {
          storageFollowUp = false;
          const seq = nextSeq("storage");
          set({ storageLoading: true });
          try {
            const storageSummary = await Service.storageGetSummary();
            if (isSeq("storage", seq)) set({ storageSummary, storageLoading: storageFollowUp });
          } catch (e) {
            if (isSeq("storage", seq)) { set({ storageLoading: storageFollowUp }); notifyError(e, () => get().loadStorageSummary({ force: true })); }
          }
        } while (storageFollowUp);
      })().finally(() => { if (storageInFlight === p) storageInFlight = null; });
      return (storageInFlight = p);
    },

    cleanupStorage: async (rule) => {
      if (typeof Service.storageCleanup !== "function") return null;
      set({ storageCleanupBusy: rule });
      try {
        const res = await Service.storageCleanup(rule);
        await Promise.all([get().loadStorageSummary({ force: true }), get().loadDownloads()]);
        return res;
      } catch (e) { notifyError(e); return null; } finally { set({ storageCleanupBusy: "" }); }
    },

    downloadEnqueue: (id) => runDownloadOp(() => Service.podcastDownloadEnqueue(id)),
    downloadPause: (id) => runDownloadOp(() => Service.podcastDownloadPause(id)),
    downloadResume: (id) => runDownloadOp(() => Service.podcastDownloadResume(id)),
    downloadCancel: (id) => runDownloadOp(() => Service.podcastDownloadCancel(id)),
    downloadRemove: (id) => runDownloadOp(() => Service.podcastDownloadRemove(id)),

    loadChapters: (id) => loadEpisodeMeta("chapters", id, Service.podcastChapters),
    loadBookmarks: (id) => loadEpisodeMeta("bookmarks", id, Service.podcastListBookmarks),

    addBookmark: (episodeId, positionMs, note) => runOp(async () => {
      await Service.podcastAddBookmark(episodeId, Math.round(positionMs), note);
      if (!listenersWired && get().bookmarksEpisodeId === episodeId) await get().loadBookmarks(episodeId);
    }),
    editBookmark: (bookmarkId, note) => {
      const epId = get().bookmarksEpisodeId;
      return runOp(async () => {
        await Service.podcastEditBookmark(bookmarkId, note);
        if (!listenersWired && epId && get().bookmarksEpisodeId === epId) await get().loadBookmarks(epId);
      });
    },
    deleteBookmark: (bookmarkId) => runOp(async () => {
      await Service.podcastDeleteBookmark(bookmarkId);
      if (!listenersWired) set((s) => ({ bookmarks: s.bookmarks.filter((b) => b.id !== bookmarkId) }));
    }),

    loadTranscript: async (episodeId, opts) => {
      const ctrl = startAbort("transcript"), seq = nextSeq("transcript");
      pendingIncremental = { seq, episodeId, cues: [], complete: false };
      set((s) => ({
        ...(s.transcriptEpisodeId === episodeId ? {} : EMPTY_TRANSCRIPT),
        transcriptEpisodeId: episodeId, transcriptLoading: true, transcriptError: "",
      }));
      try {
        const detailedLoader = opts?.preferFeed && typeof Service.podcastLoadFeedTranscript === "function"
          ? Service.podcastLoadFeedTranscript
          : typeof Service.podcastLoadTranscriptDetailed === "function" ? Service.podcastLoadTranscriptDetailed : null;
        const snap = detailedLoader
          ? await callWithSignal(detailedLoader, ctrl.signal, episodeId)
          : await callWithSignal(Service.podcastLoadTranscript, ctrl.signal, episodeId).then((cues) => ({
              cues, source: cues.length ? "feed" : "", complete: cues.length > 0, job: null as PodcastSubtitleState | null,
            }));
        if (ctrl.signal.aborted || !isSeq("transcript", seq) || get().transcriptEpisodeId !== episodeId) return;
        const inc = pendingIncremental?.seq === seq ? pendingIncremental : null;
        pendingIncremental = null;
        const extras = inc?.cues ?? [], baseCues = snap.cues ?? [];
        const mergedCues = extras.length ? mergeSortedCues(baseCues, extras) : baseCues;
        set((s) => ({
          transcript: mergedCues,
          transcriptVersion: detailedLoader ? s.transcriptVersion + 1 : s.transcriptVersion,
          transcriptSource: snap.source ?? "",
          transcriptComplete: Boolean(inc?.complete || (snap.complete && !extras.length)),
          transcriptLoading: false, transcriptError: "",
          ...(detailedLoader ? { subtitleJob: mergeSubtitleJob(s.subtitleJob, snap.job ?? null) } : {}),
        }));
        if (detailedLoader) {
          if (mergedCues.length && normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) !== "off") void get().syncTranslation(episodeId, -1);
          else void get().loadTranslations(episodeId);
        }
      } catch (e) {
        if (ctrl.signal.aborted || isAbortError(e)) return;
        if (isSeq("transcript", seq) && get().transcriptEpisodeId === episodeId) {
          pendingIncremental = null;
          set((s) => {
            const jobActive = s.subtitleJob?.episodeId === episodeId && (s.subtitleJob.status === "loading" || s.subtitleJob.status === "generating");
            return { transcriptLoading: false, transcriptError: jobActive ? s.transcriptError : String(e) };
          });
        }
      } finally {
        if (aborts.get("transcript") === ctrl) aborts.delete("transcript");
        if (pendingIncremental?.seq === seq) pendingIncremental = null;
      }
    },

    importTranscriptDialog: (episodeId) => runOp(async () => {
      const cues = await Service.podcastImportTranscriptDialog(episodeId);
      if (!cues?.length || get().transcriptEpisodeId !== episodeId) return;
      abortSlot("transcript"); pendingIncremental = null; nextSeq("transcript");
      set((s) => ({ transcript: cues, transcriptVersion: s.transcriptVersion + 1, transcriptSource: "import", transcriptComplete: true, transcriptLoading: false, transcriptError: "" }));
      if (normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) !== "off") void get().syncTranslation(episodeId, -1, { force: true });
    }),

    exportTranscriptDialog: (id) => runOp(() => Service.podcastExportTranscriptDialog(id), { fallback: "" }),
    exportTranscriptWithModeDialog: (id, mode, dir = "") => runOp(() => Service.podcastExportTranscriptWithModeDialog(id, mode, dir), { fallback: "" }),

    startTranscription: async (episodeId, startPositionMs = 0) => {
      const seqAtStart = getSeq("transcript");
      set((s) => ({
        transcriptEpisodeId: s.transcriptEpisodeId || episodeId,
        transcriptError: s.transcriptEpisodeId === episodeId || !s.transcriptEpisodeId ? "" : s.transcriptError,
      }));
      try {
        const st = await Service.podcastStartTranscription(episodeId, Math.max(0, Math.round(startPositionMs)));
        set((s) => {
          const nextJob = mergeSubtitleJob(s.subtitleJob, st);
          const same = nextJob === st || (s.subtitleJob !== null && (st.revision ?? 0) > 0 && s.subtitleJob.revision === st.revision && s.subtitleJob.status === st.status && s.subtitleJob.episodeId === st.episodeId);
          if (!same) return s;
          const viewing = s.transcriptEpisodeId === episodeId;
          const abortStale = viewing && s.transcriptLoading && (isSeq("transcript", seqAtStart) || st.status === "loading" || st.status === "generating");
          if (abortStale) { abortSlot("transcript"); pendingIncremental = null; nextSeq("transcript"); }
          return { subtitleJob: nextJob, transcriptLoading: abortStale ? false : s.transcriptLoading, transcriptError: viewing && nextJob === st ? "" : s.transcriptError };
        });
        return true;
      } catch (e) {
        if (get().transcriptEpisodeId === episodeId) set({ transcriptError: String(e) });
        notifyError(e);
        return false;
      }
    },

    cancelTranscription: (episodeId = "") => runOp(() => Service.podcastCancelTranscription(episodeId)),

    followSubtitlePosition: (episodeId, positionMs) => {
      const { subtitleJob: asr, translationJob: tr } = get();
      if ((asr?.episodeId === episodeId && (asr.status === "loading" || asr.status === "generating")) || (tr?.episodeId === episodeId && (tr.status === "loading" || tr.status === "translating"))) {
        void Service.podcastSubtitleFollow?.(episodeId, Math.max(0, Math.round(positionMs))).catch(() => {});
      }
    },

    loadTranslations: async (episodeId, directionOverride = "") => {
      if (!episodeId || typeof Service.podcastLoadTranslationSnapshot !== "function") return;
      const reqSeq = nextSeq("translation");
      try {
        const snap = await Service.podcastLoadTranslationSnapshot(episodeId, directionOverride);
        if (!isSeq("translation", reqSeq) || (get().transcriptEpisodeId && get().transcriptEpisodeId !== episodeId)) return;
        set((s) => {
          const snapGen = snap.generation ?? snap.job?.generation ?? 0;
          if (snapGen > 0 && s.translationGen > 0 && snapGen < s.translationGen) return s;
          return {
            translationEpisodeId: snap.episodeId || episodeId, translationPackId: snap.packId ?? "",
            translationGen: Math.max(s.translationGen, snapGen),
            translationUpdateRev: snapGen > s.translationGen ? 0 : s.translationUpdateRev,
            translationEntries: { ...(snap.entries ?? {}) }, translationJob: snap.job ?? s.translationJob,
          };
        });
      } catch { /* fall back to original */ }
    },

    startTranslation: async (episodeId, positionMs = -1, directionOverride = "") => {
      if (!episodeId || episodeId.startsWith("ephemeral:") || typeof Service.podcastStartTranslation !== "function") return;
      const reqSeq = nextSeq("translation");
      try {
        const st = await Service.podcastStartTranslation(episodeId, Math.round(positionMs), directionOverride);
        if (!isSeq("translation", reqSeq) || normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode) === "off" || (get().transcriptEpisodeId && get().transcriptEpisodeId !== episodeId)) return;
        set((s) => mergeTranslationJob(s, st) ?? s);
      } catch (e) {
        if (isSeq("translation", reqSeq)) lastTranslationSyncKey = "";
        if (!String(e).includes("context canceled")) notifyError(e);
      }
    },

    syncTranslation: async (episodeId, positionMs = -1, opts) => {
      const mode = normalizeTranslationMode(useSettings.getState().value.subtitleTranslationMode);
      const direction = useSettings.getState().value.subtitleTranslationDirection || "auto";
      if (!episodeId || episodeId.startsWith("ephemeral:")) { lastTranslationSyncKey = ""; return get().cancelTranslation(""); }
      if (mode === "off") {
        lastTranslationSyncKey = "";
        const job = get().translationJob;
        if (job?.episodeId === episodeId && (job.status === "loading" || job.status === "translating")) await get().cancelTranslation(episodeId);
        return;
      }
      const st = get();
      const hasCues = st.transcriptEpisodeId === episodeId && st.transcript.length > 0;
      const asrActive = st.subtitleJob?.episodeId === episodeId && (st.subtitleJob.status === "loading" || st.subtitleJob.status === "generating");
      if (!hasCues && !asrActive) return;
      const syncKey = `${episodeId}|${mode}|${direction}|${st.transcriptVersion}`;
      const job = st.translationJob;
      const healthy = job?.episodeId === episodeId && (job.status === "loading" || job.status === "translating" || job.status === "done");
      if (!opts?.force && lastTranslationSyncKey === syncKey && (healthy || !job)) return;
      lastTranslationSyncKey = syncKey;
      await get().startTranslation(episodeId, positionMs, direction);
    },

    cancelTranslation: async (episodeId = "") => { nextSeq("translation"); lastTranslationSyncKey = ""; await Service.podcastCancelTranslation?.(episodeId).catch(() => {}); },

    clearEpisodeTranscriptState: (onlyId) => {
      const s = get();
      const mTr = !onlyId || s.transcriptEpisodeId === onlyId;
      const mTl = !onlyId || s.translationEpisodeId === onlyId || s.translationJob?.episodeId === onlyId;
      if (!mTr && !mTl && (!onlyId || (s.subtitleJob?.episodeId !== onlyId && s.bookmarksEpisodeId !== onlyId && s.chaptersEpisodeId !== onlyId))) return;
      if (mTr) { abortSlot("transcript"); pendingIncremental = null; nextSeq("transcript"); }
      if (mTl) { nextSeq("translation"); lastTranslationSyncKey = ""; }
      set((cur) => ({
        ...(!onlyId || cur.transcriptEpisodeId === onlyId ? { ...EMPTY_TRANSCRIPT, transcriptVersion: cur.transcriptVersion + 1 } : {}),
        ...(onlyId && cur.subtitleJob?.episodeId === onlyId ? { subtitleJob: null } : {}),
        ...(!onlyId || cur.translationEpisodeId === onlyId ? EMPTY_TRANSLATION : {}),
        ...(!onlyId || cur.translationJob?.episodeId === onlyId ? { translationJob: null } : {}),
        ...(onlyId && cur.bookmarksEpisodeId === onlyId ? { bookmarksEpisodeId: "", bookmarks: [] } : {}),
        ...(onlyId && cur.chaptersEpisodeId === onlyId ? { chaptersEpisodeId: "", chapters: [] } : {}),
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
        set((s) => ({ translateDoctor: doc ?? s.translateDoctor, translateModels: models ?? s.translateModels, translateTask: task ?? s.translateTask, translateDoctorLoading: false }));
      } catch { set({ translateDoctorLoading: false }); }
    },

    installTranslateModel: (id) => runBoolOp(() => Service.translateInstallModel(id), true, () => get().refreshTranslateStatus()),
    verifyTranslateModel: (id) => runBoolOp(() => Service.translateVerifyModel(id)),
    removeTranslateModel: (id) => runBoolOp(() => Service.translateRemoveModel(id), false, () => get().refreshTranslateStatus()),
    cancelTranslateTask: () => { void Service.translateCancelTask?.().catch(() => {}); },

    loadLocalAudio: async () => {
      if (typeof Service.localAudioList !== "function") return;
      if (localAudioSearchTimer !== null) { clearTimeout(localAudioSearchTimer); localAudioSearchTimer = null; }
      const seq = nextSeq("localAudio"), { localAudioQuery, localAudioStatus, localAudioSort } = get();
      set({ localAudioLoading: true });
      try {
        const items = await Service.localAudioList(localAudioQuery, localAudioStatus, localAudioSort);
        if (isSeq("localAudio", seq)) set({ localAudioItems: items ?? [], localAudioLoading: false });
      } catch (e) {
        if (isSeq("localAudio", seq)) { set({ localAudioLoading: false }); notifyError(e); }
      }
    },

    setLocalAudioFilter: (patch) => {
      set(patch);
      if (localAudioSearchTimer !== null) { clearTimeout(localAudioSearchTimer); localAudioSearchTimer = null; }
      if (patch.localAudioQuery !== undefined && patch.localAudioStatus === undefined && patch.localAudioSort === undefined) {
        localAudioSearchTimer = setTimeout(() => { localAudioSearchTimer = null; void get().loadLocalAudio(); }, 180);
      } else void get().loadLocalAudio();
    },

    importLocalAudioDialog: () => runOp(async () => { const rep = await Service.localAudioImportDialog(); await get().loadLocalAudio(); return rep; }, { fallback: null }),
    importLocalAudioPaths: async (paths) => paths.length ? runOp(async () => { const rep = await Service.localAudioImportPaths(paths); await get().loadLocalAudio(); return rep; }, { fallback: null }) : null,
    relocateLocalAudioDialog: (id) => runOp(async () => { const item = await Service.localAudioRelocateDialog(id); await get().loadLocalAudio(); return item?.id ? item : null; }, { fallback: null }),
    removeLocalAudio: (id) => runOp(async () => {
      storeHooks.onLocalAudioInvalidated?.(id, { removed: true, mediaChanged: true });
      get().clearEpisodeTranscriptState(id);
      await Service.localAudioRemove(id);
      await get().loadLocalAudio();
    }),
    markLocalAudio: (id, played) => runOp(async () => { await Service.localAudioMark(id, played); await get().loadLocalAudio(); }),

    refreshSpeechStatus: async () => {
      const dSeq = nextSeq("speechDoctor"), mSeq = nextSeq("speechModels"), tSeq = nextSeq("speechTask");
      set({ speechDoctorLoading: true });
      const callRpc = <T,>(fn?: () => Promise<T>) => {
        if (typeof fn !== "function") return null;
        try { return Promise.resolve(fn()); } catch (err) { return Promise.reject(err); }
      };
      await Promise.allSettled([
        callRpc(Service.speechGetTaskProgress)?.then((task) => { if (isSeq("speechTask", tSeq)) set((s) => ({ speechTask: mergeSpeechTask(s.speechTask, task ?? null) })); }).catch(() => {}) ?? Promise.resolve(),
        callRpc(Service.speechListModels)?.then((models) => { if (isSeq("speechModels", mSeq)) set({ speechModels: models ?? [] }); }).catch((e) => { if (isSeq("speechModels", mSeq)) notifyError(e); }) ?? Promise.resolve(),
        callRpc(Service.speechDoctor)?.then((doctor) => {
          if (isSeq("speechDoctor", dSeq)) set((s) => ({ speechDoctor: doctor, speechDoctorLoading: false, transcriptError: doctor?.ready && isSpeechSetupError(s.transcriptError) ? "" : s.transcriptError }));
        }).catch((e) => { if (isSeq("speechDoctor", dSeq)) { set({ speechDoctorLoading: false }); notifyError(e); } }) ?? Promise.resolve().then(() => { if (isSeq("speechDoctor", dSeq)) set({ speechDoctorLoading: false }); }),
      ]);
    },

    prepareSpeech: (id = "") => runBoolOp(() => Service.speechPrepare(id), true),
    setupSpeechRuntime: () => runBoolOp(() => Service.speechSetupRuntime(), true),
    installSpeechModel: (id) => runBoolOp(() => Service.speechInstallModel(id), true),
    verifySpeechModel: (id) => runBoolOp(() => Service.speechVerifyModel(id), true, () => get().refreshSpeechStatus()),
    removeSpeechModel: (id) => runBoolOp(() => Service.speechRemoveModel(id), true),
    cancelSpeechTask: () => { void Service.speechCancelTask().catch(() => {}); },

    importOPML: async () => {
      set({ opmlImporting: true, lastOpmlReport: null });
      const beforeIds = new Set(get().feeds.map((f) => f.id));
      try {
        const report = await Service.podcastImportOPMLDialog();
        set({ opmlImporting: false, lastOpmlReport: report.total > 0 ? report : null });
        if (report.imported > 0) {
          await get().loadFeeds();
          const afterFeeds = get().feeds, byId = new Map(afterFeeds.map((f) => [f.id, f]));
          const imported = new Map<string, Set<string>>();
          const add = (id: string, url?: string) => { if (url) (imported.get(id) ?? imported.set(id, new Set()).get(id)!).add(url); };
          for (const r of report.results ?? []) if (r.ok && r.feedId) { add(r.feedId, r.url); add(r.feedId, byId.get(r.feedId)?.url); }
          for (const f of afterFeeds) if (f.subscribed && !beforeIds.has(f.id)) add(f.id, f.url);
          for (const [feedId, urlSet] of imported) commitSubscribedFeed(feedId, Array.from(urlSet), set, get, false);
        }
        return report;
      } catch (e) { set({ opmlImporting: false }); notifyError(e); return null; }
    },

    exportOPML: () => runOp(() => Service.podcastExportOPMLDialog(), { fallback: 0 }),
  };
});
