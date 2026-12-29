import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText, useLocale } from "../../i18n";
import { messages as m } from "../../locales";
import type { PodcastDirectoryChannel, PodcastDirectoryEpisode, PodcastDirectoryItem, PodcastTopResult } from "../../mygo";
import { isMatchingPodcastEpisode, useRadio } from "../../store";
import { expandPodcastUrlKeys, isAnyKeySubscribing, PODCAST_CHART_BATCH_SIZE, PODCAST_RANDOM_BATCH_SIZE, usePodcast } from "../../stores/podcast";
import { CLS, MediaCover, PlayPauseIcon } from "../shared";
import { EqBars } from "../ui";
import { formatDurationMs, formatPublished, REGION_PRESETS } from "./format";
import { HorizontalShelf } from "./HorizontalShelf";
import { PodcastBrowseShowDetail } from "./PodcastBrowseShowDetail";

const CHART_PREFETCH_MARGIN = "0px 0px 400px 0px";
const RANK_BUCKETS: readonly [number, number][] = [[1, 50], [51, 100], [101, 150], [151, 200]];
const escapeAttr = (v: string) => (typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(v) : v.replace(/["\\]/g, "\\$&"));
const gridCols = (w: number) => (w >= 1024 ? 3 : w >= 640 ? 2 : 1);

function findFirstVisibleCardId(scroller: HTMLElement): string {
  const rootRect = scroller.getBoundingClientRect();
  if (rootRect.height <= 0) return "";
  for (const card of scroller.querySelectorAll<HTMLElement>("[data-chart-card-id]")) {
    const r = card.getBoundingClientRect();
    if (r.height > 0 && r.bottom > rootRect.top) return card.dataset.chartCardId ?? "";
  }
  return "";
}

function focusCardAction(scroller: HTMLElement, cardId: string): boolean {
  if (!cardId) return false;
  const card = scroller.querySelector<HTMLElement>(`[data-chart-card-id="${escapeAttr(cardId)}"]`);
  const target = card?.querySelector<HTMLButtonElement>('[data-chart-primary-action="true"]:not(:disabled)') ?? card?.querySelector<HTMLButtonElement>("button:not(:disabled)");
  if (!target) return false;
  target.focus({ preventScroll: true });
  return true;
}

function DiscoverSearchForm() {
  const query = usePodcast((s) => s.discoverQuery), loading = usePodcast((s) => s.discoverLoading);
  return (
    <form className="flex min-w-52 flex-1 gap-2" onSubmit={(e) => { e.preventDefault(); void usePodcast.getState().searchDirectory(query); }}>
      <div className="relative flex min-w-0 flex-1 items-center">
        <input data-search-input="true" value={query} onChange={(e) => usePodcast.getState().setDiscoverQuery(e.target.value)} placeholder={m.podcastSearchDirectory()} aria-label={m.podcastSearchDirectory()} className="h-9 min-w-0 flex-1 rounded-xl border border-neutral-300 bg-white pl-3 pr-8 text-sm outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900" />
        {query && (
          <button type="button" aria-label={m.clear()} onClick={() => void usePodcast.getState().searchDirectory("")} className="absolute right-2 flex h-5 w-5 items-center justify-center rounded-full text-xs text-neutral-400 hover:bg-neutral-200/80 hover:text-neutral-700 dark:hover:bg-neutral-700 dark:hover:text-neutral-200">×</button>
        )}
      </div>
      <button type="submit" disabled={loading} className="h-9 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white disabled:opacity-50">{m.podcastDiscover()}</button>
    </form>
  );
}

export function PodcastDiscover() {
  const zh = useLocale().toLowerCase().startsWith("zh");
  const {
    categories, country, category, mode, items, searchResult, discoverViewSeq, chartVisibleCount, hideSubscribed,
    loading, error, activeChannel, activeChannelShows, activeChannelLoading, activeChannelError, browseShowUrl,
  } = usePodcast(
    useShallow((s) => ({
      categories: s.categories, country: s.discoverCountry, category: s.discoverCategory, mode: s.discoverMode,
      items: s.discoverItems, searchResult: s.discoverSearch, discoverViewSeq: s.discoverViewSeq,
      chartVisibleCount: s.discoverChartVisibleCount, hideSubscribed: s.discoverChartHideSubscribed,
      loading: s.discoverLoading, error: s.discoverError, activeChannel: s.activeChannel,
      activeChannelShows: s.activeChannelShows, activeChannelLoading: s.activeChannelLoading,
      activeChannelError: s.activeChannelError, browseShowUrl: s.browseShowUrl,
    })),
  );

  const scrollRef = useRef<HTMLDivElement>(null), sentinelRef = useRef<HTMLDivElement>(null);
  const scrollState = useRef({
    top: 0, width: 0, anchorId: "", explicit: null as { viewSeq: number; anchorId: string } | null,
    debounce: null as ReturnType<typeof setTimeout> | null, restored: false, prevViewSeq: discoverViewSeq,
    prevChannelId: activeChannel?.id ?? null, pendingJumpId: null as string | null,
    pendingHide: null as { removedId: string; nextId: string; prevId: string; triggerEl: Element | null } | null,
  });
  const latestMeta = useRef({ discoverViewSeq, mode, browseShowUrl });
  latestMeta.current = { discoverViewSeq, mode, browseShowUrl };

  const [expandedShows, setExpandedShows] = useState(false), [expandedChannels, setExpandedChannels] = useState(false);
  const [showBackToTop, setShowBackToTop] = useState(false), [jumpTick, setJumpTick] = useState(0);
  const isChartMode = mode === "charts", isRandomMode = mode === "random";

  const displayItems = useMemo(() => (hideSubscribed && mode !== "search" ? items.filter((it) => !it.localFeedId) : items), [items, hideSubscribed, mode]);
  const visibleCount = Math.min(displayItems.length, chartVisibleCount);
  const visibleChartItems = useMemo(() => (mode === "search" ? [] : displayItems.slice(0, visibleCount)), [mode, displayItems, visibleCount]);
  const hasMore = mode !== "search" && visibleCount < displayItems.length;

  const rankBuckets = useMemo(() => {
    if (!isChartMode || displayItems.length <= PODCAST_CHART_BATCH_SIZE) return [];
    const out: { start: number; end: number; firstIdx: number; targetId: string }[] = [];
    for (const [start, end] of RANK_BUCKETS) {
      let firstIdx = -1, maxRank = 0;
      for (let i = 0; i < displayItems.length; i++) {
        const r = displayItems[i]!.chartRank ?? i + 1;
        if (r >= start && r <= end) { if (firstIdx < 0) firstIdx = i; if (r > maxRank) maxRank = r; }
      }
      if (firstIdx >= 0) out.push({ start, end: maxRank || end, firstIdx, targetId: displayItems[firstIdx]!.collectionId });
    }
    return out.length >= 2 ? out : [];
  }, [isChartMode, displayItems]);

  const persistScroll = useCallback((anchorId?: string, focusAnchor = false) => {
    const meta = latestMeta.current;
    if (meta.mode === "search") return;
    const sc = scrollRef.current, ss = scrollState.current;
    const scrollTop = sc ? sc.scrollTop : ss.top, containerWidth = sc ? sc.clientWidth : ss.width;
    const resolved = anchorId !== undefined ? anchorId : sc ? findFirstVisibleCardId(sc) : ss.anchorId;
    ss.top = scrollTop; ss.width = containerWidth; ss.anchorId = resolved;
    ss.explicit = resolved ? { viewSeq: meta.discoverViewSeq, anchorId: resolved } : null;
    usePodcast.getState().saveDiscoverChartScroll({ viewSeq: meta.discoverViewSeq, scrollTop, anchorId: resolved, containerWidth, focusAnchor: Boolean(focusAnchor && resolved) });
  }, []);

  useEffect(() => {
    void usePodcast.getState().loadCategories();
    const st = usePodcast.getState();
    if (st.discoverMode !== "search" && !st.discoverLoading && !st.discoverItems.length) void st.loadCharts({ random: st.discoverMode === "random" });
    return () => {
      const ss = scrollState.current, meta = latestMeta.current;
      if (ss.debounce !== null) { clearTimeout(ss.debounce); ss.debounce = null; }
      if (meta.mode !== "search" && !meta.browseShowUrl && ss.explicit?.viewSeq !== meta.discoverViewSeq) {
        const sc = scrollRef.current;
        usePodcast.getState().saveDiscoverChartScroll({ viewSeq: meta.discoverViewSeq, scrollTop: sc ? sc.scrollTop : ss.top, anchorId: sc ? findFirstVisibleCardId(sc) : ss.anchorId, containerWidth: sc ? sc.clientWidth : ss.width, focusAnchor: false });
      }
    };
  }, []);

  useEffect(() => { setExpandedShows(false); setExpandedChannels(false); }, [discoverViewSeq]);

  const activeChannelId = activeChannel?.id ?? null;
  useLayoutEffect(() => {
    const ss = scrollState.current;
    if (browseShowUrl) { ss.restored = false; return; }
    const sc = scrollRef.current;
    if (!sc) return;
    const changed = ss.prevViewSeq !== discoverViewSeq || ss.prevChannelId !== activeChannelId;
    ss.prevViewSeq = discoverViewSeq; ss.prevChannelId = activeChannelId;
    if (changed) { sc.scrollTop = 0; ss.top = 0; ss.anchorId = ""; ss.explicit = null; ss.restored = false; setShowBackToTop(false); return; }
    if (mode !== "search" && !ss.restored) {
      const st = usePodcast.getState();
      if (st.discoverChartScrollViewSeq === discoverViewSeq) {
        sc.scrollTop = ss.top = st.discoverChartScrollTop; ss.width = sc.clientWidth;
        const sw = st.discoverChartAnchorWidth, cw = sc.clientWidth;
        if (sw > 0 && cw > 0 && (gridCols(sw) !== gridCols(cw) || Math.abs(cw - sw) > 40) && st.discoverChartAnchorId) {
          sc.querySelector<HTMLElement>(`[data-chart-card-id="${escapeAttr(st.discoverChartAnchorId)}"]`)?.scrollIntoView?.({ block: "nearest" });
          ss.top = sc.scrollTop;
        }
        if (st.discoverChartFocusAnchor && st.discoverChartAnchorId) { focusCardAction(sc, st.discoverChartAnchorId); st.clearDiscoverChartFocusAnchor(); }
        ss.anchorId = findFirstVisibleCardId(sc); setShowBackToTop(sc.scrollTop > 600); ss.restored = true;
      }
    }
  }, [discoverViewSeq, activeChannelId, browseShowUrl, mode]);

  useLayoutEffect(() => {
    const ss = scrollState.current, targetId = ss.pendingJumpId, sc = scrollRef.current;
    if (!targetId || !sc) return;
    const card = sc.querySelector<HTMLElement>(`[data-chart-card-id="${escapeAttr(targetId)}"]`);
    if (!card) return;
    ss.pendingJumpId = null;
    if (typeof card.scrollIntoView === "function") card.scrollIntoView({ block: "start" }); else sc.scrollTop = Math.max(0, card.offsetTop);
    focusCardAction(sc, targetId);
    ss.top = sc.scrollTop; ss.anchorId = targetId; ss.explicit = null; setShowBackToTop(sc.scrollTop > 600);
  }, [visibleCount, jumpTick]);

  useLayoutEffect(() => {
    const ss = scrollState.current, pending = ss.pendingHide;
    if (!pending) return;
    if (!hideSubscribed) { ss.pendingHide = null; return; }
    if (displayItems.some((it) => it.collectionId === pending.removedId)) return;
    ss.pendingHide = null;
    const sc = scrollRef.current, active = document.activeElement;
    if (!sc || (active && active !== document.body && active !== pending.triggerEl && active.isConnected)) return;
    if (!displayItems.length) { sc.querySelector<HTMLButtonElement>('[data-testid="show-subscribed-recovery"]')?.focus({ preventScroll: true }); return; }
    if (!focusCardAction(sc, pending.nextId) && !focusCardAction(sc, pending.prevId)) focusCardAction(sc, displayItems[0]!.collectionId);
  }, [displayItems, hideSubscribed]);

  useEffect(() => {
    if (!isChartMode || loading || Boolean(error) || !hasMore || browseShowUrl) return;
    const sentinel = sentinelRef.current, root = scrollRef.current;
    if (!sentinel || !root || typeof IntersectionObserver !== "function") return;
    let disposed = false;
    const capturedSeq = discoverViewSeq;
    const io = new IntersectionObserver((entries) => {
      if (disposed || !entries.some((e) => e.isIntersecting)) return;
      const st = usePodcast.getState();
      if (st.discoverViewSeq !== capturedSeq || st.discoverMode !== "charts" || st.discoverLoading || st.browseShowUrl) return;
      disposed = true; io.disconnect(); st.loadMoreDiscoverCharts(PODCAST_CHART_BATCH_SIZE);
    }, { root, rootMargin: CHART_PREFETCH_MARGIN, threshold: 0 });
    io.observe(sentinel);
    return () => { disposed = true; io.disconnect(); };
  }, [isChartMode, loading, error, hasMore, discoverViewSeq, visibleCount, browseShowUrl]);

  const scrollToTop = useCallback(() => {
    const sc = scrollRef.current;
    if (!sc) return;
    if (typeof sc.scrollTo === "function") sc.scrollTo({ top: 0, behavior: "smooth" }); else sc.scrollTop = 0;
    scrollState.current.top = 0; scrollState.current.anchorId = ""; scrollState.current.explicit = null; setShowBackToTop(false);
  }, []);

  const jumpToRankBucket = useCallback((b: { start: number; end: number; firstIdx: number; targetId: string }) => {
    if (b.start <= 1) { scrollToTop(); if (scrollRef.current) focusCardAction(scrollRef.current, b.targetId); scrollState.current.pendingJumpId = null; return; }
    usePodcast.getState().ensureDiscoverChartVisible(b.firstIdx + PODCAST_CHART_BATCH_SIZE);
    scrollState.current.pendingJumpId = b.targetId;
    setJumpTick((n) => n + 1);
  }, [scrollToTop]);

  const handleQuickSubscribe = useCallback((cardId: string) => {
    if (!hideSubscribed) return;
    const idx = displayItems.findIndex((it) => it.collectionId === cardId);
    if (idx >= 0) scrollState.current.pendingHide = { removedId: cardId, nextId: displayItems[idx + 1]?.collectionId ?? "", prevId: displayItems[idx - 1]?.collectionId ?? "", triggerEl: document.activeElement };
  }, [hideSubscribed, displayItems]);

  const openSubscribed = useCallback(async (feedId: string, anchorId?: string) => {
    persistScroll(anchorId, true); useRadio.getState().setSource("podcast-subscriptions"); await usePodcast.getState().openShow(feedId);
  }, [persistScroll]);

  const openPreview = useCallback((targetUrl: string, fallbackUrl = "", anchorId?: string) => {
    if (!targetUrl) return;
    persistScroll(anchorId, true); void usePodcast.getState().openBrowseShow(targetUrl, fallbackUrl);
  }, [persistScroll]);

  const openChannel = useCallback((ch: PodcastDirectoryChannel) => void usePodcast.getState().openChannel(ch), []);

  if (browseShowUrl) return <PodcastBrowseShowDetail />;

  const hasSearchResults = Boolean(searchResult && (searchResult.topResults.length || searchResult.shows.length || searchResult.channels.length || searchResult.episodes.length));
  const modeBtn = (active: boolean) => `h-9 rounded-lg border px-2.5 text-xs ${active ? "border-[var(--accent)]/50 bg-[var(--accent)]/10 text-[var(--accent)]" : "border-neutral-300 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"}`;
  const pillCls = (active: boolean) => `shrink-0 rounded-full px-2.5 py-1 text-xs transition-colors ${active ? "bg-[var(--accent)] text-white" : "bg-neutral-200/70 text-neutral-600 hover:bg-neutral-200 dark:bg-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-700"}`;

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-col gap-2.5 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex flex-wrap items-center gap-2">
          <DiscoverSearchForm />
          <select aria-label={m.podcastRegion()} value={REGION_PRESETS.some((r) => r.code === country) ? country : ""} onChange={(e) => usePodcast.getState().setDiscoverCountry(e.target.value)} className="h-9 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs dark:border-neutral-700 dark:bg-neutral-900">
            {REGION_PRESETS.map((r) => <option key={r.code || "auto"} value={r.code}>{zh ? r.labelZh : r.labelEn}</option>)}
          </select>
          <button type="button" disabled={loading} onClick={() => void usePodcast.getState().loadCharts({ random: false })} className={modeBtn(mode === "charts")}>{m.podcastTopCharts()}</button>
          <button type="button" disabled={loading} onClick={() => void usePodcast.getState().loadCharts({ random: true })} className={modeBtn(mode === "random")}>{m.podcastSurpriseMe()}</button>
          <button type="button" onClick={() => useRadio.getState().openDialog("add-podcast")} className={modeBtn(false)}>{m.podcastAddFeed()}</button>
        </div>
        <div className="flex gap-1.5 overflow-x-auto pb-0.5">
          <button type="button" onClick={() => void usePodcast.getState().loadCharts({ category: "", random: isRandomMode })} className={pillCls(category === "" && mode !== "search")}>{m.podcastAllCategories()}</button>
          {categories.map((cat) => (
            <button key={cat.id} type="button" onClick={() => void usePodcast.getState().loadCharts({ category: cat.slug, random: isRandomMode })} className={pillCls(category === cat.slug && mode !== "search")}>{zh ? cat.labelZh : cat.labelEn}</button>
          ))}
        </div>
      </div>

      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          ref={scrollRef} data-discover-scroller="true"
          onScroll={(e) => {
            const el = e.currentTarget, ss = scrollState.current;
            ss.top = el.scrollTop; ss.width = el.clientWidth; ss.explicit = null;
            if (mode !== "search") {
              if (ss.debounce !== null) clearTimeout(ss.debounce);
              ss.debounce = setTimeout(() => { ss.debounce = null; if (scrollRef.current && latestMeta.current.mode !== "search") ss.anchorId = findFirstVisibleCardId(scrollRef.current); }, 150);
            }
            const shouldShow = mode !== "search" && el.scrollTop > 600;
            setShowBackToTop((p) => (p === shouldShow ? p : shouldShow));
          }}
          className="min-h-0 flex-1 overflow-y-auto p-4"
        >
          {error && <div role="alert" className="mb-3 rounded-xl border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300">{errorText(error)}</div>}

          {mode === "search" ? (
            loading ? <SearchSkeleton /> : activeChannel ? (
              <div className="space-y-4">
                <div className={`flex flex-wrap items-center gap-3 p-3.5 ${CLS.card}`}>
                  <button type="button" onClick={() => void usePodcast.getState().openChannel(null)} className={`${CLS.btnSecondary} py-1.5`}>← {m.podcastBackToSearch()}</button>
                  <ChannelArtwork channel={activeChannel} />
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm font-semibold">{activeChannel.name}</p>
                    <p className={`mt-0.5 ${CLS.muted}`}>{activeChannelLoading ? m.loading() : m.podcastChannelShowsCount(activeChannelShows.length)}</p>
                  </div>
                </div>
                {activeChannelError && (
                  <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-900/70 dark:bg-amber-950/30 dark:text-amber-300">
                    <div className="space-y-0.5">
                      {activeChannelShows.length > 0 && <p className="font-medium">{m.podcastChannelPartialError()}</p>}
                      <p>{errorText(activeChannelError)}</p>
                    </div>
                    <button type="button" onClick={() => void usePodcast.getState().openChannel(activeChannel)} className="shrink-0 rounded-lg border border-amber-300 px-2.5 py-1 text-xs font-medium hover:bg-amber-100 dark:border-amber-800 dark:hover:bg-amber-900/50">{m.retry()}</button>
                  </div>
                )}
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
                  {activeChannelShows.map((item, idx) => <ShowCard key={`${item.collectionId || item.feedUrl || item.collectionName}-${idx}`} variant="grid" item={item} onOpenSubscribed={openSubscribed} onPreview={openPreview} />)}
                </div>
              </div>
            ) : error && !hasSearchResults ? null : !hasSearchResults ? (
              searchResult ? <div className="py-12 text-center text-sm text-neutral-500 dark:text-neutral-400">{m.podcastNoSearchResults()}</div> : null
            ) : (
              <div className="space-y-6">
                {searchResult!.topResults.length > 0 && (
                  <HorizontalShelf title={m.podcastSearchTopResults()} itemCount={searchResult!.topResults.length}>
                    {searchResult!.topResults.map((tr, idx) => <TopResultCard key={`${tr.kind}-${tr.show?.collectionId ?? tr.channel?.id ?? tr.episode?.trackId ?? idx}`} result={tr} onOpenSubscribed={openSubscribed} onPreview={openPreview} onOpenChannel={openChannel} />)}
                  </HorizontalShelf>
                )}
                {searchResult!.shows.length > 0 && (
                  <HorizontalShelf title={m.podcastSearchSectionShows()} count={searchResult!.shows.length} itemCount={searchResult!.shows.length} expandable={searchResult!.shows.length > 4} expanded={expandedShows} onToggleExpand={() => setExpandedShows((v) => !v)} gridClassName="grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5">
                    {searchResult!.shows.map((item, idx) => <ShowCard key={`${item.collectionId || item.feedUrl || item.collectionName}-${idx}`} variant="shelf" item={item} expanded={expandedShows} onOpenSubscribed={openSubscribed} onPreview={openPreview} />)}
                  </HorizontalShelf>
                )}
                {searchResult!.channels.length > 0 && (
                  <HorizontalShelf title={m.podcastSearchSectionChannels()} count={searchResult!.channels.length} itemCount={searchResult!.channels.length} expandable={searchResult!.channels.length > 3} expanded={expandedChannels} onToggleExpand={() => setExpandedChannels((v) => !v)} gridClassName="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
                    {searchResult!.channels.map((ch) => <ChannelCard key={ch.id} channel={ch} expanded={expandedChannels} onOpen={openChannel} />)}
                  </HorizontalShelf>
                )}
                {searchResult!.episodes.length > 0 && (
                  <section aria-label={m.podcastSearchSectionEpisodes()} className="space-y-2.5">
                    <div className="flex items-center gap-2">
                      <h2 className="text-sm font-semibold tracking-tight text-neutral-900 dark:text-neutral-100">{m.podcastSearchSectionEpisodes()}</h2>
                      <span className="rounded-full bg-neutral-200/80 px-2 py-0.5 text-[11px] font-medium text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">{searchResult!.episodes.length}</span>
                    </div>
                    <div className="space-y-2">
                      {searchResult!.episodes.map((ep, idx) => <DirectoryEpisodeCard variant="row" key={`${ep.trackId || ep.episodeUrl || ep.trackName}-${idx}`} ep={ep} onOpenSubscribed={openSubscribed} onPreview={openPreview} />)}
                    </div>
                  </section>
                )}
              </div>
            )
          ) : loading ? (
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {Array.from({ length: 9 }, (_, i) => <div key={i} className="h-24 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />)}
            </div>
          ) : error && !items.length ? null : !items.length ? (
            <div className="flex flex-col items-center justify-center gap-3 rounded-2xl border border-dashed border-neutral-300 px-6 py-12 text-center dark:border-neutral-700">
              <p className="max-w-md text-sm text-neutral-600 dark:text-neutral-300">{m.podcastChartsEmpty()}</p>
              {category !== "" && <button type="button" onClick={() => void usePodcast.getState().loadCharts({ category: "", random: isRandomMode })} className={CLS.btnPrimary}>{m.podcastAllCategories()}</button>}
            </div>
          ) : (
            <div className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-sm font-semibold tracking-tight text-neutral-900 dark:text-neutral-100">{isRandomMode ? m.podcastSurpriseMe() : m.podcastTopCharts()}</h2>
                  <span className="rounded-full bg-neutral-200/80 px-2 py-0.5 text-[11px] font-medium tabular-nums text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">{m.podcastChartsTotal(displayItems.length)}</span>
                  {rankBuckets.length > 0 && (
                    <div role="group" aria-label={m.podcastChartJumpTo()} className="flex flex-wrap items-center gap-1">
                      {rankBuckets.map((b) => (
                        <button key={`${b.start}-${b.end}`} type="button" onClick={() => jumpToRankBucket(b)} className="rounded-md border border-neutral-300/80 bg-white px-2 py-0.5 text-[11px] tabular-nums text-neutral-600 transition-colors hover:border-[var(--accent)] hover:text-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-300">
                          {b.start === b.end ? `${b.start}` : `${b.start}–${b.end}`}
                        </button>
                      ))}
                    </div>
                  )}
                </div>
                <div className="flex flex-wrap items-center gap-2.5">
                  <label className="flex cursor-pointer select-none items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
                    <input type="checkbox" checked={hideSubscribed} onChange={(e) => usePodcast.getState().setDiscoverChartHideSubscribed(e.target.checked)} className="h-3.5 w-3.5 rounded border-neutral-300 accent-[var(--accent)]" />
                    <span>{m.podcastHideSubscribed()}</span>
                  </label>
                  {isRandomMode && <button type="button" disabled={loading} onClick={() => void usePodcast.getState().loadCharts({ random: true })} className={CLS.btnSecondary}>{m.podcastRandomReshuffle()}</button>}
                </div>
              </div>

              {!displayItems.length ? (
                <div className="flex flex-col items-center justify-center gap-3 rounded-2xl border border-dashed border-neutral-300 px-6 py-10 text-center dark:border-neutral-700">
                  <p className="text-sm text-neutral-600 dark:text-neutral-300">{m.podcastAllSubscribedHidden(items.length)}</p>
                  <button type="button" data-testid="show-subscribed-recovery" onClick={() => usePodcast.getState().setDiscoverChartHideSubscribed(false)} className={CLS.btnPrimary}>{m.podcastShowSubscribed()}</button>
                </div>
              ) : (
                <>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
                    {visibleChartItems.map((item) => <ShowCard key={`${item.collectionId}-${item.chartRank ?? 0}`} variant="grid" item={item} softRank={isRandomMode} onOpenSubscribed={openSubscribed} onPreview={openPreview} onQuickSubscribe={handleQuickSubscribe} />)}
                  </div>
                  {isChartMode && hasMore && <div ref={sentinelRef} data-testid="chart-load-more-sentinel" className="h-1" />}
                  <div className="flex flex-col items-center gap-2.5 py-3 text-center">
                    {hasMore ? (
                      <>
                        <p className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                          {isChartMode ? m.podcastChartsShownProgress(visibleChartItems.length, displayItems.length) : m.podcastRandomExplored(visibleChartItems.length, displayItems.length)}
                        </p>
                        <button type="button" onClick={() => usePodcast.getState().loadMoreDiscoverCharts(isChartMode ? PODCAST_CHART_BATCH_SIZE : PODCAST_RANDOM_BATCH_SIZE)} className={isChartMode ? "rounded-lg border border-neutral-300 px-3.5 py-1.5 text-xs font-medium text-neutral-700 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-200 dark:hover:bg-neutral-800" : CLS.btnPrimary}>
                          {isChartMode ? m.podcastChartsLoadMore() : m.podcastRandomLoadMore(Math.min(PODCAST_RANDOM_BATCH_SIZE, displayItems.length - visibleChartItems.length))}
                        </button>
                      </>
                    ) : (
                      <>
                        <p className={CLS.muted}>{isChartMode ? m.podcastChartsAllShown(displayItems.length) : m.podcastRandomExhausted(displayItems.length)}</p>
                        <div className="flex flex-wrap items-center justify-center gap-2">
                          {!isChartMode && <button type="button" onClick={() => void usePodcast.getState().loadCharts({ random: true })} className={CLS.btnPrimary}>{m.podcastRandomReshuffle()}</button>}
                          {!showBackToTop && displayItems.length > (isChartMode ? PODCAST_CHART_BATCH_SIZE : PODCAST_RANDOM_BATCH_SIZE) && <button type="button" onClick={scrollToTop} className={`${CLS.btnSecondary} py-1.5`}>{m.podcastBackToTop()}</button>}
                        </div>
                      </>
                    )}
                  </div>
                </>
              )}
            </div>
          )}
        </div>

        {showBackToTop && mode !== "search" && (
          <button type="button" onClick={scrollToTop} aria-label={m.podcastBackToTop()} title={m.podcastBackToTop()} className="absolute bottom-4 right-5 z-10 rounded-full border border-neutral-300 bg-white/95 px-3 py-1.5 text-xs font-medium text-neutral-700 shadow-md backdrop-blur transition-colors hover:border-[var(--accent)] hover:text-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900/95 dark:text-neutral-200">
            ↑ {m.podcastBackToTop()}
          </button>
        )}
      </div>
    </div>
  );
}

const SearchSkeleton = () => (
  <div className="space-y-6">
    {[{ titleW: "w-28", count: 4, itemCls: "h-24 w-72 shrink-0", row: true }, { titleW: "w-24", count: 6, itemCls: "h-56 w-40 shrink-0", row: true }, { titleW: "w-24", count: 4, itemCls: "h-20", row: false }].map((s, idx) => (
      <div key={idx} className="space-y-2.5">
        <div className={`h-4 ${s.titleW} animate-pulse rounded bg-neutral-200/80 dark:bg-neutral-800`} />
        <div className={s.row ? "flex gap-3 overflow-hidden" : "space-y-2.5"}>
          {Array.from({ length: s.count }, (_, i) => <div key={i} className={`${s.itemCls} animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60`} />)}
        </div>
      </div>
    ))}
  </div>
);

function QuickSubscribeButton({ targetUrl, fallbackUrl = "", item, onSubscribeStart }: { targetUrl: string; fallbackUrl?: string; item?: PodcastDirectoryItem; onSubscribeStart?: (cardId: string) => void }) {
  const expandedKeys = useMemo(() => expandPodcastUrlKeys([targetUrl, fallbackUrl]), [targetUrl, fallbackUrl]);
  const subscribing = usePodcast((s) => isAnyKeySubscribing(s.subscribingUrls, expandedKeys));
  return (
    <button
      type="button" disabled={!targetUrl || subscribing}
      onClick={() => {
        if (item?.collectionId) onSubscribeStart?.(item.collectionId);
        void usePodcast.getState().subscribeShowByUrl(targetUrl, fallbackUrl, item ? { title: item.collectionName || undefined, author: item.artistName || undefined, image: item.artworkUrl || undefined, website: item.collectionViewUrl || undefined, description: item.description || undefined } : undefined);
      }}
      aria-label={subscribing ? m.podcastSubscribing() : m.podcastSubscribe()} title={subscribing ? m.podcastSubscribing() : m.podcastSubscribe()}
      className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-[var(--accent)]/40 bg-[var(--accent)]/10 text-[var(--accent)] transition-colors hover:bg-[var(--accent)] hover:text-white disabled:opacity-40"
    >
      {subscribing ? <span aria-hidden="true" className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-current border-t-transparent" /> : <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" className="h-3.5 w-3.5"><path d="M12 5v14M5 12h14" strokeLinecap="round" /></svg>}
    </button>
  );
}

function ShowCardActions({ item, onOpenSubscribed, onPreview, onQuickSubscribe, compact = false }: { item: PodcastDirectoryItem; onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>; onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void; onQuickSubscribe?: (cardId: string) => void; compact?: boolean }) {
  const targetUrl = item.feedUrl || item.collectionViewUrl || "", fallbackUrl = item.feedUrl && item.collectionViewUrl ? item.collectionViewUrl : "";
  if (item.localFeedId) {
    return <button type="button" data-chart-primary-action="true" onClick={() => void onOpenSubscribed(item.localFeedId!, item.collectionId)} className={`${compact ? "w-full px-2" : "px-2.5"} rounded-lg bg-emerald-500/15 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400`}>{m.podcastSubscribed()} →</button>;
  }
  return (
    <>
      <button type="button" data-chart-primary-action="true" disabled={!targetUrl} onClick={() => onPreview(targetUrl, fallbackUrl, item.collectionId)} className={`${compact ? "min-w-0 flex-1 px-2" : "px-2.5"} rounded-lg border border-neutral-300 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800`}>{m.podcastViewShow()}</button>
      <QuickSubscribeButton targetUrl={targetUrl} fallbackUrl={fallbackUrl} item={item} onSubscribeStart={onQuickSubscribe} />
    </>
  );
}

const ShowCard = memo(function ShowCard({ item, variant, softRank = false, expanded = false, badge, onOpenSubscribed, onPreview, onQuickSubscribe }: {
  item: PodcastDirectoryItem; variant: "grid" | "shelf" | "top"; softRank?: boolean; expanded?: boolean; badge?: string;
  onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>; onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void; onQuickSubscribe?: (cardId: string) => void;
}) {
  if (variant === "shelf") {
    return (
      <div className={`flex flex-col p-2.5 transition-colors hover:border-neutral-300 dark:hover:border-neutral-700 ${CLS.card} ${expanded ? "w-full" : "w-40 shrink-0 sm:w-44"}`}>
        <MediaCover sources={[item.artworkUrl]} isPodcast loading="lazy" className="relative flex aspect-square w-full items-center justify-center overflow-hidden rounded-lg bg-neutral-200 dark:bg-neutral-800" iconClassName="h-8 w-8 text-neutral-500" />
        <div className="mt-2.5 flex min-w-0 flex-1 flex-col">
          <p title={item.collectionName} className="line-clamp-2 text-xs font-semibold leading-snug">{item.collectionName}</p>
          <p title={item.artistName} className="mt-0.5 truncate text-[11px] text-neutral-500 dark:text-neutral-400">{item.artistName}</p>
          {item.primaryGenreName && <p className="mt-0.5 truncate text-[10px] text-neutral-400">{item.primaryGenreName}</p>}
          <div className="mt-auto flex items-center gap-1.5 pt-2.5"><ShowCardActions item={item} onOpenSubscribed={onOpenSubscribed} onPreview={onPreview} compact /></div>
        </div>
      </div>
    );
  }
  return (
    <div data-chart-card-id={variant === "grid" ? item.collectionId : undefined} className={`flex items-start gap-3 p-3 ${CLS.card} ${variant === "top" ? "w-72 shrink-0 sm:w-80" : ""}`}>
      <div className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
        <MediaCover sources={[item.artworkUrl]} isPodcast loading="lazy" className="flex h-14 w-14 items-center justify-center" iconClassName="h-6 w-6 text-neutral-500" />
        {variant === "grid" && item.chartRank && <span className={`absolute left-1 top-1 rounded px-1 text-[10px] font-semibold tabular-nums ${softRank ? "bg-black/45 text-white/85" : "bg-black/70 text-white"}`}>#{item.chartRank}</span>}
      </div>
      <div className="min-w-0 flex-1">
        {badge && <span className="inline-block rounded bg-[var(--accent)]/12 px-1.5 py-0.5 text-[10px] font-medium text-[var(--accent)]">{badge}</span>}
        <p title={item.collectionName} className={`${badge ? "mt-1 font-semibold" : "font-medium"} truncate text-sm`}>{item.collectionName}</p>
        <p title={item.artistName} className={`mt-0.5 truncate ${CLS.muted}`}>{item.artistName}</p>
        {variant === "grid" && item.primaryGenreName && <p className="mt-0.5 truncate text-[11px] text-neutral-400">{item.primaryGenreName}</p>}
        <div className="mt-2 flex items-center gap-1.5"><ShowCardActions item={item} onOpenSubscribed={onOpenSubscribed} onPreview={onPreview} onQuickSubscribe={onQuickSubscribe} /></div>
      </div>
    </div>
  );
});

function ChannelArtwork({ channel }: { channel: PodcastDirectoryChannel }) {
  const arts = (channel.artworks?.length ? channel.artworks : channel.artworkUrl ? [channel.artworkUrl] : []).slice(0, 4);
  if (arts.length >= 2) {
    return (
      <div className="grid h-14 w-14 shrink-0 grid-cols-2 grid-rows-2 gap-0.5 overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
        {arts.map((src, i) => <img key={i} src={src} alt="" className="h-full w-full object-cover" />)}
        {arts.length < 4 && Array.from({ length: 4 - arts.length }, (_, i) => <div key={`pad-${i}`} className="bg-neutral-300/60 dark:bg-neutral-700/60" />)}
      </div>
    );
  }
  return <MediaCover sources={[arts[0]]} isPodcast className="flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800" iconClassName="h-6 w-6 text-neutral-500" />;
}

const ChannelCard = memo(function ChannelCard({ channel, expanded = false, top = false, onOpen }: { channel: PodcastDirectoryChannel; expanded?: boolean; top?: boolean; onOpen: (ch: PodcastDirectoryChannel) => void }) {
  const sampleTitles = !top ? (channel.shows ?? []).slice(0, 2).map((s) => s.collectionName).join(" · ") : "";
  return (
    <div className={`flex items-start gap-3 p-3 transition-colors hover:border-neutral-300 dark:hover:border-neutral-700 ${CLS.card} ${top ? "w-72 shrink-0 sm:w-80" : expanded ? "w-full" : "w-64 shrink-0"}`}>
      <ChannelArtwork channel={channel} />
      <div className="min-w-0 flex-1">
        {top && <span className="inline-block rounded bg-indigo-500/12 px-1.5 py-0.5 text-[10px] font-medium text-indigo-700 dark:text-indigo-300">{m.podcastTypeChannel()}</span>}
        <p title={channel.name} className={`${top ? "mt-1 " : ""}truncate text-sm font-semibold`}>{channel.name}</p>
        <p className={`mt-0.5 truncate ${CLS.muted}`}>{channel.showCount > 1 ? m.podcastChannelShowsCount(channel.showCount) : m.podcastChannelPublisher()}</p>
        {sampleTitles && <p title={sampleTitles} className="mt-0.5 truncate text-[11px] text-neutral-400">{sampleTitles}</p>}
        <div className="mt-2"><button type="button" onClick={() => onOpen(channel)} className={CLS.btnSecondary}>{m.podcastViewChannel()} →</button></div>
      </div>
    </div>
  );
});

const TopResultCard = memo(function TopResultCard({ result, onOpenSubscribed, onPreview, onOpenChannel }: { result: PodcastTopResult; onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>; onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void; onOpenChannel: (ch: PodcastDirectoryChannel) => void }) {
  if (result.kind === "channel" && result.channel) return <ChannelCard channel={result.channel} top onOpen={onOpenChannel} />;
  if (result.kind === "episode" && result.episode) return <DirectoryEpisodeCard variant="card" ep={result.episode} onOpenSubscribed={onOpenSubscribed} onPreview={onPreview} />;
  return result.show ? <ShowCard variant="top" item={result.show} badge={m.podcastTypeShow()} onOpenSubscribed={onOpenSubscribed} onPreview={onPreview} /> : null;
});

function playDirectoryEpisode(ep: PodcastDirectoryEpisode) {
  if (!ep.episodeUrl) return;
  const s = useRadio.getState();
  if (isMatchingPodcastEpisode(s, { url: ep.episodeUrl, guid: ep.episodeGuid, feedId: ep.localFeedId })) return s.togglePlay();
  void s.playTransientPodcastEpisode({
    title: ep.trackName, feedTitle: ep.collectionName, feedImage: ep.artworkUrl, feedUrl: ep.feedUrl,
    subscriptionUrl: ep.collectionViewUrl || ep.feedUrl || "", localFeedId: ep.localFeedId || "",
    guid: ep.episodeGuid || "", published: ep.published, description: ep.description,
    website: ep.trackViewUrl || ep.collectionViewUrl || "", url: ep.episodeUrl, durationMs: ep.durationMs,
  });
}

const DirectoryEpisodeCard = memo(function DirectoryEpisodeCard({ ep, variant, onOpenSubscribed, onPreview }: { ep: PodcastDirectoryEpisode; variant: "card" | "row"; onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>; onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void }) {
  const playState = useRadio((s) => (isMatchingPodcastEpisode(s, { url: ep.episodeUrl, guid: ep.episodeGuid, feedId: ep.localFeedId }) ? s.playState : null));
  const isCurrent = playState !== null, playing = isCurrent && playState === "playing", active = isCurrent && (playState === "playing" || playState === "connecting");
  const targetUrl = ep.feedUrl || ep.collectionViewUrl || "", fallbackUrl = ep.feedUrl && ep.collectionViewUrl ? ep.collectionViewUrl : "", isCard = variant === "card";
  const meta = (isCard ? [ep.collectionName, formatDurationMs(ep.durationMs)] : [ep.collectionName, formatPublished(ep.published), formatDurationMs(ep.durationMs)]).filter(Boolean).join(" · ");
  const btnPy = isCard ? "py-1" : "py-1.5";
  const actions = (
    <>
      {ep.episodeUrl && <button type="button" onClick={() => playDirectoryEpisode(ep)} className={`rounded-lg bg-[var(--accent)] px-2.5 ${btnPy} text-xs font-medium text-white hover:opacity-95`}>{active ? m.pause() : m.play()}</button>}
      {ep.localFeedId
        ? <button type="button" onClick={() => void onOpenSubscribed(ep.localFeedId!)} className={`rounded-lg bg-emerald-500/15 px-2.5 ${btnPy} text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400`}>{m.podcastSubscribed()} →</button>
        : <button type="button" disabled={!targetUrl} onClick={() => onPreview(targetUrl, fallbackUrl)} className={`rounded-lg border border-neutral-300 px-2.5 ${btnPy} text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800`}>{m.podcastViewShow()}</button>}
    </>
  );
  return (
    <div className={`flex items-start gap-3 rounded-xl border p-3 ${isCard ? "w-72 shrink-0 sm:w-80" : "transition-colors"} ${isCurrent ? "border-[var(--accent)]/50 bg-[var(--accent)]/6 dark:bg-[var(--accent)]/12" : isCard ? "border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900" : "border-neutral-200 bg-white hover:border-neutral-300 dark:border-neutral-800 dark:bg-neutral-900 dark:hover:border-neutral-700"}`}>
      <button type="button" disabled={!ep.episodeUrl} onClick={() => playDirectoryEpisode(ep)} aria-label={active ? m.pause() : m.play()} title={active ? m.pause() : m.play()} className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 disabled:cursor-default dark:bg-neutral-800">
        <MediaCover sources={[ep.artworkUrl]} isPodcast loading="lazy" className="flex h-14 w-14 items-center justify-center" iconClassName="h-6 w-6 text-neutral-500" />
        {ep.episodeUrl && (
          <span className={`absolute inset-0 flex items-center justify-center transition-opacity ${active ? "bg-black/45 opacity-100" : "bg-black/35 opacity-0 hover:opacity-100"}`}>
            {playing ? <EqBars /> : <PlayPauseIcon playing={active} className={`${active ? "" : "ml-0.5 "}h-5 w-5 text-white`} />}
          </span>
        )}
      </button>
      <div className={`min-w-0 flex-1 ${!isCard && ep.episodeUrl ? "cursor-pointer" : ""}`} onClick={!isCard ? () => ep.episodeUrl && playDirectoryEpisode(ep) : undefined}>
        {isCard && <span className="inline-block rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-300">{m.podcastTypeEpisode()}</span>}
        <p title={ep.trackName} className={isCard ? "mt-1 truncate text-sm font-semibold" : "line-clamp-1 text-sm font-medium"}>{ep.trackName}</p>
        {meta && <p title={meta} className={`mt-0.5 truncate ${CLS.muted}`}>{meta}</p>}
        {!isCard && ep.description && <p className="mt-1 line-clamp-2 text-xs leading-relaxed text-neutral-600 dark:text-neutral-300">{ep.description}</p>}
        {isCard && <div className="mt-2 flex flex-wrap items-center gap-1.5">{actions}</div>}
      </div>
      {!isCard && <div className="flex shrink-0 items-center gap-1.5 self-center">{actions}</div>}
    </div>
  );
});
