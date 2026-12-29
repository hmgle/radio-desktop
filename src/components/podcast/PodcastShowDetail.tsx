import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { useVirtualList } from "../../hooks/useVirtualList";
import { errorText } from "../../i18n";
import { messages as m } from "../../locales";
import { notifyInfo } from "../../notifications";
import { usePodcast, type PodcastSortKey, type PodcastStatusFilter } from "../../stores/podcast";
import { buildPodcastShowShareLink, buildPodcastShowShareText, copyToClipboard } from "../../utils/shareLink";
import { CLS, EpisodeFilterBar, InlineConfirm, MediaCover, SkeletonList } from "../shared";
import { BatchSelectBar, EPISODE_ROW_STRIDE, EpisodeRow } from "./EpisodeRow";

const EMPTY_IDS: string[] = [];

export function PodcastShowDetail() {
  const { selectedFeedId, feed, episodes, total, loading, loadingMore, showQuery, showStatus, showSort, showDownloadedOnly, refreshing, selectedIds } = usePodcast(
    useShallow((s) => ({
      selectedFeedId: s.selectedFeedId, feed: s.feeds.find((f) => f.id === s.selectedFeedId) ?? null,
      episodes: s.showEpisodes, total: s.showTotal, loading: s.showLoading, loadingMore: s.showLoadingMore,
      showQuery: s.showQuery, showStatus: s.showStatus, showSort: s.showSort, showDownloadedOnly: s.showDownloadedOnly,
      refreshing: s.refreshingFeeds, selectedIds: s.selectionScope === "show" ? s.selectedEpisodeIds : EMPTY_IDS,
    })),
  );
  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const onToggleCheck = useCallback((id: string) => usePodcast.getState().toggleEpisodeSelected(id, "show"), []);
  const [confirmUnsub, setConfirmUnsub] = useState(false);
  const listRef = useRef<HTMLDivElement>(null), sentinelRef = useRef<HTMLDivElement>(null);
  const virtual = useVirtualList(listRef, episodes.length, EPISODE_ROW_STRIDE);

  useEffect(() => () => usePodcast.getState().clearSelectedEpisodes("show"), []);
  useEffect(() => {
    const el = sentinelRef.current;
    if (!el || loading || episodes.length >= total) return;
    const io = new IntersectionObserver((entries) => { if (entries.some((e) => e.isIntersecting)) void usePodcast.getState().loadShowEpisodes(false); }, { root: listRef.current, rootMargin: "400px" });
    io.observe(el);
    return () => io.disconnect();
  }, [loading, episodes.length, total]);

  if (!selectedFeedId) return null;

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex items-start gap-3">
          <button type="button" onClick={() => void usePodcast.getState().openShow(null)} className={`mt-0.5 ${CLS.btnSecondary}`}>← {m.podcastBackToShows()}</button>
          <MediaCover sources={[feed?.image]} isPodcast className="flex h-12 w-12 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800" iconClassName="h-6 w-6 text-neutral-500" />
          <div className="min-w-0 flex-1">
            <h2 className="truncate text-base font-semibold">{feed?.title || "Podcast"}</h2>
            {feed?.author && <p className={`truncate ${CLS.muted}`}>{feed.author}</p>}
            {feed?.description && <p className={`mt-1 line-clamp-2 ${CLS.muted}`}>{feed.description}</p>}
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            <button type="button" disabled={refreshing} onClick={() => void usePodcast.getState().refreshFeeds(selectedFeedId)} className={CLS.btnSecondary}>{refreshing ? m.podcastRefreshing() : m.podcastRefreshShow()}</button>
            <button type="button" onClick={() => void usePodcast.getState().openShowSettings(selectedFeedId)} className={CLS.btnSecondary}>{m.podcastShowSettings()}</button>
            {feed?.url && (
              <>
                <button type="button" onClick={async () => { if (await copyToClipboard(buildPodcastShowShareLink(feed.url))) notifyInfo(m.shareLinkCopied()); }} className={CLS.btnSecondary}>{m.shareCopyLink()}</button>
                <button type="button" onClick={async () => { if (await copyToClipboard(buildPodcastShowShareText(feed))) notifyInfo(m.shareTextCopied()); }} className={CLS.btnSecondary}>{m.shareCopyAsText()}</button>
              </>
            )}
            {!confirmUnsub ? (
              <button type="button" onClick={() => setConfirmUnsub(true)} className="rounded-lg border border-red-300 px-2.5 py-1 text-xs text-red-600 hover:bg-red-50 dark:border-red-900 dark:text-red-400 dark:hover:bg-red-950/30">{m.podcastUnsubscribe()}</button>
            ) : (
              <InlineConfirm confirmLabel={m.podcastUnsubscribe()} onConfirm={() => { setConfirmUnsub(false); void usePodcast.getState().unsubscribeFeed(selectedFeedId); }} onCancel={() => setConfirmUnsub(false)} />
            )}
          </div>
        </div>
        {confirmUnsub && <p className="mt-2 text-xs text-red-600 dark:text-red-400">{m.podcastConfirmUnsubscribe()}</p>}
        {feed?.error && (
          <div role="alert" className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-red-200 bg-red-50 px-3 py-1.5 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300">
            <span className="min-w-0 flex-1 break-words">{errorText(feed.error)}</span>
            <button type="button" disabled={refreshing} onClick={() => void usePodcast.getState().refreshFeeds(selectedFeedId)} className="shrink-0 rounded-md border border-red-300 px-2 py-0.5 text-xs font-medium hover:bg-red-100 disabled:opacity-40 dark:border-red-800 dark:hover:bg-red-900/40">{m.retry()}</button>
          </div>
        )}
        {feed?.initialSyncPending && !feed.error && (
          <div role="status" className="mt-2 flex items-center gap-2 rounded-lg bg-[var(--accent)]/10 px-3 py-1.5 text-xs text-[var(--accent)]">
            <span aria-hidden="true" className="h-3 w-3 animate-spin rounded-full border-2 border-current border-t-transparent" /><span>{m.podcastSyncingEpisodes()}</span>
          </div>
        )}
        <EpisodeFilterBar
          className="mt-3" query={showQuery} onQueryChange={(v) => usePodcast.getState().setShowFilter({ showQuery: v })}
          status={showStatus} onStatusChange={(v) => usePodcast.getState().setShowFilter({ showStatus: v as PodcastStatusFilter })}
          sort={showSort} onSortChange={(v) => usePodcast.getState().setShowFilter({ showSort: v as PodcastSortKey })}
          downloadedOnly={showDownloadedOnly} onDownloadedOnlyChange={(v) => usePodcast.getState().setShowFilter({ showDownloadedOnly: v })}
          rightSlot={<span className="text-xs text-neutral-400">{m.results(total)}</span>}
        />
        <BatchSelectBar selectedIds={selectedIds} scope="show" className="mt-2" />
      </div>

      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-3 py-2">
        {loading && !episodes.length ? <SkeletonList count={8} /> : !episodes.length ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">{feed?.initialSyncPending && !feed.error ? m.podcastSyncingEpisodes() : m.podcastEmptyEpisodes()}</div>
        ) : (
          <>
            <div style={{ paddingTop: virtual.paddingTop, paddingBottom: virtual.paddingBottom }} className="flex flex-col gap-1">
              {episodes.slice(virtual.start, virtual.end).map((ep) => <EpisodeRow key={ep.id} episode={ep} selectable checked={selectedSet.has(ep.id)} onToggleCheck={onToggleCheck} />)}
            </div>
            <div ref={sentinelRef} className="h-4" />
            {loadingMore && <p className="py-2 text-center text-xs text-neutral-400">{m.loading()}</p>}
          </>
        )}
      </div>
    </div>
  );
}
