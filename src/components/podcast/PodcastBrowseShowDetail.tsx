import { memo, useEffect, useMemo, useRef, useState } from "react";
import { messages as m } from "../../locales";
import { errorText, useLocale } from "../../i18n";
import type { PodcastEpisode, PodcastFeed } from "../../mygo";
import { isMatchingPodcastEpisode, useRadio } from "../../store";
import { usePodcast, type PodcastSortKey } from "../../stores/podcast";
import { useVirtualList } from "../../hooks/useVirtualList";
import { EqBars } from "../ui";
import { PodcastIcon } from "./EpisodeRow";
import { formatDurationMs, formatPublished } from "./format";

const BROWSE_ROW_STRIDE = 88; // 84px row + 4px gap

interface IndexedBrowseEpisode {
  ep: PodcastEpisode;
  publishedMs: number;
  titleLower: string;
  descLower: string;
}

function compareIndexedPublished(a: IndexedBrowseEpisode, b: IndexedBrowseEpisode): number {
  if (a.ep.published && b.ep.published && a.ep.published !== b.ep.published) {
    if (!Number.isNaN(a.publishedMs) && !Number.isNaN(b.publishedMs) && a.publishedMs !== b.publishedMs) {
      return a.publishedMs - b.publishedMs;
    }
    return a.ep.published.localeCompare(b.ep.published);
  }
  return 0;
}

export function PodcastBrowseShowDetail() {
  useLocale();
  const browseUrl = usePodcast((s) => s.browseShowUrl);
  const browseFallbackUrl = usePodcast((s) => s.browseShowFallbackUrl);
  const data = usePodcast((s) => s.browseShowData);
  const loading = usePodcast((s) => s.browseShowLoading);
  const loadingAll = usePodcast((s) => s.browseShowLoadingAll);
  const error = usePodcast((s) => s.browseShowError);
  const subscribing = usePodcast((s) => s.browseShowSubscribing);
  const activeChannel = usePodcast((s) => s.activeChannel);
  const discoverMode = usePodcast((s) => s.discoverMode);

  const [query, setQuery] = useState("");
  const [sort, setSort] = useState<PodcastSortKey>("newest");
  const [descExpanded, setDescExpanded] = useState(false);
  const listRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setQuery("");
    setSort("newest");
    setDescExpanded(false);
    if (listRef.current) listRef.current.scrollTop = 0;
  }, [browseUrl]);

  const rawEpisodes = data?.episodes ?? [];
  const hasCandidates = Boolean(data?.candidateUrls && data.candidateUrls.length > 0);
  const hasFeed = Boolean(data && !hasCandidates && (data.feed.title || data.feed.url || data.feed.id));
  const episodesCap = data?.episodesCap ?? 0;

  const indexedEpisodes = useMemo<IndexedBrowseEpisode[]>(() => {
    if (!data?.episodes) return [];
    return data.episodes.map((ep) => ({
      ep,
      publishedMs: ep.published ? Date.parse(ep.published) : Number.NaN,
      titleLower: ep.title.toLowerCase(),
      descLower: ep.description ? ep.description.toLowerCase() : "",
    }));
  }, [data?.episodes]);

  // Pre-sort once per (indexedEpisodes, sort) with a cached Intl.Collator;
  // subsequent search keystrokes only filter (preserving sort order in O(N)).
  const sortedEpisodes = useMemo(() => {
    if (indexedEpisodes.length === 0) return [];
    const copy = [...indexedEpisodes];
    if (sort === "newest") {
      copy.sort((a, b) => {
        const cmp = compareIndexedPublished(b, a);
        if (cmp !== 0) return cmp;
        if (a.ep.published && !b.ep.published) return -1;
        if (!a.ep.published && b.ep.published) return 1;
        return (a.ep.sourceOrder ?? 0) - (b.ep.sourceOrder ?? 0);
      });
    } else if (sort === "oldest") {
      copy.sort((a, b) => {
        const cmp = compareIndexedPublished(a, b);
        if (cmp !== 0) return cmp;
        if (a.ep.published && !b.ep.published) return -1;
        if (!a.ep.published && b.ep.published) return 1;
        return (b.ep.sourceOrder ?? 0) - (a.ep.sourceOrder ?? 0);
      });
    } else if (sort === "title") {
      const collator = new Intl.Collator(undefined, { sensitivity: "base" });
      copy.sort((a, b) => collator.compare(a.ep.title, b.ep.title));
    }
    return copy;
  }, [indexedEpisodes, sort]);

  const episodes = useMemo(() => {
    if (sortedEpisodes.length === 0) return [];
    const needle = query.trim().toLowerCase();
    if (!needle) return sortedEpisodes.map((item) => item.ep);
    const out: typeof sortedEpisodes[number]["ep"][] = [];
    for (let i = 0; i < sortedEpisodes.length; i++) {
      const item = sortedEpisodes[i]!;
      if (item.titleLower.includes(needle) || item.descLower.includes(needle)) {
        out.push(item.ep);
      }
    }
    return out;
  }, [sortedEpisodes, query]);

  const virtual = useVirtualList(listRef, episodes.length, BROWSE_ROW_STRIDE);

  if (!browseUrl) return null;

  const backLabel = activeChannel
    ? m.podcastBackToChannel()
    : discoverMode === "search"
      ? m.podcastBackToSearch()
      : m.podcastBackToDiscover();

  const openSubscribed = async (feedId: string) => {
    useRadio.getState().setSource("podcast-subscriptions");
    await usePodcast.getState().openShow(feedId);
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Header */}
      <div className="border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex items-start gap-3">
          <button
            type="button"
            onClick={() => void usePodcast.getState().openBrowseShow(null)}
            className="mt-0.5 shrink-0 rounded-lg border border-neutral-300 px-2.5 py-1 text-xs font-medium hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            ← {backLabel}
          </button>

          {hasFeed && data ? (
            <>
              <div className="flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
                {data.feed.image ? (
                  <img src={data.feed.image} alt="" className="h-14 w-14 object-cover" />
                ) : (
                  <PodcastIcon className="h-6 w-6 text-neutral-500" />
                )}
              </div>
              <div className="min-w-0 flex-1">
                <h2 className="truncate text-base font-semibold">{data.feed.title}</h2>
                <p className="truncate text-xs text-neutral-500 dark:text-neutral-400">
                  {[
                    data.feed.author,
                    data.episodesTruncated || episodesCap > 0
                      ? m.podcastEpisodesCountMore(rawEpisodes.length)
                      : m.podcastEpisodesCount(rawEpisodes.length),
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </p>
                {data.feed.description && (
                  <p
                    onClick={() => setDescExpanded((v) => !v)}
                    className={`mt-1 cursor-pointer whitespace-pre-line text-xs text-neutral-600 dark:text-neutral-300 ${
                      descExpanded ? "max-h-36 overflow-y-auto" : "line-clamp-2"
                    }`}
                  >
                    {data.feed.description}
                  </p>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {data.feed.subscribed && data.feed.id ? (
                  <button
                    type="button"
                    onClick={() => void openSubscribed(data.feed.id)}
                    title={m.podcastOpenSubscribedShow()}
                    className="rounded-lg bg-emerald-500/15 px-3 py-1.5 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
                  >
                    {m.podcastSubscribed()} →
                  </button>
                ) : (
                  <button
                    type="button"
                    disabled={subscribing}
                    onClick={() => void usePodcast.getState().subscribeBrowseShow()}
                    className="rounded-lg bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-white hover:opacity-95 disabled:opacity-50"
                  >
                    {subscribing ? m.podcastSubscribing() : m.podcastSubscribe()}
                  </button>
                )}
              </div>
            </>
          ) : (
            <div className="min-w-0 flex-1 py-1 text-xs text-neutral-500 dark:text-neutral-400">
              {loading ? m.loading() : browseUrl}
            </div>
          )}
        </div>

        {/* Filter bar */}
        {data && (!data.candidateUrls || data.candidateUrls.length === 0) && (
          <div className="mt-3 flex flex-wrap items-center gap-2">
            <input
              data-search-input="true"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={m.podcastSearchEpisodes()}
              aria-label={m.podcastSearchEpisodes()}
              className="h-8 min-w-44 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
            />
            <select
              aria-label={m.sortOrder()}
              value={sort}
              onChange={(e) => setSort(e.target.value as PodcastSortKey)}
              className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900"
            >
              <option value="newest">{m.podcastSortNewest()}</option>
              <option value="oldest">{m.podcastSortOldest()}</option>
              <option value="title">{m.podcastSortTitle()}</option>
            </select>
          </div>
        )}
      </div>

      {/* Body */}
      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
        {loading ? (
          <div className="space-y-2">
            {Array.from({ length: 8 }, (_, i) => (
              <div key={i} className="h-20 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : error ? (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300"
          >
            <span>{errorText(error)}</span>
            <button
              type="button"
              onClick={() => void usePodcast.getState().openBrowseShow(browseUrl, browseFallbackUrl)}
              className="shrink-0 rounded-lg border border-red-300 px-2.5 py-1 text-xs font-medium hover:bg-red-100 dark:border-red-800 dark:hover:bg-red-900/40"
            >
              {m.retry()}
            </button>
          </div>
        ) : data?.candidateUrls && data.candidateUrls.length > 0 ? (
          <div className="mx-auto max-w-xl space-y-2.5 py-4">
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{m.podcastChooseFeed()}</p>
            {data.candidateUrls.map((cand) => (
              <button
                key={cand}
                type="button"
                onClick={() => void usePodcast.getState().openBrowseShow(cand)}
                className="block w-full truncate rounded-lg border border-neutral-200 bg-white px-3 py-2 text-left font-mono text-xs hover:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
              >
                {cand}
              </button>
            ))}
          </div>
        ) : data ? (
          <>
            {episodes.length === 0 ? (
              <p className="py-12 text-center text-sm text-neutral-500 dark:text-neutral-400">
                {m.podcastEmptyEpisodes()}
              </p>
            ) : (
              <div
                style={{ paddingTop: virtual.paddingTop, paddingBottom: virtual.paddingBottom }}
                className="flex flex-col gap-1"
              >
                {episodes.slice(virtual.start, virtual.end).map((ep, idx) => (
                  <TransientEpisodeRow
                    key={ep.guid || ep.url || `${virtual.start + idx}`}
                    episode={ep}
                    feed={data.feed}
                    subscriptionUrl={data.subscriptionUrl || browseUrl}
                  />
                ))}
              </div>
            )}

            {data.episodesTruncated ? (
              <div className="mt-4 flex justify-center pb-4">
                <button
                  type="button"
                  disabled={loadingAll}
                  onClick={() => void usePodcast.getState().loadAllBrowseEpisodes()}
                  className="rounded-lg border border-neutral-300 bg-white px-4 py-2 text-xs font-medium hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:bg-neutral-900 dark:hover:bg-neutral-800"
                >
                  {episodesCap > 0
                    ? loadingAll
                      ? m.podcastLoadingMoreEpisodes()
                      : m.podcastLoadMoreEpisodesCap(episodesCap)
                    : loadingAll
                      ? m.podcastLoadingAllEpisodes()
                      : m.podcastLoadAllEpisodes()}
                </button>
              </div>
            ) : episodesCap > 0 ? (
              <p className="mt-4 pb-4 text-center text-xs text-neutral-500 dark:text-neutral-400">
                {m.podcastDirectoryCapHint(episodesCap)}
              </p>
            ) : null}
          </>
        ) : null}
      </div>
    </div>
  );
}

export const TransientEpisodeRow = memo(function TransientEpisodeRow({
  episode,
  feed,
  subscriptionUrl,
  compact = false,
}: {
  episode: PodcastEpisode;
  feed: Pick<PodcastFeed, "id" | "url" | "title" | "author" | "image" | "subscribed">;
  subscriptionUrl: string;
  compact?: boolean;
}) {
  const feedId = !compact && feed.subscribed ? feed.id : "";
  const isCurrent = useRadio((s) =>
    isMatchingPodcastEpisode(s, { url: episode.url, guid: episode.guid, feedId: feedId || undefined }),
  );
  const playState = useRadio((s) =>
    isMatchingPodcastEpisode(s, { url: episode.url, guid: episode.guid, feedId: feedId || undefined })
      ? s.playState
      : null,
  );
  const togglePlay = useRadio((s) => s.togglePlay);
  const playTransient = useRadio((s) => s.playTransientPodcastEpisode);

  const playing = isCurrent && playState === "playing";
  const active = isCurrent && (playState === "playing" || playState === "connecting");

  const onPlay = () => {
    if (!episode.url) return;
    if (isCurrent) {
      togglePlay();
      return;
    }
    void playTransient({
      title: episode.title,
      feedTitle: feed.title,
      feedAuthor: feed.author,
      feedImage: feed.image,
      feedUrl: feed.url,
      subscriptionUrl,
      ...(compact ? {} : { localFeedId: feedId }),
      guid: episode.guid,
      published: episode.published,
      description: episode.description,
      website: episode.website,
      url: episode.url,
      mime: episode.mime,
      bytes: episode.bytes,
      durationMs: episode.durationMs,
      chapters: episode.chapters,
      chaptersUrl: episode.chaptersUrl,
    });
  };

  const meta = [formatPublished(episode.published), formatDurationMs(episode.durationMs)].filter(Boolean).join(" · ");
  const iconCls = compact ? "h-3 w-3" : "h-4 w-4";

  return (
    <div
      className={
        compact
          ? `flex items-center gap-2 rounded-lg px-2 py-1.5 text-xs transition-colors ${
              isCurrent
                ? "bg-[var(--accent)]/10 dark:bg-[var(--accent)]/15"
                : "hover:bg-neutral-100 dark:hover:bg-neutral-800/70"
            }`
          : `group flex h-[84px] shrink-0 items-center gap-3 rounded-xl px-3 transition-colors ${
              isCurrent
                ? "bg-[var(--accent)]/8 dark:bg-[var(--accent)]/15"
                : "hover:bg-neutral-200/50 dark:hover:bg-neutral-800/60"
            }`
      }
    >
      <button
        type="button"
        disabled={!episode.url}
        onClick={onPlay}
        aria-label={active ? m.pause() : m.play()}
        title={active ? m.pause() : m.play()}
        className={`flex shrink-0 items-center justify-center rounded-full transition-colors disabled:opacity-40 ${
          compact ? "h-7 w-7" : "h-10 w-10"
        } ${
          active
            ? "bg-[var(--accent)] text-white"
            : `${compact ? "bg-neutral-200" : "bg-neutral-200/90"} text-neutral-700 hover:bg-[var(--accent)] hover:text-white dark:bg-neutral-800 dark:text-neutral-200`
        }`}
      >
        {playing ? (
          <EqBars />
        ) : active ? (
          <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className={iconCls}>
            <rect x="6" y="5" width="4" height="14" rx="1" />
            <rect x="14" y="5" width="4" height="14" rx="1" />
          </svg>
        ) : (
          <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className={`ml-0.5 ${iconCls}`}>
            <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
          </svg>
        )}
      </button>

      <div className="min-w-0 flex-1 cursor-pointer" onClick={onPlay}>
        <p title={compact ? undefined : episode.title} className={compact ? "truncate font-medium" : "truncate text-sm font-medium"}>
          {episode.title}
        </p>
        {compact ? (
          <p className="text-[11px] text-neutral-400">{meta}</p>
        ) : (
          <>
            {meta && (
              <p className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
                {meta}
              </p>
            )}
            {episode.description && (
              <p className="mt-0.5 line-clamp-1 text-xs text-neutral-500 dark:text-neutral-400">
                {episode.description}
              </p>
            )}
          </>
        )}
      </div>
    </div>
  );
});
