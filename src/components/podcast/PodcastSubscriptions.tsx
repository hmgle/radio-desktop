import { useEffect, useState } from "react";
import { messages as m } from "../../locales";
import { errorText } from "../../i18n";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { PodcastIcon } from "./EpisodeRow";

export function PodcastSubscriptions() {
  const feeds = usePodcast((s) => s.feeds);
  const feedsQuery = usePodcast((s) => s.feedsQuery);
  const feedsLoading = usePodcast((s) => s.feedsLoading);
  const refreshing = usePodcast((s) => s.refreshingFeeds);
  const opmlImporting = usePodcast((s) => s.opmlImporting);
  const lastOpmlReport = usePodcast((s) => s.lastOpmlReport);
  const activeFeedId = useRadio((s) => (s.mediaKind === "podcast" ? s.episode?.feedId ?? "" : ""));
  const [exportMsg, setExportMsg] = useState("");
  const q = feedsQuery.trim().toLowerCase();
  const visibleFeeds = q
    ? feeds.filter((f) => f.title.toLowerCase().includes(q) || f.author.toLowerCase().includes(q))
    : feeds;

  useEffect(() => {
    void usePodcast.getState().loadFeeds();
  }, []);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="relative min-w-44 flex-1">
          <input
            data-search-input="true"
            value={feedsQuery}
            onChange={(e) => usePodcast.getState().setFeedsQuery(e.target.value)}
            placeholder={m.podcastSearchShows()}
            aria-label={m.podcastSearchShows()}
            className="h-9 w-full rounded-xl border border-neutral-300 bg-white px-3 text-sm outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
          />
        </div>
        <button
          type="button"
          onClick={() => useRadio.getState().openDialog("add-podcast")}
          className="h-9 rounded-lg bg-[var(--accent)] px-3 text-xs font-medium text-white hover:opacity-90"
        >
          {m.podcastAddFeed()}
        </button>
        <button
          type="button"
          disabled={refreshing}
          onClick={() => void usePodcast.getState().refreshFeeds()}
          className="h-9 rounded-lg border border-neutral-300 px-3 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
        >
          {refreshing ? m.podcastRefreshing() : m.podcastRefreshAll()}
        </button>
        <button
          type="button"
          disabled={opmlImporting}
          onClick={() => void usePodcast.getState().importOPML()}
          className="h-9 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
        >
          {opmlImporting ? m.podcastOpmlImporting() : m.podcastImportOPML()}
        </button>
        <button
          type="button"
          disabled={feeds.length === 0}
          onClick={async () => {
            const count = await usePodcast.getState().exportOPML();
            if (count > 0) setExportMsg(m.podcastOpmlExported(count));
          }}
          className="h-9 rounded-lg border border-neutral-300 px-2.5 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
        >
          {m.podcastExportOPML()}
        </button>
      </div>

      {lastOpmlReport && (
        <div role="status" className="border-b border-neutral-200 bg-emerald-500/10 px-4 py-2 text-xs text-emerald-700 dark:border-neutral-800 dark:text-emerald-300">
          {m.podcastOpmlSummary(lastOpmlReport.imported, lastOpmlReport.total, lastOpmlReport.failed)}
        </div>
      )}
      {exportMsg && (
        <div role="status" className="border-b border-neutral-200 bg-emerald-500/10 px-4 py-2 text-xs text-emerald-700 dark:border-neutral-800 dark:text-emerald-300">
          {exportMsg}
        </div>
      )}

      <div className="min-h-0 flex-1 overflow-y-auto p-4">
        {feedsLoading && feeds.length === 0 ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {Array.from({ length: 6 }, (_, i) => (
              <div key={i} className="h-24 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : visibleFeeds.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 text-center">
            <PodcastIcon className="h-10 w-10 text-neutral-300 dark:text-neutral-600" />
            <p className="max-w-72 text-xs leading-relaxed text-neutral-500 dark:text-neutral-400">
              {q ? m.noMatches() : m.podcastEmptySubscriptions()}
            </p>
            {q ? (
              <button
                type="button"
                onClick={() => usePodcast.getState().setFeedsQuery("")}
                className="rounded-lg border border-neutral-300 px-3 py-1.5 text-xs dark:border-neutral-700"
              >
                {m.resetSearch()}
              </button>
            ) : (
              <div className="flex gap-2">
                <button
                  type="button"
                  onClick={() => useRadio.getState().setSource("podcast-discover")}
                  className="rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white"
                >
                  {m.podcastDiscover()}
                </button>
                <button
                  type="button"
                  onClick={() => useRadio.getState().openDialog("add-podcast")}
                  className="rounded-lg border border-neutral-300 px-3 py-1.5 text-xs dark:border-neutral-700"
                >
                  {m.podcastAddFeed()}
                </button>
              </div>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {visibleFeeds.map((feed) => (
              <button
                key={feed.id}
                type="button"
                onClick={() => void usePodcast.getState().openShow(feed.id)}
                className={`flex items-start gap-3 rounded-xl border p-3 text-left transition-colors ${
                  activeFeedId === feed.id
                    ? "border-[var(--accent)]/40 bg-[var(--accent)]/5"
                    : "border-neutral-200 bg-white hover:border-neutral-300 dark:border-neutral-800 dark:bg-neutral-900 dark:hover:border-neutral-700"
                }`}
              >
                <ShowArt src={feed.image} />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-sm font-medium">{feed.title}</p>
                  {feed.author && (
                    <p className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">{feed.author}</p>
                  )}
                  <div className="mt-2 flex flex-wrap items-center gap-1.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                    {feed.initialSyncPending && !feed.error && (
                      <span className="rounded-full bg-[var(--accent)]/10 px-2 py-0.5 font-medium text-[var(--accent)]">
                        {m.podcastSyncing()}
                      </span>
                    )}
                    {feed.unplayedCount > 0 && (
                      <span className="rounded-full bg-[var(--accent)]/12 px-2 py-0.5 font-medium text-[var(--accent)]">
                        {m.podcastUnplayedCount(feed.unplayedCount)}
                      </span>
                    )}
                    {(!feed.initialSyncPending || feed.episodeCount > 0 || Boolean(feed.error)) && (
                      <span>{m.podcastEpisodesCount(feed.episodeCount)}</span>
                    )}
                  </div>
                  {feed.error && (
                    <p title={feed.error} className="mt-1 truncate text-[11px] text-red-500">
                      {errorText(feed.error)}
                    </p>
                  )}
                </div>
              </button>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

function ShowArt({ src }: { src?: string }) {
  const [err, setErr] = useState(false);
  useEffect(() => setErr(false), [src]);
  return (
    <div className="flex h-16 w-16 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400">
      {src && !err ? (
        <img src={src} alt="" onError={() => setErr(true)} className="h-16 w-16 object-cover" />
      ) : (
        <PodcastIcon className="h-7 w-7" />
      )}
    </div>
  );
}
