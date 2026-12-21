import { useState } from "react";
import { messages as m } from "../../locales";
import { errorText } from "../../i18n";
import type { PodcastShowSettings } from "../../mygo";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { Modal } from "../Dialogs";
import { SPEED_PRESETS } from "./format";
import { PodcastIcon } from "./EpisodeRow";
import { TransientEpisodeRow } from "./PodcastBrowseShowDetail";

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
              <TransientEpisodeRow
                key={ep.guid || ep.url || i}
                episode={ep}
                feed={data.feed}
                subscriptionUrl={data.subscriptionUrl || data.feed.url}
                compact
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

export function PodcastShowSettingsDialog() {
  const feedId = usePodcast((s) => s.showSettingsFeedId);
  const current = usePodcast((s) => s.showSettings);
  if (!feedId || !current) return null;
  return <ShowSettingsForm key={feedId} feedId={feedId} initial={current} />;
}

function ShowSettingsForm({ feedId, initial }: { feedId: string; initial: PodcastShowSettings }) {
  const [edits, setEdits] = useState<Partial<PodcastShowSettings>>({});
  const cfg = { ...initial, ...edits };
  const [saving, setSaving] = useState(false);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      if (Object.keys(edits).length) await usePodcast.getState().saveShowSettings(feedId, edits);
      else await usePodcast.getState().openShowSettings(null);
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
            onChange={(e) => setEdits({ ...edits, speed: Number(e.target.value) })}
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 dark:border-neutral-700 dark:bg-neutral-800"
          >
            <option value={0}>{m.podcastInherit()}</option>
            {cfg.speed > 0 && !SPEED_PRESETS.includes(cfg.speed) && (
              <option value={cfg.speed}>{cfg.speed}x</option>
            )}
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
            onChange={(e) => setEdits({ ...edits, sort: e.target.value })}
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
              onChange={(e) => setEdits({ ...edits, [field]: Math.max(0, Number(e.target.value) || 0) })}
              className="h-8 w-24 rounded-lg border border-neutral-300 bg-white px-2 text-right dark:border-neutral-700 dark:bg-neutral-800"
            />
          </label>
        ))}

        <label className="flex cursor-pointer items-center justify-between gap-2 pt-1">
          <span>{m.podcastAutoDownload()}</span>
          <input
            type="checkbox"
            checked={cfg.autoDownload}
            onChange={(e) => setEdits({ ...edits, autoDownload: e.target.checked })}
            className="accent-[var(--accent)]"
          />
        </label>

        <label className="flex cursor-pointer items-center justify-between gap-2">
          <span>{m.podcastAutoCleanup()}</span>
          <input
            type="checkbox"
            checked={cfg.autoCleanup}
            onChange={(e) => setEdits({ ...edits, autoCleanup: e.target.checked })}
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
