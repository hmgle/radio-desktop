import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { messages as m } from "../../locales";
import { errorText } from "../../i18n";
import { usePodcast, type PodcastSortKey, type PodcastStatusFilter } from "../../stores/podcast";
import { notifyInfo } from "../../notifications";
import { buildPodcastShowShareLink, buildPodcastShowShareText, copyToClipboard } from "../../utils/shareLink";
import { useVirtualList } from "../../hooks/useVirtualList";
import { BatchSelectBar, EPISODE_ROW_STRIDE, EpisodeRow, PodcastIcon } from "./EpisodeRow";

const EMPTY_IDS: string[] = [];

export function PodcastShowDetail() {
  const selectedFeedId = usePodcast((s) => s.selectedFeedId);
  const feed = usePodcast((s) => s.feeds.find((f) => f.id === s.selectedFeedId) ?? null);
  const episodes = usePodcast((s) => s.showEpisodes);
  const total = usePodcast((s) => s.showTotal);
  const loading = usePodcast((s) => s.showLoading);
  const loadingMore = usePodcast((s) => s.showLoadingMore);
  const showQuery = usePodcast((s) => s.showQuery);
  const showStatus = usePodcast((s) => s.showStatus);
  const showSort = usePodcast((s) => s.showSort);
  const showDownloadedOnly = usePodcast((s) => s.showDownloadedOnly);
  const refreshing = usePodcast((s) => s.refreshingFeeds);
  const selectedIds = usePodcast((s) => (s.selectionScope === "show" ? s.selectedEpisodeIds : EMPTY_IDS));
  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const onToggleCheck = useCallback((id: string) => usePodcast.getState().toggleEpisodeSelected(id, "show"), []);

  const [confirmUnsub, setConfirmUnsub] = useState(false);
  const listRef = useRef<HTMLDivElement>(null);
  const sentinelRef = useRef<HTMLDivElement>(null);
  const virtual = useVirtualList(listRef, episodes.length, EPISODE_ROW_STRIDE);

  useEffect(() => {
    return () => usePodcast.getState().clearSelectedEpisodes("show");
  }, []);

  useEffect(() => {
    const el = sentinelRef.current;
    if (!el || loading || episodes.length >= total) return;
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) void usePodcast.getState().loadShowEpisodes(false);
      },
      { root: listRef.current, rootMargin: "400px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [loading, episodes.length, total]);

  if (!selectedFeedId) return null;

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Show header */}
      <div className="border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex items-start gap-3">
          <button
            type="button"
            onClick={() => void usePodcast.getState().openShow(null)}
            className="mt-0.5 rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            ← {m.podcastBackToShows()}
          </button>
          {feed?.image ? (
            <img src={feed.image} alt="" className="h-12 w-12 shrink-0 rounded-xl object-cover" />
          ) : (
            <div className="flex h-12 w-12 shrink-0 items-center justify-center rounded-xl bg-neutral-200 dark:bg-neutral-800">
              <PodcastIcon className="h-6 w-6 text-neutral-500" />
            </div>
          )}
          <div className="min-w-0 flex-1">
            <h2 className="truncate text-base font-semibold">{feed?.title || "Podcast"}</h2>
            {feed?.author && <p className="truncate text-xs text-neutral-500 dark:text-neutral-400">{feed.author}</p>}
            {feed?.description && (
              <p className="mt-1 line-clamp-2 text-xs text-neutral-500 dark:text-neutral-400">{feed.description}</p>
            )}
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            <button
              type="button"
              disabled={refreshing}
              onClick={() => void usePodcast.getState().refreshFeeds(selectedFeedId)}
              className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {refreshing ? m.podcastRefreshing() : m.podcastRefreshShow()}
            </button>
            <button
              type="button"
              onClick={() => void usePodcast.getState().openShowSettings(selectedFeedId)}
              className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {m.podcastShowSettings()}
            </button>
            {feed?.url && (
              <>
                <button
                  type="button"
                  onClick={async () => {
                    if (await copyToClipboard(buildPodcastShowShareLink(feed.url))) {
                      notifyInfo(m.shareLinkCopied());
                    }
                  }}
                  className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                >
                  {m.shareCopyLink()}
                </button>
                <button
                  type="button"
                  onClick={async () => {
                    if (await copyToClipboard(buildPodcastShowShareText(feed))) {
                      notifyInfo(m.shareTextCopied());
                    }
                  }}
                  className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                >
                  {m.shareCopyAsText()}
                </button>
              </>
            )}
            {!confirmUnsub ? (
              <button
                type="button"
                onClick={() => setConfirmUnsub(true)}
                className="rounded-lg border border-red-300 px-2.5 py-1 text-xs text-red-600 hover:bg-red-50 dark:border-red-900 dark:text-red-400 dark:hover:bg-red-950/30"
              >
                {m.podcastUnsubscribe()}
              </button>
            ) : (
              <div className="flex items-center gap-1">
                <button
                  type="button"
                  onClick={() => {
                    setConfirmUnsub(false);
                    void usePodcast.getState().unsubscribeFeed(selectedFeedId);
                  }}
                  className="rounded-lg bg-red-600 px-2.5 py-1 text-xs font-medium text-white"
                >
                  {m.podcastUnsubscribe()}
                </button>
                <button
                  type="button"
                  onClick={() => setConfirmUnsub(false)}
                  className="rounded-lg border border-neutral-300 px-2 py-1 text-xs dark:border-neutral-700"
                >
                  {m.cancel()}
                </button>
              </div>
            )}
          </div>
        </div>
        {confirmUnsub && (
          <p className="mt-2 text-xs text-red-600 dark:text-red-400">{m.podcastConfirmUnsubscribe()}</p>
        )}
        {feed?.error && (
          <div
            role="alert"
            className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-red-200 bg-red-50 px-3 py-1.5 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300"
          >
            <span className="min-w-0 flex-1 break-words">{errorText(feed.error)}</span>
            <button
              type="button"
              disabled={refreshing}
              onClick={() => void usePodcast.getState().refreshFeeds(selectedFeedId)}
              className="shrink-0 rounded-md border border-red-300 px-2 py-0.5 text-xs font-medium hover:bg-red-100 disabled:opacity-40 dark:border-red-800 dark:hover:bg-red-900/40"
            >
              {m.retry()}
            </button>
          </div>
        )}
        {feed?.initialSyncPending && !feed.error && (
          <div
            role="status"
            className="mt-2 flex items-center gap-2 rounded-lg bg-[var(--accent)]/10 px-3 py-1.5 text-xs text-[var(--accent)]"
          >
            <span
              aria-hidden="true"
              className="h-3 w-3 animate-spin rounded-full border-2 border-current border-t-transparent"
            />
            <span>{m.podcastSyncingEpisodes()}</span>
          </div>
        )}

        {/* Filter bar */}
        <div className="mt-3 flex flex-wrap items-center gap-2">
          <input
            data-search-input="true"
            value={showQuery}
            onChange={(e) => usePodcast.getState().setShowFilter({ showQuery: e.target.value })}
            placeholder={m.podcastSearchEpisodes()}
            aria-label={m.podcastSearchEpisodes()}
            className="h-8 min-w-44 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
          />
          <select
            aria-label={m.podcastStatusAll()}
            value={showStatus}
            onChange={(e) => usePodcast.getState().setShowFilter({ showStatus: e.target.value as PodcastStatusFilter })}
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
          >
            <option value="all">{m.podcastStatusAll()}</option>
            <option value="unplayed">{m.podcastStatusUnplayed()}</option>
            <option value="progress">{m.podcastStatusInProgress()}</option>
            <option value="played">{m.podcastStatusPlayed()}</option>
          </select>
          <select
            aria-label={m.sortOrder()}
            value={showSort}
            onChange={(e) => usePodcast.getState().setShowFilter({ showSort: e.target.value as PodcastSortKey })}
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
          >
            <option value="newest">{m.podcastSortNewest()}</option>
            <option value="oldest">{m.podcastSortOldest()}</option>
            <option value="title">{m.podcastSortTitle()}</option>
          </select>
          <label className="flex cursor-pointer items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
            <input
              type="checkbox"
              checked={showDownloadedOnly}
              onChange={(e) => usePodcast.getState().setShowFilter({ showDownloadedOnly: e.target.checked })}
              className="accent-[var(--accent)]"
            />
            {m.podcastDownloadedOnly()}
          </label>
          <span className="text-xs text-neutral-400">{m.results(total)}</span>
        </div>

        <BatchSelectBar selectedIds={selectedIds} scope="show" className="mt-2" />
      </div>

      {/* Episodes list */}
      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-3 py-2">
        {loading && episodes.length === 0 ? (
          <div className="flex flex-col gap-2">
            {Array.from({ length: 8 }, (_, i) => (
              <div key={i} className="h-16 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : episodes.length === 0 ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">
            {feed?.initialSyncPending && !feed.error ? m.podcastSyncingEpisodes() : m.podcastEmptyEpisodes()}
          </div>
        ) : (
          <>
            <div style={{ paddingTop: virtual.paddingTop, paddingBottom: virtual.paddingBottom }} className="flex flex-col gap-1">
              {episodes.slice(virtual.start, virtual.end).map((ep) => (
                <EpisodeRow
                  key={ep.id}
                  episode={ep}
                  selectable
                  checked={selectedSet.has(ep.id)}
                  onToggleCheck={onToggleCheck}
                />
              ))}
            </div>
            <div ref={sentinelRef} className="h-4" />
            {loadingMore && <p className="py-2 text-center text-xs text-neutral-400">{m.loading()}</p>}
          </>
        )}
      </div>
    </div>
  );
}
