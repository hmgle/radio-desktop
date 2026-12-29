import { memo, useEffect, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { errorText } from "../../i18n";
import { messages as m } from "../../locales";
import type { PodcastEpisodeDetail } from "../../mygo";
import { useRadio } from "../../store";
import { usePodcast } from "../../stores/podcast";
import { cleanupFeedback, CLS, InlineConfirm, MediaCover, openSettingsSection, SkeletonList } from "../shared";
import { formatBytes } from "./format";

const DownloadRowProgress = memo(function DownloadRowProgress({ ep }: { ep: PodcastEpisodeDetail }) {
  const live = usePodcast((s) => s.downloadProgressById[ep.id]);
  const st = live?.state ?? ep.downloadState ?? "", bytes = live ? live.bytes : (ep.downloadBytes ?? 0);
  const total = live ? live.totalBytes : (ep.downloadTotalBytes ?? 0), speed = live ? live.bytesPerSecond : (ep.downloadSpeed ?? 0);
  const pct = total > 0 ? Math.min(100, Math.round((bytes / total) * 100)) : null;
  return (
    <>
      <p className={`mt-0.5 truncate ${CLS.muted}`}>{ep.feedTitle} · {formatBytes(bytes)}{total > 0 ? ` / ${formatBytes(total)}` : ""}{pct !== null ? ` (${pct}%)` : ""}{st === "downloading" && speed > 0 ? ` · ${formatBytes(speed)}/s` : ""}</p>
      {st === "downloading" && pct !== null && <div className="mt-1.5 h-1.5 w-full max-w-xs overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800"><div className="h-full rounded-full bg-[var(--accent)] transition-all" style={{ width: `${pct}%` }} /></div>}
    </>
  );
});

const DL_STATE_LABELS: Record<string, () => string> = {
  downloading: m.podcastDownloading, queued: m.podcastDownloadQueued, paused: m.podcastDownloadPaused,
  complete: m.podcastDownloadComplete, failed: m.podcastDownloadFailed, stale: m.podcastDownloadStale, cancelled: m.podcastDownloadCancel,
};

export function PodcastDownloads() {
  const { downloads, stats, storage, cleanupBusy, loading } = usePodcast(
    useShallow((s) => ({ downloads: s.downloads, stats: s.downloadStats, storage: s.storageSummary, cleanupBusy: s.storageCleanupBusy, loading: s.downloadsLoading })),
  );
  const [confirmRemoveId, setConfirmRemoveId] = useState<string | null>(null), [cleanupNotice, setCleanupNotice] = useState("");

  useEffect(() => { void usePodcast.getState().loadDownloads(); void usePodcast.getState().loadStorageSummary(); }, []);

  const playedCount = storage?.playedAudioCount ?? 0, playedBytes = storage?.playedAudioBytes ?? 0, maxStorageBytes = storage?.maxStorageBytes ?? 0;
  const completedCount = storage ? storage.audioCompletedCount : (stats?.completed ?? 0);
  const audioBytes = storage ? storage.audioBytes : (stats?.bytes ?? 0), availableBytes = storage ? storage.availableBytes : (stats?.availableBytes ?? 0);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-neutral-200 bg-white/70 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/50">
        <div className="min-w-0">
          <h2 className="text-sm font-semibold">{m.podcastDownloads()}</h2>
          {(storage !== null || stats !== null) && (
            <p className={`mt-0.5 ${CLS.muted}`}>{m.podcastStorageStats(completedCount, formatBytes(audioBytes), formatBytes(availableBytes))}{maxStorageBytes > 0 ? ` · ${m.storageLimitUsage(formatBytes(audioBytes), formatBytes(maxStorageBytes))}` : ""}</p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2 text-xs">
          {playedCount > 0 && (
            <button type="button" disabled={cleanupBusy !== ""} onClick={async () => { setCleanupNotice(""); const res = await usePodcast.getState().cleanupStorage("played"); if (res) setCleanupNotice(cleanupFeedback(res)); }} className="rounded-lg bg-[var(--accent)] px-2.5 py-1 font-medium text-white hover:opacity-90 disabled:opacity-40">
              {m.storageCleanPlayed()} ({playedCount} · {formatBytes(playedBytes)})
            </button>
          )}
          <button type="button" onClick={() => openSettingsSection("storage-settings")} className={CLS.btnSecondary}>{m.storageManageButton()}</button>
        </div>
      </div>
      {cleanupNotice && <div role="status" aria-live="polite" className="border-b border-neutral-200 bg-neutral-50 px-4 py-1.5 text-xs text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900/70 dark:text-neutral-300">{cleanupNotice}</div>}

      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
        {loading && !downloads.length ? <SkeletonList count={4} /> : !downloads.length ? (
          <div className="flex h-full items-center justify-center text-xs text-neutral-500">{m.podcastEmptyDownloads()}</div>
        ) : (
          <div className="flex flex-col gap-2">
            {downloads.map((ep) => {
              const st = ep.downloadState ?? "";
              return (
                <div key={ep.id} className={`flex flex-wrap items-center gap-3 p-3 ${CLS.card}`}>
                  <MediaCover sources={[ep.feedImage]} isPodcast className="flex h-11 w-11 shrink-0 items-center justify-center overflow-hidden rounded-lg bg-neutral-200 dark:bg-neutral-800" iconClassName="h-5 w-5 text-neutral-500" />
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <p className="truncate text-sm font-medium">{ep.title}</p>
                      <span className={`shrink-0 rounded px-1.5 py-0.5 text-[10px] font-medium ${st === "complete" ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-400" : st === "failed" || st === "stale" ? "bg-red-500/15 text-red-700 dark:text-red-400" : "bg-sky-500/15 text-sky-700 dark:text-sky-400"}`}>{DL_STATE_LABELS[st]?.() ?? st}</span>
                    </div>
                    <DownloadRowProgress ep={ep} />
                    {ep.downloadError && <p className="mt-1 text-xs text-red-500">{errorText(ep.downloadError)}</p>}
                    {confirmRemoveId === ep.id && <p className="mt-1 text-xs text-red-600 dark:text-red-400">{m.podcastConfirmRemoveDownload()}</p>}
                  </div>
                  <div className="flex shrink-0 items-center gap-1.5 text-xs">
                    {st === "complete" && <button type="button" onClick={() => void useRadio.getState().playPodcastEpisode(ep.id)} className="rounded-lg bg-[var(--accent)] px-2.5 py-1 font-medium text-white">{m.play()}</button>}
                    {(st === "downloading" || st === "queued") && (
                      <>
                        <button type="button" onClick={() => void usePodcast.getState().downloadPause(ep.id)} className={CLS.btnSecondary}>{m.pause()}</button>
                        <button type="button" onClick={() => void usePodcast.getState().downloadCancel(ep.id)} className={CLS.btnSecondary}>{m.podcastDownloadCancel()}</button>
                      </>
                    )}
                    {(st === "paused" || st === "failed" || st === "cancelled" || st === "stale") && (
                      <button type="button" onClick={() => void usePodcast.getState().downloadResume(ep.id)} className="rounded-lg bg-[var(--accent)] px-2.5 py-1 font-medium text-white">{m.podcastDownloadResume()}</button>
                    )}
                    {confirmRemoveId === ep.id ? (
                      <InlineConfirm confirmLabel={m.podcastDownloadRemove()} onConfirm={() => { setConfirmRemoveId(null); void usePodcast.getState().downloadRemove(ep.id); }} onCancel={() => setConfirmRemoveId(null)} />
                    ) : (
                      <button type="button" onClick={() => (st === "complete" ? setConfirmRemoveId(ep.id) : void usePodcast.getState().downloadRemove(ep.id))} className="rounded-lg border border-neutral-300 px-2.5 py-1 text-neutral-500 hover:text-red-500 dark:border-neutral-700">{m.podcastDownloadRemove()}</button>
                    )}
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
