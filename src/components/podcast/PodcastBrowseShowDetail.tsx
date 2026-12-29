import { memo, useEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { useVirtualList } from "../../hooks/useVirtualList";
import { errorText, useLocale } from "../../i18n";
import { messages as m } from "../../locales";
import type { PodcastEpisode, PodcastFeed } from "../../mygo";
import { isMatchingPodcastEpisode, useRadio } from "../../store";
import { usePodcast, type PodcastSortKey } from "../../stores/podcast";
import { CLS, EpisodeFilterBar, MediaCover, PlayPauseIcon, SkeletonList } from "../shared";
import { EqBars } from "../ui";
import { formatDurationMs, formatPublished } from "./format";

const BROWSE_ROW_STRIDE = 88;
interface IndexedEp { ep: PodcastEpisode; publishedMs: number; titleLower: string; descLower: string; }

function cmpPublished(a: IndexedEp, b: IndexedEp): number {
  if (!a.ep.published || !b.ep.published || a.ep.published === b.ep.published) return 0;
  return !Number.isNaN(a.publishedMs) && !Number.isNaN(b.publishedMs) && a.publishedMs !== b.publishedMs
    ? a.publishedMs - b.publishedMs : a.ep.published.localeCompare(b.ep.published);
}

export function PodcastBrowseShowDetail() {
  useLocale();
  const { browseUrl, browseFallbackUrl, data, loading, loadingAll, error, subscribing, activeChannel, discoverMode } = usePodcast(
    useShallow((s) => ({
      browseUrl: s.browseShowUrl, browseFallbackUrl: s.browseShowFallbackUrl, data: s.browseShowData,
      loading: s.browseShowLoading, loadingAll: s.browseShowLoadingAll, error: s.browseShowError,
      subscribing: s.browseShowSubscribing, activeChannel: s.activeChannel, discoverMode: s.discoverMode,
    })),
  );
  const [query, setQuery] = useState(""), [sort, setSort] = useState<PodcastSortKey>("newest"), [descExpanded, setDescExpanded] = useState(false);
  const listRef = useRef<HTMLDivElement>(null);

  useEffect(() => { setQuery(""); setSort("newest"); setDescExpanded(false); if (listRef.current) listRef.current.scrollTop = 0; }, [browseUrl]);

  const rawEpisodes = data?.episodes ?? [], hasCandidates = Boolean(data?.candidateUrls?.length);
  const hasFeed = Boolean(data && !hasCandidates && (data.feed.title || data.feed.url || data.feed.id));
  const episodesCap = data?.episodesCap ?? 0;

  const indexed = useMemo<IndexedEp[]>(() => (data?.episodes ?? []).map((ep) => ({
    ep, publishedMs: ep.published ? Date.parse(ep.published) : Number.NaN,
    titleLower: ep.title.toLowerCase(), descLower: ep.description ? ep.description.toLowerCase() : "",
  })), [data?.episodes]);

  const sorted = useMemo(() => {
    if (!indexed.length) return [];
    const copy = [...indexed];
    if (sort === "newest" || sort === "oldest") {
      const dir = sort === "newest" ? -1 : 1;
      copy.sort((a, b) => cmpPublished(a, b) * dir || (a.ep.published && !b.ep.published ? -1 : !a.ep.published && b.ep.published ? 1 : ((a.ep.sourceOrder ?? 0) - (b.ep.sourceOrder ?? 0)) * -dir));
    } else if (sort === "title") {
      const collator = new Intl.Collator(undefined, { sensitivity: "base" });
      copy.sort((a, b) => collator.compare(a.ep.title, b.ep.title));
    }
    return copy;
  }, [indexed, sort]);

  const episodes = useMemo(() => {
    const needle = query.trim().toLowerCase();
    return needle ? sorted.filter((it) => it.titleLower.includes(needle) || it.descLower.includes(needle)).map((it) => it.ep) : sorted.map((it) => it.ep);
  }, [sorted, query]);

  const virtual = useVirtualList(listRef, episodes.length, BROWSE_ROW_STRIDE);
  if (!browseUrl) return null;
  const backLabel = activeChannel ? m.podcastBackToChannel() : discoverMode === "search" ? m.podcastBackToSearch() : m.podcastBackToDiscover();

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="flex items-start gap-3">
          <button type="button" onClick={() => void usePodcast.getState().openBrowseShow(null)} className={`mt-0.5 shrink-0 ${CLS.btnSecondary}`}>← {backLabel}</button>
          {hasFeed && data ? (
            <>
              <MediaCover sources={[data.feed.image]} isPodcast className="flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800" iconClassName="h-6 w-6 text-neutral-500" />
              <div className="min-w-0 flex-1">
                <h2 className="truncate text-base font-semibold">{data.feed.title}</h2>
                <p className={`truncate ${CLS.muted}`}>
                  {[data.feed.author, data.episodesTruncated || episodesCap > 0 ? m.podcastEpisodesCountMore(rawEpisodes.length) : m.podcastEpisodesCount(rawEpisodes.length)].filter(Boolean).join(" · ")}
                </p>
                {data.feed.description && (
                  <p onClick={() => setDescExpanded((v) => !v)} className={`mt-1 cursor-pointer whitespace-pre-line text-xs text-neutral-600 dark:text-neutral-300 ${descExpanded ? "max-h-36 overflow-y-auto" : "line-clamp-2"}`}>{data.feed.description}</p>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {data.feed.subscribed && data.feed.id ? (
                  <button type="button" onClick={async () => { useRadio.getState().setSource("podcast-subscriptions"); await usePodcast.getState().openShow(data.feed.id); }} title={m.podcastOpenSubscribedShow()} className="rounded-lg bg-emerald-500/15 px-3 py-1.5 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400">{m.podcastSubscribed()} →</button>
                ) : (
                  <button type="button" disabled={subscribing} onClick={() => void usePodcast.getState().subscribeBrowseShow()} className="rounded-lg bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-white hover:opacity-95 disabled:opacity-50">{subscribing ? m.podcastSubscribing() : m.podcastSubscribe()}</button>
                )}
              </div>
            </>
          ) : <div className={`min-w-0 flex-1 py-1 ${CLS.muted}`}>{loading ? m.loading() : browseUrl}</div>}
        </div>
        {data && !hasCandidates && <EpisodeFilterBar className="mt-3" query={query} onQueryChange={setQuery} sort={sort} onSortChange={(v) => setSort(v as PodcastSortKey)} />}
      </div>

      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
        {loading ? <SkeletonList count={8} heightClass="h-20" /> : error ? (
          <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300">
            <span>{errorText(error)}</span>
            <button type="button" onClick={() => void usePodcast.getState().openBrowseShow(browseUrl, browseFallbackUrl)} className="shrink-0 rounded-lg border border-red-300 px-2.5 py-1 text-xs font-medium hover:bg-red-100 dark:border-red-800 dark:hover:bg-red-900/40">{m.retry()}</button>
          </div>
        ) : hasCandidates ? (
          <div className="mx-auto max-w-xl space-y-2.5 py-4">
            <p className={CLS.muted}>{m.podcastChooseFeed()}</p>
            {data!.candidateUrls!.map((cand) => (
              <button key={cand} type="button" onClick={() => void usePodcast.getState().openBrowseShow(cand)} className="block w-full truncate rounded-lg border border-neutral-200 bg-white px-3 py-2 text-left font-mono text-xs hover:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900">{cand}</button>
            ))}
          </div>
        ) : data ? (
          <>
            {!episodes.length ? (
              <p className="py-12 text-center text-sm text-neutral-500 dark:text-neutral-400">{m.podcastEmptyEpisodes()}</p>
            ) : (
              <div style={{ paddingTop: virtual.paddingTop, paddingBottom: virtual.paddingBottom }} className="flex flex-col gap-1">
                {episodes.slice(virtual.start, virtual.end).map((ep, idx) => (
                  <TransientEpisodeRow key={ep.guid || ep.url || `${virtual.start + idx}`} episode={ep} feed={data.feed} subscriptionUrl={data.subscriptionUrl || browseUrl} />
                ))}
              </div>
            )}
            {data.episodesTruncated ? (
              <div className="mt-4 flex justify-center pb-4">
                <button type="button" disabled={loadingAll} onClick={() => void usePodcast.getState().loadAllBrowseEpisodes()} className="rounded-lg border border-neutral-300 bg-white px-4 py-2 text-xs font-medium hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:bg-neutral-900 dark:hover:bg-neutral-800">
                  {episodesCap > 0 ? (loadingAll ? m.podcastLoadingMoreEpisodes() : m.podcastLoadMoreEpisodesCap(episodesCap)) : (loadingAll ? m.podcastLoadingAllEpisodes() : m.podcastLoadAllEpisodes())}
                </button>
              </div>
            ) : episodesCap > 0 ? <p className={`mt-4 pb-4 text-center ${CLS.muted}`}>{m.podcastDirectoryCapHint(episodesCap)}</p> : null}
          </>
        ) : null}
      </div>
    </div>
  );
}

export const TransientEpisodeRow = memo(function TransientEpisodeRow({ episode, feed, subscriptionUrl, compact = false }: {
  episode: PodcastEpisode; feed: Pick<PodcastFeed, "id" | "url" | "title" | "author" | "image" | "subscribed">; subscriptionUrl: string; compact?: boolean;
}) {
  const feedId = !compact && feed.subscribed ? feed.id : "";
  const playState = useRadio((s) => (isMatchingPodcastEpisode(s, { url: episode.url, guid: episode.guid, feedId: feedId || undefined }) ? s.playState : null));
  const isCurrent = playState !== null, playing = isCurrent && playState === "playing", active = isCurrent && (playState === "playing" || playState === "connecting");

  const onPlay = () => {
    if (!episode.url) return;
    if (isCurrent) return useRadio.getState().togglePlay();
    void useRadio.getState().playTransientPodcastEpisode({
      title: episode.title, feedTitle: feed.title, feedAuthor: feed.author, feedImage: feed.image, feedUrl: feed.url, subscriptionUrl,
      ...(compact ? {} : { localFeedId: feedId }), guid: episode.guid, published: episode.published, description: episode.description,
      website: episode.website, url: episode.url, mime: episode.mime, bytes: episode.bytes, durationMs: episode.durationMs,
      chapters: episode.chapters, chaptersUrl: episode.chaptersUrl,
    });
  };

  const meta = [formatPublished(episode.published), formatDurationMs(episode.durationMs)].filter(Boolean).join(" · ");
  return (
    <div className={compact
      ? `flex items-center gap-2 rounded-lg px-2 py-1.5 text-xs transition-colors ${isCurrent ? "bg-[var(--accent)]/10 dark:bg-[var(--accent)]/15" : "hover:bg-neutral-100 dark:hover:bg-neutral-800/70"}`
      : `group flex h-[84px] shrink-0 items-center gap-3 rounded-xl px-3 transition-colors ${isCurrent ? "bg-[var(--accent)]/8 dark:bg-[var(--accent)]/15" : "hover:bg-neutral-200/50 dark:hover:bg-neutral-800/60"}`}>
      <button type="button" disabled={!episode.url} onClick={onPlay} aria-label={active ? m.pause() : m.play()} title={active ? m.pause() : m.play()} className={`flex shrink-0 items-center justify-center rounded-full transition-colors disabled:opacity-40 ${compact ? "h-7 w-7" : "h-10 w-10"} ${active ? "bg-[var(--accent)] text-white" : `${compact ? "bg-neutral-200" : "bg-neutral-200/90"} text-neutral-700 hover:bg-[var(--accent)] hover:text-white dark:bg-neutral-800 dark:text-neutral-200`}`}>
        {playing ? <EqBars /> : <PlayPauseIcon playing={active} className={`${active ? "" : "ml-0.5 "}${compact ? "h-3 w-3" : "h-4 w-4"}`} />}
      </button>
      <div className="min-w-0 flex-1 cursor-pointer" onClick={onPlay}>
        <p title={compact ? undefined : episode.title} className={compact ? "truncate font-medium" : "truncate text-sm font-medium"}>{episode.title}</p>
        {compact ? <p className="text-[11px] text-neutral-400">{meta}</p> : (
          <>
            {meta && <p className={`mt-0.5 truncate ${CLS.muted}`}>{meta}</p>}
            {episode.description && <p className={`mt-0.5 line-clamp-1 ${CLS.muted}`}>{episode.description}</p>}
          </>
        )}
      </div>
    </div>
  );
});
