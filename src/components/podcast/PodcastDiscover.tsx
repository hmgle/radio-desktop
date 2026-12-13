import { useEffect } from "react";
import { messages as m } from "../../locales";
import { errorText, useLocale } from "../../i18n";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { PodcastIcon } from "./EpisodeRow";
import { REGION_PRESETS } from "./format";

export function PodcastDiscover() {
  const locale = useLocale();
  const zh = locale.toLowerCase().startsWith("zh");
  const categories = usePodcast((s) => s.categories);
  const country = usePodcast((s) => s.discoverCountry);
  const category = usePodcast((s) => s.discoverCategory);
  const query = usePodcast((s) => s.discoverQuery);
  const mode = usePodcast((s) => s.discoverMode);
  const items = usePodcast((s) => s.discoverItems);
  const loading = usePodcast((s) => s.discoverLoading);
  const error = usePodcast((s) => s.discoverError);

  useEffect(() => {
    void usePodcast.getState().loadCategories();
    if (usePodcast.getState().discoverItems.length === 0) {
      void usePodcast.getState().loadCharts();
    }
  }, []);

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
            <input
              data-search-input="true"
              value={query}
              onChange={(e) => usePodcast.getState().setDiscoverQuery(e.target.value)}
              placeholder={m.podcastSearchDirectory()}
              aria-label={m.podcastSearchDirectory()}
              className="h-9 min-w-0 flex-1 rounded-xl border border-neutral-300 bg-white px-3 text-sm outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900"
            />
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

      <div className="min-h-0 flex-1 overflow-y-auto p-4">
        {error && (
          <div role="alert" className="mb-3 rounded-xl border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300">
            {errorText(error)}
          </div>
        )}
        {loading ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {Array.from({ length: 9 }, (_, i) => (
              <div key={i} className="h-24 animate-pulse rounded-xl bg-neutral-200/60 dark:bg-neutral-800/60" />
            ))}
          </div>
        ) : (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {items.map((item) => {
              const targetUrl = item.feedUrl || item.collectionViewUrl || "";
              const subscribed = Boolean(item.localFeedId);
              return (
                <div
                  key={`${item.collectionId}-${item.chartRank ?? 0}`}
                  className="flex items-start gap-3 rounded-xl border border-neutral-200 bg-white p-3 dark:border-neutral-800 dark:bg-neutral-900"
                >
                  <div className="relative flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
                    {item.artworkUrl ? (
                      <img src={item.artworkUrl} alt="" className="h-14 w-14 object-cover" />
                    ) : (
                      <PodcastIcon className="h-6 w-6 text-neutral-500" />
                    )}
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
                    <div className="mt-2">
                      {subscribed ? (
                        <button
                          type="button"
                          onClick={async () => {
                            useRadio.getState().setSource("podcast-subscriptions");
                            await usePodcast.getState().openShow(item.localFeedId!);
                          }}
                          className="rounded-lg bg-emerald-500/15 px-2.5 py-1 text-xs font-medium text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-400"
                        >
                          {m.podcastSubscribed()} →
                        </button>
                      ) : (
                        <button
                          type="button"
                          disabled={!targetUrl}
                          onClick={() => void usePodcast.getState().openPreview(targetUrl)}
                          className="rounded-lg border border-neutral-300 px-2.5 py-1 text-xs hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800"
                        >
                          {m.podcastPreview()}
                        </button>
                      )}
                    </div>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
}
