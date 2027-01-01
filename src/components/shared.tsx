import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";
import { messages as m } from "../locales";
import type { StorageCleanupResult } from "../mygo";
import { player } from "../player";
import { useSettings } from "../settings";
import { useRadio } from "../store";
import { usePlaybackTime } from "../stores/playbackTime";
import { usePodcast } from "../stores/podcast";
import type { TranslationDisplayMode } from "../utils/subtitles";
import { Modal } from "./Dialogs";
import { EqBars, RadioIcon } from "./ui";
import { formatBytes, formatDurationMs, formatTimeSec, resolveScrubberSeekSec } from "./podcast/format";

export function cleanupFeedback(res: StorageCleanupResult): string {
  if (res.removedCount === 0 && res.freedBytes === 0) return m.storageCleanupNothing();
  return res.skippedActive > 0
    ? m.storageCleanupDoneWithSkipped(res.removedCount, formatBytes(res.freedBytes), res.skippedActive)
    : m.storageCleanupDone(res.removedCount, formatBytes(res.freedBytes));
}

export const CLS = {
  btnPrimary: "rounded-lg bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-white transition-opacity hover:opacity-90 disabled:opacity-40",
  btnSecondary: "rounded-lg border border-neutral-300 px-2.5 py-1 text-xs font-medium hover:bg-neutral-100 disabled:opacity-40 dark:border-neutral-700 dark:hover:bg-neutral-800",
  btnGhost: "rounded-lg px-2 py-1 text-xs font-medium text-neutral-600 hover:bg-neutral-200/70 dark:text-neutral-300 dark:hover:bg-neutral-800",
  btnDanger: "rounded-lg bg-red-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-red-700 disabled:opacity-50",
  btnDangerSoft: "rounded-lg bg-red-500/12 px-2.5 py-1 text-xs font-medium text-red-600 hover:bg-red-500/20 disabled:opacity-40 dark:text-red-400",
  card: "rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900",
  cardLg: "rounded-2xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900",
  input: "h-8 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none transition-colors focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800",
  inputMd: "h-9 w-full rounded-lg border border-neutral-300 bg-white px-2.5 text-sm outline-none transition-colors focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-800",
  select: "rounded-lg border border-neutral-300 bg-white px-2 py-1 text-xs outline-none dark:border-neutral-700 dark:bg-neutral-800",
  badge: "rounded-md bg-neutral-200/70 px-2 py-0.5 text-[11px] text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300",
  muted: "text-xs text-neutral-500 dark:text-neutral-400",
  sectionTitle: "mb-2.5 text-xs font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400",
} as const;

let pendingSettingsSection: string | null = null;
let unsubscribeSettingsClose: (() => void) | null = null;
const settingsSectionListeners = new Set<() => void>();

function clearPendingSettingsSection() {
  pendingSettingsSection = null;
  unsubscribeSettingsClose?.();
  unsubscribeSettingsClose = null;
}

export function consumePendingSettingsSection(): string | null {
  const sectionId = pendingSettingsSection;
  clearPendingSettingsSection();
  return sectionId;
}

export function subscribePendingSettingsSection(listener: () => void): () => void {
  settingsSectionListeners.add(listener);
  return () => { settingsSectionListeners.delete(listener); };
}

export function openSettingsSection(sectionId: string) {
  useRadio.getState().openSettings(true);
  const el = typeof document !== "undefined" ? document.getElementById(sectionId) : null;
  if (el) {
    clearPendingSettingsSection();
    el.scrollIntoView?.({ behavior: "smooth", block: "start" });
    return;
  }
  clearPendingSettingsSection();
  pendingSettingsSection = sectionId;
  unsubscribeSettingsClose = useRadio.subscribe((s) => {
    if (!s.settingsOpen) clearPendingSettingsSection();
  });
  for (const listener of settingsSectionListeners) listener();
}

export function useMounted() {
  const mounted = useRef(true);
  useLayoutEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  return mounted;
}

export function useFlashFlag(ms = 2500): [boolean, () => void] {
  const [on, setOn] = useState(false);
  useEffect(() => { if (!on) return; const t = setTimeout(() => setOn(false), ms); return () => clearTimeout(t); }, [on, ms]);
  return [on, () => setOn(true)];
}

export const CloseIcon = ({ className = "h-4 w-4" }: { className?: string }) => (
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" className={className} aria-hidden="true">
    <path d="M6 6l12 12M18 6L6 18" strokeLinecap="round" />
  </svg>
);

export const PlayPauseIcon = ({ playing, className = "h-5 w-5" }: { playing: boolean; className?: string }) => (
  <svg viewBox="0 0 24 24" fill="currentColor" className={className} aria-hidden="true">
    {playing ? <><rect x="6" y="5" width="4" height="14" rx="1" /><rect x="14" y="5" width="4" height="14" rx="1" /></> : <path d="M8 5.5v13a.6.6 0 0 0 .92.5l10.2-6.5a.6.6 0 0 0 0-1L8.92 5A.6.6 0 0 0 8 5.5z" />}
  </svg>
);

export const StopIcon = ({ className = "h-4 w-4" }: { className?: string }) => (
  <svg viewBox="0 0 24 24" fill="currentColor" className={className} aria-hidden="true"><rect x="5" y="5" width="14" height="14" rx="2" /></svg>
);

export const PodcastGlyph = ({ className = "h-5 w-5" }: { className?: string }) => (
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" className={className} aria-hidden="true">
    <circle cx="12" cy="11" r="2" fill="currentColor" />
    <path d="M8.5 14.5a5 5 0 1 1 7 0M5.5 17.5a9 9 0 1 1 13 0" strokeLinecap="round" />
    <path d="M10.5 21h3l-.7-6h-1.6l-.7 6z" fill="currentColor" stroke="none" />
  </svg>
);

export function MediaCover({
  sources, isPodcast = false, playing = false, className = "", imgClassName = "h-full w-full object-cover", iconClassName = "h-5 w-5", loading,
}: {
  sources: (string | undefined | null)[]; isPodcast?: boolean; playing?: boolean; className?: string; imgClassName?: string; iconClassName?: string; loading?: "lazy" | "eager";
}) {
  const [failed, setFailed] = useState<string[]>([]);
  const sig = sources.filter(Boolean).join("\n");
  useEffect(() => setFailed([]), [sig]);
  const src = sources.find((u): u is string => Boolean(u) && !failed.includes(u!));
  return (
    <div className={className}>
      {src ? (
        <img key={src} src={src} alt="" loading={loading} decoding={loading === "lazy" ? "async" : undefined} onError={() => setFailed((p) => [...p, src])} className={imgClassName} />
      ) : isPodcast ? <PodcastGlyph className={iconClassName} /> : <RadioIcon className={iconClassName} />}
      {playing && (
        <span className="absolute inset-x-0 bottom-0 flex h-3.5 items-end justify-center gap-[2px] bg-gradient-to-t from-black/60 to-transparent pb-0.5"><EqBars compact /></span>
      )}
    </div>
  );
}

const SCRUBBER_NAV_KEYS = new Set(["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"]);

export function PodcastScrubber({ variant, episodeDurationMs, seekPodcast }: { variant: "bar" | "detail" | "zen"; episodeDurationMs?: number; seekPodcast: (seconds: number) => void }) {
  const { currentTime, duration, playbackRate, seeking, buffering } = usePlaybackTime(
    useShallow((s) => ({
      currentTime: s.currentTime,
      duration: s.duration,
      playbackRate: s.playbackRate,
      seeking: s.seeking,
      buffering: Boolean(s.buffering),
    })),
  );
  const playing = useRadio((s) => s.playState === "playing");
  const occluded = useRadio((s) =>
    variant === "bar" ? s.nowPlayingOpen || s.zenOpen : variant === "detail" ? s.zenOpen : false,
  );
  const [dragging, setDragging] = useState<number | null>(null);
  const [holdValue, setHoldValue] = useState<number | null>(null);
  const [pointerActive, setPointerActive] = useState(false);
  const [trackWidth, setTrackWidth] = useState(320);

  const gestureRef = useRef<"idle" | "pointer" | "cancelled">("idle");
  const activePointersRef = useRef<Set<number>>(new Set());
  const draggingRef = useRef<number | null>(null);
  const keyDragRef = useRef<number | null>(null);
  const activeKeyRef = useRef<string | null>(null);
  const cancelledKeyRef = useRef<string | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const detachWindowRef = useRef<(() => void) | null>(null);

  const effectiveDuration = duration > 0 ? duration : (episodeDurationMs || 0) / 1000;
  const max = effectiveDuration > 0 ? effectiveDuration : Math.max(currentTime, 1);
  const interacting = pointerActive || dragging !== null;
  const liveNow =
    !interacting && playing && !seeking && !buffering && typeof player.liveVodTimeSec === "function"
      ? player.liveVodTimeSec()
      : null;
  const value = dragging !== null ? dragging : holdValue !== null ? holdValue : Math.min(max, liveNow !== null ? liveNow : currentTime);

  const seekRef = useRef(seekPodcast);
  seekRef.current = seekPodcast;
  const effectiveDurationRef = useRef(effectiveDuration);
  effectiveDurationRef.current = effectiveDuration;

  const commitValue = (raw: number) => seekRef.current(resolveScrubberSeekSec(raw, effectiveDurationRef.current));

  const setKeyPreviewFlag = (active: boolean) => {
    const el = inputRef.current;
    if (!el) return;
    if (active) el.dataset.scrubberKeyPreview = "true";
    else delete el.dataset.scrubberKeyPreview;
  };

  const detachWindowListeners = () => {
    detachWindowRef.current?.();
    detachWindowRef.current = null;
  };

  const clearPointerPreview = () => {
    draggingRef.current = null;
    setDragging(null);
    setHoldValue(null);
    setPointerActive(false);
  };

  const resetPointerGesture = () => {
    detachWindowListeners();
    gestureRef.current = "idle";
    activePointersRef.current.clear();
    clearPointerPreview();
  };

  const clearKeyPreview = (keepCancelledKey = false) => {
    keyDragRef.current = null;
    activeKeyRef.current = null;
    if (!keepCancelledKey) cancelledKeyRef.current = null;
    setKeyPreviewFlag(false);
    setDragging(null);
  };

  useEffect(() => detachWindowListeners, []);

  // Cache track width on mount and window resize so smooth scheduling reacts to
  // layout size changes without reading clientWidth inside rAF ticks.
  useEffect(() => {
    const syncWidth = () => {
      const w = Math.round(inputRef.current?.clientWidth || 0);
      if (w > 0) setTrackWidth((prev) => (prev === w ? prev : w));
    };
    syncWidth();
    if (typeof window === "undefined") return;
    window.addEventListener("resize", syncWidth);
    return () => window.removeEventListener("resize", syncWidth);
  }, []);

  const endLabel = duration > 0 ? formatTimeSec(duration) : formatDurationMs(episodeDurationMs) || "--:--";

  // Smoothly advance the range thumb between ~4Hz audio timeupdate events when
  // playback crosses the track fast enough to look jumpy (short recordings or
  // high playback speed), without triggering React re-renders or running timers
  // on long podcasts or while hidden/paused/interacting.
  useEffect(() => {
    if (!playing || seeking || buffering || interacting || occluded || max <= 0) return;
    if (typeof player.liveVodTimeSec !== "function" || player.liveVodTimeSec() === null) return;

    let rafId: number | null = null;
    let timerId: ReturnType<typeof setTimeout> | null = null;
    let active = true;

    const clearScheduled = () => {
      if (rafId !== null) { cancelAnimationFrame(rafId); rafId = null; }
      if (timerId !== null) { clearTimeout(timerId); timerId = null; }
    };

    const width = Math.max(trackWidth, 320);
    const rate = Math.max(playbackRate || 1, 0.5);
    // Target ~0.5 CSS px per update; skip extra polling when 4Hz timeupdate is already <= 0.5px/tick.
    const stepMs = (max / (width * 2 * rate)) * 1000;
    if (stepMs >= 200) return;

    const schedule = () => {
      if (!active || (typeof document !== "undefined" && document.hidden)) return;
      if (stepMs <= 24) rafId = requestAnimationFrame(tick);
      else timerId = setTimeout(tick, Math.round(stepMs));
    };

    const tick = () => {
      rafId = null;
      timerId = null;
      if (!active || gestureRef.current === "pointer" || draggingRef.current !== null || keyDragRef.current !== null) return;
      const el = inputRef.current;
      const liveSec = player.liveVodTimeSec?.();
      if (!el || liveSec === null || liveSec === undefined) return;
      const next = String(Math.min(max, Math.max(0, liveSec)));
      if (el.value !== next) el.value = next;
      schedule();
    };

    const onVisibility = () => {
      clearScheduled();
      if (!document.hidden) tick();
    };

    schedule();
    if (typeof document !== "undefined") document.addEventListener("visibilitychange", onVisibility);
    return () => {
      active = false;
      clearScheduled();
      if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [playing, seeking, buffering, interacting, occluded, max, playbackRate, trackWidth]);

  const rangeProps = {
    onPointerDown: (e: React.PointerEvent<HTMLInputElement>) => {
      if (e.button !== 0) return;
      const pid = e.pointerId ?? 0;
      if (gestureRef.current === "pointer") {
        // A second finger/pointer touching the range can mutate native input
        // without carrying a pointerId; cancel the drag until all pointers end.
        if (!activePointersRef.current.has(pid)) {
          activePointersRef.current.add(pid);
          gestureRef.current = "cancelled";
          clearPointerPreview();
        }
        return;
      }
      if (gestureRef.current === "cancelled") {
        if (e.pointerType === "touch" && activePointersRef.current.size > 0) {
          activePointersRef.current.add(pid);
          return;
        }
        resetPointerGesture();
      }
      const startVal = Number.isFinite(e.currentTarget.valueAsNumber) ? e.currentTarget.valueAsNumber : value;
      gestureRef.current = "pointer";
      activePointersRef.current.clear();
      activePointersRef.current.add(pid);
      draggingRef.current = null;
      if (keyDragRef.current !== null) clearKeyPreview();
      setHoldValue(startVal);
      setPointerActive(true);

      // Listen on window instead of calling setPointerCapture on the <input>:
      // WebKit's native SliderThumbElement owns internal drag tracking and
      // explicit capture on the host <input> suppresses subsequent input events.
      if (typeof window !== "undefined") {
        const handleWindowEnd = (we: PointerEvent, commit: boolean) => {
          const endId = we.pointerId ?? 0;
          if (!activePointersRef.current.has(endId)) return;
          activePointersRef.current.delete(endId);
          if (gestureRef.current === "pointer") {
            const committed = draggingRef.current;
            resetPointerGesture();
            if (commit && committed !== null) commitValue(committed);
          } else if (activePointersRef.current.size === 0) {
            resetPointerGesture();
          }
        };
        const onWinUp = (we: PointerEvent) => handleWindowEnd(we, true);
        const onWinCancel = (we: PointerEvent) => handleWindowEnd(we, false);
        window.addEventListener("pointerup", onWinUp);
        window.addEventListener("pointercancel", onWinCancel);
        detachWindowRef.current = () => {
          window.removeEventListener("pointerup", onWinUp);
          window.removeEventListener("pointercancel", onWinCancel);
        };
      }
    },
    onChange: (e: React.ChangeEvent<HTMLInputElement>) => {
      const v = Number.isFinite(e.currentTarget.valueAsNumber) ? e.currentTarget.valueAsNumber : Number(e.target.value);
      if (!Number.isFinite(v)) return;
      if (gestureRef.current === "cancelled") return;
      if (gestureRef.current === "pointer") {
        draggingRef.current = v;
        setDragging(v);
        return;
      }
      if (keyDragRef.current !== null || cancelledKeyRef.current !== null) return;
      commitValue(v);
    },
    onKeyDown: (e: React.KeyboardEvent<HTMLInputElement>) => {
      if (e.altKey || e.ctrlKey || e.metaKey) {
        // Prevent browser's native step="any" big-step on modified nav keys
        // while keeping propagation open for app-level shortcuts (e.g. Alt+Arrow).
        if (SCRUBBER_NAV_KEYS.has(e.key)) e.preventDefault();
        return;
      }
      if (activePointersRef.current.size > 0 || gestureRef.current !== "idle") {
        if (SCRUBBER_NAV_KEYS.has(e.key)) e.preventDefault();
        return;
      }
      if (e.key === "Escape" && keyDragRef.current !== null) {
        e.preventDefault();
        e.stopPropagation();
        cancelledKeyRef.current = activeKeyRef.current;
        clearKeyPreview(true);
        return;
      }
      if (!SCRUBBER_NAV_KEYS.has(e.key)) return;
      e.preventDefault();
      if (cancelledKeyRef.current === e.key) return;
      cancelledKeyRef.current = null;
      const liveSec =
        !interacting && playing && !seeking && !buffering && typeof player.liveVodTimeSec === "function"
          ? player.liveVodTimeSec()
          : null;
      const domVal = e.currentTarget.valueAsNumber;
      const base =
        keyDragRef.current ??
        (liveSec !== null ? Math.min(max, Math.max(0, liveSec)) : Number.isFinite(domVal) ? domVal : value);
      let next = base;
      if (e.key === "ArrowLeft" || e.key === "ArrowDown") next = Math.max(0, base - 1);
      else if (e.key === "ArrowRight" || e.key === "ArrowUp") next = Math.min(max, base + 1);
      else if (e.key === "PageDown") next = Math.max(0, base - 10);
      else if (e.key === "PageUp") next = Math.min(max, base + 10);
      else if (e.key === "Home") next = 0;
      else if (e.key === "End") next = max;
      keyDragRef.current = next;
      activeKeyRef.current = e.key;
      setKeyPreviewFlag(true);
      setDragging(next);
    },
    onKeyUp: (e: React.KeyboardEvent<HTMLInputElement>) => {
      if (!SCRUBBER_NAV_KEYS.has(e.key)) return;
      if (cancelledKeyRef.current === e.key) {
        cancelledKeyRef.current = null;
        return;
      }
      if (keyDragRef.current === null || activeKeyRef.current !== e.key) return;
      const committed = keyDragRef.current;
      clearKeyPreview();
      commitValue(committed);
    },
    onBlur: () => {
      if (gestureRef.current === "pointer") {
        // Keep tracked pointers and window listeners until release so any
        // remaining native drag input events are ignored rather than committed.
        gestureRef.current = "cancelled";
        clearPointerPreview();
      }
      if (keyDragRef.current !== null || cancelledKeyRef.current !== null) clearKeyPreview();
    },
  };

  const inputEl = (cls: string) => (
    <input ref={inputRef} type="range" aria-label={m.podcastEpisodeDetails()} min={0} max={max} step="any" value={Math.min(max, value)} {...rangeProps} className={cls} />
  );

  if (variant === "detail") {
    return (
      <div className="w-full space-y-1">
        {inputEl("h-1.5 w-full cursor-pointer appearance-none rounded-full bg-neutral-300 accent-[var(--accent)] dark:bg-neutral-700")}
        <div className="flex justify-between text-[11px] tabular-nums text-neutral-500 dark:text-neutral-400">
          <span>{formatTimeSec(value)}</span><span>{endLabel}</span>
        </div>
      </div>
    );
  }
  const isZen = variant === "zen";
  return (
    <div className={isZen ? "flex items-center gap-3 text-xs tabular-nums text-white/70" : "flex w-full items-center gap-2 px-4 pt-1"}>
      <span className={isZen ? undefined : "w-11 text-right text-[10px] tabular-nums text-neutral-500 dark:text-neutral-400"}>{formatTimeSec(value)}</span>
      {inputEl(isZen ? "h-1.5 flex-1 cursor-pointer accent-[var(--accent)]" : "h-1 min-w-0 flex-1 cursor-pointer appearance-none rounded-full bg-neutral-300 accent-[var(--accent)] dark:bg-neutral-700")}
      <span className={isZen ? undefined : "w-11 text-[10px] tabular-nums text-neutral-500 dark:text-neutral-400"}>{endLabel}</span>
    </div>
  );
}

export function TranslationControls({
  mode, direction, showDirection = false, episodeId, variant = "surface",
}: {
  mode: TranslationDisplayMode; direction?: string; showDirection?: boolean; episodeId?: string; variant?: "surface" | "dark" | "compact";
}) {
  const selectCls = variant === "dark"
    ? "rounded-lg bg-white/10 px-2 py-1 text-white outline-none hover:bg-white/20"
    : variant === "compact"
      ? "rounded-lg border border-neutral-300 bg-white px-1.5 py-1 text-xs text-neutral-700 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-200"
      : "rounded-lg border border-neutral-300 bg-white px-2 py-1 text-[11px] dark:border-neutral-700 dark:bg-neutral-800";
  const optCls = variant === "dark" ? "bg-neutral-900 text-white" : undefined;
  return (
    <>
      <select
        aria-label={m.translationMode()}
        value={mode}
        onChange={(e) => {
          const next = e.target.value;
          void useSettings.getState().update({ subtitleTranslationMode: next });
          if (next === "off" && episodeId) void usePodcast.getState().cancelTranslation(episodeId);
        }}
        className={selectCls}
      >
        <option value="off" className={optCls}>{m.translationModeOff()}</option>
        <option value="bilingual" className={optCls}>{m.translationModeBilingual()}</option>
        <option value="translated" className={optCls}>{m.translationModeTranslated()}</option>
      </select>
      {showDirection && mode !== "off" && (
        <select aria-label={m.translationDirection()} value={direction || "auto"} onChange={(e) => void useSettings.getState().update({ subtitleTranslationDirection: e.target.value })} className={selectCls}>
          <option value="auto" className={optCls}>{m.translationDirAuto()}</option>
          <option value="en-zh" className={optCls}>{m.translationDirEnZh()}</option>
          <option value="zh-en" className={optCls}>{m.translationDirZhEn()}</option>
        </select>
      )}
    </>
  );
}

export function ConfirmModal({
  title, message, confirmLabel, busyLabel, busy = false, danger = true, onConfirm, onClose,
}: {
  title: string; message: string; confirmLabel: string; busyLabel?: string; busy?: boolean; danger?: boolean; onConfirm: () => void | Promise<void>; onClose: () => void;
}) {
  return (
    <Modal title={title} onClose={() => !busy && onClose()}>
      <div className="space-y-4">
        <p className="text-xs leading-relaxed text-neutral-600 dark:text-neutral-300">{message}</p>
        <div className="flex justify-end gap-2">
          <button type="button" disabled={busy} onClick={onClose} className="rounded-lg px-3 py-1.5 text-xs text-neutral-600 hover:bg-neutral-100 disabled:opacity-50 dark:text-neutral-300 dark:hover:bg-neutral-800">{m.cancel()}</button>
          <button type="button" disabled={busy} onClick={() => void onConfirm()} className={danger ? CLS.btnDanger : CLS.btnPrimary}>{busy && busyLabel ? busyLabel : confirmLabel}</button>
        </div>
      </div>
    </Modal>
  );
}

export function InlineConfirm({ message, confirmLabel, busy = false, onConfirm, onCancel, className = "" }: { message?: string; confirmLabel: string; busy?: boolean; onConfirm: () => void | Promise<void>; onCancel: () => void; className?: string }) {
  return (
    <div className={`flex flex-wrap items-center gap-1.5 text-xs ${className}`}>
      {message && <span className="text-neutral-600 dark:text-neutral-300">{message}</span>}
      <button type="button" disabled={busy} onClick={() => void onConfirm()} className="rounded-lg bg-red-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-red-700 disabled:opacity-50">{confirmLabel}</button>
      <button type="button" disabled={busy} onClick={onCancel} className="rounded-lg border border-neutral-300 px-2 py-1 text-xs hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:hover:bg-neutral-800">{m.cancel()}</button>
    </div>
  );
}

export const SkeletonList = ({ count = 4, heightClass = "h-16" }: { count?: number; heightClass?: string }) => (
  <div className="space-y-2">{Array.from({ length: count }).map((_, i) => <div key={i} className={`${heightClass} animate-pulse rounded-xl bg-neutral-200/70 dark:bg-neutral-800/60`} />)}</div>
);

export function EpisodeFilterBar({
  query, onQueryChange, placeholder = m.podcastSearchEpisodes(), searchType, dataSearchInput = true,
  status, onStatusChange, sort, onSortChange, sortOptions, downloadedOnly, onDownloadedOnlyChange,
  extraBeforeStatus, rightSlot, className = "",
}: {
  query: string; onQueryChange: (q: string) => void; placeholder?: string; searchType?: "search" | "text"; dataSearchInput?: boolean;
  status?: string; onStatusChange?: (v: string) => void; sort?: string; onSortChange?: (v: string) => void;
  sortOptions?: readonly { value: string; label: string }[]; downloadedOnly?: boolean; onDownloadedOnlyChange?: (v: boolean) => void;
  extraBeforeStatus?: React.ReactNode; rightSlot?: React.ReactNode; className?: string;
}) {
  const defaultSorts = [{ value: "newest", label: m.podcastSortNewest() }, { value: "oldest", label: m.podcastSortOldest() }, { value: "title", label: m.podcastSortTitle() }];
  const selCls = "h-8 rounded-lg border border-neutral-300 bg-white px-2 text-xs dark:border-neutral-700 dark:bg-neutral-900";
  return (
    <div className={`flex flex-wrap items-center gap-2 ${className}`}>
      <input type={searchType} data-search-input={dataSearchInput ? "true" : undefined} value={query} onChange={(e) => onQueryChange(e.target.value)} placeholder={placeholder} aria-label={placeholder} className="h-8 min-w-44 flex-1 rounded-lg border border-neutral-300 bg-white px-2.5 text-xs outline-none focus:border-[var(--accent)] dark:border-neutral-700 dark:bg-neutral-900" />
      {extraBeforeStatus}
      {status !== undefined && onStatusChange && (
        <select aria-label={m.podcastStatusAll()} value={status} onChange={(e) => onStatusChange(e.target.value)} className={selCls}>
          <option value="all">{m.podcastStatusAll()}</option>
          <option value="unplayed">{m.podcastStatusUnplayed()}</option>
          <option value="progress">{m.podcastStatusInProgress()}</option>
          <option value="played">{m.podcastStatusPlayed()}</option>
        </select>
      )}
      {sort !== undefined && onSortChange && (
        <select aria-label={sortOptions ? m.podcastSortNewest() : m.sortOrder()} value={sort} onChange={(e) => onSortChange(e.target.value)} className={selCls}>
          {(sortOptions ?? defaultSorts).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </select>
      )}
      {downloadedOnly !== undefined && onDownloadedOnlyChange && (
        <label className="flex cursor-pointer items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
          <input type="checkbox" checked={downloadedOnly} onChange={(e) => onDownloadedOnlyChange(e.target.checked)} className="accent-[var(--accent)]" />
          {m.podcastDownloadedOnly()}
        </label>
      )}
      {rightSlot}
    </div>
  );
}
