import { useEffect, useRef, useState } from "react";
import { onFileDrop } from "mygo-runtime";
import { useShallow } from "zustand/react/shallow";
import { messages as m } from "../../locales";
import type { LocalAudioImportReport, LocalAudioItem } from "../../mygo";
import { notifyInfo } from "../../notifications";
import { useRadio } from "../../store";
import { usePodcast, type PodcastStatusFilter } from "../../stores/podcast";
import { Modal } from "../Dialogs";
import { formatBytes, formatDurationMs } from "./format";

function isPointInDropZone(el: HTMLElement | null, x: number, y: number): boolean {
  if (!el) return false;
  if (typeof document.elementFromPoint === "function") {
    const target = document.elementFromPoint(x, y);
    if (target) {
      return el.contains(target);
    }
  }
  const rect = el.getBoundingClientRect();
  return (
    rect.width > 0 &&
    rect.height > 0 &&
    x >= rect.left &&
    x <= rect.right &&
    y >= rect.top &&
    y <= rect.bottom
  );
}

export function LocalAudioView() {
  const { items, loading, query, status, sort } = usePodcast(
    useShallow((s) => ({
      items: s.localAudioItems,
      loading: s.localAudioLoading,
      query: s.localAudioQuery,
      status: s.localAudioStatus,
      sort: s.localAudioSort,
    })),
  );
  const currentEpisodeId = useRadio((s) => (s.mediaKind === "podcast" ? s.episode?.id ?? "" : ""));
  const playState = useRadio((s) => s.playState);

  const dropZoneRef = useRef<HTMLDivElement>(null);
  const [removeTarget, setRemoveTarget] = useState<LocalAudioItem | null>(null);
  const removeModalOpenRef = useRef(false);
  removeModalOpenRef.current = removeTarget !== null;
  const [dragging, setDragging] = useState(false);

  useEffect(() => {
    void usePodcast.getState().loadLocalAudio();
  }, []);

  const reportImportFeedback = (report: LocalAudioImportReport | null) => {
    if (!report) return;
    if (report.added > 0) {
      notifyInfo(m.localAudioImportedToast(report.added));
    }
    if (report.skipped > 0) {
      notifyInfo(m.localAudioImportSkippedToast(report.skipped));
    }
  };

  useEffect(() => {
    if (typeof onFileDrop !== "function") return;
    let off: (() => void) | undefined;
    try {
      off = onFileDrop(({ paths, x, y }) => {
        setDragging(false);
        if (removeModalOpenRef.current) return;
        if (!isPointInDropZone(dropZoneRef.current, x, y)) return;
        const cleanPaths = (paths ?? []).map((p) => p.trim()).filter(Boolean);
        if (cleanPaths.length === 0) return;
        void usePodcast
          .getState()
          .importLocalAudioPaths(cleanPaths)
          .then((report) => {
            reportImportFeedback(report);
          });
      });
    } catch {
      // Non-MyGo preview or unit test environment without window.__mygo__.
    }
    return () => {
      off?.();
    };
  }, []);

  const handleImportDialog = async () => {
    const report = await usePodcast.getState().importLocalAudioDialog();
    reportImportFeedback(report);
  };

  return (
    <div
      ref={dropZoneRef}
      data-testid="local-audio-drop-zone"
      className={`flex min-h-0 flex-1 flex-col ${dragging ? "ring-2 ring-inset ring-[var(--accent)]" : ""}`}
      onDragOver={(e) => {
        e.preventDefault();
        if (!dragging) setDragging(true);
      }}
      onDragLeave={(e) => {
        if (e.currentTarget.contains(e.relatedTarget as Node | null)) return;
        setDragging(false);
      }}
      onDrop={(e) => {
        e.preventDefault();
        setDragging(false);
      }}
    >
      <div className="shrink-0 space-y-3 border-b border-neutral-200 px-5 py-4 dark:border-neutral-800">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="min-w-0">
            <h2 className="text-lg font-semibold tracking-tight">{m.localAudioTitle()}</h2>
            <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{m.localAudioImportHint()}</p>
          </div>
          <button
            type="button"
            onClick={() => void handleImportDialog()}
            className="shrink-0 rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white hover:opacity-90"
          >
            {m.localAudioImport()}
          </button>
        </div>

        <div className="flex flex-wrap items-center gap-2 text-xs">
          <input
            type="search"
            value={query}
            onChange={(e) => usePodcast.getState().setLocalAudioFilter({ localAudioQuery: e.target.value })}
            placeholder={m.localAudioSearchPlaceholder()}
            aria-label={m.localAudioSearchPlaceholder()}
            className="h-8 min-w-44 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800"
          />
          <select
            aria-label={m.podcastStatusAll()}
            value={status}
            onChange={(e) =>
              usePodcast.getState().setLocalAudioFilter({ localAudioStatus: e.target.value as PodcastStatusFilter })
            }
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-800"
          >
            <option value="all">{m.podcastStatusAll()}</option>
            <option value="unplayed">{m.podcastStatusUnplayed()}</option>
            <option value="progress">{m.podcastStatusInProgress()}</option>
            <option value="played">{m.podcastStatusPlayed()}</option>
          </select>
          <select
            aria-label={m.podcastSortNewest()}
            value={sort}
            onChange={(e) =>
              usePodcast
                .getState()
                .setLocalAudioFilter({ localAudioSort: e.target.value as "newest" | "oldest" | "title" | "recent" })
            }
            className="h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-800"
          >
            <option value="newest">{m.podcastSortNewest()}</option>
            <option value="recent">{m.localAudioSortRecent()}</option>
            <option value="oldest">{m.podcastSortOldest()}</option>
            <option value="title">{m.podcastSortTitle()}</option>
          </select>
        </div>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
        {loading && items.length === 0 ? (
          <p className="text-sm text-neutral-500">{m.loading()}</p>
        ) : items.length === 0 ? (
          <div className="flex flex-col items-center justify-center gap-3 rounded-2xl border border-dashed border-neutral-300 px-6 py-12 text-center dark:border-neutral-700">
            <p className="text-sm font-medium text-neutral-700 dark:text-neutral-200">{m.localAudioEmpty()}</p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{m.localAudioDropHint()}</p>
            <button
              type="button"
              onClick={() => void handleImportDialog()}
              className="rounded-lg bg-[var(--accent)] px-3.5 py-2 text-xs font-medium text-white hover:opacity-90"
            >
              {m.localAudioImport()}
            </button>
          </div>
        ) : (
          <div className="space-y-2">
            {items.map((item) => {
              const isCurrent = currentEpisodeId === item.id;
              const isPlaying = isCurrent && (playState === "playing" || playState === "connecting");
              const durMs = item.durationMs ?? item.observedDurationMs ?? 0;
              const pct =
                durMs > 0 && item.positionMs > 0
                  ? Math.min(100, Math.round((item.positionMs / durMs) * 100))
                  : 0;
              return (
                <div
                  key={item.id}
                  data-testid="local-audio-row"
                  className={`flex flex-wrap items-center gap-3 rounded-xl border px-3.5 py-3 transition-colors ${
                    isCurrent
                      ? "border-[var(--accent)]/60 bg-[var(--accent)]/5"
                      : "border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900"
                  }`}
                >
                  <button
                    type="button"
                    disabled={item.missing}
                    onClick={() => {
                      if (isCurrent) {
                        useRadio.getState().togglePlay();
                      } else {
                        void useRadio.getState().playPodcastEpisode(item.id);
                      }
                    }}
                    aria-label={isPlaying ? m.pause() : m.play()}
                    className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-[var(--accent)] text-white hover:opacity-90 disabled:opacity-40"
                  >
                    <svg viewBox="0 0 24 24" fill="currentColor" className="h-4 w-4" aria-hidden="true">
                      {isPlaying ? (
                        <>
                          <rect x="6" y="5" width="4" height="14" rx="1" />
                          <rect x="14" y="5" width="4" height="14" rx="1" />
                        </>
                      ) : (
                        <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />
                      )}
                    </svg>
                  </button>

                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-sm font-medium">{item.title}</span>
                      {item.missing && (
                        <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-300">
                          {m.localAudioMissingBadge()}
                        </span>
                      )}
                      {item.completed && (
                        <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-medium text-emerald-700 dark:text-emerald-300">
                          {m.podcastStatusPlayed()}
                        </span>
                      )}
                    </div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-2 text-[11px] text-neutral-500 dark:text-neutral-400">
                      <span className="truncate">{item.fileName}</span>
                      {item.sizeBytes > 0 && <span>· {formatBytes(item.sizeBytes)}</span>}
                      {durMs > 0 && <span>· {formatDurationMs(durMs)}</span>}
                      {item.positionMs > 0 && !item.completed && (
                        <span>· {formatDurationMs(item.positionMs)}</span>
                      )}
                    </div>
                    {pct > 0 && !item.completed && (
                      <div className="mt-1.5 h-1 w-full max-w-xs overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
                        <div className="h-full rounded-full bg-[var(--accent)]" style={{ width: `${pct}%` }} />
                      </div>
                    )}
                  </div>

                  <div className="flex shrink-0 flex-wrap items-center gap-1.5 text-xs">
                    {item.missing && (
                      <button
                        type="button"
                        onClick={() => void usePodcast.getState().relocateLocalAudioDialog(item.id)}
                        className="rounded-lg bg-amber-500/15 px-2.5 py-1 font-medium text-amber-700 hover:bg-amber-500/25 dark:text-amber-300"
                      >
                        {m.localAudioRelocate()}
                      </button>
                    )}
                    {isCurrent && (
                      <button
                        type="button"
                        onClick={() => {
                          useRadio.getState().setNowPlayingTab("subtitles");
                          useRadio.getState().openNowPlaying(true);
                        }}
                        className="rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                      >
                        {m.podcastSubtitles()}
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => void usePodcast.getState().markLocalAudio(item.id, !item.completed)}
                      className="rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800"
                    >
                      {item.completed ? m.podcastMarkUnplayed() : m.podcastMarkPlayed()}
                    </button>
                    <button
                      type="button"
                      onClick={() => setRemoveTarget(item)}
                      className="rounded-lg border border-neutral-300 px-2.5 py-1 text-red-600 hover:bg-red-50 dark:border-neutral-700 dark:text-red-400 dark:hover:bg-red-950/40"
                    >
                      {m.localAudioRemove()}
                    </button>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      {removeTarget && (
        <Modal title={m.localAudioRemoveConfirmTitle()} onClose={() => setRemoveTarget(null)}>
          <p className="text-sm leading-relaxed text-neutral-600 dark:text-neutral-300">
            {m.localAudioRemoveConfirmBody(removeTarget.title)}
          </p>
          <div className="mt-4 flex justify-end gap-2">
            <button
              type="button"
              onClick={() => setRemoveTarget(null)}
              className="rounded-lg px-3 py-2 text-sm hover:bg-neutral-100 dark:hover:bg-neutral-800"
            >
              {m.cancel()}
            </button>
            <button
              type="button"
              onClick={async () => {
                const id = removeTarget.id;
                setRemoveTarget(null);
                await usePodcast.getState().removeLocalAudio(id);
              }}
              className="rounded-lg bg-red-600 px-3 py-2 text-sm text-white hover:opacity-90"
            >
              {m.localAudioRemove()}
            </button>
          </div>
        </Modal>
      )}
    </div>
  );
}
