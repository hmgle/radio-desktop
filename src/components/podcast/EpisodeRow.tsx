import { memo, useEffect, useState } from "react";
import { messages as m } from "../../locales";
import type { PodcastEpisodeDetail } from "../../mygo";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { useLocale } from "../../i18n";
import { EqBars } from "../ui";
import { formatBytes, formatDurationMs, formatPublished } from "./format";

export interface EpisodeRowProps {
  episode: PodcastEpisodeDetail;
  showFeedName?: boolean;
  selectable?: boolean;
  checked?: boolean;
  onToggleCheck?: (id: string) => void;
  inboxMode?: boolean;
  queueMode?: boolean;
  queueIndex?: number;
  queueTotal?: number;
}

export const EPISODE_ROW_STRIDE = 76; // fixed 72px EpisodeRow + 4px gap-1

export const EpisodeRow = memo(function EpisodeRow(props: EpisodeRowProps) {
  useLocale();
  const {
    episode,
    showFeedName = false,
    selectable = false,
    checked = false,
    onToggleCheck,
    inboxMode = false,
    queueMode = false,
    queueIndex = 0,
    queueTotal = 0,
  } = props;

  const isCurrent = useRadio((s) => s.mediaKind === "podcast" && s.episode?.id === episode.id);
  const playState = useRadio((s) => (s.mediaKind === "podcast" && s.episode?.id === episode.id ? s.playState : null));
  const playPodcastEpisode = useRadio((s) => s.playPodcastEpisode);
  const togglePlay = useRadio((s) => s.togglePlay);

  const [imgErr, setImgErr] = useState(false);
  useEffect(() => setImgErr(false), [episode.feedImage]);

  const playing = isCurrent && playState === "playing";
  const durMs = episode.observedDurationMs || episode.durationMs || 0;
  const pct = durMs > 0 ? Math.min(100, Math.round((episode.positionMs / durMs) * 100)) : 0;
  const dlState = episode.downloadState;
  const dlPct =
    dlState === "downloading" && episode.downloadTotalBytes && episode.downloadTotalBytes > 0
      ? Math.min(100, Math.round(((episode.downloadBytes ?? 0) / episode.downloadTotalBytes) * 100))
      : null;

  const onPrimaryClick = () => {
    if (isCurrent) {
      togglePlay();
    } else {
      void playPodcastEpisode(episode.id, { queueMode });
    }
  };

  return (
    <div
      className={`group flex h-[72px] shrink-0 items-center gap-3 rounded-xl px-3 transition-colors ${
        isCurrent
          ? "bg-[var(--accent)]/8 dark:bg-[var(--accent)]/15"
          : "hover:bg-neutral-200/50 dark:hover:bg-neutral-800/60"
      }`}
    >
      {selectable && (
        <input
          type="checkbox"
          checked={checked}
          onChange={() => onToggleCheck?.(episode.id)}
          aria-label={episode.title}
          className="h-4 w-4 shrink-0 cursor-pointer accent-[var(--accent)]"
        />
      )}

      <button
        type="button"
        onClick={onPrimaryClick}
        aria-label={playing ? m.pause() : m.play()}
        className="relative flex h-11 w-11 shrink-0 items-center justify-center overflow-hidden rounded-lg bg-neutral-200 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400"
      >
        {episode.feedImage && !imgErr ? (
          <img
            src={episode.feedImage}
            alt=""
            onError={() => setImgErr(true)}
            className="h-11 w-11 object-cover"
          />
        ) : (
          <PodcastIcon className="h-5 w-5" />
        )}
        {playing && (
          <span className="absolute inset-0 flex items-center justify-center bg-black/45">
            <EqBars />
          </span>
        )}
      </button>

      <div className="min-w-0 flex-1 cursor-pointer" onClick={onPrimaryClick}>
        <div className="flex items-center gap-2">
          <p
            title={episode.title}
            className={`truncate text-sm ${
              isCurrent
                ? "font-medium text-[var(--accent)]"
                : episode.completed
                  ? "text-neutral-400 dark:text-neutral-500"
                  : "font-medium"
            }`}
          >
            {episode.title}
          </p>
          {episode.offlineAvailable && (
            <span className="shrink-0 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-700 dark:text-emerald-400">
              {m.podcastOffline()}
            </span>
          )}
          {dlState === "downloading" && (
            <span className="shrink-0 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-medium tabular-nums text-sky-700 dark:text-sky-400">
              {dlPct !== null ? `${dlPct}%` : formatBytes(episode.downloadBytes)}
            </span>
          )}
          {dlState === "queued" && (
            <span className="shrink-0 rounded bg-neutral-200 px-1.5 py-0.5 text-[10px] text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
              {m.podcastDownloadQueued()}
            </span>
          )}
          {episode.completed && (
            <span className="shrink-0 text-[10px] text-neutral-400">✓</span>
          )}
        </div>

        <div className="mt-0.5 flex items-center gap-2 overflow-hidden whitespace-nowrap text-[11px] text-neutral-500 dark:text-neutral-400">
          {showFeedName && episode.feedTitle && <span className="min-w-0 truncate font-medium">{episode.feedTitle}</span>}
          {episode.published && <span className="shrink-0">{formatPublished(episode.published)}</span>}
          {durMs > 0 && <span className="shrink-0 tabular-nums">{formatDurationMs(durMs)}</span>}
          {!episode.completed && episode.positionMs > 0 && (
            <span className="shrink-0 tabular-nums text-[var(--accent)]">
              {formatDurationMs(episode.positionMs)}
              {durMs > 0 ? ` / ${formatDurationMs(durMs)}` : ""}
            </span>
          )}
        </div>

        {!episode.completed && pct > 0 && (
          <div className="mt-1.5 h-1 w-40 max-w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
            <div className="h-full rounded-full bg-[var(--accent)]" style={{ width: `${pct}%` }} />
          </div>
        )}
      </div>

      {/* Row action buttons */}
      <div className="flex shrink-0 items-center gap-0.5 opacity-80 transition-opacity group-hover:opacity-100">
        {queueMode ? (
          <>
            <button
              type="button"
              disabled={queueIndex <= 0}
              onClick={() => void usePodcast.getState().queueMove(episode.id, queueIndex - 1)}
              aria-label={m.podcastMoveUp()}
              title={m.podcastMoveUp()}
              className="rounded-lg p-1.5 text-neutral-500 hover:bg-neutral-200 disabled:opacity-30 dark:hover:bg-neutral-700"
            >
              ↑
            </button>
            <button
              type="button"
              disabled={queueIndex >= queueTotal - 1}
              onClick={() => void usePodcast.getState().queueMove(episode.id, queueIndex + 1)}
              aria-label={m.podcastMoveDown()}
              title={m.podcastMoveDown()}
              className="rounded-lg p-1.5 text-neutral-500 hover:bg-neutral-200 disabled:opacity-30 dark:hover:bg-neutral-700"
            >
              ↓
            </button>
            <button
              type="button"
              onClick={() => void usePodcast.getState().queueRemove(episode.id)}
              aria-label={m.podcastRemoveFromQueue()}
              title={m.podcastRemoveFromQueue()}
              className="rounded-lg p-1.5 text-neutral-500 hover:text-red-500"
            >
              ×
            </button>
          </>
        ) : (
          <>
            {episode.positionMs > 0 && (
              <button
                type="button"
                onClick={() => void playPodcastEpisode(episode.id, { fromStart: true })}
                aria-label={m.podcastPlayFromStart()}
                title={m.podcastPlayFromStart()}
                className="rounded-lg px-1.5 py-1 text-[11px] text-neutral-500 hover:bg-neutral-200 dark:hover:bg-neutral-700"
              >
                ↺
              </button>
            )}

            <button
              type="button"
              onClick={() => void usePodcast.getState().toggleSaveEpisode(episode)}
              aria-label={episode.saved ? m.podcastUnsave() : m.podcastSaveLater()}
              aria-pressed={episode.saved}
              title={episode.saved ? m.podcastUnsave() : m.podcastSaveLater()}
              className={`rounded-lg p-1.5 ${
                episode.saved ? "text-[var(--accent)]" : "text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200"
              }`}
            >
              <svg aria-hidden="true" viewBox="0 0 24 24" fill={episode.saved ? "currentColor" : "none"} stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
                <path d="M6 4h12v16l-6-4-6 4V4z" strokeLinejoin="round" />
              </svg>
            </button>

            <button
              type="button"
              onClick={() =>
                episode.queued
                  ? void usePodcast.getState().queueRemove(episode.id)
                  : void usePodcast.getState().queueAdd(episode.id)
              }
              aria-label={episode.queued ? m.podcastRemoveFromQueue() : m.podcastAddToQueue()}
              title={episode.queued ? m.podcastRemoveFromQueue() : m.podcastAddToQueue()}
              className={`rounded-lg p-1.5 ${
                episode.queued ? "text-[var(--accent)]" : "text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200"
              }`}
            >
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
                <path d="M4 6h12M4 12h12M4 18h8M17 15v6M14 18h6" strokeLinecap="round" />
              </svg>
            </button>

            {!episode.queued && (
              <button
                type="button"
                onClick={() => {
                  const st = useRadio.getState();
                  const curId = st.mediaKind === "podcast" ? (st.episode?.id ?? "") : "";
                  void usePodcast.getState().queueNext(episode.id, curId);
                }}
                aria-label={m.podcastPlayNext()}
                title={m.podcastPlayNext()}
                className="rounded-lg px-1.5 py-1 text-[11px] text-neutral-400 hover:bg-neutral-200 hover:text-neutral-700 dark:hover:bg-neutral-700 dark:hover:text-neutral-200"
              >
                ⏭
              </button>
            )}

            {episode.offlineAvailable ? (
              <button
                type="button"
                onClick={() => void usePodcast.getState().downloadRemove(episode.id)}
                aria-label={m.podcastDownloadRemove()}
                title={m.podcastDownloadRemove()}
                className="rounded-lg p-1.5 text-emerald-600 hover:text-red-500 dark:text-emerald-400"
              >
                <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
                  <path d="M5 13l4 4L19 7" strokeLinecap="round" strokeLinejoin="round" />
                </svg>
              </button>
            ) : dlState === "downloading" || dlState === "queued" ? (
              <button
                type="button"
                onClick={() => void usePodcast.getState().downloadPause(episode.id)}
                aria-label={m.pause()}
                title={m.pause()}
                className="rounded-lg p-1.5 text-sky-600 hover:bg-neutral-200 dark:text-sky-400 dark:hover:bg-neutral-700"
              >
                ⏸
              </button>
            ) : (
              <button
                type="button"
                onClick={() => void usePodcast.getState().downloadEnqueue(episode.id)}
                aria-label={m.podcastDownload()}
                title={m.podcastDownload()}
                className="rounded-lg p-1.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200"
              >
                <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" className="h-4 w-4">
                  <path d="M12 4v11m0 0-4-4m4 4 4-4M5 19h14" strokeLinecap="round" strokeLinejoin="round" />
                </svg>
              </button>
            )}

            <button
              type="button"
              onClick={() => void usePodcast.getState().markEpisodes([episode.id], !episode.completed)}
              aria-label={episode.completed ? m.podcastMarkUnplayed() : m.podcastMarkPlayed()}
              title={episode.completed ? m.podcastMarkUnplayed() : m.podcastMarkPlayed()}
              className="rounded-lg px-1.5 py-1 text-[11px] text-neutral-400 hover:bg-neutral-200 hover:text-neutral-700 dark:hover:bg-neutral-700 dark:hover:text-neutral-200"
            >
              {episode.completed ? "○" : "✓"}
            </button>

            {inboxMode && (
              <button
                type="button"
                onClick={() => void usePodcast.getState().dismissInbox(episode.id)}
                aria-label={m.podcastDismiss()}
                title={m.podcastDismiss()}
                className="rounded-lg px-1.5 py-1 text-xs text-neutral-400 hover:text-red-500"
              >
                ×
              </button>
            )}
          </>
        )}
      </div>
    </div>
  );
});

export function BatchSelectBar({
  selectedIds,
  scope,
  className = "",
}: {
  selectedIds: string[];
  scope: "show" | "library";
  className?: string;
}) {
  if (selectedIds.length === 0) return null;
  return (
    <div className={`flex items-center gap-2 rounded-lg bg-[var(--accent)]/10 px-3 py-1.5 text-xs ${className}`}>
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
        onClick={() => usePodcast.getState().clearSelectedEpisodes(scope)}
        className="ml-auto text-neutral-500 hover:underline"
      >
        {m.cancel()}
      </button>
    </div>
  );
}

export function PodcastIcon({ className = "h-5 w-5" }: { className?: string }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" className={className}>
      <circle cx="12" cy="11" r="2.2" fill="currentColor" stroke="none" />
      <path d="M8.5 14.5a5 5 0 1 1 7 0" strokeLinecap="round" />
      <path d="M5.5 17.5a9 9 0 1 1 13 0" strokeLinecap="round" />
      <path d="M12 13.5v7" strokeLinecap="round" />
    </svg>
  );
}
