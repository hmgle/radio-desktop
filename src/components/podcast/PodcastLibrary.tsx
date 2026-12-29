import { useCallback, useEffect, useMemo, useRef } from "react";
import { useShallow } from "zustand/react/shallow";
import { useVirtualList } from "../../hooks/useVirtualList";
import { messages as m } from "../../locales";
import {
  usePodcast,
  type PodcastLibraryView,
  type PodcastSortKey,
  type PodcastStatusFilter,
} from "../../stores/podcast";
import { EpisodeFilterBar, SkeletonList } from "../shared";
import { BatchSelectBar, EPISODE_ROW_STRIDE, EpisodeRow } from "./EpisodeRow";

const EMPTY_IDS: string[] = [];

export function PodcastLibrary() {
  const { view, feeds, feedId, query, status, sort, downloadedOnly, items, total, loading, loadingMore, selectedIds } =
    usePodcast(
      useShallow((s) => ({
        view: s.libraryView,
        feeds: s.feeds,
        feedId: s.libraryFeedId,
        query: s.libraryQuery,
        status: s.libraryStatus,
        sort: s.librarySort,
        downloadedOnly: s.libraryDownloadedOnly,
        items: s.libraryItems,
        total: s.libraryTotal,
        loading: s.libraryLoading,
        loadingMore: s.libraryLoadingMore,
        selectedIds: s.selectionScope === "library" ? s.selectedEpisodeIds : EMPTY_IDS,
      })),
    );
  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const onToggleCheck = useCallback((id: string) => usePodcast.getState().toggleEpisodeSelected(id, "library"), []);

  const listRef = useRef<HTMLDivElement>(null);
  const sentinelRef = useRef<HTMLDivElement>(null);
  const virtual = useVirtualList(listRef, items.length, EPISODE_ROW_STRIDE);

  useEffect(() => {
    void usePodcast.getState().loadFeeds();
    void usePodcast.getState().loadLibrary(true);
    return () => usePodcast.getState().clearSelectedEpisodes("library");
  }, []);

  useEffect(() => {
    const el = sentinelRef.current;
    if (!el || loading || items.length >= total) return;
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) void usePodcast.getState().loadLibrary(false);
      },
      { root: listRef.current, rootMargin: "400px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [loading, items.length, total]);

  const TABS: { key: PodcastLibraryView; label: string }[] = [
    { key: "inbox", label: m.podcastInbox() },
    { key: "continue", label: m.podcastContinue() },
    { key: "saved", label: m.podcastSaved() },
    { key: "history", label: m.podcastHistory() },
    { key: "all", label: m.podcastAllEpisodes() },
  ];

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-col gap-2.5 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex flex-wrap items-center gap-1.5">
          {TABS.map((tab) => (
            <button
              key={tab.key}
              type="button"
              onClick={() => usePodcast.getState().setLibraryView(tab.key)}
              aria-pressed={view === tab.key}
              className={`rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                view === tab.key
                  ? "bg-[var(--accent)] text-white"
                  : "text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800"
              }`}
            >
              {tab.label}
            </button>
          ))}
          <span className="ml-auto text-xs text-neutral-400">{m.results(total)}</span>
        </div>

        <EpisodeFilterBar
          query={query}
          onQueryChange={(v) => usePodcast.getState().setLibraryFilter({ libraryQuery: v })}
          status={status}
          onStatusChange={(v) => usePodcast.getState().setLibraryFilter({ libraryStatus: v as PodcastStatusFilter })}
          sort={view !== "history" && view !== "continue" ? sort : undefined}
          onSortChange={(v) => usePodcast.getState().setLibraryFilter({ librarySort: v as PodcastSortKey })}
          downloadedOnly={downloadedOnly}
          onDownloadedOnlyChange={(v) => usePodcast.getState().setLibraryFilter({ libraryDownloadedOnly: v })}
          extraBeforeStatus={
            feeds.length > 0 ? (
              <select
                aria-label={m.podcastSubscriptions()}
                value={feedId}
                onChange={(e) => usePodcast.getState().setLibraryFilter({ libraryFeedId: e.target.value })}
                className="h-8 max-w-44 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
              >
                <option value="">{m.podcastBackToShows()}</option>
                {feeds.map((f) => (
                  <option key={f.id} value={f.id}>{f.title}</option>
                ))}
              </select>
            ) : undefined
          }
        />
        <BatchSelectBar selectedIds={selectedIds} scope="library" />
      </div>

      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-3 py-2">
        {loading && items.length === 0 ? (
          <SkeletonList count={8} />
        ) : items.length === 0 ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">{m.podcastEmptyEpisodes()}</div>
        ) : (
          <>
            <div style={{ paddingTop: virtual.paddingTop, paddingBottom: virtual.paddingBottom }} className="flex flex-col gap-1">
              {items.slice(virtual.start, virtual.end).map((ep) => (
                <EpisodeRow
                  key={ep.id}
                  episode={ep}
                  showFeedName
                  selectable
                  inboxMode={view === "inbox"}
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
