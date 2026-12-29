import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { messages as m } from "../../locales";
import { errorText, useLocale } from "../../i18n";
import type {
  PodcastDirectoryChannel,
  PodcastDirectoryEpisode,
  PodcastDirectoryItem,
  PodcastTopResult,
} from "../../mygo";
import { isMatchingPodcastEpisode, useRadio } from "../../store";
import {
  expandPodcastUrlKeys,
  isAnyKeySubscribing,
  PODCAST_CHART_BATCH_SIZE,
  PODCAST_RANDOM_BATCH_SIZE,
  usePodcast,
} from "../../stores/podcast";
import { EqBars } from "../ui";
import { PodcastIcon } from "./EpisodeRow";
import { HorizontalShelf } from "./HorizontalShelf";
import { PodcastBrowseShowDetail } from "./PodcastBrowseShowDetail";
import { formatDurationMs, formatPublished, REGION_PRESETS } from "./format";

const CHART_PREFETCH_MARGIN = "0px 0px 400px 0px";
const RANK_BUCKETS: readonly [number, number][] = [
  [1, 50],
  [51, 100],
  [101, 150],
  [151, 200],
];

function escapeAttrValue(value: string): string {
  if (typeof CSS !== "undefined" && typeof CSS.escape === "function") {
    return CSS.escape(value);
  }
  return value.replace(/["\\]/g, "\\$&");
}

function gridColumnsForWidth(width: number): number {
  if (width >= 1024) return 3;
  if (width >= 640) return 2;
  return 1;
}

function findFirstVisibleChartCardId(scroller: HTMLElement): string {
  const rootRect = scroller.getBoundingClientRect();
  if (rootRect.height <= 0) return "";
  const cards = scroller.querySelectorAll<HTMLElement>("[data-chart-card-id]");
  for (const card of cards) {
    const rect = card.getBoundingClientRect();
    if (rect.height > 0 && rect.bottom > rootRect.top) {
      return card.dataset.chartCardId ?? "";
    }
  }
  return "";
}

function focusCardPrimaryAction(scroller: HTMLElement, cardId: string): boolean {
  if (!cardId) return false;
  const card = scroller.querySelector<HTMLElement>(`[data-chart-card-id="${escapeAttrValue(cardId)}"]`);
  if (!card) return false;
  const target =
    card.querySelector<HTMLButtonElement>('[data-chart-primary-action="true"]:not(:disabled)') ??
    card.querySelector<HTMLButtonElement>("button:not(:disabled)");
  if (!target) return false;
  target.focus({ preventScroll: true });
  return true;
}

function DiscoverSearchForm() {
  const query = usePodcast((s) => s.discoverQuery);
  const loading = usePodcast((s) => s.discoverLoading);
  return (
    <form
      className="flex min-w-52 flex-1 gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        void usePodcast.getState().searchDirectory(query);
      }}
    >
      <div className="relative flex min-w-0 flex-1 items-center">
        <input
          data-search-input="true"
          value={query}
          onChange={(e) => usePodcast.getState().setDiscoverQuery(e.target.value)}
          placeholder={m.podcastSearchDirectory()}
          aria-label={m.podcastSearchDirectory()}
          className="h-9 min-w-0 flex-1 rounded-xl border border-neutral-300 bg-white pl-3 pr-8 text-sm outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
        />
        {query && (
          <button
            type="button"
            aria-label={m.clear()}
            onClick={() => void usePodcast.getState().searchDirectory("")}
            className="absolute right-2 flex h-5 w-5 items-center justify-center rounded-full text-xs text-neutral-400 hover:bg-neutral-200/80 hover:text-neutral-700 dark:hover:bg-neutral-700 dark:hover:text-neutral-200"
          >
            ×
          </button>
        )}
      </div>
      <button
        type="submit"
        disabled={loading}
        className="h-9 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white disabled:opacity-50"
      >
        {m.podcastDiscover()}
      </button>
    </form>
  );
}

export function PodcastDiscover() {
  const locale = useLocale();
  const zh = locale.toLowerCase().startsWith("zh");
  const categories = usePodcast((s) => s.categories);
  const country = usePodcast((s) => s.discoverCountry);
  const category = usePodcast((s) => s.discoverCategory);
  const mode = usePodcast((s) => s.discoverMode);
  const items = usePodcast((s) => s.discoverItems);
  const searchResult = usePodcast((s) => s.discoverSearch);
  const discoverViewSeq = usePodcast((s) => s.discoverViewSeq);
  const chartVisibleCount = usePodcast((s) => s.discoverChartVisibleCount);
  const hideSubscribed = usePodcast((s) => s.discoverChartHideSubscribed);
  const loading = usePodcast((s) => s.discoverLoading);
  const error = usePodcast((s) => s.discoverError);
  const activeChannel = usePodcast((s) => s.activeChannel);
  const activeChannelShows = usePodcast((s) => s.activeChannelShows);
  const activeChannelLoading = usePodcast((s) => s.activeChannelLoading);
  const activeChannelError = usePodcast((s) => s.activeChannelError);
  const browseShowUrl = usePodcast((s) => s.browseShowUrl);

  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const loadMoreSentinelRef = useRef<HTMLDivElement>(null);
  const scrollTopRef = useRef(0);
  const containerWidthRef = useRef(0);
  const visibleAnchorIdRef = useRef("");
  const anchorDebounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const explicitAnchorRef = useRef<{ viewSeq: number; anchorId: string } | null>(null);
  const pendingHideFocusRef = useRef<{
    removedId: string;
    nextId: string;
    prevId: string;
    triggerEl: Element | null;
  } | null>(null);
  const restoredForMountRef = useRef(false);
  const prevViewSeqRef = useRef(discoverViewSeq);
  const prevChannelIdRef = useRef<string | null>(activeChannel?.id ?? null);
  const pendingJumpIdRef = useRef<string | null>(null);
  const latestMetaRef = useRef({ discoverViewSeq, mode, browseShowUrl });
  latestMetaRef.current = { discoverViewSeq, mode, browseShowUrl };

  const [expandedShows, setExpandedShows] = useState(false);
  const [expandedChannels, setExpandedChannels] = useState(false);
  const [showBackToTop, setShowBackToTop] = useState(false);
  const [jumpTick, setJumpTick] = useState(0);

  const isChartMode = mode === "charts";
  const isRandomMode = mode === "random";

  const displayItems = useMemo(
    () => (hideSubscribed && mode !== "search" ? items.filter((it) => !it.localFeedId) : items),
    [items, hideSubscribed, mode],
  );
  const effectiveVisibleCount = Math.min(displayItems.length, chartVisibleCount);
  const visibleChartItems = useMemo(
    () => (mode === "search" ? [] : displayItems.slice(0, effectiveVisibleCount)),
    [mode, displayItems, effectiveVisibleCount],
  );
  const hasMoreCharts = mode !== "search" && effectiveVisibleCount < displayItems.length;

  const rankBuckets = useMemo(() => {
    if (!isChartMode || displayItems.length <= PODCAST_CHART_BATCH_SIZE) return [];
    const buckets: { start: number; end: number; firstIdx: number; targetId: string }[] = [];
    for (const [start, end] of RANK_BUCKETS) {
      let firstIdx = -1;
      let maxRank = 0;
      for (let idx = 0; idx < displayItems.length; idx++) {
        const rank = displayItems[idx]!.chartRank ?? idx + 1;
        if (rank >= start && rank <= end) {
          if (firstIdx < 0) firstIdx = idx;
          if (rank > maxRank) maxRank = rank;
        }
      }
      if (firstIdx >= 0) {
        buckets.push({
          start,
          end: maxRank || end,
          firstIdx,
          targetId: displayItems[firstIdx]!.collectionId,
        });
      }
    }
    return buckets.length >= 2 ? buckets : [];
  }, [isChartMode, displayItems]);

  const persistChartScroll = useCallback((anchorId?: string, focusAnchor = false) => {
    const meta = latestMetaRef.current;
    if (meta.mode === "search") return;
    const scroller = scrollContainerRef.current;
    const scrollTop = scroller ? scroller.scrollTop : scrollTopRef.current;
    const containerWidth = scroller ? scroller.clientWidth : containerWidthRef.current;
    const resolvedAnchor =
      anchorId !== undefined ? anchorId : scroller ? findFirstVisibleChartCardId(scroller) : visibleAnchorIdRef.current;
    scrollTopRef.current = scrollTop;
    containerWidthRef.current = containerWidth;
    visibleAnchorIdRef.current = resolvedAnchor;
    explicitAnchorRef.current = resolvedAnchor ? { viewSeq: meta.discoverViewSeq, anchorId: resolvedAnchor } : null;
    usePodcast.getState().saveDiscoverChartScroll({
      viewSeq: meta.discoverViewSeq,
      scrollTop,
      anchorId: resolvedAnchor,
      containerWidth,
      focusAnchor: Boolean(focusAnchor && resolvedAnchor),
    });
  }, []);

  useEffect(() => {
    void usePodcast.getState().loadCategories();
    const st = usePodcast.getState();
    if (st.discoverMode !== "search" && !st.discoverLoading && st.discoverItems.length === 0) {
      void st.loadCharts({ random: st.discoverMode === "random" });
    }
    return () => {
      if (anchorDebounceRef.current !== null) {
        clearTimeout(anchorDebounceRef.current);
        anchorDebounceRef.current = null;
      }
      const meta = latestMetaRef.current;
      if (meta.mode !== "search" && !meta.browseShowUrl) {
        const explicit = explicitAnchorRef.current;
        const preserveExplicit = explicit && explicit.viewSeq === meta.discoverViewSeq;
        if (preserveExplicit) return;
        const scroller = scrollContainerRef.current;
        const resolvedAnchor = scroller ? findFirstVisibleChartCardId(scroller) : visibleAnchorIdRef.current;
        usePodcast.getState().saveDiscoverChartScroll({
          viewSeq: meta.discoverViewSeq,
          scrollTop: scroller ? scroller.scrollTop : scrollTopRef.current,
          anchorId: resolvedAnchor,
          containerWidth: scroller ? scroller.clientWidth : containerWidthRef.current,
          focusAnchor: false,
        });
      }
    };
  }, []);

  useEffect(() => {
    setExpandedShows(false);
    setExpandedChannels(false);
  }, [discoverViewSeq]);

  const activeChannelId = activeChannel?.id ?? null;
  useLayoutEffect(() => {
    if (browseShowUrl) {
      restoredForMountRef.current = false;
      return;
    }
    const scroller = scrollContainerRef.current;
    if (!scroller) return;

    const viewChanged = prevViewSeqRef.current !== discoverViewSeq;
    const channelChanged = prevChannelIdRef.current !== activeChannelId;
    prevViewSeqRef.current = discoverViewSeq;
    prevChannelIdRef.current = activeChannelId;

    if (viewChanged || channelChanged) {
      scroller.scrollTop = 0;
      scrollTopRef.current = 0;
      visibleAnchorIdRef.current = "";
      explicitAnchorRef.current = null;
      setShowBackToTop(false);
      restoredForMountRef.current = false;
      return;
    }

    if (mode !== "search" && !restoredForMountRef.current) {
      const st = usePodcast.getState();
      if (st.discoverChartScrollViewSeq === discoverViewSeq) {
        scroller.scrollTop = st.discoverChartScrollTop;
        scrollTopRef.current = st.discoverChartScrollTop;
        containerWidthRef.current = scroller.clientWidth;
        const savedWidth = st.discoverChartAnchorWidth;
        const currWidth = scroller.clientWidth;
        const layoutChanged =
          savedWidth > 0 &&
          currWidth > 0 &&
          (gridColumnsForWidth(savedWidth) !== gridColumnsForWidth(currWidth) || Math.abs(currWidth - savedWidth) > 40);
        if (layoutChanged && st.discoverChartAnchorId) {
          const card = scroller.querySelector<HTMLElement>(
            `[data-chart-card-id="${escapeAttrValue(st.discoverChartAnchorId)}"]`,
          );
          if (card && typeof card.scrollIntoView === "function") {
            card.scrollIntoView({ block: "nearest" });
            scrollTopRef.current = scroller.scrollTop;
          }
        }
        if (st.discoverChartFocusAnchor && st.discoverChartAnchorId) {
          focusCardPrimaryAction(scroller, st.discoverChartAnchorId);
          st.clearDiscoverChartFocusAnchor();
        }
        visibleAnchorIdRef.current = findFirstVisibleChartCardId(scroller);
        setShowBackToTop(scroller.scrollTop > 600);
        restoredForMountRef.current = true;
      }
    }
  }, [discoverViewSeq, activeChannelId, browseShowUrl, mode]);

  useLayoutEffect(() => {
    const targetId = pendingJumpIdRef.current;
    if (!targetId) return;
    const scroller = scrollContainerRef.current;
    if (!scroller) return;
    const card = scroller.querySelector<HTMLElement>(`[data-chart-card-id="${escapeAttrValue(targetId)}"]`);
    if (!card) return;
    pendingJumpIdRef.current = null;
    if (typeof card.scrollIntoView === "function") {
      card.scrollIntoView({ block: "start" });
    } else {
      scroller.scrollTop = Math.max(0, card.offsetTop);
    }
    focusCardPrimaryAction(scroller, targetId);
    scrollTopRef.current = scroller.scrollTop;
    visibleAnchorIdRef.current = targetId;
    explicitAnchorRef.current = null;
    setShowBackToTop(scroller.scrollTop > 600);
  }, [effectiveVisibleCount, jumpTick]);

  useLayoutEffect(() => {
    const pending = pendingHideFocusRef.current;
    if (!pending) return;
    if (!hideSubscribed) {
      pendingHideFocusRef.current = null;
      return;
    }
    const stillPresent = displayItems.some((it) => it.collectionId === pending.removedId);
    if (stillPresent) return;

    pendingHideFocusRef.current = null;
    const scroller = scrollContainerRef.current;
    if (!scroller) return;
    const active = document.activeElement;
    const focusWasLost =
      !active ||
      active === document.body ||
      active === pending.triggerEl ||
      !active.isConnected;
    if (!focusWasLost) return;

    if (displayItems.length === 0) {
      scroller.querySelector<HTMLButtonElement>('[data-testid="show-subscribed-recovery"]')?.focus({ preventScroll: true });
      return;
    }
    if (!focusCardPrimaryAction(scroller, pending.nextId)) {
      if (!focusCardPrimaryAction(scroller, pending.prevId)) {
        focusCardPrimaryAction(scroller, displayItems[0]!.collectionId);
      }
    }
  }, [displayItems, hideSubscribed]);

  useEffect(() => {
    if (!isChartMode || loading || Boolean(error) || !hasMoreCharts || browseShowUrl) return;
    const sentinel = loadMoreSentinelRef.current;
    const root = scrollContainerRef.current;
    if (!sentinel || !root || typeof IntersectionObserver !== "function") return;
    let disposed = false;
    const capturedViewSeq = discoverViewSeq;
    const io = new IntersectionObserver(
      (entries) => {
        if (disposed) return;
        if (!entries.some((e) => e.isIntersecting)) return;
        const st = usePodcast.getState();
        if (
          st.discoverViewSeq !== capturedViewSeq ||
          st.discoverMode !== "charts" ||
          st.discoverLoading ||
          Boolean(st.browseShowUrl)
        ) {
          return;
        }
        disposed = true;
        io.disconnect();
        st.loadMoreDiscoverCharts(PODCAST_CHART_BATCH_SIZE);
      },
      { root, rootMargin: CHART_PREFETCH_MARGIN, threshold: 0 },
    );
    io.observe(sentinel);
    return () => {
      disposed = true;
      io.disconnect();
    };
  }, [isChartMode, loading, error, hasMoreCharts, discoverViewSeq, effectiveVisibleCount, browseShowUrl]);

  const scrollToTop = useCallback(() => {
    const scroller = scrollContainerRef.current;
    if (!scroller) return;
    if (typeof scroller.scrollTo === "function") {
      scroller.scrollTo({ top: 0, behavior: "smooth" });
    } else {
      scroller.scrollTop = 0;
    }
    scrollTopRef.current = 0;
    visibleAnchorIdRef.current = "";
    explicitAnchorRef.current = null;
    setShowBackToTop(false);
  }, []);

  const jumpToRankBucket = useCallback(
    (bucket: { start: number; end: number; firstIdx: number; targetId: string }) => {
      if (bucket.start <= 1) {
        scrollToTop();
        const scroller = scrollContainerRef.current;
        if (scroller) focusCardPrimaryAction(scroller, bucket.targetId);
        pendingJumpIdRef.current = null;
        return;
      }
      usePodcast.getState().ensureDiscoverChartVisible(bucket.firstIdx + PODCAST_CHART_BATCH_SIZE);
      pendingJumpIdRef.current = bucket.targetId;
      setJumpTick((n) => n + 1);
    },
    [scrollToTop],
  );

  const handleQuickSubscribe = useCallback(
    (cardId: string) => {
      if (!hideSubscribed) return;
      const idx = displayItems.findIndex((it) => it.collectionId === cardId);
      if (idx < 0) return;
      pendingHideFocusRef.current = {
        removedId: cardId,
        nextId: displayItems[idx + 1]?.collectionId ?? "",
        prevId: displayItems[idx - 1]?.collectionId ?? "",
        triggerEl: document.activeElement,
      };
    },
    [hideSubscribed, displayItems],
  );

  const openSubscribedShow = useCallback(
    async (feedId: string, anchorId?: string) => {
      persistChartScroll(anchorId, true);
      useRadio.getState().setSource("podcast-subscriptions");
      await usePodcast.getState().openShow(feedId);
    },
    [persistChartScroll],
  );

  const openShowPreview = useCallback(
    (targetUrl: string, fallbackUrl = "", anchorId?: string) => {
      if (!targetUrl) return;
      persistChartScroll(anchorId, true);
      void usePodcast.getState().openBrowseShow(targetUrl, fallbackUrl);
    },
    [persistChartScroll],
  );

  const openChannel = useCallback((ch: PodcastDirectoryChannel) => {
    void usePodcast.getState().openChannel(ch);
  }, []);

  if (browseShowUrl) {
    return <PodcastBrowseShowDetail />;
  }

  const hasAnySearchResults = Boolean(
    searchResult &&
      (searchResult.topResults.length > 0 ||
        searchResult.shows.length > 0 ||
        searchResult.channels.length > 0 ||
        searchResult.episodes.length > 0),
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-col gap-2.5 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex flex-wrap items-center gap-2">
          <DiscoverSearchForm />

          <select
            aria-label={m.podcastRegion()}
            value={REGION_PRESETS.some((r) => r.code === country) ? country : ""}
            onChange={(e) => usePodcast.getState().setDiscoverCountry(e.target.value)}
            className="h-9 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs dark:border-neutral-700 dark:bg-neutral-900"
          >
            {REGION_PRESETS.map((r) => (
              <option key={r.code || "auto"} value={r.code}>
                {zh ? r.labelZh : r.labelEn}
              </option>
            ))}
          </select>

          <button
            type="button"
            disabled={loading}
            onClick={() => void usePodcast.getState().loadCharts({ random: false })}
            className={`h-9 rounded-lg border px-2.5 text-xs ${
              mode === "charts"
                ? "border-[var(--accent)]/50 bg-[var(--accent)]/10 text-[var(--accent)]"
                : "border-neutral-300 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            }`}
          >
            {m.podcastTopCharts()}
          </button>

          <button
            type="button"
            disabled={loading}
            onClick={() => void usePodcast.getState().loadCharts({ random: true })}
            className={`h-9 rounded-lg border px-2.5 text-xs ${
              mode === "random"
                ? "border-[var(--accent)]/50 bg-[var(--accent)]/10 text-[var(--accent)]"
                : "border-neutral-300 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            }`}
          >
            {m.podcastSurpriseMe()}
          </button>

          <button
            type="button"
            onClick={() => useRadio.getState().openDialog("add-podcast")}
            className="h-9 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {m.podcastAddFeed()}
          </button>
        </div>

        {/* Category pills */}
        <div className="flex gap-1.5 overflow-x-auto pb-0.5">
          <button
            type="button"
            onClick={() => void usePodcast.getState().loadCharts({ category: "", random: mode === "random" })}
            className={`shrink-0 rounded-full px-2.5 py-1 text-xs transition-colors ${
              category === "" && mode !== "search"
                ? "bg-[var(--accent)] text-white"
                : "bg-neutral-200/70 text-neutral-600 hover:bg-neutral-200 dark:bg-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-700"
            }`}
          >
            {m.podcastAllCategories()}
          </button>
          {categories.map((cat) => (
            <button
              key={cat.id}
              type="button"
              onClick={() => void usePodcast.getState().loadCharts({ category: cat.slug, random: mode === "random" })}
              className={`shrink-0 rounded-full px-2.5 py-1 text-xs transition-colors ${
                category === cat.slug && mode !== "search"
                  ? "bg-[var(--accent)] text-white"
                  : "bg-neutral-200/70 text-neutral-600 hover:bg-neutral-200 dark:bg-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-700"
              }`}
            >
              {zh ? cat.labelZh : cat.labelEn}
            </button>
          ))}
        </div>
      </div>

      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          ref={scrollContainerRef}
          data-discover-scroller="true"
          onScroll={(e) => {
            const el = e.currentTarget;
            scrollTopRef.current = el.scrollTop;
            containerWidthRef.current = el.clientWidth;
            explicitAnchorRef.current = null;
            if (mode !== "search") {
              if (anchorDebounceRef.current !== null) clearTimeout(anchorDebounceRef.current);
              anchorDebounceRef.current = setTimeout(() => {
                anchorDebounceRef.current = null;
                const scroller = scrollContainerRef.current;
                if (scroller && latestMetaRef.current.mode !== "search") {
                  visibleAnchorIdRef.current = findFirstVisibleChartCardId(scroller);
                }
              }, 150);
            }
            const shouldShow = mode !== "search" && el.scrollTop > 600;
            setShowBackToTop((prev) => (prev === shouldShow ? prev : shouldShow));
          }}
          className="min-h-0 flex-1 overflow-y-auto p-4"
        >
        {error && (
          <div
            role="alert"
            className="mb-3 rounded-xl border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300"
          >
            {errorText(error)}
          </div>
        )}

        {mode === "search" ? (
          loading ? (
            <SearchSkeleton />
          ) : activeChannel ? (
            <div className="space-y-4">
              <div className="flex flex-wrap items-center gap-3 rounded-xl border border-neutral-200 bg-white p-3.5 dark:border-neutral-800 dark:bg-neutral-900">
                <button
                  type="button"
                  onClick={() => void usePodcast.getState().openChannel(null)}
                  className="rounded-lg border border-neutral-300 px-2.5 py-1.5 text-xs font-medium hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                >
                  ← {m.podcastBackToSearch()}
                </button>
                <ChannelArtwork channel={activeChannel} />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-sm font-semibold">{activeChannel.name}</p>
                  <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                    {activeChannelLoading
                      ? m.loading()
                      : m.podcastChannelShowsCount(activeChannelShows.length)}
                  </p>
                </div>
              </div>

              {activeChannelError && (
                <div
                  role="alert"
                  className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-900/70 dark:bg-amber-950/30 dark:text-amber-300"
                >
                  <div className="space-y-0.5">
                    {activeChannelShows.length > 0 && (
                      <p className="font-medium">{m.podcastChannelPartialError()}</p>
                    )}
                    <p>{errorText(activeChannelError)}</p>
                  </div>
                  <button
                    type="button"
                    onClick={() => void usePodcast.getState().openChannel(activeChannel)}
                    className="shrink-0 rounded-lg border border-amber-300 px-2.5 py-1 text-xs font-medium hover:bg-amber-100 dark:border-amber-800 dark:hover:bg-amber-900/50"
                  >
                    {m.retry()}
                  </button>
                </div>
              )}

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
                {activeChannelShows.map((item, idx) => (
                  <ShowGridCard
                    key={`${item.collectionId || item.feedUrl || item.collectionName}-${idx}`}
                    item={item}
                    onOpenSubscribed={openSubscribedShow}
                    onPreview={openShowPreview}
                  />
                ))}
              </div>
            </div>
          ) : error && !hasAnySearchResults ? null : !hasAnySearchResults ? (
            searchResult ? (
              <div className="py-12 text-center text-sm text-neutral-500 dark:text-neutral-400">
                {m.podcastNoSearchResults()}
              </div>
            ) : null
          ) : (
            <div className="space-y-6">
              {searchResult!.topResults.length > 0 && (
                <HorizontalShelf
                  title={m.podcastSearchTopResults()}
                  itemCount={searchResult!.topResults.length}
                >
                  {searchResult!.topResults.map((tr, idx) => (
                    <TopResultCard
                      key={`${tr.kind}-${tr.show?.collectionId ?? tr.channel?.id ?? tr.episode?.trackId ?? idx}`}
                      result={tr}
                      onOpenSubscribed={openSubscribedShow}
                      onPreview={openShowPreview}
                      onOpenChannel={openChannel}
                    />
                  ))}
                </HorizontalShelf>
              )}

              {searchResult!.shows.length > 0 && (
                <HorizontalShelf
                  title={m.podcastSearchSectionShows()}
                  count={searchResult!.shows.length}
                  itemCount={searchResult!.shows.length}
                  expandable={searchResult!.shows.length > 4}
                  expanded={expandedShows}
                  onToggleExpand={() => setExpandedShows((v) => !v)}
                  gridClassName="grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5"
                >
                  {searchResult!.shows.map((item, idx) => (
                    <ShowShelfCard
                      key={`${item.collectionId || item.feedUrl || item.collectionName}-${idx}`}
                      item={item}
                      expanded={expandedShows}
                      onOpenSubscribed={openSubscribedShow}
                      onPreview={openShowPreview}
                    />
                  ))}
                </HorizontalShelf>
              )}

              {searchResult!.channels.length > 0 && (
                <HorizontalShelf
                  title={m.podcastSearchSectionChannels()}
                  count={searchResult!.channels.length}
                  itemCount={searchResult!.channels.length}
                  expandable={searchResult!.channels.length > 3}
                  expanded={expandedChannels}
                  onToggleExpand={() => setExpandedChannels((v) => !v)}
                  gridClassName="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3"
                >
                  {searchResult!.channels.map((ch) => (
                    <ChannelCard
                      key={ch.id}
                      channel={ch}
                      expanded={expandedChannels}
                      onOpen={openChannel}
                    />
                  ))}
                </HorizontalShelf>
              )}

              {searchResult!.episodes.length > 0 && (
                <section aria-label={m.podcastSearchSectionEpisodes()} className="space-y-2.5">
                  <div className="flex items-center gap-2">
                    <h2 className="text-sm font-semibold tracking-tight text-neutral-900 dark:text-neutral-100">
                      {m.podcastSearchSectionEpisodes()}
                    </h2>
                    <span className="rounded-full bg-neutral-200/80 px-2 py-0.5 text-[11px] font-medium text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
                      {searchResult!.episodes.length}
                    </span>
                  </div>
                  <div className="space-y-2">
                    {searchResult!.episodes.map((ep, idx) => (
                      <DirectoryEpisodeCard
                        variant="row"
                        key={`${ep.trackId || ep.episodeUrl || ep.trackName}-${idx}`}
                        ep={ep}
                        onOpenSubscribed={openSubscribedShow}
                        onPreview={openShowPreview}
                      />
                    ))}
                  </div>
                </section>
              )}
            </div>
          )
        ) : loading ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {Array.from({ length: 9 }, (_, i) => (
              <div key={i} className="h-24 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : error && items.length === 0 ? null : items.length === 0 ? (
          <div className="flex flex-col items-center justify-center gap-3 rounded-2xl border border-dashed border-neutral-300 px-6 py-12 text-center dark:border-neutral-700">
            <p className="max-w-md text-sm text-neutral-600 dark:text-neutral-300">{m.podcastChartsEmpty()}</p>
            {category !== "" && (
              <button
                type="button"
                onClick={() => void usePodcast.getState().loadCharts({ category: "", random: isRandomMode })}
                className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white hover:opacity-90"
              >
                {m.podcastAllCategories()}
              </button>
            )}
          </div>
        ) : (
          <div className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-sm font-semibold tracking-tight text-neutral-900 dark:text-neutral-100">
                  {isRandomMode ? m.podcastSurpriseMe() : m.podcastTopCharts()}
                </h2>
                <span className="rounded-full bg-neutral-200/80 px-2 py-0.5 text-[11px] font-medium tabular-nums text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
                  {m.podcastChartsTotal(displayItems.length)}
                </span>
                {rankBuckets.length > 0 && (
                  <div
                    role="group"
                    aria-label={m.podcastChartJumpTo()}
                    className="flex flex-wrap items-center gap-1"
                  >
                    {rankBuckets.map((bucket) => (
                      <button
                        key={`${bucket.start}-${bucket.end}`}
                        type="button"
                        onClick={() => jumpToRankBucket(bucket)}
                        className="rounded-md border border-neutral-300/80 bg-white px-2 py-0.5 text-[11px] tabular-nums text-neutral-600 transition-colors hover:border-[var(--accent)] hover:text-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-300"
                      >
                        {bucket.start === bucket.end ? `${bucket.start}` : `${bucket.start}–${bucket.end}`}
                      </button>
                    ))}
                  </div>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-2.5">
                <label className="flex cursor-pointer select-none items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
                  <input
                    type="checkbox"
                    checked={hideSubscribed}
                    onChange={(e) => usePodcast.getState().setDiscoverChartHideSubscribed(e.target.checked)}
                    className="h-3.5 w-3.5 rounded border-neutral-300 accent-[var(--accent)]"
                  />
                  <span>{m.podcastHideSubscribed()}</span>
                </label>
                {isRandomMode && (
                  <button
                    type="button"
                    disabled={loading}
                    onClick={() => void usePodcast.getState().loadCharts({ random: true })}
                    className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs font-medium hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:hover:bg-neutral-800"
                  >
                    {m.podcastRandomReshuffle()}
                  </button>
                )}
              </div>
            </div>

            {displayItems.length === 0 ? (
              <div className="flex flex-col items-center justify-center gap-3 rounded-2xl border border-dashed border-neutral-300 px-6 py-10 text-center dark:border-neutral-700">
                <p className="text-sm text-neutral-600 dark:text-neutral-300">
                  {m.podcastAllSubscribedHidden(items.length)}
                </p>
                <button
                  type="button"
                  data-testid="show-subscribed-recovery"
                  onClick={() => usePodcast.getState().setDiscoverChartHideSubscribed(false)}
                  className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white hover:opacity-90"
                >
                  {m.podcastShowSubscribed()}
                </button>
              </div>
            ) : (
              <>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
                  {visibleChartItems.map((item) => (
                    <ShowGridCard
                      key={`${item.collectionId}-${item.chartRank ?? 0}`}
                      item={item}
                      softRank={isRandomMode}
                      onOpenSubscribed={openSubscribedShow}
                      onPreview={openShowPreview}
                      onQuickSubscribe={handleQuickSubscribe}
                    />
                  ))}
                </div>

                {isChartMode && hasMoreCharts && (
                  <div ref={loadMoreSentinelRef} data-testid="chart-load-more-sentinel" className="h-1" />
                )}

                <div className="flex flex-col items-center gap-2.5 py-3 text-center">
                  {isChartMode ? (
                    hasMoreCharts ? (
                      <>
                        <p className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                          {m.podcastChartsShownProgress(visibleChartItems.length, displayItems.length)}
                        </p>
                        <button
                          type="button"
                          onClick={() => usePodcast.getState().loadMoreDiscoverCharts(PODCAST_CHART_BATCH_SIZE)}
                          className="rounded-lg border border-neutral-300 px-3.5 py-1.5 text-xs font-medium text-neutral-700 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-200 dark:hover:bg-neutral-800"
                        >
                          {m.podcastChartsLoadMore()}
                        </button>
                      </>
                    ) : (
                      <>
                        <p className="text-xs text-neutral-500 dark:text-neutral-400">
                          {m.podcastChartsAllShown(displayItems.length)}
                        </p>
                        {!showBackToTop && displayItems.length > PODCAST_CHART_BATCH_SIZE && (
                          <button
                            type="button"
                            onClick={scrollToTop}
                            className="rounded-lg border border-neutral-300 px-3 py-1.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                          >
                            {m.podcastBackToTop()}
                          </button>
                        )}
                      </>
                    )
                  ) : hasMoreCharts ? (
                    <>
                      <p className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                        {m.podcastRandomExplored(visibleChartItems.length, displayItems.length)}
                      </p>
                      <button
                        type="button"
                        onClick={() => usePodcast.getState().loadMoreDiscoverCharts(PODCAST_RANDOM_BATCH_SIZE)}
                        className="rounded-lg bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-white hover:opacity-90"
                      >
                        {m.podcastRandomLoadMore(
                          Math.min(PODCAST_RANDOM_BATCH_SIZE, displayItems.length - visibleChartItems.length),
                        )}
                      </button>
                    </>
                  ) : (
                    <>
                      <p className="text-xs text-neutral-500 dark:text-neutral-400">
                        {m.podcastRandomExhausted(displayItems.length)}
                      </p>
                      <div className="flex flex-wrap items-center justify-center gap-2">
                        <button
                          type="button"
                          onClick={() => void usePodcast.getState().loadCharts({ random: true })}
                          className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white hover:opacity-90"
                        >
                          {m.podcastRandomReshuffle()}
                        </button>
                        {!showBackToTop && displayItems.length > PODCAST_RANDOM_BATCH_SIZE && (
                          <button
                            type="button"
                            onClick={scrollToTop}
                            className="rounded-lg border border-neutral-300 px-3 py-1.5 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                          >
                            {m.podcastBackToTop()}
                          </button>
                        )}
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
          <button
            type="button"
            onClick={scrollToTop}
            aria-label={m.podcastBackToTop()}
            title={m.podcastBackToTop()}
            className="absolute bottom-4 right-5 z-10 rounded-full border border-neutral-300 bg-white/95 px-3 py-1.5 text-xs font-medium text-neutral-700 shadow-md backdrop-blur transition-colors hover:border-[var(--accent)] hover:text-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900/95 dark:text-neutral-200"
          >
            ↑ {m.podcastBackToTop()}
          </button>
        )}
      </div>
    </div>
  );
}

function SearchSkeleton() {
  return (
    <div className="space-y-6">
      <div className="space-y-2.5">
        <div className="h-4 w-28 animate-pulse rounded bg-neutral-200/80 dark:bg-neutral-800" />
        <div className="flex gap-3 overflow-hidden">
          {Array.from({ length: 4 }, (_, i) => (
            <div key={i} className="h-24 w-72 shrink-0 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
          ))}
        </div>
      </div>
      <div className="space-y-2.5">
        <div className="h-4 w-24 animate-pulse rounded bg-neutral-200/80 dark:bg-neutral-800" />
        <div className="flex gap-3 overflow-hidden">
          {Array.from({ length: 6 }, (_, i) => (
            <div key={i} className="h-56 w-40 shrink-0 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
          ))}
        </div>
      </div>
      <div className="space-y-2.5">
        <div className="h-4 w-24 animate-pulse rounded bg-neutral-200/80 dark:bg-neutral-800" />
        {Array.from({ length: 4 }, (_, i) => (
          <div key={i} className="h-20 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
        ))}
      </div>
    </div>
  );
}

function CoverImage({
  src,
  className,
  iconClassName = "h-6 w-6 text-neutral-500",
}: {
  src?: string;
  className: string;
  iconClassName?: string;
}) {
  const [failed, setFailed] = useState(false);
  useEffect(() => setFailed(false), [src]);
  if (!src || failed) {
    return <PodcastIcon className={iconClassName} />;
  }
  return (
    <img
      src={src}
      alt=""
      loading="lazy"
      decoding="async"
      onError={() => setFailed(true)}
      className={className}
    />
  );
}

function QuickSubscribeButton({
  targetUrl,
  fallbackUrl = "",
  item,
  onSubscribeStart,
}: {
  targetUrl: string;
  fallbackUrl?: string;
  item?: PodcastDirectoryItem;
  onSubscribeStart?: (cardId: string) => void;
}) {
  const expandedKeys = useMemo(
    () => expandPodcastUrlKeys([targetUrl, fallbackUrl]),
    [targetUrl, fallbackUrl],
  );
  const subscribing = usePodcast((s) => isAnyKeySubscribing(s.subscribingUrls, expandedKeys));
  return (
    <button
      type="button"
      disabled={!targetUrl || subscribing}
      onClick={() => {
        if (item?.collectionId) onSubscribeStart?.(item.collectionId);
        void usePodcast.getState().subscribeShowByUrl(
          targetUrl,
          fallbackUrl,
          item
            ? {
                title: item.collectionName || undefined,
                author: item.artistName || undefined,
                image: item.artworkUrl || undefined,
                website: item.collectionViewUrl || undefined,
                description: item.description || undefined,
              }
            : undefined,
        );
      }}
      aria-label={subscribing ? m.podcastSubscribing() : m.podcastSubscribe()}
      title={subscribing ? m.podcastSubscribing() : m.podcastSubscribe()}
      className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-[var(--accent)]/40 bg-[var(--accent)]/10 text-[var(--accent)] transition-colors hover:bg-[var(--accent)] hover:text-white disabled:opacity-40"
    >
      {subscribing ? (
        <span
          aria-hidden="true"
          className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-current border-t-transparent"
        />
      ) : (
        <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" className="h-3.5 w-3.5">
          <path d="M12 5v14M5 12h14" strokeLinecap="round" />
        </svg>
      )}
    </button>
  );
}

function ShowCardActions({
  item,
  onOpenSubscribed,
  onPreview,
  onQuickSubscribe,
  compact = false,
}: {
  item: PodcastDirectoryItem;
  onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void;
  onQuickSubscribe?: (cardId: string) => void;
  compact?: boolean;
}) {
  const targetUrl = item.feedUrl || item.collectionViewUrl || "";
  const fallbackUrl = item.feedUrl && item.collectionViewUrl ? item.collectionViewUrl : "";
  if (item.localFeedId) {
    return (
      <button
        type="button"
        data-chart-primary-action="true"
        onClick={() => void onOpenSubscribed(item.localFeedId!, item.collectionId)}
        className={`${compact ? "w-full px-2" : "px-2.5"} rounded-lg bg-emerald-500/15 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400`}
      >
        {m.podcastSubscribed()} →
      </button>
    );
  }
  return (
    <>
      <button
        type="button"
        data-chart-primary-action="true"
        disabled={!targetUrl}
        onClick={() => onPreview(targetUrl, fallbackUrl, item.collectionId)}
        className={`${compact ? "min-w-0 flex-1 px-2" : "px-2.5"} rounded-lg border border-neutral-300 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800`}
      >
        {m.podcastViewShow()}
      </button>
      <QuickSubscribeButton
        targetUrl={targetUrl}
        fallbackUrl={fallbackUrl}
        item={item}
        onSubscribeStart={onQuickSubscribe}
      />
    </>
  );
}

const ShowGridCard = memo(function ShowGridCard({
  item,
  softRank = false,
  onOpenSubscribed,
  onPreview,
  onQuickSubscribe,
}: {
  item: PodcastDirectoryItem;
  softRank?: boolean;
  onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void;
  onQuickSubscribe?: (cardId: string) => void;
}) {
  return (
    <div
      data-chart-card-id={item.collectionId}
      className="flex items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 dark:border-neutral-800 dark:bg-neutral-900"
    >
      <div className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
        <CoverImage src={item.artworkUrl} className="h-14 w-14 object-cover" />
        {item.chartRank && (
          <span
            className={`absolute left-1 top-1 rounded px-1 text-[10px] font-semibold tabular-nums ${
              softRank ? "bg-black/45 text-white/85" : "bg-black/70 text-white"
            }`}
          >
            #{item.chartRank}
          </span>
        )}
      </div>
      <div className="min-w-0 flex-1">
        <p title={item.collectionName} className="truncate text-sm font-medium">
          {item.collectionName}
        </p>
        <p className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
          {item.artistName}
        </p>
        {item.primaryGenreName && (
          <p className="mt-0.5 truncate text-[11px] text-neutral-400">{item.primaryGenreName}</p>
        )}
        <div className="mt-2 flex items-center gap-1.5">
          <ShowCardActions
            item={item}
            onOpenSubscribed={onOpenSubscribed}
            onPreview={onPreview}
            onQuickSubscribe={onQuickSubscribe}
          />
        </div>
      </div>
    </div>
  );
});

const ShowShelfCard = memo(function ShowShelfCard({
  item,
  expanded,
  onOpenSubscribed,
  onPreview,
}: {
  item: PodcastDirectoryItem;
  expanded: boolean;
  onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void;
}) {
  return (
    <div
      className={`flex flex-col rounded-xl border border-neutral-200 bg-white p-2.5 transition-colors hover:border-neutral-300 dark:border-neutral-800 dark:bg-neutral-900 dark:hover:border-neutral-700 ${
        expanded ? "w-full" : "w-40 shrink-0 sm:w-44"
      }`}
    >
      <div className="relative flex aspect-square w-full items-center justify-center overflow-hidden rounded-lg bg-neutral-200 dark:bg-neutral-800">
        <CoverImage src={item.artworkUrl} className="h-full w-full object-cover" iconClassName="h-8 w-8 text-neutral-500" />
      </div>
      <div className="mt-2.5 flex min-w-0 flex-1 flex-col">
        <p title={item.collectionName} className="line-clamp-2 text-xs font-semibold leading-snug">
          {item.collectionName}
        </p>
        <p title={item.artistName} className="mt-0.5 truncate text-[11px] text-neutral-500 dark:text-neutral-400">
          {item.artistName}
        </p>
        {item.primaryGenreName && (
          <p className="mt-0.5 truncate text-[10px] text-neutral-400">{item.primaryGenreName}</p>
        )}
        <div className="mt-auto flex items-center gap-1.5 pt-2.5">
          <ShowCardActions item={item} onOpenSubscribed={onOpenSubscribed} onPreview={onPreview} compact />
        </div>
      </div>
    </div>
  );
});

function ChannelArtwork({ channel }: { channel: PodcastDirectoryChannel }) {
  const arts = (channel.artworks && channel.artworks.length > 0
    ? channel.artworks
    : channel.artworkUrl
      ? [channel.artworkUrl]
      : []
  ).slice(0, 4);

  if (arts.length >= 2) {
    return (
      <div className="grid h-14 w-14 shrink-0 grid-cols-2 grid-rows-2 gap-0.5 overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
        {arts.map((src, i) => (
          <img key={i} src={src} alt="" className="h-full w-full object-cover" />
        ))}
        {arts.length < 4 &&
          Array.from({ length: 4 - arts.length }, (_, i) => (
            <div key={`pad-${i}`} className="bg-neutral-300/60 dark:bg-neutral-700/60" />
          ))}
      </div>
    );
  }
  return (
    <div className="flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
      {arts[0] ? (
        <img src={arts[0]} alt="" className="h-full w-full object-cover" />
      ) : (
        <PodcastIcon className="h-6 w-6 text-neutral-500" />
      )}
    </div>
  );
}

const ChannelCard = memo(function ChannelCard({
  channel,
  expanded,
  onOpen,
}: {
  channel: PodcastDirectoryChannel;
  expanded: boolean;
  onOpen: (ch: PodcastDirectoryChannel) => void;
}) {
  const sampleTitles = (channel.shows ?? [])
    .slice(0, 2)
    .map((s) => s.collectionName)
    .join(" · ");
  const metaLabel =
    channel.showCount > 1
      ? m.podcastChannelShowsCount(channel.showCount)
      : m.podcastChannelPublisher();

  return (
    <div
      className={`flex items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 transition-colors hover:border-neutral-300 dark:border-neutral-800 dark:bg-neutral-900 dark:hover:border-neutral-700 ${
        expanded ? "w-full" : "w-64 shrink-0"
      }`}
    >
      <ChannelArtwork channel={channel} />
      <div className="min-w-0 flex-1">
        <p title={channel.name} className="truncate text-sm font-semibold">
          {channel.name}
        </p>
        <p className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
          {metaLabel}
        </p>
        {sampleTitles && (
          <p title={sampleTitles} className="mt-0.5 truncate text-[11px] text-neutral-400">
            {sampleTitles}
          </p>
        )}
        <div className="mt-2">
          <button
            type="button"
            onClick={() => onOpen(channel)}
            className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {m.podcastViewChannel()} →
          </button>
        </div>
      </div>
    </div>
  );
});

const TopResultCard = memo(function TopResultCard({
  result,
  onOpenSubscribed,
  onPreview,
  onOpenChannel,
}: {
  result: PodcastTopResult;
  onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void;
  onOpenChannel: (ch: PodcastDirectoryChannel) => void;
}) {
  if (result.kind === "channel" && result.channel) {
    const ch = result.channel;
    const sub =
      ch.showCount > 1 ? m.podcastChannelShowsCount(ch.showCount) : m.podcastChannelPublisher();
    return (
      <div className="flex w-72 shrink-0 items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 sm:w-80 dark:border-neutral-800 dark:bg-neutral-900">
        <ChannelArtwork channel={ch} />
        <div className="min-w-0 flex-1">
          <span className="inline-block rounded bg-indigo-500/12 px-1.5 py-0.5 text-[10px] font-medium text-indigo-700 dark:text-indigo-300">
            {m.podcastTypeChannel()}
          </span>
          <p title={ch.name} className="mt-1 truncate text-sm font-semibold">
            {ch.name}
          </p>
          <p className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">{sub}</p>
          <div className="mt-2">
            <button
              type="button"
              onClick={() => onOpenChannel(ch)}
              className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {m.podcastViewChannel()} →
            </button>
          </div>
        </div>
      </div>
    );
  }

  if (result.kind === "episode" && result.episode) {
    return (
      <DirectoryEpisodeCard
        variant="card"
        ep={result.episode}
        onOpenSubscribed={onOpenSubscribed}
        onPreview={onPreview}
      />
    );
  }

  if (result.show) {
    const show = result.show;
    return (
      <div className="flex w-72 shrink-0 items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 sm:w-80 dark:border-neutral-800 dark:bg-neutral-900">
        <div className="flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
          <CoverImage src={show.artworkUrl} className="h-14 w-14 object-cover" />
        </div>
        <div className="min-w-0 flex-1">
          <span className="inline-block rounded bg-[var(--accent)]/12 px-1.5 py-0.5 text-[10px] font-medium text-[var(--accent)]">
            {m.podcastTypeShow()}
          </span>
          <p title={show.collectionName} className="mt-1 truncate text-sm font-semibold">
            {show.collectionName}
          </p>
          <p title={show.artistName} className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
            {show.artistName}
          </p>
          <div className="mt-2 flex items-center gap-1.5">
            <ShowCardActions item={show} onOpenSubscribed={onOpenSubscribed} onPreview={onPreview} />
          </div>
        </div>
      </div>
    );
  }

  return null;
});

function playDirectoryEpisode(ep: PodcastDirectoryEpisode) {
  if (!ep.episodeUrl) return;
  const s = useRadio.getState();
  const isCurrent = isMatchingPodcastEpisode(s, {
    url: ep.episodeUrl,
    guid: ep.episodeGuid,
    feedId: ep.localFeedId,
  });
  if (isCurrent) {
    s.togglePlay();
    return;
  }
  void s.playTransientPodcastEpisode({
    title: ep.trackName,
    feedTitle: ep.collectionName,
    feedImage: ep.artworkUrl,
    feedUrl: ep.feedUrl,
    subscriptionUrl: ep.collectionViewUrl || ep.feedUrl || "",
    localFeedId: ep.localFeedId || "",
    guid: ep.episodeGuid || "",
    published: ep.published,
    description: ep.description,
    website: ep.trackViewUrl || ep.collectionViewUrl || "",
    url: ep.episodeUrl,
    durationMs: ep.durationMs,
  });
}

const DirectoryEpisodeCard = memo(function DirectoryEpisodeCard({
  ep,
  variant,
  onOpenSubscribed,
  onPreview,
}: {
  ep: PodcastDirectoryEpisode;
  variant: "card" | "row";
  onOpenSubscribed: (feedId: string, anchorId?: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string, anchorId?: string) => void;
}) {
  const isCurrent = useRadio((s) =>
    isMatchingPodcastEpisode(s, { url: ep.episodeUrl, guid: ep.episodeGuid, feedId: ep.localFeedId }),
  );
  const playState = useRadio((s) =>
    isMatchingPodcastEpisode(s, { url: ep.episodeUrl, guid: ep.episodeGuid, feedId: ep.localFeedId })
      ? s.playState
      : null,
  );
  const playing = isCurrent && playState === "playing";
  const active = isCurrent && (playState === "playing" || playState === "connecting");
  const targetUrl = ep.feedUrl || ep.collectionViewUrl || "";
  const fallbackUrl = ep.feedUrl && ep.collectionViewUrl ? ep.collectionViewUrl : "";
  const isCard = variant === "card";
  const meta = (isCard
    ? [ep.collectionName, formatDurationMs(ep.durationMs)]
    : [ep.collectionName, formatPublished(ep.published), formatDurationMs(ep.durationMs)]
  )
    .filter(Boolean)
    .join(" · ");
  const btnPy = isCard ? "py-1" : "py-1.5";
  const actions = (
    <>
      {ep.episodeUrl && (
        <button
          type="button"
          onClick={() => playDirectoryEpisode(ep)}
          className={`rounded-lg bg-[var(--accent)] px-2.5 ${btnPy} text-xs font-medium text-white hover:opacity-95`}
        >
          {active ? m.pause() : m.play()}
        </button>
      )}
      {ep.localFeedId ? (
        <button
          type="button"
          onClick={() => void onOpenSubscribed(ep.localFeedId!)}
          className={`rounded-lg bg-emerald-500/15 px-2.5 ${btnPy} text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400`}
        >
          {m.podcastSubscribed()} →
        </button>
      ) : (
        <button
          type="button"
          disabled={!targetUrl}
          onClick={() => onPreview(targetUrl, fallbackUrl)}
          className={`rounded-lg border border-neutral-300 px-2.5 ${btnPy} text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800`}
        >
          {m.podcastViewShow()}
        </button>
      )}
    </>
  );

  return (
    <div
      className={`flex items-start gap-3 rounded-xl border p-3 ${isCard ? "w-72 shrink-0 sm:w-80" : "transition-colors"} ${
        isCurrent
          ? "border-[var(--accent)]/50 bg-[var(--accent)]/6 dark:bg-[var(--accent)]/12"
          : isCard
            ? "border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900"
            : "border-neutral-200 bg-white hover:border-neutral-300 dark:border-neutral-800 dark:bg-neutral-900 dark:hover:border-neutral-700"
      }`}
    >
      <button
        type="button"
        disabled={!ep.episodeUrl}
        onClick={() => playDirectoryEpisode(ep)}
        aria-label={active ? m.pause() : m.play()}
        title={active ? m.pause() : m.play()}
        className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 disabled:cursor-default dark:bg-neutral-800"
      >
        <CoverImage src={ep.artworkUrl} className="h-14 w-14 object-cover" />
        {ep.episodeUrl && (
          <span
            className={`absolute inset-0 flex items-center justify-center transition-opacity ${
              active ? "bg-black/45 opacity-100" : "bg-black/35 opacity-0 hover:opacity-100"
            }`}
          >
            {playing ? (
              <EqBars />
            ) : active ? (
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="h-5 w-5 text-white">
                <rect x="6" y="5" width="4" height="14" rx="1" />
                <rect x="14" y="5" width="4" height="14" rx="1" />
              </svg>
            ) : (
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="ml-0.5 h-5 w-5 text-white">
                <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
              </svg>
            )}
          </span>
        )}
      </button>
      <div
        className={`min-w-0 flex-1 ${!isCard && ep.episodeUrl ? "cursor-pointer" : ""}`}
        onClick={
          !isCard
            ? () => {
                if (ep.episodeUrl) playDirectoryEpisode(ep);
              }
            : undefined
        }
      >
        {isCard && (
          <span className="inline-block rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-300">
            {m.podcastTypeEpisode()}
          </span>
        )}
        <p
          title={ep.trackName}
          className={isCard ? "mt-1 truncate text-sm font-semibold" : "line-clamp-1 text-sm font-medium"}
        >
          {ep.trackName}
        </p>
        {meta && (
          <p title={meta} className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
            {meta}
          </p>
        )}
        {!isCard && ep.description && (
          <p className="mt-1 line-clamp-2 text-xs leading-relaxed text-neutral-600 dark:text-neutral-300">
            {ep.description}
          </p>
        )}
        {isCard && <div className="mt-2 flex flex-wrap items-center gap-1.5">{actions}</div>}
      </div>
      {!isCard && <div className="flex shrink-0 items-center gap-1.5 self-center">{actions}</div>}
    </div>
  );
});
