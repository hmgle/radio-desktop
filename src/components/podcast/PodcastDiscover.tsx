import { useEffect, useRef, useState } from "react";
import { messages as m } from "../../locales";
import { errorText, useLocale } from "../../i18n";
import type {
  PodcastDirectoryChannel,
  PodcastDirectoryEpisode,
  PodcastDirectoryItem,
  PodcastTopResult,
} from "../../mygo";
import { isMatchingPodcastEpisode, useRadio } from "../../store";
import { isAnyUrlSubscribing, usePodcast } from "../../stores/podcast";
import { EqBars } from "../ui";
import { PodcastIcon } from "./EpisodeRow";
import { HorizontalShelf } from "./HorizontalShelf";
import { PodcastBrowseShowDetail } from "./PodcastBrowseShowDetail";
import { formatDurationMs, formatPublished, REGION_PRESETS } from "./format";

export function PodcastDiscover() {
  const locale = useLocale();
  const zh = locale.toLowerCase().startsWith("zh");
  const categories = usePodcast((s) => s.categories);
  const country = usePodcast((s) => s.discoverCountry);
  const category = usePodcast((s) => s.discoverCategory);
  const query = usePodcast((s) => s.discoverQuery);
  const mode = usePodcast((s) => s.discoverMode);
  const items = usePodcast((s) => s.discoverItems);
  const searchResult = usePodcast((s) => s.discoverSearch);
  const discoverViewSeq = usePodcast((s) => s.discoverViewSeq);
  const loading = usePodcast((s) => s.discoverLoading);
  const error = usePodcast((s) => s.discoverError);
  const activeChannel = usePodcast((s) => s.activeChannel);
  const activeChannelShows = usePodcast((s) => s.activeChannelShows);
  const activeChannelLoading = usePodcast((s) => s.activeChannelLoading);
  const activeChannelError = usePodcast((s) => s.activeChannelError);
  const browseShowUrl = usePodcast((s) => s.browseShowUrl);

  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const [expandedShows, setExpandedShows] = useState(false);
  const [expandedChannels, setExpandedChannels] = useState(false);

  useEffect(() => {
    void usePodcast.getState().loadCategories();
    const st = usePodcast.getState();
    if (st.discoverMode !== "search" && !st.discoverLoading && st.discoverItems.length === 0) {
      void st.loadCharts({ random: st.discoverMode === "random" });
    }
  }, []);

  useEffect(() => {
    setExpandedShows(false);
    setExpandedChannels(false);
  }, [discoverViewSeq]);

  const activeChannelId = activeChannel?.id ?? null;
  useEffect(() => {
    if (scrollContainerRef.current) {
      scrollContainerRef.current.scrollTop = 0;
    }
  }, [discoverViewSeq, activeChannelId]);

  const openSubscribedShow = async (feedId: string) => {
    useRadio.getState().setSource("podcast-subscriptions");
    await usePodcast.getState().openShow(feedId);
  };

  const openShowPreview = (targetUrl: string, fallbackUrl = "") => {
    if (!targetUrl) return;
    void usePodcast.getState().openBrowseShow(targetUrl, fallbackUrl);
  };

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

      <div ref={scrollContainerRef} data-discover-scroller="true" className="min-h-0 flex-1 overflow-y-auto p-4">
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
                <ChannelArtwork channel={activeChannel} size="md" />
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
                      onOpenChannel={(ch) => void usePodcast.getState().openChannel(ch)}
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
                      onOpen={(c) => void usePodcast.getState().openChannel(c)}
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
                      <DirectoryEpisodeRow
                        key={`${ep.trackId || ep.episodeUrl || ep.trackName}-${idx}`}
                        episode={ep}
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
        ) : (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {items.map((item) => (
              <ShowGridCard
                key={`${item.collectionId}-${item.chartRank ?? 0}`}
                item={item}
                onOpenSubscribed={openSubscribedShow}
                onPreview={openShowPreview}
              />
            ))}
          </div>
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
  return <img src={src} alt="" onError={() => setFailed(true)} className={className} />;
}

function QuickSubscribeButton({
  targetUrl,
  fallbackUrl = "",
  item,
}: {
  targetUrl: string;
  fallbackUrl?: string;
  item?: PodcastDirectoryItem;
}) {
  const subscribing = usePodcast((s) => isAnyUrlSubscribing(s.subscribingUrls, [targetUrl, fallbackUrl]));
  return (
    <button
      type="button"
      disabled={!targetUrl || subscribing}
      onClick={() =>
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
        )
      }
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

function ShowGridCard({
  item,
  onOpenSubscribed,
  onPreview,
}: {
  item: PodcastDirectoryItem;
  onOpenSubscribed: (feedId: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string) => void;
}) {
  const targetUrl = item.feedUrl || item.collectionViewUrl || "";
  const fallbackUrl = item.feedUrl && item.collectionViewUrl ? item.collectionViewUrl : "";
  const subscribed = Boolean(item.localFeedId);
  return (
    <div className="flex items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 dark:border-neutral-800 dark:bg-neutral-900">
      <div className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
        <CoverImage src={item.artworkUrl} className="h-14 w-14 object-cover" />
        {item.chartRank && (
          <span className="absolute left-1 top-1 rounded bg-black/70 px-1 text-[10px] font-semibold text-white">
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
          {subscribed ? (
            <button
              type="button"
              onClick={() => void onOpenSubscribed(item.localFeedId!)}
              className="rounded-lg bg-emerald-500/15 px-2.5 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
            >
              {m.podcastSubscribed()} →
            </button>
          ) : (
            <>
              <button
                type="button"
                disabled={!targetUrl}
                onClick={() => onPreview(targetUrl, fallbackUrl)}
                className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
              >
                {m.podcastViewShow()}
              </button>
              <QuickSubscribeButton targetUrl={targetUrl} fallbackUrl={fallbackUrl} item={item} />
            </>
          )}
        </div>
      </div>
    </div>
  );
}

function ShowShelfCard({
  item,
  expanded,
  onOpenSubscribed,
  onPreview,
}: {
  item: PodcastDirectoryItem;
  expanded: boolean;
  onOpenSubscribed: (feedId: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string) => void;
}) {
  const targetUrl = item.feedUrl || item.collectionViewUrl || "";
  const fallbackUrl = item.feedUrl && item.collectionViewUrl ? item.collectionViewUrl : "";
  const subscribed = Boolean(item.localFeedId);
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
          {subscribed ? (
            <button
              type="button"
              onClick={() => void onOpenSubscribed(item.localFeedId!)}
              className="w-full rounded-lg bg-emerald-500/15 px-2 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
            >
              {m.podcastSubscribed()} →
            </button>
          ) : (
            <>
              <button
                type="button"
                disabled={!targetUrl}
                onClick={() => onPreview(targetUrl, fallbackUrl)}
                className="min-w-0 flex-1 rounded-lg border border-neutral-300 px-2 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
              >
                {m.podcastViewShow()}
              </button>
              <QuickSubscribeButton targetUrl={targetUrl} fallbackUrl={fallbackUrl} item={item} />
            </>
          )}
        </div>
      </div>
    </div>
  );
}

function ChannelArtwork({ channel, size = "md" }: { channel: PodcastDirectoryChannel; size?: "sm" | "md" }) {
  const arts = (channel.artworks && channel.artworks.length > 0
    ? channel.artworks
    : channel.artworkUrl
      ? [channel.artworkUrl]
      : []
  ).slice(0, 4);
  const dim = size === "sm" ? "h-14 w-14" : "h-14 w-14";

  if (arts.length >= 2) {
    return (
      <div className={`grid ${dim} shrink-0 grid-cols-2 grid-rows-2 gap-0.5 overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800`}>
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
    <div className={`flex ${dim} shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800`}>
      {arts[0] ? (
        <img src={arts[0]} alt="" className="h-full w-full object-cover" />
      ) : (
        <PodcastIcon className="h-6 w-6 text-neutral-500" />
      )}
    </div>
  );
}

function ChannelCard({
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
      <ChannelArtwork channel={channel} size="md" />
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
}

function TopResultCard({
  result,
  onOpenSubscribed,
  onPreview,
  onOpenChannel,
}: {
  result: PodcastTopResult;
  onOpenSubscribed: (feedId: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string) => void;
  onOpenChannel: (ch: PodcastDirectoryChannel) => void;
}) {
  if (result.kind === "channel" && result.channel) {
    const ch = result.channel;
    const sub =
      ch.showCount > 1 ? m.podcastChannelShowsCount(ch.showCount) : m.podcastChannelPublisher();
    return (
      <div className="flex w-72 shrink-0 items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 sm:w-80 dark:border-neutral-800 dark:bg-neutral-900">
        <ChannelArtwork channel={ch} size="sm" />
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
      <TopEpisodeResultCard
        ep={result.episode}
        onOpenSubscribed={onOpenSubscribed}
        onPreview={onPreview}
      />
    );
  }

  if (result.show) {
    const show = result.show;
    const targetUrl = show.feedUrl || show.collectionViewUrl || "";
    const fallbackUrl = show.feedUrl && show.collectionViewUrl ? show.collectionViewUrl : "";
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
            {show.localFeedId ? (
              <button
                type="button"
                onClick={() => void onOpenSubscribed(show.localFeedId!)}
                className="rounded-lg bg-emerald-500/15 px-2.5 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
              >
                {m.podcastSubscribed()} →
              </button>
            ) : (
              <>
                <button
                  type="button"
                  disabled={!targetUrl}
                  onClick={() => onPreview(targetUrl, fallbackUrl)}
                  className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
                >
                  {m.podcastViewShow()}
                </button>
                <QuickSubscribeButton targetUrl={targetUrl} fallbackUrl={fallbackUrl} item={show} />
              </>
            )}
          </div>
        </div>
      </div>
    );
  }

  return null;
}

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

function TopEpisodeResultCard({
  ep,
  onOpenSubscribed,
  onPreview,
}: {
  ep: PodcastDirectoryEpisode;
  onOpenSubscribed: (feedId: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string) => void;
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
  const meta = [ep.collectionName, formatDurationMs(ep.durationMs)].filter(Boolean).join(" · ");

  return (
    <div
      className={`flex w-72 shrink-0 items-start gap-3 rounded-xl border p-3 sm:w-80 ${
        isCurrent
          ? "border-[var(--accent)]/50 bg-[var(--accent)]/6 dark:bg-[var(--accent)]/12"
          : "border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900"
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
      <div className="min-w-0 flex-1">
        <span className="inline-block rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-300">
          {m.podcastTypeEpisode()}
        </span>
        <p title={ep.trackName} className="mt-1 truncate text-sm font-semibold">
          {ep.trackName}
        </p>
        <p title={meta} className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
          {meta}
        </p>
        <div className="mt-2 flex flex-wrap items-center gap-1.5">
          {ep.episodeUrl && (
            <button
              type="button"
              onClick={() => playDirectoryEpisode(ep)}
              className="rounded-lg bg-[var(--accent)] px-2.5 py-1 text-xs font-medium text-white hover:opacity-95"
            >
              {active ? m.pause() : m.play()}
            </button>
          )}
          {ep.localFeedId ? (
            <button
              type="button"
              onClick={() => void onOpenSubscribed(ep.localFeedId!)}
              className="rounded-lg bg-emerald-500/15 px-2.5 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
            >
              {m.podcastSubscribed()} →
            </button>
          ) : (
            <button
              type="button"
              disabled={!targetUrl}
              onClick={() => onPreview(targetUrl, fallbackUrl)}
              className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
            >
              {m.podcastViewShow()}
            </button>
          )}
        </div>
      </div>
    </div>
  );
}

function DirectoryEpisodeRow({
  episode,
  onOpenSubscribed,
  onPreview,
}: {
  episode: PodcastDirectoryEpisode;
  onOpenSubscribed: (feedId: string) => Promise<void>;
  onPreview: (url: string, fallbackUrl?: string) => void;
}) {
  const isCurrent = useRadio((s) =>
    isMatchingPodcastEpisode(s, {
      url: episode.episodeUrl,
      guid: episode.episodeGuid,
      feedId: episode.localFeedId,
    }),
  );
  const playState = useRadio((s) =>
    isMatchingPodcastEpisode(s, {
      url: episode.episodeUrl,
      guid: episode.episodeGuid,
      feedId: episode.localFeedId,
    })
      ? s.playState
      : null,
  );
  const playing = isCurrent && playState === "playing";
  const active = isCurrent && (playState === "playing" || playState === "connecting");
  const targetUrl = episode.feedUrl || episode.collectionViewUrl || "";
  const fallbackUrl = episode.feedUrl && episode.collectionViewUrl ? episode.collectionViewUrl : "";
  const meta = [
    episode.collectionName,
    formatPublished(episode.published),
    formatDurationMs(episode.durationMs),
  ]
    .filter(Boolean)
    .join(" · ");

  return (
    <div
      className={`flex items-start gap-3 rounded-xl border p-3 transition-colors ${
        isCurrent
          ? "border-[var(--accent)]/50 bg-[var(--accent)]/6 dark:bg-[var(--accent)]/12"
          : "border-neutral-200 bg-white hover:border-neutral-300 dark:border-neutral-800 dark:bg-neutral-900 dark:hover:border-neutral-700"
      }`}
    >
      <button
        type="button"
        disabled={!episode.episodeUrl}
        onClick={() => playDirectoryEpisode(episode)}
        aria-label={active ? m.pause() : m.play()}
        title={active ? m.pause() : m.play()}
        className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 disabled:cursor-default dark:bg-neutral-800"
      >
        <CoverImage src={episode.artworkUrl} className="h-14 w-14 object-cover" />
        {episode.episodeUrl && (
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
        className={`min-w-0 flex-1 ${episode.episodeUrl ? "cursor-pointer" : ""}`}
        onClick={() => {
          if (episode.episodeUrl) playDirectoryEpisode(episode);
        }}
      >
        <p title={episode.trackName} className="line-clamp-1 text-sm font-medium">
          {episode.trackName}
        </p>
        {meta && (
          <p title={meta} className="mt-0.5 truncate text-xs text-neutral-500 dark:text-neutral-400">
            {meta}
          </p>
        )}
        {episode.description && (
          <p className="mt-1 line-clamp-2 text-xs leading-relaxed text-neutral-600 dark:text-neutral-300">
            {episode.description}
          </p>
        )}
      </div>
      <div className="flex shrink-0 items-center gap-1.5 self-center">
        {episode.episodeUrl && (
          <button
            type="button"
            onClick={() => playDirectoryEpisode(episode)}
            className="rounded-lg bg-[var(--accent)] px-2.5 py-1.5 text-xs font-medium text-white hover:opacity-95"
          >
            {active ? m.pause() : m.play()}
          </button>
        )}
        {episode.localFeedId ? (
          <button
            type="button"
            onClick={() => void onOpenSubscribed(episode.localFeedId!)}
            className="rounded-lg bg-emerald-500/15 px-2.5 py-1.5 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
          >
            {m.podcastSubscribed()} →
          </button>
        ) : (
          <button
            type="button"
            disabled={!targetUrl}
            onClick={() => onPreview(targetUrl, fallbackUrl)}
            className="rounded-lg border border-neutral-300 px-2.5 py-1.5 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
          >
            {m.podcastViewShow()}
          </button>
        )}
      </div>
    </div>
  );
}
