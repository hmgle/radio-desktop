import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { PodcastTranscriptCue } from "../../mygo";
import { usePrefersReducedMotion } from "../../hooks/useReducedMotion";
import {
  getValidatedWordUnits,
  nextWordBoundaryDelayMs,
  resolveActiveWordIndex,
  type HighlightClockReading,
} from "../../utils/wordHighlight";

export type TimedCaptionVariant = "bar" | "zen" | "overlay" | "list";

export interface TimedCaptionTextProps {
  cue: PodcastTranscriptCue;
  enabled: boolean;
  rate: number;
  readClock: () => HighlightClockReading;
  /** Changes whenever an external seek, pause, buffering, rate change, or live update occurs. */
  clockRevision: number | string;
  variant: TimedCaptionVariant;
  /** Enclosing line-clamped paragraph element (via callback ref) for truncation fallback. */
  containerEl?: HTMLElement | null;
  /** Extra layout dependency (e.g. font size or viewport dimensions) to re-check truncation. */
  layoutKey?: number | string;
}

const VARIANT_CLASSES: Record<TimedCaptionVariant, { read: string; active: string; unread: string }> = {
  bar: {
    read: "text-neutral-900 dark:text-neutral-100",
    active: "text-[var(--accent)]",
    unread: "text-neutral-400 dark:text-neutral-500",
  },
  zen: {
    read: "text-white/90",
    active: "text-white",
    unread: "text-white/45",
  },
  overlay: {
    read: "text-white/95",
    active: "text-white",
    unread: "text-white/50",
  },
  list: {
    read: "text-neutral-900 dark:text-neutral-100",
    active: "text-neutral-950 dark:text-white underline decoration-[var(--accent)] decoration-2 underline-offset-[3px]",
    unread: "text-neutral-600 dark:text-neutral-400",
  },
};

function isElementClamped(el: HTMLElement): boolean {
  return (
    (el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 2) ||
    (el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 2)
  );
}

/**
 * Renders a single active caption cue with cumulative word/character-level
 * highlighting driven by a single per-boundary setTimeout isolated to this
 * component (zero parent/list re-renders, zero layout shift, aria-live safe).
 * Automatically falls back to plain text when disabled, reduced motion is
 * active, timings are absent/invalid, or the enclosing container truncates text.
 */
export function TimedCaptionText({
  cue,
  enabled,
  rate,
  readClock,
  clockRevision,
  variant,
  containerEl,
  layoutKey,
}: TimedCaptionTextProps) {
  const reducedMotion = usePrefersReducedMotion();
  const units = enabled && !reducedMotion ? getValidatedWordUnits(cue) : null;
  const [truncated, setTruncated] = useState(false);
  const [tick, setTick] = useState(0);
  const stallRef = useRef<{ posMs: number; count: number; rev: number | string; cue: PodcastTranscriptCue | null }>({
    posMs: -1,
    count: 0,
    rev: clockRevision,
    cue: null,
  });

  // Detect line-clamp truncation on mount, cue/layout change, and container resize
  // (never during per-word ticks).
  useLayoutEffect(() => {
    if (!containerEl || !units) {
      setTruncated(false);
      return;
    }
    const measure = () => setTruncated(isElementClamped(containerEl));
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(containerEl);
    return () => ro.disconnect();
  }, [containerEl, cue, units, layoutKey]);

  const activeUnits = units && !truncated ? units : null;
  const reading = activeUnits ? readClock() : null;
  const activeIdx = activeUnits && reading ? resolveActiveWordIndex(activeUnits, reading.positionMs) : -1;

  // Schedule a single timer for the exact next word boundary after the rendered
  // activeIdx. If playback crossed a boundary between render and effect, fire
  // immediately (0ms) so the final word is never skipped; if advancing is false
  // (paused, buffering, or stalled), stop scheduling timers completely. If the
  // clock silently stalls without updating position across consecutive wakes,
  // back off cleanly instead of spinning at 12ms.
  useEffect(() => {
    if (!activeUnits) return;
    const nowReading = readClock();
    const baseDelay = nextWordBoundaryDelayMs(
      activeUnits,
      activeIdx,
      nowReading.positionMs,
      rate,
      nowReading.advancing,
    );
    if (baseDelay === null) {
      stallRef.current = { posMs: -1, count: 0, rev: clockRevision, cue };
      return;
    }
    const prev = stallRef.current;
    let stallCount = 0;
    if (prev.cue === cue && prev.rev === clockRevision && prev.posMs === nowReading.positionMs) {
      stallCount = prev.count + 1;
    }
    stallRef.current = { posMs: nowReading.positionMs, count: stallCount, rev: clockRevision, cue };
    const delay = stallCount >= 3 ? Math.max(baseDelay, 250) : stallCount >= 2 ? Math.max(baseDelay, 100) : baseDelay;
    const id = window.setTimeout(() => setTick((n) => n + 1), delay);
    return () => window.clearTimeout(id);
  }, [activeUnits, activeIdx, rate, clockRevision, tick, readClock, cue]);

  if (!activeUnits) {
    return <>{cue.text}</>;
  }

  const palette = VARIANT_CLASSES[variant];
  return (
    <>
      {activeUnits.map((unit, idx) => {
        const state = idx < activeIdx ? "read" : idx === activeIdx ? "active" : "unread";
        return (
          <span
            key={unit.startUtf16}
            data-word-state={state}
            className={palette[state]}
          >
            {cue.text.slice(unit.startUtf16, unit.endUtf16)}
          </span>
        );
      })}
    </>
  );
}
