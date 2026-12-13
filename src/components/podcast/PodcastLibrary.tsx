import { useEffect, useRef } from "react";
import { messages as m } from "../../locales";
import {
  usePodcast,
  type PodcastLibraryView,
  type PodcastSortKey,
  type PodcastStatusFilter,
} from "../../stores/podcast";
import { useVirtualList } from "../../hooks/useVirtualList";
import { EPISODE_ROW_STRIDE, EpisodeRow } from "./EpisodeRow";

const EMPTY_IDS: string[] = [];

export function PodcastLibrary() {
  const view = usePodcast((s) => s.libraryView);
  const feeds = usePodcast((s) => s.feeds);
  const feedId = usePodcast((s) => s.libraryFeedId);
  const query = usePodcast((s) => s.libraryQuery);
  const status = usePodcast((s) => s.libraryStatus);
  const sort = usePodcast((s) => s.librarySort);
  const downloadedOnly = usePodcast((s) => s.libraryDownloadedOnly);
  const items = usePodcast((s) => s.libraryItems);
  const total = usePodcast((s) => s.libraryTotal);
  const loading = usePodcast((s) => s.libraryLoading);
  const loadingMore = usePodcast((s) => s.libraryLoadingMore);
  const selectedIds = usePodcast((s) => (s.selectionScope === "library" ? s.selectedEpisodeIds : EMPTY_IDS));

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

        <div className="flex flex-wrap items-center gap-2">
          <input
            data-search-input="true"
            value={query}
            onChange={(e) => usePodcast.getState().setLibraryFilter({ libraryQuery: e.target.value })}
            placeholder={m.podcastSearchEpisodes()}
            aria-label={m.podcastSearchEpisodes()}
            className="h-8 min-w-44 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
          />
          {feeds.length > 0 && (
            <select
              aria-label={m.podcastSubscriptions()}
              value={feedId}
              onChange={(e) => usePodcast.getState().setLibraryFilter({ libraryFeedId: e.target.value })}
              className="h-8 max-w-44 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
            >
              <option value="">{m.podcastBackToShows()}</option>
              {feeds.map((f) => (
                <option key={f.id} value={f.id}>
                  {f.title}
                </option>
              ))}
            </select>
          )}
          <select
            aria-label={m.podcastStatusAll()}
            value={status}
            onChange={(e) => usePodcast.getState().setLibraryFilter({ libraryStatus: e.target.value as PodcastStatusFilter })}
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
          >
            <option value="all">{m.podcastStatusAll()}</option>
            <option value="unplayed">{m.podcastStatusUnplayed()}</option>
            <option value="progress">{m.podcastStatusInProgress()}</option>
            <option value="played">{m.podcastStatusPlayed()}</option>
          </select>
          {view !== "history" && view !== "continue" && (
            <select
              aria-label={m.sortOrder()}
              value={sort}
              onChange={(e) => usePodcast.getState().setLibraryFilter({ librarySort: e.target.value as PodcastSortKey })}
              className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
            >
              <option value="newest">{m.podcastSortNewest()}</option>
              <option value="oldest">{m.podcastSortOldest()}</option>
              <option value="title">{m.podcastSortTitle()}</option>
            </select>
          )}
          <label className="flex cursor-pointer items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
            <input
              type="checkbox"
              checked={downloadedOnly}
              onChange={(e) => usePodcast.getState().setLibraryFilter({ libraryDownloadedOnly: e.target.checked })}
              className="accent-[var(--accent)]"
            />
            {m.podcastDownloadedOnly()}
          </label>
        </div>

        {selectedIds.length > 0 && (
          <div className="flex items-center gap-2 rounded-lg bg-[var(--accent)]/10 px-3 py-1.5 text-xs">
            <span className="font-medium text-[var(--accent)]">{m.podcastSelectedCount(selectedIds.length)}</span>
            <button
              type="button"
              onClick={() => void usePodcast.getState().markEpisodes(selectedIds, true)}
              className="rounded bg-[var(--accent)] px-2 py-0.5 text-white"
            >
              {m.podcastMarkPlayed()}
            </button>
            <button
              type="button"
              onClick={() => void usePodcast.getState().markEpisodes(selectedIds, false)}
              className="rounded border border-neutral-300 bg-white px-2 py-0.5 dark:border-neutral-700 dark:bg-neutral-800"
            >
              {m.podcastMarkUnplayed()}
            </button>
            <button
              type="button"
              onClick={() => usePodcast.getState().clearSelectedEpisodes("library")}
              className="ml-auto text-neutral-500 hover:underline"
            >
              {m.cancel()}
            </button>
          </div>
        )}
      </div>

      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-3 py-2">
        {loading && items.length === 0 ? (
          <div className="flex flex-col gap-2">
            {Array.from({ length: 8 }, (_, i) => (
              <div key={i} className="h-16 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : items.length === 0 ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">
            {m.podcastEmptyEpisodes()}
          </div>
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
                  checked={selectedIds.includes(ep.id)}
                  onToggleCheck={(id) => usePodcast.getState().toggleEpisodeSelected(id, "library")}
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
