import { useState } from "react";
import { messages as m } from "../../locales";
import { errorText } from "../../i18n";
import type { PodcastShowSettings } from "../../mygo";
import { isMatchingPodcastEpisode, useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { Modal } from "../Dialogs";
import { EqBars } from "../ui";
import { formatDurationMs, formatPublished, SPEED_PRESETS } from "./format";
import { PodcastIcon } from "./EpisodeRow";

const inputClass =
  "h-9 w-full rounded-lg border border-neutral-300 bg-white px-2.5 text-sm outline-none transition-colors focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800";

export function AddPodcastDialog({ onClose }: { onClose: () => void }) {
  const [url, setURL] = useState("");

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = url.trim();
    if (!trimmed) return;
    onClose();
    await usePodcast.getState().openPreview(trimmed);
  };

  return (
    <Modal title={m.podcastAddTitle()} onClose={onClose}>
      <form onSubmit={(e) => void submit(e)} className="flex flex-col gap-2.5">
        <input
          autoFocus
          required
          aria-label={m.podcastAddPlaceholder()}
          value={url}
          onChange={(e) => setURL(e.target.value)}
          placeholder="https://example.org/feed.xml"
          className={inputClass}
        />
        <p className="text-[11px] leading-relaxed text-neutral-500 dark:text-neutral-400">
          {m.podcastAddHint()}
        </p>
        <div className="mt-1 flex justify-end gap-2">
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg px-3 py-1.5 text-sm text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {m.cancel()}
          </button>
          <button
            type="submit"
            className="rounded-lg bg-[var(--accent)] px-3.5 py-1.5 text-sm font-medium text-white"
          >
            {m.podcastPreview()}
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function PodcastPreviewDialog() {
  const open = usePodcast((s) => s.previewOpen);
  const loading = usePodcast((s) => s.previewLoading);
  const error = usePodcast((s) => s.previewError);
  const data = usePodcast((s) => s.previewData);
  const subscribing = usePodcast((s) => s.previewSubscribing);

  if (!open) return null;

  return (
    <Modal
      title={m.podcastPreviewTitle()}
      onClose={() => usePodcast.getState().closePreview()}
      className="max-h-[calc(100vh-var(--app-titlebar-height)-2rem)] w-[32rem] max-w-[calc(100vw-2rem)] overflow-y-auto rounded-2xl border border-neutral-200 bg-white p-5 shadow-2xl dark:border-neutral-700 dark:bg-neutral-900"
    >
      {loading ? (
        <div className="py-8 text-center text-sm text-neutral-500">{m.loading()}</div>
      ) : error ? (
        <div className="space-y-3">
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {errorText(error)}
          </p>
          <div className="flex justify-end">
            <button
              type="button"
              onClick={() => usePodcast.getState().closePreview()}
              className="rounded-lg border border-neutral-300 px-3 py-1.5 text-sm dark:border-neutral-700"
            >
              {m.cancel()}
            </button>
          </div>
        </div>
      ) : data?.candidateUrls && data.candidateUrls.length > 0 ? (
        <div className="space-y-2.5">
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{m.podcastChooseFeed()}</p>
          {data.candidateUrls.map((cand) => (
            <button
              key={cand}
              type="button"
              onClick={() => void usePodcast.getState().openPreview(cand)}
              className="block w-full truncate rounded-lg border border-neutral-200 px-3 py-2 text-left font-mono text-xs hover:border-[var(--accent)] dark:border-neutral-700"
            >
              {cand}
            </button>
          ))}
        </div>
      ) : data ? (
        <div className="space-y-4">
          <div className="flex items-start gap-3">
            <div className="flex h-16 w-16 shrink-0 items-center justify-center overflow-hidden rounded-xl bg-neutral-200 dark:bg-neutral-800">
              {data.feed.image ? (
                <img src={data.feed.image} alt="" className="h-16 w-16 object-cover" />
              ) : (
                <PodcastIcon className="h-7 w-7 text-neutral-500" />
              )}
            </div>
            <div className="min-w-0 flex-1">
              <h3 className="text-base font-semibold">{data.feed.title}</h3>
              {data.feed.author && (
                <p className="text-xs text-neutral-500 dark:text-neutral-400">{data.feed.author}</p>
              )}
              <p className="mt-1 text-xs text-neutral-400">
                {data.episodesTruncated || (data.episodesCap ?? 0) > 0
                  ? m.podcastEpisodesCountMore((data.episodes ?? []).length)
                  : m.podcastEpisodesCount((data.episodes ?? []).length)}
              </p>
              {(data.episodesCap ?? 0) > 0 && (
                <p className="mt-0.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                  {m.podcastDirectoryCapHint(data.episodesCap!)}
                </p>
              )}
            </div>
          </div>

          {data.feed.description && (
            <p className="max-h-28 overflow-y-auto whitespace-pre-line text-xs leading-relaxed text-neutral-600 dark:text-neutral-300">
              {data.feed.description}
            </p>
          )}

          <div className="max-h-56 space-y-1 overflow-y-auto rounded-xl border border-neutral-200 p-2 dark:border-neutral-800">
            {(data.episodes ?? []).slice(0, 8).map((ep, i) => (
              <PreviewEpisodeRow
                key={ep.guid || ep.url || i}
                episode={ep}
                feedTitle={data.feed.title}
                feedAuthor={data.feed.author}
                feedImage={data.feed.image}
                feedUrl={data.feed.url}
                subscriptionUrl={data.subscriptionUrl || data.feed.url}
              />
            ))}
          </div>

          <div className="flex justify-end gap-2">
            <button
              type="button"
              onClick={() => usePodcast.getState().closePreview()}
              className="rounded-lg px-3 py-1.5 text-sm text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              {m.cancel()}
            </button>
            <button
              type="button"
              disabled={subscribing}
              onClick={async () => {
                const sub = await usePodcast.getState().confirmSubscribe(data.subscriptionUrl || data.feed.url);
                if (sub) {
                  useRadio.getState().setSource("podcast-subscriptions");
                  void usePodcast.getState().openShow(sub.id);
                }
              }}
              className="rounded-lg bg-[var(--accent)] px-4 py-1.5 text-sm font-medium text-white disabled:opacity-50"
            >
              {subscribing ? m.podcastSubscribing() : m.podcastSubscribe()}
            </button>
          </div>
        </div>
      ) : null}
    </Modal>
  );
}

function PreviewEpisodeRow({
  episode,
  feedTitle,
  feedAuthor,
  feedImage,
  feedUrl,
  subscriptionUrl,
}: {
  episode: NonNullable<ReturnType<typeof usePodcast.getState>["previewData"]>["episodes"][number];
  feedTitle: string;
  feedAuthor: string;
  feedImage: string;
  feedUrl: string;
  subscriptionUrl: string;
}) {
  const isCurrent = useRadio((s) => isMatchingPodcastEpisode(s, { url: episode.url, guid: episode.guid }));
  const playState = useRadio((s) =>
    isMatchingPodcastEpisode(s, { url: episode.url, guid: episode.guid }) ? s.playState : null,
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
      feedTitle,
      feedAuthor,
      feedImage,
      feedUrl,
      subscriptionUrl,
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

  return (
    <div
      className={`flex items-center gap-2 rounded-lg px-2 py-1.5 text-xs transition-colors ${
        isCurrent
          ? "bg-[var(--accent)]/10 dark:bg-[var(--accent)]/15"
          : "hover:bg-neutral-100 dark:hover:bg-neutral-800/70"
      }`}
    >
      <button
        type="button"
        disabled={!episode.url}
        onClick={onPlay}
        aria-label={active ? m.pause() : m.play()}
        title={active ? m.pause() : m.play()}
        className={`flex h-7 w-7 shrink-0 items-center justify-center rounded-full transition-colors disabled:opacity-40 ${
          active
            ? "bg-[var(--accent)] text-white"
            : "bg-neutral-200 text-neutral-700 hover:bg-[var(--accent)] hover:text-white dark:bg-neutral-800 dark:text-neutral-200"
        }`}
      >
        {playing ? (
          <EqBars />
        ) : active ? (
          <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="h-3 w-3">
            <rect x="6" y="5" width="4" height="14" rx="1" />
            <rect x="14" y="5" width="4" height="14" rx="1" />
          </svg>
        ) : (
          <svg aria-hidden="true" viewBox="0 0 24 24" fill="currentColor" className="ml-0.5 h-3 w-3">
            <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
          </svg>
        )}
      </button>
      <div className="min-w-0 flex-1 cursor-pointer" onClick={onPlay}>
        <p className="truncate font-medium">{episode.title}</p>
        <p className="text-[11px] text-neutral-400">
          {[formatPublished(episode.published), formatDurationMs(episode.durationMs)].filter(Boolean).join(" · ")}
        </p>
      </div>
    </div>
  );
}

export function PodcastShowSettingsDialog() {
  const feedId = usePodcast((s) => s.showSettingsFeedId);
  const current = usePodcast((s) => s.showSettings);
  if (!feedId || !current) return null;
  return <ShowSettingsForm key={feedId} feedId={feedId} initial={current} />;
}

function ShowSettingsForm({ feedId, initial }: { feedId: string; initial: PodcastShowSettings }) {
  const [cfg, setCfg] = useState<PodcastShowSettings>(initial);
  const [saving, setSaving] = useState(false);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      await usePodcast.getState().saveShowSettings(feedId, cfg);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Modal
      title={m.podcastShowSettings()}
      onClose={() => void usePodcast.getState().openShowSettings(null)}
      className="max-h-[calc(100vh-var(--app-titlebar-height)-2rem)] w-[28rem] max-w-[calc(100vw-2rem)] overflow-y-auto rounded-2xl border border-neutral-200 bg-white p-5 shadow-2xl dark:border-neutral-700 dark:bg-neutral-900"
    >
      <form onSubmit={(e) => void submit(e)} className="flex flex-col gap-3 text-xs">
        <label className="flex items-center justify-between gap-2">
          <span>{m.podcastSpeed()}</span>
          <select
            value={cfg.speed}
            onChange={(e) => setCfg({ ...cfg, speed: Number(e.target.value) })}
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 dark:border-neutral-700 dark:bg-neutral-800"
          >
            <option value={0}>{m.podcastInherit()}</option>
            {SPEED_PRESETS.map((r) => (
              <option key={r} value={r}>
                {r}x
              </option>
            ))}
          </select>
        </label>

        <label className="flex items-center justify-between gap-2">
          <span>{m.sortOrder()}</span>
          <select
            value={cfg.sort}
            onChange={(e) => setCfg({ ...cfg, sort: e.target.value })}
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 dark:border-neutral-700 dark:bg-neutral-800"
          >
            <option value="">{m.podcastInherit()}</option>
            <option value="newest">{m.podcastSortNewest()}</option>
            <option value="oldest">{m.podcastSortOldest()}</option>
            <option value="title">{m.podcastSortTitle()}</option>
          </select>
        </label>

        {(
          [
            ["skipBack", m.podcastSkipBackSeconds()],
            ["skipForward", m.podcastSkipForwardSeconds()],
            ["skipIntro", m.podcastSkipIntro()],
            ["skipOutro", m.podcastSkipOutro()],
            ["completionSeconds", m.podcastCompletionSeconds()],
          ] as const
        ).map(([field, label]) => (
          <label key={field} className="flex items-center justify-between gap-2">
            <span>{label}</span>
            <input
              type="number"
              min={0}
              max={86400}
              value={cfg[field]}
              onChange={(e) => setCfg({ ...cfg, [field]: Math.max(0, Number(e.target.value) || 0) })}
              className="h-8 w-24 rounded-lg border border-neutral-300 bg-white px-2 text-right dark:border-neutral-700 dark:bg-neutral-800"
            />
          </label>
        ))}

        <label className="flex cursor-pointer items-center justify-between gap-2 pt-1">
          <span>{m.podcastAutoDownload()}</span>
          <input
            type="checkbox"
            checked={cfg.autoDownload}
            onChange={(e) => setCfg({ ...cfg, autoDownload: e.target.checked })}
            className="accent-[var(--accent)]"
          />
        </label>

        <label className="flex cursor-pointer items-center justify-between gap-2">
          <span>{m.podcastAutoCleanup()}</span>
          <input
            type="checkbox"
            checked={cfg.autoCleanup}
            onChange={(e) => setCfg({ ...cfg, autoCleanup: e.target.checked })}
            className="accent-[var(--accent)]"
          />
        </label>

        <div className="mt-2 flex justify-end gap-2">
          <button
            type="button"
            onClick={() => void usePodcast.getState().openShowSettings(null)}
            className="rounded-lg px-3 py-1.5 text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {m.cancel()}
          </button>
          <button
            type="submit"
            disabled={saving}
            className="rounded-lg bg-[var(--accent)] px-3.5 py-1.5 font-medium text-white disabled:opacity-50"
          >
            {saving ? m.saving() : m.apply()}
          </button>
        </div>
      </form>
    </Modal>
  );
}
