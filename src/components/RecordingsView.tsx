import { useEffect, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { messages as m } from "../locales";
import type { LocalAudioItem } from "../mygo";
import { useRadio } from "../store";
import { usePodcast, type PodcastStatusFilter } from "../stores/podcast";
import { useRecording, type RecordingSort } from "../stores/recording";
import { formatBytes, formatDurationMs } from "./podcast/format";
import { CLS, ConfirmModal, EpisodeFilterBar, PlayPauseIcon } from "./shared";

export function RecordingsView() {
  const { items, loading, query, status, sort } = useRecording(
    useShallow((s) => ({ items: s.items, loading: s.loading, query: s.query, status: s.status, sort: s.sort })),
  );
  const currentEpisodeId = useRadio((s) => (s.mediaKind === "podcast" ? s.episode?.id ?? "" : ""));
  const playState = useRadio((s) => s.playState);
  const [deleteTarget, setDeleteTarget] = useState<LocalAudioItem | null>(null);

  useEffect(() => {
    void useRecording.getState().loadRecordings();
  }, []);

  return (
    <div data-testid="recordings-view" className="flex min-h-0 flex-1 flex-col">
      <div className="shrink-0 space-y-3 border-b border-neutral-200 px-5 py-4 dark:border-neutral-800">
        <div className="min-w-0">
          <h2 className="text-lg font-semibold tracking-tight">{m.recordingTitle()}</h2>
          <p className={`mt-0.5 ${CLS.muted}`}>{m.recordingSubtitle()}</p>
        </div>
        <EpisodeFilterBar
          searchType="search"
          dataSearchInput={false}
          query={query}
          onQueryChange={(v) => useRecording.getState().setFilter({ query: v })}
          placeholder={m.localAudioSearchPlaceholder()}
          status={status}
          onStatusChange={(v) => useRecording.getState().setFilter({ status: v as PodcastStatusFilter })}
          sort={sort}
          onSortChange={(v) => useRecording.getState().setFilter({ sort: v as RecordingSort })}
          sortOptions={[
            { value: "newest", label: m.podcastSortNewest() },
            { value: "recent", label: m.localAudioSortRecent() },
            { value: "oldest", label: m.podcastSortOldest() },
            { value: "title", label: m.podcastSortTitle() },
          ]}
        />
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
        {loading && !items.length ? (
          <p className="text-sm text-neutral-500">{m.loading()}</p>
        ) : !items.length ? (
          <div className="flex flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-neutral-300 px-6 py-12 text-center dark:border-neutral-700">
            <p className="text-sm font-medium text-neutral-700 dark:text-neutral-200">{m.recordingEmpty()}</p>
            <p className={CLS.muted}>{m.recordingEmptyHint()}</p>
          </div>
        ) : (
          <div className="space-y-2">
            {items.map((item) => {
              const isCurrent = currentEpisodeId === item.id;
              const isPlaying = isCurrent && (playState === "playing" || playState === "connecting");
              const durMs = item.durationMs ?? item.observedDurationMs ?? 0;
              const pct = durMs > 0 && item.positionMs > 0 ? Math.min(100, Math.round((item.positionMs / durMs) * 100)) : 0;
              return (
                <div
                  key={item.id}
                  data-testid="recording-row"
                  className={`flex flex-wrap items-center gap-3 rounded-xl border px-3.5 py-3 transition-colors ${
                    isCurrent ? "border-[var(--accent)]/60 bg-[var(--accent)]/5" : "border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900"
                  }`}
                >
                  <button
                    type="button"
                    disabled={item.missing}
                    onClick={() => (isCurrent ? useRadio.getState().togglePlay() : void useRadio.getState().playPodcastEpisode(item.id))}
                    aria-label={isPlaying ? m.pause() : m.play()}
                    className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-[var(--accent)] text-white hover:opacity-90 disabled:opacity-40"
                  >
                    <PlayPauseIcon playing={isPlaying} className="h-4 w-4" />
                  </button>
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-sm font-medium">{item.title}</span>
                      {item.missing && <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-300">{m.localAudioMissingBadge()}</span>}
                      {item.completed && <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-medium text-emerald-700 dark:text-emerald-300">{m.podcastStatusPlayed()}</span>}
                    </div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-2 text-[11px] text-neutral-500 dark:text-neutral-400">
                      <span className="truncate">{item.fileName}</span>
                      {item.sizeBytes > 0 && <span>· {formatBytes(item.sizeBytes)}</span>}
                      {durMs > 0 && <span>· {formatDurationMs(durMs)}</span>}
                      {item.positionMs > 0 && !item.completed && <span>· {formatDurationMs(item.positionMs)}</span>}
                    </div>
                    {pct > 0 && !item.completed && (
                      <div className="mt-1.5 h-1 w-full max-w-xs overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
                        <div className="h-full rounded-full bg-[var(--accent)]" style={{ width: `${pct}%` }} />
                      </div>
                    )}
                  </div>
                  <div className="flex shrink-0 flex-wrap items-center gap-1.5 text-xs">
                    {item.missing && (
                      <button type="button" onClick={() => void usePodcast.getState().relocateLocalAudioDialog(item.id).then(() => useRecording.getState().loadRecordings())} className="rounded-lg bg-amber-500/15 px-2.5 py-1 font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300">
                        {m.localAudioRelocate()}
                      </button>
                    )}
                    {isCurrent && (
                      <button type="button" onClick={() => { useRadio.getState().setNowPlayingTab("subtitles"); useRadio.getState().openNowPlaying(true); }} className={CLS.btnSecondary}>
                        {m.podcastSubtitles()}
                      </button>
                    )}
                    <button type="button" onClick={() => void usePodcast.getState().markLocalAudio(item.id, !item.completed).then(() => useRecording.getState().loadRecordings())} className={CLS.btnSecondary}>
                      {item.completed ? m.podcastMarkUnplayed() : m.podcastMarkPlayed()}
                    </button>
                    <button type="button" onClick={() => void useRecording.getState().removeRecording(item.id, false)} className={CLS.btnSecondary}>
                      {m.recordingRemoveFromList()}
                    </button>
                    {item.managed && (
                      <button type="button" onClick={() => setDeleteTarget(item)} className="rounded-lg border border-neutral-300 px-2.5 py-1 text-red-600 hover:bg-red-50 dark:border-neutral-700 dark:text-red-400 dark:hover:bg-red-950/40">
                        {m.recordingDeleteFile()}
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      {deleteTarget && (
        <ConfirmModal
          title={m.recordingDeleteConfirmTitle()}
          message={m.recordingDeleteConfirmBody(deleteTarget.title)}
          confirmLabel={m.recordingDeleteFile()}
          onClose={() => setDeleteTarget(null)}
          onConfirm={async () => {
            const id = deleteTarget.id;
            setDeleteTarget(null);
            await useRecording.getState().removeRecording(id, true);
          }}
        />
      )}
    </div>
  );
}
